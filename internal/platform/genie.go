// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

func init() { Register(config.KindGenie, "Databricks Genie space", openGenie) }

// GenieEnv replaces parts of the Genie connection in tests.
var GenieEnv = struct {
	Tokens databricks.Tokens
	HTTP   *http.Client
	Sleep  func(ctx context.Context, d time.Duration) error
}{}

func genieSettings(cfg *config.Config) (databricks.Settings, []model.TruthSource, error) {
	s := databricks.Settings{Space: cfg.Agent.Name, Warehouse: cfg.Agent.String("warehouse")}
	if s.Space == "" {
		s.Space = cfg.Agent.String("space") // the space's title or ID, under its own name
	}
	var files []model.TruthSource
	for _, src := range cfg.Sources {
		switch {
		case src.Auto, src.Kind == "examples", src.Kind == "space":
			s.Auto = true
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Kind == "metric_view":
			ref := databricks.ViewRef{Name: fmt.Sprint(src.Value)}
			if src.Value == true || ref.Name == "" {
				return s, nil, &config.Error{What: "a metric_view source needs its full name", Fix: "write it like metric_view: main.sales.orders_mv"}
			}
			if v, ok := src.Settings["fiscal_start_month"]; ok {
				n, err := strconv.Atoi(fmt.Sprint(v))
				if err != nil || n < 1 || n > 12 {
					return s, nil, &config.Error{What: fmt.Sprintf("fiscal_start_month for %s is %v", ref.Name, v), Fix: "use a month number from 1 to 12"}
				}
				ref.FiscalStart = n
			}
			s.MetricViews = append(s.MetricViews, ref)
		case src.Kind == "tables":
			if src.Value == true {
				return s, nil, &config.Error{What: "a tables source needs a table or schema name", Fix: "write it like tables: main.sales (every table in it) or main.sales.orders"}
			}
			s.Tables = append(s.Tables, fmt.Sprint(src.Value))
			if v, ok := src.Settings["max"]; ok {
				s.TableMax, _ = strconv.Atoi(fmt.Sprint(v))
			}
		case src.Kind == "dashboard":
			ref, err := dashboardRef(src)
			if err != nil {
				return s, nil, err
			}
			s.Dashboards = append(s.Dashboards, ref)
		case src.Kind == "model":
			return s, nil, &config.Error{What: "a Genie space reads metric views, not models", Fix: "use metric_view: catalog.schema.view"}
		default:
			return s, nil, &config.Error{What: fmt.Sprintf("a Genie space can't use a %s source", src.Kind), Fix: "use auto, metric_view:, tables:, dashboard: or file:"}
		}
	}
	if cfg.Agent.DataOnly {
		if s.Auto {
			return s, nil, &config.Error{What: "auto reads a Genie space's sources, and this agent isn't one",
				Fix: "name the sources: - metric_view: catalog.schema.view or - tables: catalog.schema"}
		}
		if s.Warehouse == "" {
			return s, nil, &config.Error{What: "engine.databricks.warehouse is missing", Fix: "set it to the ID of a SQL warehouse you can use"}
		}
		return s, files, nil
	}
	if s.Space == "" {
		return s, nil, &config.Error{What: "agent.name is missing", Fix: "set it to the Genie space's title or ID"}
	}
	return s, files, nil
}

// dashboardRef reads a dashboard source: its ID, or its address, and the
// pages and widgets to read.
func dashboardRef(src config.Source) (databricks.DashboardRef, error) {
	v, _ := src.Value.(string)
	if v == "" {
		return databricks.DashboardRef{}, &config.Error{What: "a dashboard source needs the dashboard's ID",
			Fix: "write it like dashboard: 01ef0123456789abcdef0123456789ab (the part after /dashboardsv3/ in its address)"}
	}
	id, err := databricks.DashboardID(v)
	if err != nil {
		return databricks.DashboardRef{}, &config.Error{What: err.Error(), Fix: "copy the ID from the dashboard's address, after /dashboardsv3/"}
	}
	ref := databricks.DashboardRef{ID: id}
	for k, dst := range map[string]*[]string{"pages": &ref.Pages, "widgets": &ref.Widgets} {
		raw, ok := src.Settings[k]
		if !ok {
			continue
		}
		list, ok := stringList(raw)
		if !ok {
			return ref, &config.Error{What: fmt.Sprintf("%s for dashboard %s isn't a list of names", k, id),
				Fix: fmt.Sprintf("write it like %s: [Overview, Regions]", k)}
		}
		*dst = list
	}
	for k := range src.Settings {
		if k != "pages" && k != "widgets" {
			return ref, &config.Error{What: fmt.Sprintf("a dashboard source has no setting %s", k), Fix: "use pages: or widgets:"}
		}
	}
	return ref, nil
}

