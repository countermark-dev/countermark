// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/retailcal"
	"github.com/countermark-dev/countermark/internal/sources"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// KQL databases, as a source of right answers: Fabric Eventhouse and KQL
// databases and Azure Data Explorer (kind kusto), and Azure Monitor Log
// Analytics workspaces (kind loganalytics).
//
//	engine:
//	  kql:
//	    cluster: https://mycluster.westeurope.kusto.windows.net
//	    database: Sales
//	    auth: { method: user }
//	    measures:
//	      - { name: revenue, expr: sum(Amount), table: Orders, date_column: OrderDate }
//
// Every query passes readonly.CheckKQL before it's sent, and is sent with
// Kusto's read-only request properties. Discovery sends only the .show
// commands readonly.CheckKQLShow allows, which it builds itself.
const kindKQL = "kql"

// KQLEnv lets tests and the Kusto emulator use their own endpoint, client
// and token. A token source that returns "" sends no sign-in.
var KQLEnv = struct {
	Tokens               kusto.Tokens
	HTTP                 *http.Client
	LogAnalyticsEndpoint string
}{}

func init() { engineOpeners[kindKQL] = openKQL }

// kqlSource is one KQL database or workspace opened as engine:.
type kqlSource struct {
	client *kusto.Client
	engine *kql.Engine
	label  string // "Azure Data Explorer" or "Log Analytics"
	where  string
	method string
	tokens kusto.Tokens
	signed func() string
	cred   *entra.Credential // nil when KQLEnv.Tokens stands in
	// tenant and clientID are auth.tenant and the app a person signs in
	// with, for doctor's admin consent link.
	tenant, clientID string
}

// kustoDomains are the public cloud Kusto domains that take a token for
// kusto.KustoUserScope: Azure Data Explorer, Fabric Eventhouses and KQL
// databases, and Synapse Data Explorer.
var kustoDomains = []string{".kusto.windows.net", ".kusto.fabric.microsoft.com", ".kusto.azuresynapse.net", ".kusto.data.microsoft.com"}

// kqlUserScope is the delegated permission browser sign-in asks for. See
// kusto.KustoUserScope for why a cluster on a known domain gets the
// cloud-wide resource and any other host its own URI.
func kqlUserScope(kind, cluster string) string {
	if kind == kusto.KindLogAnalytics {
		return kusto.LogAnalyticsUserScope
	}
	u, err := url.Parse(cluster)
	if err != nil || u.Hostname() == "" {
		return kusto.KustoUserScope
	}
	h := strings.ToLower(u.Hostname())
	for _, d := range kustoDomains {
		if strings.HasSuffix(h, d) {
			return kusto.KustoUserScope
		}
	}
	if h == "localhost" || h == "127.0.0.1" || h == "::1" {
		// The Kusto emulator has no sign-in.
		return kusto.KustoUserScope
	}
	return "https://" + h + "/user_impersonation"
}

// kqlPermission names, for doctor, the delegated permission browser
// sign-in needs for a kind, the API it's on, and the role on the data
// that's needed as well.
func kqlPermission(kind string) (perm, api, role string) {
	if kind == kusto.KindLogAnalytics {
		return "Data.Read", "Log Analytics API", "Log Analytics Reader on the workspace"
	}
	return "user_impersonation", "Azure Data Explorer", "the viewer role on the database (Database Viewer in Azure Data Explorer, or Viewer on the KQL database in Fabric)"
}

// AdminConsentURL is the Microsoft Entra page where an admin grants
// consent for an app to one delegated permission, for the whole directory.
func AdminConsentURL(tenant, clientID, scope string) string {
	if tenant == "" {
		tenant = "<directory ID>"
	}
	return "https://login.microsoftonline.com/" + tenant + "/v2.0/adminconsent?client_id=" + clientID + "&scope=" + scope + "&redirect_uri=http://localhost"
}