// stringList reads a list of names, or one name, or names split by commas.
func stringList(v any) ([]string, bool) {
	var out []string
	switch t := v.(type) {
	case string:
		for _, p := range strings.Split(t, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	case []any:
		for _, x := range t {
			s, ok := x.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return nil, false
			}
			out = append(out, strings.TrimSpace(s))
		}
	default:
		return nil, false
	}
	return out, len(out) > 0
}

func genieHost(cfg *config.Config) string {
	if h := cfg.Agent.Workspace; h != "" {
		return databricks.NormalizeHost(h)
	}
	return databricks.NormalizeHost(os.Getenv("DATABRICKS_HOST"))
}

// genieTokens picks the sign-in from auth.method.
func genieTokens(cfg *config.Config, host string) (databricks.Tokens, error) {
	get := func(keys ...string) string {
		v, _ := authSetting(cfg, keys...)
		return v
	}
	entraTokens := func(method string) (databricks.Tokens, error) {
		o := entra.Options{Method: method, TenantID: get("tenant", "tenant_id"), ClientID: get("client_id"),
			ClientSecret: get("client_secret"), CertPath: get("certificate"), CertPassword: get("certificate_password")}
		cred, err := entra.New(o)
		var se *entra.SettingError
		if errors.As(err, &se) {
			return nil, &config.Error{What: se.What, Fix: se.Fix}
		}
		if err != nil {
			return nil, err
		}
		return databricks.EntraTokens{T: cred}, nil
	}
	switch cfg.Auth.Method {
	case "user", "oauth", "":
		u := &databricks.UserOAuth{Host: host, Open: databricks.OpenBrowser, Prompt: func(msg string) { fmt.Fprintln(os.Stderr, msg) }}
		if dir, err := os.UserCacheDir(); err == nil {
			u.Store = entra.NewSealedFile(filepath.Join(dir, "countermark"), "databricks-tokens.bin", nil)
		}
		return u, nil
	case "token":
		t := get("token")
		if t == "" {
			return nil, &config.Error{What: "auth.token is missing", Fix: "set it from an environment variable: token: ${DATABRICKS_TOKEN}"}
		}
		return databricks.StaticToken(t), nil
	case "service-principal":
		if get("tenant", "tenant_id") != "" {
			// A Microsoft Entra ID service principal on Azure Databricks.
			return entraTokens("service-principal")
		}
		id, secret := get("client_id"), get("client_secret")
		if id == "" || secret == "" {
			return nil, &config.Error{What: "a service principal needs client_id and client_secret",
				Fix: "set them from environment variables: client_id: ${DATABRICKS_CLIENT_ID}, client_secret: ${DATABRICKS_CLIENT_SECRET}"}
		}
		return &databricks.ClientCredentials{Host: host, ClientID: id, Secret: secret}, nil
	case "env":
		if t := os.Getenv("DATABRICKS_TOKEN"); t != "" {
			return databricks.StaticToken(t), nil
		}
		if id, secret := os.Getenv("DATABRICKS_CLIENT_ID"), os.Getenv("DATABRICKS_CLIENT_SECRET"); id != "" && secret != "" {
			return &databricks.ClientCredentials{Host: host, ClientID: id, Secret: secret}, nil
		}
		return nil, &config.Error{What: "auth.method env found no Databricks credentials",
			Fix: "set DATABRICKS_TOKEN, or DATABRICKS_CLIENT_ID and DATABRICKS_CLIENT_SECRET"}
	case "azure-cli":
		return entraTokens("azure-cli")
	case "databricks-cli":
		return &databricks.CLITokens{Host: host, Profile: get("profile")}, nil
	}
	return nil, &config.Error{What: fmt.Sprintf("auth.method %s doesn't work with Databricks", cfg.Auth.Method),
		Fix: "use user, service-principal, token, env, azure-cli or databricks-cli"}
}

func openGenie(ctx context.Context, cfg *config.Config) (*Conn, error) {
	settings, files, err := genieSettings(cfg)
	if err != nil {
		return nil, err
	}
	host := genieHost(cfg)
	if host == "" {
		what := "agent.workspace is missing"
		if cfg.Agent.DataOnly {
			what = "engine.databricks.workspace is missing"
		}
		return nil, &config.Error{What: what, Fix: "set it to the workspace URL, like https://adb-1234567890123456.7.azuredatabricks.net"}
	}
	tokens := GenieEnv.Tokens
	if tokens == nil {
		if tokens, err = genieTokens(cfg, host); err != nil {
			return nil, err
		}
	}
	c := databricks.NewClient(host, tokens)
	c.HTTP, c.Sleep = GenieEnv.HTTP, GenieEnv.Sleep
	if c.HTTP == nil && DebugLog != nil {
		c.HTTP = httplog.Client(DebugLog, 5*time.Minute, DebugFull)
	}
	s := &databricks.Session{C: c, S: settings}
	computedBy := "Databricks SQL on the space's SQL warehouse"
	if cfg.Agent.DataOnly {
		computedBy = "Databricks SQL on the SQL warehouse " + settings.Warehouse
	}
	return &Conn{
		Label:      "Databricks Genie space",
		Engine:     s.Engine(),
		ComputedBy: computedBy,
		AskNote:    GenieCostNote,
		Currency:   "$",
		LoadSources: func(ctx context.Context) ([]model.TruthSource, error) {
			srcs, err := s.Build(ctx)
			if err != nil {
				var sd *databricks.SetupDenied
				if errors.As(err, &sd) && len(files) > 0 {
					return files, nil
				}
				return nil, err
			}
			return append(srcs, files...), nil
		},
		Agent: func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			if _, err := s.Build(ctx); err != nil {
				var sd *databricks.SetupDenied
				if !errors.As(err, &sd) {
					return nil, err
				}
			}
			return s.Agent(ctx)
		},
		Explain: s.Explain,
		LeftBehind: func() string {
			c.RetryDeletes()
			n, err := c.Undeleted()
			if n == 0 {
				return ""
			}
			return plural(n, "test conversation") + " couldn't be deleted from the Genie space (" + deleteReason(err) + "). You can delete them in Genie."
		},
		Doctor: func(ctx context.Context) []Check {
			return genieDoctor(ctx, s, cfg.Auth.Method, tokens, cfg.Agent.DataOnly)
		},
	}, nil
}