// kqlSignInFailed explains a failed browser sign-in that needs an admin:
// the directory doesn't let people consent to the app themselves, or the
// app isn't set up for the permission. It reports whether it changed c.
func kqlSignInFailed(c *Check, s *kqlSource, err error) bool {
	perm, api, role := kqlPermission(s.client.Kind)
	raw := err.Error()
	if u := errors.Unwrap(err); u != nil {
		raw += " " + u.Error()
	}
	switch {
	case strings.Contains(raw, "AADSTS650057"):
		c.Why = fmt.Sprintf("The Countermark app can't ask for %s on %s yet.", perm, api)
		c.Fix = "Sign in through the Azure CLI for now: set auth: { method: azure-cli } under engine.kql, then run: az login"
	case entra.AppBlocked(err):
		app := "the Countermark app"
		if s.clientID != entra.DefaultClientID {
			app = "the app"
		}
		c.Why = fmt.Sprintf("Your directory needs an admin to consent before %s can use %s on %s for you.", app, perm, api)
		c.Fix = fmt.Sprintf("Ask an admin for admin consent for %s (client ID %s) for the delegated permission %s on %s. "+
			"Or sign in through the Azure CLI meanwhile: set auth: { method: azure-cli } under engine.kql, then run: az login. "+
			"The admin grants consent here: %s",
			app, s.clientID, perm, api, AdminConsentURL(s.tenant, s.clientID, s.client.TokenScope()))
	default:
		return false
	}
	c.Note = "Reading the data also needs " + role + "."
	return true
}

func openKQL(ctx context.Context, cfg *config.Config) (*Conn, error) {
	kind := strings.ToLower(strings.TrimSpace(cfg.Agent.String("kind")))
	if kind == "" {
		kind = kusto.KindKusto
	}
	c := &kusto.Client{Kind: kind, HTTP: KQLEnv.HTTP}
	s := &kqlSource{client: c}
	switch kind {
	case kusto.KindKusto:
		cluster := strings.TrimRight(strings.TrimSpace(cfg.Agent.String("cluster")), "/")
		if cluster == "" {
			return nil, &config.Error{What: "engine.kql has no cluster",
				Fix: "add cluster: <query URI>, like https://mycluster.westeurope.kusto.windows.net, or an Eventhouse's query URI from its details page in Fabric"}
		}
		if err := checkCluster(cluster); err != nil {
			return nil, err
		}
		c.Cluster = cluster
		c.Database = strings.TrimSpace(cfg.Agent.String("database"))
		if c.Database == "" {
			return nil, &config.Error{What: "engine.kql has no database", Fix: "add database: <name>, the KQL database to read"}
		}
		if _, err := readonly.KQLSchemaCommand(c.Database); err != nil {
			return nil, &config.Error{What: "engine.kql.database is " + strconv.Quote(c.Database), Fix: "use the database's name: letters, digits, spaces, dots, dashes and underscores"}
		}
		if v := strings.TrimSpace(cfg.Agent.String("scope")); v != "" {
			c.Scope = v
		}
		s.label = "Kusto"
		s.where = fmt.Sprintf("%s, database %s", cluster, c.Database)
	case kusto.KindLogAnalytics:
		c.Workspace = strings.TrimSpace(cfg.Agent.Workspace)
		if c.Workspace == "" {
			return nil, &config.Error{What: "engine.kql has kind loganalytics but no workspace",
				Fix: "add workspace: <workspace ID>, the GUID on the workspace's Overview page in the Azure portal"}
		}
		if cfg.Agent.String("cluster") != "" || cfg.Agent.String("database") != "" {
			return nil, &config.Error{What: "engine.kql has kind loganalytics and a cluster or database",
				Fix: "a Log Analytics workspace takes only workspace: <workspace ID>; leave out cluster and database"}
		}
		c.Cluster = kusto.LogAnalyticsEndpoint
		if KQLEnv.LogAnalyticsEndpoint != "" {
			c.Cluster = KQLEnv.LogAnalyticsEndpoint
		}
		s.label = "Log Analytics"
		s.where = "workspace " + c.Workspace
	default:
		return nil, &config.Error{What: "engine.kql.kind is " + kind,
			Fix: "use kusto (Fabric Eventhouse, KQL database or Azure Data Explorer) or loganalytics (an Azure Monitor Log Analytics workspace)"}
	}

	// auth.method user, the default, is the browser sign-in Fabric uses:
	// the Countermark app, the same saved sign-in, auth.tenant, time limit
	// and device code fallback. It asks only for a read permission.
	s.method = cfg.Auth.Method
	switch s.method {
	case "", "user":
		s.method = "user"
	case "azure-cli", "service-principal", "env", "token":
	default:
		return nil, &config.Error{What: fmt.Sprintf("engine.kql.auth.method %q doesn't work with KQL", s.method),
			Fix: "use user (browser sign-in, the default), azure-cli (after az login), service-principal, env or token: KQL signs in with Microsoft Entra"}
	}
	cfg.Auth.Method = s.method
	if s.method == "user" && c.Scope == "" {
		c.Scope = kqlUserScope(kind, c.Cluster)
	}
	var err error
	if s.tenant, err = authSetting(cfg, "tenant", "tenant_id"); err != nil {
		return nil, err
	}
	if s.clientID, err = authSetting(cfg, "client_id"); err != nil {
		return nil, err
	}
	if s.clientID == "" {
		s.clientID = entra.DefaultClientID
	}
	s.tokens = KQLEnv.Tokens
	s.signed = func() string { return "auth.method " + s.method }
	if s.tokens == nil {
		cred, err := fabricCredential(cfg)
		if err != nil {
			return nil, err
		}
		s.tokens = cred
		s.cred = cred
		s.signed = func() string { return signedInDetail(cred) }
	}
	c.Tokens = s.tokens
	s.where += ", with Microsoft Entra (" + s.method + ")"

	e := &kql.Engine{Run: c.Query}
	e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) { return kqlTables(ctx, c) }
	s.engine = e
	return openKQLSource(cfg, s)
}

// checkCluster takes an https query URI, or http to this machine for the
// Kusto emulator, which has no TLS.
func checkCluster(cluster string) error {
	u, err := url.Parse(cluster)
	if err != nil || u.Host == "" {
		return &config.Error{What: "engine.kql.cluster is " + cluster, Fix: "use the query URI, like https://mycluster.westeurope.kusto.windows.net"}
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if h == "localhost" || h == "127.0.0.1" || h == "::1" {
			return nil
		}
	}
	return &config.Error{What: "engine.kql.cluster is " + cluster,
		Fix: "use an https:// query URI; only the Kusto emulator on this machine may use http://localhost"}
}

// openKQLSource reads the measures and the sources: list and builds the
// connection, as openSQLSource does for SQL.
func openKQLSource(cfg *config.Config, s *kqlSource) (*Conn, error) {
	ms, err := sqlm.ParseMeasures(kindKQL, cfg.Agent.Settings["measures"])
	var se *sqlm.SettingError
	if errors.As(err, &se) {
		return nil, &config.Error{What: se.What, Fix: se.Fix}
	}
	if err != nil {
		return nil, err
	}
	s.engine.Measures = ms
	groups := sqlm.Groups(ms)

	var files []model.TruthSource
	auto := false
	var only []string
	max := tableDefault
	for _, src := range cfg.Sources {
		switch {
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Auto:
			auto = true
		case src.Kind == "tables":
			auto = true
			only = append(only, strings.TrimSpace(fmt.Sprint(src.Value)))
			if v, ok := src.Settings["max"]; ok {
				n, err := strconv.Atoi(fmt.Sprint(v))
				if err != nil || n < 1 {
					return nil, &config.Error{What: fmt.Sprintf("tables: %v has max %v", src.Value, v), Fix: "use a whole number of 1 or more"}
				}
				max = n
			}
		default:
			return nil, &config.Error{What: fmt.Sprintf("a %s source doesn't work with engine: kql", src.Kind),
				Fix: "use auto (the measures in countermark.yaml, or the tables when there are none), tables:, or a question file"}
		}
	}

	var srcs []model.TruthSource
	if auto && len(ms) > 0 {
		var once sync.Once
		var cats []*model.Catalog
		read := func(i int) sources.Discover {
			return func(ctx context.Context) (*model.Catalog, error) {
				once.Do(func() { cats = s.engine.Catalogs(ctx, groups) })
				return cats[i], nil
			}
		}
		for i, g := range groups {
			srcs = append(srcs, &sources.Model{KindName: kindKQL + "-measures", Label: kindKQL + ":" + groupLabel(g, groups), Read: read(i),
				GradeOf: g.Grade, Decorate: definitions(g)})
		}
	} else if auto {
		if only != nil {
			inner := s.engine.Tables
			s.engine.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) {
				ts, num, err := inner(ctx)
				return pickTables(ts, only), num, err
			}
		}
		srcs = append(srcs, &sources.Tables{KindName: kindKQL + "-tables", Label: "table:" + kindKQL, Max: max,
			Read: func(ctx context.Context) (*model.Catalog, error) { return s.engine.TableCatalog(ctx, s.label) }})
	}
	srcs = append(srcs, files...)
	if len(srcs) == 0 {
		return nil, &config.Error{What: "there are no sources", Fix: "add - auto under sources:"}
	}
	computed := s.label + " (the measures in countermark.yaml)"
	if len(ms) == 0 {
		computed = s.label + " (table mode)"
	}
	c := s.client
	var read dbread.Reader
	note := ""
	if c.Kind == kusto.KindLogAnalytics {
		read = dbread.LogAnalytics(func(ctx context.Context) (*dbread.Metadata, error) { return laMetadata(ctx, c) })
	} else {
		read = dbread.Kusto(c.Database, c.Show)
		note = history.NoteFor(kindKQL)
		if eventhouse(c.Cluster) {
			read = eventhouseHistory(read)
		}
	}
	// gen --from-history reads the history discovery reads: .show queries,
	// sent only as readonly.CheckKQLShow allows, and parsed as KQL. Log
	// Analytics keeps none, and its catalog says so.
	var hist *History
	if len(ms) > 0 {
		hist = &History{Label: s.label, Measures: history.KQLMeasures(ms), Note: note, Source: history.SQL{
			ReadCatalog: func(ctx context.Context) (*discover.Catalog, error) { return read(ctx, s.engine.Execute) }}}
	}
	return &Conn{
		Label:      s.label,
		Engine:     s.engine,
		ComputedBy: computed,
		Sources:    srcs,
		Doctor:     func(ctx context.Context) []Check { return kqlDoctor(ctx, s, groups, auto) },
		Discovery: &Discovery{Engine: kindKQL, Label: s.label, Read: read, Run: s.engine.Execute, D: dbread.KQLDialect, Measures: ms,
			Prober: func() discover.Prober { return &dbread.KQLProber{Run: s.engine.Execute} },
			Finish: func(r *discover.Result) { discover.ToKQL(r, kql.Ident) }},
		History: hist,
	}, nil
}