func genieDoctor(ctx context.Context, s *databricks.Session, method string, tokens databricks.Tokens, dataOnly bool) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }
	if method == "" {
		method = "user"
	}
	if _, err := tokens.Token(ctx); err != nil {
		c := Check{Name: "Signed in to Databricks", Code: "auth", Detail: ErrText(err), Fix: genieSignInFix(method)}
		if problemCheck(&c, err) {
			c.Name = "Databricks workspace answers"
		}
		add(c)
		return out
	}
	add(Check{Name: "Signed in to Databricks", OK: true, Detail: "auth.method " + method})
	if u, ok := tokens.(*databricks.UserOAuth); ok {
		if saved, d := u.CacheStatus(); saved {
			add(Check{Name: "Sign-in saved", OK: true, Detail: d})
		} else {
			add(Check{Name: "Sign-in saved", Warn: true, Detail: d, Fix: "On a server with no keychain, use a service principal: auth.method service-principal"})
		}
	}
	if !dataOnly && !genieSpaceChecks(ctx, s, method, add) {
		return out
	}
	wh, err := s.WarehouseID(ctx)
	if err != nil {
		add(Check{Name: "SQL warehouse", Code: "config", Detail: ErrText(err), Fix: "Set agent.warehouse to a SQL warehouse ID."})
		return out
	}
	w, err := s.C.Warehouse(ctx, wh)
	switch {
	case err != nil:
		add(genieAPICheck("SQL warehouse", err, "Ask an admin for CAN USE on the space's SQL warehouse."))
	case w.State == "RUNNING" || w.State == "STARTING":
		add(Check{Name: "SQL warehouse", OK: true, Detail: fmt.Sprintf("%s, %s", w.Name, strings.ToLower(w.State))})
	case w.State == "STOPPED" || w.State == "STOPPING":
		add(Check{Name: "SQL warehouse", Warn: true, Detail: fmt.Sprintf("%s is stopped", w.Name),
			Why: "It starts on the first query, which can take a few minutes, and it costs money while it runs.",
			Fix: "Nothing to do: the first question starts it. To skip the wait, start it in Databricks before you run."})
	default:
		add(Check{Name: "SQL warehouse", Code: "unreachable", Detail: fmt.Sprintf("%s is %s", w.Name, strings.ToLower(w.State)),
			Fix: "Set agent.warehouse to a working SQL warehouse."})
	}
	if _, err := s.Build(ctx); err != nil {
		var sd *databricks.SetupDenied
		if !errors.As(err, &sd) {
			add(genieAPICheck("Sources found", err, ""))
		}
		return out
	}
	for _, d := range s.Dashboards() {
		add(dashboardCheck(ctx, d))
	}
	for _, v := range s.Views() {
		name := "Metric view " + v.Name
		cat, err := s.ReadView(ctx, v.Name)
		switch {
		case err != nil:
			add(genieAPICheck(name, err, "You need SELECT on the metric view, and USE CATALOG and USE SCHEMA above it."))
		case cat.Calendar == nil:
			add(Check{Name: name, Warn: true, Detail: fmt.Sprintf("%d measures, no date field, so no model questions", len(cat.Measures)),
				Fix: "Add a date field to the metric view."})
		default:
			add(Check{Name: name, OK: true, Detail: fmt.Sprintf("%d measures, %d dimensions, dates %s to %s", len(cat.Measures), len(cat.Dimensions),
				cat.Calendar.First.Format("2006-01-02"), cat.Calendar.Last.Format("2006-01-02"))})
		}
	}
	return out
}

// DashboardPermissionFix is what to do when a dashboard can't be read.
const DashboardPermissionFix = "Ask the dashboard's owner to share it with you: Can View (CAN_READ in the API) is enough. " +
	"Its datasets' SQL runs as you, so you also need SELECT on the tables they read."

// dashboardCheck reads a dashboard and says how many widgets become
// questions and how many are skipped, and why.
func dashboardCheck(ctx context.Context, d *databricks.DashSource) Check {
	dash, plan, err := d.Read(ctx)
	if err != nil {
		c := genieAPICheck("Dashboard "+d.Ref().ID, err, DashboardPermissionFix)
		if databricks.NotFound(err) {
			c.Fix = "Check the dashboard ID in sources: it's the part after /dashboardsv3/ in the dashboard's address. " + DashboardPermissionFix
		}
		if c.Fix == "" {
			c.Fix = DashboardPermissionFix
		}
		return c
	}
	name := "Dashboard " + dash.DisplayName
	n := len(plan.Questions)
	detail := fmt.Sprintf("%s read, %s", plural(plan.Widgets, "widget"), plural(n, "question"))
	if sum := gen.SkipSummary(plan.Skipped(d.Name())); sum != "" {
		detail += "; " + sum
	}
	if n == 0 {
		return Check{Name: name, Warn: true, Detail: detail,
			Why: "No widget gives a number Countermark can work out again, so this dashboard adds no tests.",
			Fix: "See which widgets are read and why some are skipped: https://countermark.sh/docs/databricks-dashboards"}
	}
	return Check{Name: name, OK: true, Detail: detail}
}

// GenieCostNote is what doctor and run say about Genie billing. The
// Databricks docs (read 2026-12-09) say users' Genie usage "is free through
// January 31, 2027" and that service principals are billed. Re-check the
// Databricks pricing page before the website goes up (Phase 9).
const GenieCostNote = "Each test is one Genie question. Databricks says questions by users are free through January 31, 2027, " +
	"and may be billed from February 1, 2027; questions by service principals are billed already."