// laMetadata fetches a workspace's metadata for discovery.
func laMetadata(ctx context.Context, c *kusto.Client) (*dbread.Metadata, error) {
	m, err := c.Metadata(ctx)
	if err != nil {
		return nil, err
	}
	out := &dbread.Metadata{}
	for _, t := range m.Tables {
		mt := dbread.MetaTable{Name: t.Name}
		for _, col := range t.Columns {
			mt.Columns = append(mt.Columns, dbread.MetaColumn{Name: col.Name, Type: col.Type})
		}
		out.Tables = append(out.Tables, mt)
	}
	for _, f := range m.Functions {
		out.Functions = append(out.Functions, dbread.MetaFunction{Name: f.Name, Body: f.Body, Parameters: f.Parameters})
	}
	return out, nil
}

var kqlNumeric = map[string]bool{"int": true, "long": true, "real": true, "double": true, "decimal": true}

// kqlTables lists the tables, materialized views and columns, for table
// mode: from the database schema for Kusto, from the metadata for Log
// Analytics.
func kqlTables(ctx context.Context, c *kusto.Client) ([]model.Table, map[string]bool, error) {
	type col struct{ name, typ string }
	var names []string
	cols := map[string][]col{}
	if c.Kind == kusto.KindLogAnalytics {
		m, err := c.Metadata(ctx)
		if err != nil {
			return nil, nil, err
		}
		for _, t := range m.Tables {
			names = append(names, t.Name)
			for _, cl := range t.Columns {
				cols[t.Name] = append(cols[t.Name], col{cl.Name, cl.Type})
			}
		}
	} else {
		cmd, err := readonly.KQLSchemaCommand(c.Database)
		if err != nil {
			return nil, nil, err
		}
		t, err := c.Show(ctx, cmd)
		if err != nil {
			return nil, nil, err
		}
		ts, err := dbread.KustoSchema(t)
		if err != nil {
			return nil, nil, err
		}
		for _, tb := range ts {
			names = append(names, tb.Name)
			for _, cl := range tb.Columns {
				cols[tb.Name] = append(cols[tb.Name], col{cl.Name, cl.Type})
			}
		}
	}
	var out []model.Table
	numeric := map[string]bool{}
	for _, n := range names {
		t := model.Table{Name: n}
		for _, cl := range cols[n] {
			typ := strings.ToLower(strings.TrimPrefix(cl.typ, "System."))
			key := keyish(cl.name)
			if kqlNumeric[typ] {
				numeric[n+"["+cl.name+"]"] = true
			}
			t.Columns = append(t.Columns, model.Column{Name: cl.name, Numeric: kqlNumeric[typ] && !key, Key: key})
		}
		out = append(out, t)
	}
	return out, numeric, nil
}

// kqlErrors are the fixes for the failures people meet first.
var kqlErrors = map[int]Check{
	http.StatusUnauthorized: {Code: "auth",
		Why: "The service didn't take the sign-in token.",
		Fix: "Sign in again, and check that the cluster or workspace is in the directory you sign in to (auth.tenant)."},
	http.StatusForbidden: {Code: "permission",
		Why: "The sign-in can't read the database or workspace.",
		Fix: "Give it the viewer role on the database (Database Viewer in Azure Data Explorer, or Viewer on the KQL database in Fabric), or Log Analytics Reader on the workspace."},
	http.StatusNotFound: {Code: "config",
		Why: "The cluster, database or workspace wasn't found.",
		Fix: "Check engine.kql.cluster and database, or the workspace ID."},
	http.StatusBadRequest: {Code: "config",
		Why: "The service couldn't run the query. A table or column may not exist.",
		Fix: "Check table, date_column, dimensions and expr against the database's tables. expr is one KQL aggregate, like sum(Amount)."},
}

func explainKQL(c *Check, err error) {
	if problemCheck(c, err) {
		return
	}
	var ae *kusto.APIError
	if errors.As(err, &ae) {
		if e, ok := kqlErrors[ae.Status]; ok {
			c.Code, c.Why, c.Fix = e.Code, e.Why, e.Fix
		}
	}
}

func kqlDoctor(ctx context.Context, s *kqlSource, groups []*sqlm.Group, auto bool) []Check {
	var out []Check
	c := s.client
	in := Check{Name: "Signed in to Microsoft Entra"}
	tok, err := s.tokens.Token(ctx, c.TokenScope())
	if err != nil {
		in.Code, in.Detail = "auth", ErrText(err)
		if !signInProblem(&in, err) && !(s.method == "user" && kqlSignInFailed(&in, s, err)) {
			in.Fix = signInFix(s.method)
		}
		return append(out, in)
	}
	in.OK, in.Detail = true, s.signed()
	if tok == "" {
		in.Detail = "no sign-in: the Kusto emulator on this machine has none"
	}
	out = append(out, in)
	if s.method == "user" && tok != "" {
		perm, api, role := kqlPermission(c.Kind)
		out = append(out, Check{Name: "Read permission for the app", OK: true,
			Detail: fmt.Sprintf("%s on %s, granted to client ID %s", perm, api, s.clientID),
			Note:   "Reading the data also needs " + role + "."})
		if s.cred != nil {
			if saved, d := s.cred.CacheStatus(); saved {
				out = append(out, Check{Name: "Sign-in saved", OK: true, Detail: d})
			} else {
				out = append(out, Check{Name: "Sign-in saved", Warn: true, OK: true, Detail: d,
					Fix: "On a server with no keychain, use auth.method azure-cli or service-principal under engine.kql."})
			}
		}
	}

	name := "Connected to " + s.label
	if _, err := s.engine.Execute(ctx, "print v = 1"); err != nil {
		ch := Check{Name: name, Detail: ErrText(err), Code: "unreachable"}
		explainKQL(&ch, err)
		return append(out, ch)
	}
	out = append(out, Check{Name: name, OK: true, Detail: s.where})

	if c.Kind == kusto.KindLogAnalytics {
		out = append(out, Check{Name: "Read-only", OK: true,
			Detail: "every query is checked by Countermark's KQL guard; the Log Analytics query API has no way to write"})
		if _, err := c.Metadata(ctx); err != nil {
			ch := Check{Name: "Workspace metadata readable", Warn: true, OK: true, Detail: ErrText(err),
				Why: "Discovery and table mode read the tables and saved functions from the workspace's metadata.",
				Fix: "Give the sign-in Log Analytics Reader on the workspace."}
			out = append(out, ch)
		} else {
			out = append(out, Check{Name: "Workspace metadata readable", OK: true, Detail: "tables and saved functions"})
		}
	} else {
		out = append(out, Check{Name: "Read-only", OK: true,
			Detail: "every query is checked by Countermark's KQL guard and sent with request_readonly, request_readonly_hardline and x-ms-readonly"})
		out = append(out, kqlShowChecks(ctx, c)...)
	}
	if !auto {
		return out
	}
	if len(s.engine.Measures) == 0 {
		cat, err := s.engine.TableCatalog(ctx, s.label)
		if err != nil {
			ch := Check{Name: "Tables readable", Detail: ErrText(err), Code: "permission",
				Fix: "Give the sign-in permission to read the tables, or list measures under engine.kql.measures."}
			explainKQL(&ch, err)
			return append(out, ch)
		}
		if len(cat.Tables) == 0 {
			return append(out, Check{Name: "Tables readable", Code: "config", Detail: "no tables found",
				Why: "Table mode asks about the tables the sign-in can see, and it sees none.",
				Fix: "Check the database, or the tables: source, and that the sign-in can read them."})
		}
		return append(out, Check{Name: "Tables readable", OK: true, Warn: true,
			Detail: plural(len(cat.Tables), "table") + ", table mode",
			Why:    "With no measures, answers are shown but not scored (grade C).",
			Fix:    "List measures under engine.kql.measures for scored answers. See https://countermark.sh/docs/kql"})
	}
	for _, g := range groups {
		first, last, dateErr := s.engine.DateRange(ctx, g)
		for _, m := range g.Measures {
			out = append(out, kqlMeasureCheck(ctx, s, m, first.Format("2006-01-02")+" to "+last.Format("2006-01-02"), dateErr))
		}
		if g.Calendar != nil && dateErr == nil {
			out = append(out, kqlCalendarCheck(ctx, s, g))
		}
	}
	return out
}