func genieSignInFix(method string) string {
	switch method {
	case "token":
		return "Check the token in auth.token: it may have expired or been revoked. Make one under Settings, Developer, Access tokens."
	case "service-principal":
		return "Check client_id and client_secret, and that the service principal is added to the workspace."
	case "databricks-cli":
		return "Run: databricks auth login --host <workspace URL>"
	case "azure-cli":
		return "Run: az login"
	}
	return "Run countermark doctor again to sign in, or use auth.method token or service-principal."
}

func genieAPICheck(name string, err error, permFix string) Check {
	c := Check{Name: name, Detail: ErrText(err)}
	var se *databricks.SQLError
	var ae *databricks.APIError
	switch {
	case problemCheck(&c, err):
	case databricks.Denied(err) || (errors.As(err, &se) && se.PermissionDenied()):
		c.Code, c.Fix = "permission", permFix
	case databricks.NotFound(err):
		c.Code = "config"
		if errors.As(err, &ae) && ae.Code == "" {
			// A 404 with no Databricks error code isn't from a workspace.
			c.Fix = databricks.WorkspaceFix
		}
	case databricks.Unauthenticated(err):
		c.Code = "auth"
	case errors.As(err, &ae) && ae.Status >= 500 && ae.Code != "":
		c.Code, c.Fix = "unreachable", "Databricks is failing right now. Try again in a few minutes."
	case errors.As(err, &ae):
		c.Code, c.Fix = "unreachable", databricks.WorkspaceFix
	default:
		c.Code = "unreachable"
	}
	var nf *databricks.SpaceNotFound
	if errors.As(err, &nf) {
		c.Code, c.Fix = "config", "Set agent.name to one of the spaces listed. If it's missing, ask its owner to share it with you (CAN VIEW is enough to ask questions)."
	}
	return c
}

// genieSpaceChecks checks the Genie space. It returns false when the rest
// can't be checked.
func genieSpaceChecks(ctx context.Context, s *databricks.Session, method string, add func(Check)) bool {
	sp, err := s.SpaceInfo(ctx)
	if err != nil {
		c := genieAPICheck("Genie space found", err, "Ask the space's owner to share it with you (CAN VIEW is enough to ask questions).")
		if databricks.Unauthenticated(err) {
			c.Code, c.Fix = "auth", genieSignInFix(method)
		}
		add(c)
		return false
	}
	space := Check{Name: "Genie space found", OK: true, Detail: sp.Title, Note: GenieCostNote}
	if method == "service-principal" {
		space.Note = GenieCostNote
	}
	add(space)
	if s.S.Auto {
		st, err := s.Setup(ctx)
		switch {
		case err != nil && databricks.Denied(err):
			add(Check{Name: "Space setup readable", Warn: true, Detail: "not read: that needs CAN EDIT on the space",
				Why: "Without it, Countermark can't see the space's example SQL, metric views and tables.",
				Fix: "Name the sources by hand in sources:, like - metric_view: main.sales.orders_mv and - tables: main.sales"})
		case err != nil:
			add(genieAPICheck("Space setup readable", err, ""))
		default:
			ex, skipped := st.Examples()
			d := fmt.Sprintf("%d example queries, %d metric views, %d tables", len(ex), len(st.DataSources.MetricViews), len(st.DataSources.Tables))
			if skipped > 0 {
				d += fmt.Sprintf(" (%d with parameters can't be checked)", skipped)
			}
			add(Check{Name: "Space setup readable", OK: true, Detail: d})
		}
	}
	return true
}

// deleteReason says briefly why Databricks didn't delete a conversation.
func deleteReason(err error) string {
	var ae *databricks.APIError
	if errors.As(err, &ae) {
		if ae.Code != "" {
			return fmt.Sprintf("Databricks answered %d %s", ae.Status, ae.Code)
		}
		return fmt.Sprintf("Databricks answered %d", ae.Status)
	}
	return ErrText(err)
}