// kqlCalendarCheck reads a group's calendar table the way gen does, and
// says why it can't be used when it can't.
func kqlCalendarCheck(ctx context.Context, s *kqlSource, g *sqlm.Group) Check {
	name := "Fiscal calendar for " + g.Table
	rc, err := s.engine.RetailCalendar(ctx, g)
	if err != nil {
		c := Check{Name: name, Code: "config", Detail: ErrText(err),
			Why: "Without it there are no questions about fiscal periods, quarters or weeks. Questions about calendar years still run.",
			Fix: "Check calendar: under the measures on " + g.Table + ". See https://countermark.sh/docs/config#measures"}
		var re *retailcal.Error
		if errors.As(err, &re) {
			c.Detail = g.Calendar.Table + " can't be used"
			c.Why = re.Reason + " Without it there are no questions about fiscal periods, quarters or weeks."
		} else {
			explainKQL(&c, err)
		}
		return c
	}
	return Check{Name: name, OK: true, Detail: retailcal.Describe(*g.Calendar, rc)}
}

// EventhouseHistoryNote is what doctor and discovery say when .show queries
// comes back empty on a Fabric Eventhouse or KQL database. In our live test
// on December 21, 2026 it returned none of the 60 queries the same sign-in
// had sent, while Azure Data Explorer returned all of them (#135).
const EventhouseHistoryNote = "On a Fabric Eventhouse or KQL database, .show queries comes back empty, even for queries your own sign-in ran, " +
	"so discovery and gen --from-history propose nothing from history there. Everything else works."

// eventhouse reports whether a query URI is a Fabric Eventhouse or KQL database.
func eventhouse(cluster string) bool {
	u, err := url.Parse(cluster)
	return err == nil && strings.HasSuffix(strings.ToLower(u.Hostname()), ".kusto.fabric.microsoft.com")
}

// eventhouseHistory adds a note to the catalog when an Eventhouse's
// .show queries could be sent but gave no history.
func eventhouseHistory(read dbread.Reader) dbread.Reader {
	return func(ctx context.Context, run dbread.Exec) (*discover.Catalog, error) {
		cat, err := read(ctx, run)
		if err != nil || cat == nil {
			return cat, err
		}
		for _, d := range cat.Defs {
			if d.Kind == "history" {
				return cat, nil
			}
		}
		for _, u := range cat.Unread {
			if strings.Contains(u, ".show queries") {
				return cat, nil
			}
		}
		cat.Unread = append(cat.Unread, "query history: .show queries came back empty. "+EventhouseHistoryNote)
		return cat, nil
	}
}

// kqlShowChecks says which of discovery's .show commands the sign-in may
// send. Only the schema is needed; the rest add evidence.
func kqlShowChecks(ctx context.Context, c *kusto.Client) []Check {
	cmd, _ := readonly.KQLSchemaCommand(c.Database)
	var out []Check
	if _, err := c.Show(ctx, cmd); err != nil {
		ch := Check{Name: "Database schema readable", OK: true, Warn: true, Detail: ErrText(err),
			Why: "Discovery and table mode read the tables and columns with .show database schema.",
			Fix: "Give the sign-in the viewer role on the database."}
		return append(out, ch)
	}
	out = append(out, Check{Name: "Database schema readable", OK: true, Detail: ".show database schema"})
	var missing []string
	emptyHistory := false
	for _, cmd := range []string{".show functions", ".show materialized-views", ".show queries"} {
		t, err := c.Show(ctx, cmd)
		if err != nil {
			missing = append(missing, cmd)
		} else if cmd == ".show queries" && (t == nil || len(t.Rows) == 0) {
			emptyHistory = true
		}
	}
	if len(missing) > 0 {
		out = append(out, Check{Name: "Definitions and history readable", OK: true, Warn: true, Detail: "can't send " + strings.Join(missing, ", "),
			Why: "Discovery reads stored functions, materialized views and recent queries as evidence for what a measure means.",
			Fix: "Give the sign-in the viewer role on the database. .show queries shows each user their own queries."})
	} else {
		out = append(out, Check{Name: "Definitions and history readable", OK: true, Detail: ".show functions, .show materialized-views, .show queries"})
	}
	if emptyHistory && eventhouse(c.Cluster) {
		out = append(out, Check{Name: "Query history", OK: true, Detail: "came back empty: .show queries returned no queries",
			Note: EventhouseHistoryNote})
	}
	return out
}

func kqlMeasureCheck(ctx context.Context, s *kqlSource, m sqlm.Measure, dates string, dateErr error) Check {
	cols := append([]string{m.DateColumn}, m.Dimensions...)
	if _, err := s.engine.Execute(ctx, s.engine.Probe(m)); err != nil {
		c := Check{Name: "Measure " + m.Name, Code: "config", Detail: ErrText(err),
			Why: fmt.Sprintf("Countermark couldn't read %s from %s.", strings.Join(cols, ", "), m.Table),
			Fix: fmt.Sprintf("Check that %s exists and has those columns, and that the sign-in can read it.", m.Table)}
		var re *readonly.Error
		if errors.As(err, &re) {
			c.Why = "filter or joins make a query that might not only read, so it wasn't sent."
			c.Fix = "Write filter as one KQL condition, like Status != \"Cancelled\"."
		}
		return c
	}
	text, err := s.engine.Compile(model.Query{Measure: m.Name})
	var t *model.ResultTable
	if err == nil {
		t, err = s.engine.Execute(ctx, text)
	}
	if err != nil {
		var re *readonly.Error
		c := Check{Name: "Measure " + m.Name, Code: "config", Detail: ErrText(err),
			Why: "The test query with expr failed: " + text,
			Fix: fmt.Sprintf("Check expr for %s. It's one KQL aggregate, like sum(Amount) or dcount(CustomerId).", m.Name)}
		if errors.As(err, &re) {
			c.Why = "expr makes a query that might not only read, so it wasn't sent."
			c.Fix = "Write expr as one KQL aggregate, like sum(Amount), with no ; no dot commands and no plugins."
		}
		return c
	}
	if len(t.Rows) != 1 || len(t.Rows[0]) == 0 || t.Rows[0][0].Num == nil {
		return Check{Name: "Measure " + m.Name, Warn: true, Detail: m.Table + ": the test query gave no number",
			Why: "expr over the whole table returned no rows, or null, or text.",
			Fix: fmt.Sprintf("Check that %s has rows, and that expr returns a number.", m.Table)}
	}
	if dateErr != nil {
		return Check{Name: "Measure " + m.Name, Warn: true, Detail: m.Table + ": no dates in " + m.DateColumn,
			Why: "Without dates there are no questions about years, quarters or months.",
			Fix: "Check that " + m.DateColumn + " is a datetime column with values."}
	}
	return Check{Name: "Measure " + m.Name, OK: true, Detail: m.Table + ", dates " + dates}
}
