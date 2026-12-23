// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/httplog"
	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/readonly"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// A Microsoft Fabric data agent.
//
//	agent:
//	  kind: fabric
//	  workspace: Sales Analytics      # name or ID
//	  name: Sales Agent               # the data agent, name or ID
//	  impersonate: someone@contoso.com  # optional: run DAX as this user (RLS)
//	sources:
//	  - auto                          # everything the agent's definition lists
//	  - model: Finance Model          # another semantic model
//	    fiscal_start_month: 7         # when the model's DAX doesn't say
//	  - tables: SalesLakehouse        # table mode on a lakehouse or warehouse
//	  - report: Sales Overview        # a Power BI report's visuals (needs discovery)
//	    workspace: Reports            # optional: another workspace
//	    model_workspace: Models       # optional: where its semantic model is
//	  - file: tests/questions.xlsx
//	auth:
//	  method: user                    # user | service-principal | env | azure-cli | token
//	  tenant: contoso.onmicrosoft.com
//	  client_id: ${FABRIC_CLIENT_ID}
//	  client_secret: ${FABRIC_CLIENT_SECRET}   # or certificate: path/to/cert.pem
func init() {
	Register(config.KindFabric, "Fabric data agent", openFabric)
}

// FabricEnv lets tests point the platform at fake servers.
var FabricEnv = struct {
	FabricURL, PowerBIURL string
	Tokens                entra.Tokens
	HTTP                  *http.Client
	OpenSQL               func(host, db string) (fabric.Runner, error)
	Sleep                 func(ctx context.Context, d time.Duration) error
	Version               string
	// Now fixes the date relative report filters are worked out from.
	Now time.Time
}{}

func authSetting(cfg *config.Config, keys ...string) (string, error) {
	for _, k := range keys {
		v, ok := cfg.Auth.Settings[k]
		if !ok {
			continue
		}
		s := fmt.Sprint(v)
		x, err := config.Expand(s)
		if err != nil {
			return "", fmt.Errorf("auth.%s: %w", k, err)
		}
		return x, nil
	}
	return "", nil
}

// tokenEnvBySource reads auth.token_env_by_source: a source's name, as the
// agent names it, to the environment variable that holds its token.
func tokenEnvBySource(cfg *config.Config) (map[string]string, error) {
	v, ok := cfg.Auth.Settings[entra.TokenEnvBySourceKey]
	if !ok || v == nil {
		return nil, nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, &config.Error{What: "auth." + entra.TokenEnvBySourceKey + " isn't a list of sources",
			Fix: "write each source's name and the variable that holds its token, like token_env_by_source: { Logs: CM_LOGS_TOKEN }"}
	}
	out := map[string]string{}
	for name, val := range m {
		x, err := config.Expand(fmt.Sprint(val))
		if err != nil {
			return nil, fmt.Errorf("auth.%s.%s: %w", entra.TokenEnvBySourceKey, name, err)
		}
		out[name] = x
	}
	return out, nil
}

func fabricCredential(cfg *config.Config) (*entra.Credential, error) {
	var o entra.Options
	o.Method = cfg.Auth.Method
	var err error
	if o.TenantID, err = authSetting(cfg, "tenant", "tenant_id"); err != nil {
		return nil, err
	}
	if o.ClientID, err = authSetting(cfg, "client_id"); err != nil {
		return nil, err
	}
	if o.ClientSecret, err = authSetting(cfg, "client_secret"); err != nil {
		return nil, err
	}
	if o.CertPath, err = authSetting(cfg, "certificate"); err != nil {
		return nil, err
	}
	if o.CertPassword, err = authSetting(cfg, "certificate_password"); err != nil {
		return nil, err
	}
	if o.TokenEnv, err = authSetting(cfg, "token_env"); err != nil {
		return nil, err
	}
	if o.SQLTokenEnv, err = authSetting(cfg, "sql_token_env"); err != nil {
		return nil, err
	}
	if o.KustoTokenEnv, err = authSetting(cfg, "kusto_token_env"); err != nil {
		return nil, err
	}
	if o.TokenEnvBySource, err = tokenEnvBySource(cfg); err != nil {
		return nil, err
	}
	if dir, err := os.UserCacheDir(); err == nil {
		o.CacheDir = filepath.Join(dir, "countermark")
	}
	o.Prompt = func(msg string) { fmt.Fprintln(os.Stderr, msg) }
	// agent.discovery: true is the opt-in for the write scopes Fabric asks
	// for to read definitions. false never reads them (see fabricSettings).
	optIn := strings.EqualFold(cfg.Agent.String("discovery"), "true")
	o.Consent = func(scope string) error {
		if optIn {
			return nil
		}
		return askConsent(scope)
	}
	o.DeviceCode = DeviceCode
	c, err := entra.New(o)
	var se *entra.SettingError
	if errors.As(err, &se) {
		return nil, &config.Error{What: se.What, Fix: se.Fix}
	}
	return c, err
}

// DeviceCode makes Microsoft sign-in use a device code instead of the
// browser. The CLI sets it from --device-code.
var DeviceCode bool

// ConsentAsk shows why a write permission is needed and says whether to go
// on. The CLI sets it only for init, gen and doctor, in a terminal. When
// it's nil the permission isn't asked for: run never asks, and neither does
// anything with no one to answer.
var ConsentAsk func(msg string) bool

// ReadOnlyProof is where the code shows Countermark never writes to Fabric.
const ReadOnlyProof = "https://github.com/countermark-dev/countermark/blob/main/internal/fabric/client.go (readOnly)"

// ConsentMessage explains the write permissions before Microsoft's sign-in
// asks for them. Both are asked for in one sign-in.
func ConsentMessage(scope string) string {
	what := "your agent's setup, or your report's"
	if scope == entra.ScopeModelDefinition {
		what = "your semantic model's setup"
	}
	return fmt.Sprintf("To find your sources, Countermark reads %s. Fabric only allows that with the permissions "+
		"Item.ReadWrite.All and SemanticModel.ReadWrite.All. They have \"write\" in their names, but Fabric requires them even to read. "+
		"Countermark never writes: its Fabric client refuses any request that isn't a read. See %s. "+
		"Without them, name your sources by hand: --source model=... --source tables=...", what, ReadOnlyProof)
}

func askConsent(scope string) error {
	if ConsentAsk == nil {
		return entra.ErrWriteNotAsked
	}
	msg := ConsentMessage(scope)
	if !ConsentAsk(msg) {
		return entra.ErrConsentDeclined
	}
	return nil
}

func fabricSettings(cfg *config.Config) (fabric.Settings, []model.TruthSource, error) {
	s := fabric.Settings{Workspace: cfg.Agent.Workspace, Agent: cfg.Agent.Name, Impersonate: cfg.Agent.String("impersonate"), Version: FabricEnv.Version,
		NoDiscovery: strings.EqualFold(cfg.Agent.String("discovery"), "false"), Now: FabricEnv.Now}
	var files []model.TruthSource
	for _, src := range cfg.Sources {
		switch {
		case src.Auto:
			s.Auto = true
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Value == true:
			// `model: true` (what init --source model writes) means the agent's own.
			s.Auto = true
		case src.Kind == "model":
			ref := fabric.ModelRef{Name: fmt.Sprint(src.Value)}
			if v, ok := src.Settings["workspace"]; ok {
				ref.Workspace = fmt.Sprint(v)
			}
			switch v := src.Settings["measures"].(type) {
			case []string:
				ref.Measures = append(ref.Measures, v...)
			case []any:
				for _, m := range v {
					ref.Measures = append(ref.Measures, fmt.Sprint(m))
				}
			case string:
				for _, m := range strings.Split(v, ",") {
					if m = strings.TrimSpace(m); m != "" {
						ref.Measures = append(ref.Measures, m)
					}
				}
			case nil:
			default:
				return s, nil, &config.Error{What: fmt.Sprintf("measures for model %s isn't a list", ref.Name), Fix: "write it like measures: [Revenue, Orders]"}
			}
			if v, ok := src.Settings["fiscal_start_month"]; ok {
				n, err := strconv.Atoi(fmt.Sprint(v))
				if err != nil || n < 1 || n > 12 {
					return s, nil, &config.Error{What: fmt.Sprintf("fiscal_start_month for model %s is %v", ref.Name, v), Fix: "use a month number from 1 to 12"}
				}
				ref.FiscalStart = n
			}
			s.Models = append(s.Models, ref)
		case src.Kind == "tables":
			s.Tables = append(s.Tables, fmt.Sprint(src.Value))
			if v, ok := src.Settings["max"]; ok {
				s.TableMax, _ = strconv.Atoi(fmt.Sprint(v))
			}
		case src.Kind == "examples":
			s.Auto = true
		case src.Kind == "report":
			ref, err := reportRef(src)
			if err != nil {
				return s, nil, err
			}
			s.Reports = append(s.Reports, ref)
		default:
			return s, nil, &config.Error{What: fmt.Sprintf("a Fabric agent can't use a %s source", src.Kind), Fix: "use auto, model:, tables:, report: or file:"}
		}
	}
	for _, r := range s.Reports {
		if r.API && s.NoDiscovery {
			return s, nil, &config.Error{What: fmt.Sprintf("the report %s has api: true, which reads its definition from Fabric, and agent.discovery is false", r.Name),
				Fix: "read it from its Power BI project folder instead: path: reports/Sales.Report, or set agent.discovery: true"}
		}
	}
	if s.Workspace == "" && cfg.Agent.DataOnly {
		return s, nil, &config.Error{What: "engine.powerbi.workspace is missing",
			Fix: "set it to the Fabric workspace that holds your semantic model, like powerbi: { workspace: Sales }, and name your sources, like - model: Sales Model"}
	}
	if s.Workspace == "" {
		return s, nil, &config.Error{What: "agent.workspace is missing", Fix: "set it to the Fabric workspace name or ID"}
	}
	if cfg.Agent.DataOnly {
		if s.Auto {
			return s, nil, &config.Error{What: "auto reads a Fabric data agent's sources, and this agent isn't one",
				Fix: "name the sources: - model: <semantic model> or - tables: <lakehouse or warehouse>"}
		}
		return s, files, nil
	}
	if s.Agent == "" {
		return s, nil, &config.Error{What: "agent.name is missing", Fix: "set it to the data agent's name"}
	}
	return s, files, nil
}

// reportRef reads a report source: report: <name>, with path: to its Power
// BI project folder (the default route, which needs no write permission),
// or api: true to read it from Fabric with Get Report Definition. Optional:
// model:, workspace:, model_workspace: and max:.
func reportRef(src config.Source) (fabric.ReportRef, error) {
	name, ok := src.Value.(string)
	if !ok || strings.TrimSpace(name) == "" {
		return fabric.ReportRef{}, &config.Error{What: "a report source needs a name",
			Fix: "write it like - report: Sales Overview, with path: reports/Sales.Report under it"}
	}
	ref := fabric.ReportRef{Name: strings.TrimSpace(name)}
	str := func(k string) string {
		if v, ok := src.Settings[k]; ok && v != nil {
			return strings.TrimSpace(fmt.Sprint(v))
		}
		return ""
	}
	ref.Path, ref.Model, ref.Workspace, ref.ModelWorkspace = str("path"), str("model"), str("workspace"), str("model_workspace")
	if v, ok := src.Settings["api"]; ok {
		b, isBool := v.(bool)
		if !isBool {
			return ref, &config.Error{What: fmt.Sprintf("api for the report %s is %v", ref.Name, v), Fix: "use api: true, or leave it out to read the report's folder"}
		}
		ref.API = b
	}
	switch {
	case ref.API && ref.Path != "":
		return ref, &config.Error{What: fmt.Sprintf("the report %s has both path: and api: true", ref.Name),
			Fix: "keep path: to read its Power BI project folder (no write permission needed), or api: true to read it from Fabric"}
	case !ref.API && ref.Path == "":
		return ref, &config.Error{What: fmt.Sprintf("the report %s has no path:", ref.Name),
			Fix: "point path: at the report's Power BI project folder, like path: reports/Sales.Report, and name its published semantic model with model: and workspace:. " +
				"Reading a report by name or ID from Fabric needs api: true, and Microsoft requires Contributor and Item.ReadWrite.All for it"}
	}
	if v, ok := src.Settings["max"]; ok {
		n, err := strconv.Atoi(fmt.Sprint(v))
		if err != nil || n < 1 {
			return ref, &config.Error{What: fmt.Sprintf("max for the report %s is %v", ref.Name, v), Fix: "use a whole number of tests, like max: 50"}
		}
		ref.Max = n
	}
	return ref, nil
}

func openFabric(ctx context.Context, cfg *config.Config) (*Conn, error) {
	settings, files, err := fabricSettings(cfg)
	if err != nil {
		return nil, err
	}
	var tokens entra.Tokens
	var cred *entra.Credential
	if FabricEnv.Tokens != nil {
		tokens = FabricEnv.Tokens
	} else {
		cred, err = fabricCredential(cfg)
		if err != nil {
			return nil, err
		}
		tokens = cred
	}
	c := fabric.NewClient(tokens)
	c.HTTP, c.Sleep = FabricEnv.HTTP, FabricEnv.Sleep
	if c.HTTP == nil && DebugLog != nil {
		c.HTTP = httplog.Client(DebugLog, 5*time.Minute, DebugFull)
	}
	if FabricEnv.FabricURL != "" {
		c.FabricURL = FabricEnv.FabricURL
	}
	if FabricEnv.PowerBIURL != "" {
		c.PowerBIURL = FabricEnv.PowerBIURL
	}
	s := &fabric.Session{C: c, S: settings, OpenSQL: FabricEnv.OpenSQL, OpenKQL: fabricKQL(cred, c.HTTP)}
	return &Conn{
		Label: "Fabric data agent",
		// A live Fabric data agent took about 55 seconds to answer one
		// question on an F2 capacity, so the general 60 seconds is too tight.
		Timeout:    FabricTimeout,
		AskNote:    FabricCostNote,
		Engine:     s.Engine(),
		ComputedBy: "Fabric (DAX on the semantic model, T-SQL on the SQL endpoint, KQL on a KQL database)",
		Currency:   "$",
		LoadSources: func(ctx context.Context) ([]model.TruthSource, error) {
			srcs, err := s.Build(ctx)
			if err != nil {
				return nil, err
			}
			return append(srcs, files...), nil
		},
		Agent: func(ctx context.Context, _ []model.Test) (model.AgentClient, error) {
			// Asking needs only the agent. Without its definition, the tests
			// keep the right answers gen wrote.
			var dd *fabric.DefinitionDenied
			if _, err := s.Build(ctx); err != nil && !errors.As(err, &dd) {
				return nil, err
			}
			return s.Agent(ctx)
		},
		Explain: s.Explain,
		Doctor:  func(ctx context.Context) []Check { return fabricDoctor(ctx, s, cred, cfg.Agent.DataOnly) },
		Close:   s.Close,
	}, nil
}

// FabricCostNote is what run says before it asks a Fabric data agent. The
// figure is from our own live test: $15.46 of Copilot and AI capacity usage
// on December 13 and 14, 2026 for about 300 answers on an F2 in East US.
const FabricCostNote = "Each test is one data agent answer. Fabric bills answers as the capacity's Copilot and AI usage, " +
	"separate from the hours the capacity runs. Our live test measured about $0.05 an answer (F2, December 2026). " +
	"For a cheap first run, try --sample 10."

// FabricTimeout is how long run waits for a Fabric data agent's answer
// when run.timeout isn't set.
const FabricTimeout = 3 * time.Minute

func fabricDoctor(ctx context.Context, s *fabric.Session, cred *entra.Credential, dataOnly bool) []Check {
	var out []Check
	add := func(c Check) { out = append(out, c) }
	// Sign-in.
	if cred != nil {
		if _, err := cred.Token(ctx, entra.ScopeFabric); err != nil {
			c := Check{Name: "Signed in to Microsoft Entra ID", Code: "auth", Detail: ErrText(err), Fix: signInFix(cred.Method())}
			if cred.Method() == "user" && entra.AppBlocked(err) && cred.ClientID() == entra.DefaultClientID {
				c.Why = "Your tenant doesn't allow the Countermark app yet: an admin has to consent to it, or it's blocked."
				c.Fix = "Ask an admin to consent to Countermark, or sign in through the Azure CLI's app: set auth.client_id: " + entra.FallbackClientID
			}
			if !signInNetCheck(&c, err) {
				signInProblem(&c, err)
			}
			add(c)
			return out
		}
		add(Check{Name: "Signed in to Microsoft Entra ID", OK: true, Detail: signedInDetail(cred)})
		if cred.Method() == "user" {
			if saved, d := cred.CacheStatus(); saved {
				add(Check{Name: "Sign-in saved", OK: true, Detail: d})
			} else {
				add(Check{Name: "Sign-in saved", Warn: true, Detail: d,
					Fix: "On a server with no keychain, use a service principal: auth.method service-principal"})
			}
		}
	}
	w, err := s.Workspace(ctx)
	if err != nil {
		fix := "Check agent.workspace. You need at least the Viewer role in it."
		if cred != nil && cred.Method() == "user" {
			fix += " If you signed in as the wrong account, run: " + entra.SignOutCommand
		}
		add(apiCheck("Workspace found", err, fix))
		return out
	}
	add(Check{Name: "Workspace found", OK: true, Detail: w.DisplayName})
	if !dataOnly && !fabricAgentChecks(ctx, s, w.DisplayName, add) {
		return out
	}
	if _, err := s.Build(ctx); err != nil {
		var dd *fabric.DefinitionDenied
		if !errors.As(err, &dd) {
			add(apiCheck("Sources found", err, ""))
		}
		return out
	}
	reportChecks(ctx, s, add)
	for _, m := range s.Models() {
		name := "Model " + m.Name
		// A model only a report uses has no read check of its own: the
		// report check says whether its definition was read.
		if !m.ForReport {
			modelChecks(ctx, s, m, name, add)
		}
		_, qerr := m.Engine.Execute(ctx, `EVALUATE ROW("ok", 1)`)
		if qerr != nil {
			add(Check{Name: name + " answers DAX queries", Code: "permission", Detail: ErrText(qerr),
				Why: "The executeQueries API needs the tenant setting \"Dataset Execute Queries REST API\" and both Read and Build permission on the model.",
				Fix: "In the Power BI admin portal, turn on Integration settings > Dataset Execute Queries REST API, and give your account Read and Build on " + m.Name + "."})
		} else {
			add(Check{Name: name + " answers DAX queries", OK: true, Detail: "executeQueries, up to 120 queries a minute"})
		}
		if cred != nil && cred.IsServicePrincipal() {
			ds, err := s.C.Dataset(ctx, m.Workspace, m.ID)
			switch {
			case err != nil:
				add(Check{Name: name + " row-level security", Warn: true, Detail: "can't tell: " + ErrText(err),
					Fix: "Service principals also need the tenant setting \"Allow service principals to use Power BI APIs\"."})
			case ds.HasRLS():
				add(Check{Name: name + " row-level security", Warn: true, Detail: "the model uses RLS, and executeQueries doesn't support service principals on RLS models",
					Fix: "Sign in as a user instead: auth.method user"})
			default:
				add(Check{Name: name + " row-level security", OK: true, Detail: "none"})
			}
		}
	}
	checks := s.CheckTables(ctx)
	names := make([]string, 0, len(checks))
	for n := range checks {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		tc := checks[n]
		if tc.Err != nil {
			add(Check{Name: n + " SQL endpoint answers", Code: "unreachable", Detail: tc.Err.Error(),
				Why: "Table mode uses T-SQL on the SQL analytics endpoint, over TCP port 1433, with an Entra token.",
				Fix: "Check that port 1433 is open to *.datawarehouse.fabric.microsoft.com and that you can read " + n + "."})
			continue
		}
		add(Check{Name: n + " SQL endpoint answers", OK: true, Detail: fmt.Sprintf("%d tables", tc.Tables)})
	}
	for _, k := range s.CheckKQL(ctx) {
		kqlSourceChecks(k, cred, add)
	}
	return out
}

// kqlSourceChecks are doctor's lines for one KQL database a data agent
// uses: its own sign-in, as it may take a token of its own, then its tables.
func kqlSourceChecks(k fabric.KQLCheck, cred *entra.Credential, add func(Check)) {
	name := "KQL database " + k.Name
	if k.Err != nil {
		c := Check{Name: name + " found", Code: "unreachable", Detail: ErrText(k.Err),
			Fix: "Check that the data agent's KQL database " + k.Name + " still exists and that you can read it."}
		if fabric.IsStatus(k.Err, http.StatusUnauthorized, http.StatusForbidden) {
			c.Code, c.Fix = "permission", "Give your account at least the Viewer role on "+k.Name+" in Fabric."
		}
		add(c)
		return
	}
	in := Check{Name: name + " signed in"}
	if k.SignInErr != nil {
		in.Code, in.Detail = "auth", ErrText(k.SignInErr)
		var te *entra.TokenEnvError
		switch {
		case errors.As(k.SignInErr, &te) && te.Missing != "":
			in.Fix = "Name the environment variable that holds a token for Kusto: kusto_token_env: CM_KUSTO_TOKEN under auth:, " +
				"or one for this source alone: token_env_by_source: { " + k.Name + ": CM_KUSTO_TOKEN }."
		case cred != nil:
			if !signInProblem(&in, k.SignInErr) {
				in.Fix = signInFix(cred.Method())
			}
		}
		add(in)
		return
	}
	in.OK, in.Detail = true, "signed in"
	if cred != nil {
		in.Detail = "auth.method " + cred.Method()
		if v := cred.TokenSetting(k.Scope, k.Name); v != "" {
			in.Detail += ", token from " + v
		}
	}
	add(in)
	if k.TablesErr != nil {
		c := Check{Name: name + " answers", Code: "unreachable", Detail: ErrText(k.TablesErr),
			Why: "Table mode reads the database schema with .show database schema, and sends read-only KQL to the query URI.",
			Fix: "Give your account the Viewer role on " + k.Name + " in Fabric."}
		explainKQL(&c, k.TablesErr)
		add(c)
		return
	}
	add(Check{Name: name + " answers", OK: true, Detail: fmt.Sprintf("%s, %s, table mode", plural(k.Tables, "table"), k.Where)})
}

// fabricKQL opens a data agent's KQL database with the KQL engine
// engine: kql uses, signed with the session's tokens for the source.
func fabricKQL(cred *entra.Credential, hc *http.Client) func(cluster, database string, tokens entra.Tokens) (*fabric.KQLConn, error) {
	return func(cluster, database string, tokens entra.Tokens) (*fabric.KQLConn, error) {
		cluster = strings.TrimRight(strings.TrimSpace(cluster), "/")
		u, err := url.Parse(cluster)
		local := err == nil && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")
		if err != nil || u.Host == "" || u.Scheme != "https" && !local {
			return nil, fmt.Errorf("the query URI Fabric gave for the KQL database %s is %q, and Countermark sends queries only to an https:// query URI", database, cluster)
		}
		if _, err := readonly.KQLSchemaCommand(database); err != nil {
			return nil, fmt.Errorf("the KQL database %q has a character in its name that Kusto doesn't allow in one, so Countermark can't read it", database)
		}
		c := &kusto.Client{Kind: kusto.KindKusto, Cluster: cluster, Database: database, Tokens: tokens, HTTP: hc}
		if KQLEnv.HTTP != nil {
			c.HTTP = KQLEnv.HTTP
		}
		if cred != nil && cred.Method() == "user" {
			// Browser sign-in asks for the delegated read permission, as
			// engine: kql does.
			c.Scope = kqlUserScope(kusto.KindKusto, cluster)
		}
		e := &kql.Engine{Run: c.Query}
		e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) { return kqlTables(ctx, c) }
		return &fabric.KQLConn{Engine: e, Scope: c.TokenScope(), Where: cluster + ", database " + database}, nil
	}
}

func modelChecks(ctx context.Context, s *fabric.Session, m fabric.ModelInfo, name string, add func(Check)) {
	cat, err := s.ReadModel(ctx, m.ID)
	switch {
	case err != nil:
		add(modelReadCheck(name+" read", err))
	case s.ByHand(m.ID):
		d := fmt.Sprintf("%d measures named by hand, %d dimensions", len(cat.Measures), len(cat.Dimensions))
		if cat.Calendar == nil {
			d += ", no date table found, so no model questions"
			add(Check{Name: name + " read", Warn: true, Detail: d, Fix: "Check the model has a date table with a date column; or read its definition (needs Contributor)."})
		} else {
			add(Check{Name: name + " read", OK: true, Detail: d})
		}
	default:
		add(Check{Name: name + " read", OK: true, Detail: fmt.Sprintf("%d measures from its definition", len(cat.Measures))})
	}
}

// reportChecks reads each report source: its definition, its semantic
// model and what its visuals give.
func reportChecks(ctx context.Context, s *fabric.Session, add func(Check)) {
	infos, errs := s.Reports(ctx)
	for i, r := range infos {
		name := "Report " + r.Name
		if r.API {
			add(Check{Name: name + " read with Microsoft's API", Warn: true,
				Detail: "api: true reads the report with Get Report Definition. Microsoft requires Contributor on the workspace and the write-capable Item.ReadWrite.All scope for that call, even though Countermark only reads",
				Why:    "Countermark never writes: its Fabric client refuses any request that isn't a read. See " + ReadOnlyProof,
				Fix:    "Run it against a test workspace, or read the report from its Power BI project folder with path: instead, which needs only Build on the semantic model."})
		}
		if err := errs[i]; err != nil {
			add(reportCheck(name+" read", err))
			continue
		}
		where := "from Fabric"
		if r.Folder != "" {
			where = "from the folder " + r.Folder
		}
		add(Check{Name: name + " read", OK: true, Detail: fmt.Sprintf("PBIR %s, %d pages, semantic model %s", where, r.Pages, r.Model)})
		d := fmt.Sprintf("%d visuals give %d questions, %d skipped", r.Visuals, r.Questions, len(r.Skipped))
		c := Check{Name: name + " visuals", OK: true, Detail: d}
		if len(r.Skipped) > 0 {
			k := r.Skipped[0]
			c.Detail += fmt.Sprintf(". First skipped: %s on %s, because %s", k.Visual, k.Page, k.Reason)
		}
		if r.Questions == 0 {
			c.OK, c.Warn = false, true
			c.Fix = "Check the report has cards, KPIs, tables, matrices, bar, column or line charts built on its semantic model. countermark gen lists every visual it skipped and why."
		}
		add(c)
		if r.ModelNote != "" {
			c := Check{Name: name + " semantic model definition", Warn: true, Detail: r.ModelNote,
				Why: "With path:, the model's definition is read from the model folder beside the report, if there is one. Nothing is read from Fabric for it.",
				Fix: "Keep the <name>.SemanticModel folder beside the report in the project, or leave it: the report is still read."}
			if r.API {
				c.Why = "Reading the model's definition needs SemanticModel.ReadWrite.All, asked for with the same OK as the report's, and Contributor on the model's workspace."
				c.Fix = "Allow it when asked, or set agent.discovery: true. Without it, the report is still read."
			}
			add(c)
		}
	}
}

// reportCheck says why a report source couldn't be read, with the fix.
func reportCheck(name string, err error) Check {
	var rd *fabric.ReportDenied
	switch {
	case errors.As(err, &rd) && errors.Is(err, entra.ErrConsentDeclined):
		return Check{Name: name, Code: "permission", Detail: "not read: Fabric requires Item.ReadWrite.All to read a report's definition, and it wasn't granted",
			Why: "Countermark never writes: its Fabric client refuses any request that isn't a read. See " + ReadOnlyProof,
			Fix: "Run countermark doctor in a terminal to be asked, or set agent.discovery: true to allow it."}
	case errors.As(err, &rd) && fabric.HasCode(err, "InsufficientScopes"):
		return Check{Name: name, Code: "permission", Detail: "the sign-in doesn't include Item.ReadWrite.All",
			Why: "Microsoft's Get Report Definition API asks for Report.ReadWrite.All or Item.ReadWrite.All, even though reading changes nothing.",
			Fix: "Run countermark doctor in a terminal and allow it when asked."}
	case errors.As(err, &rd) && fabric.IsStatus(err, http.StatusForbidden, http.StatusUnauthorized):
		return Check{Name: name, Code: "permission", Detail: ErrText(err),
			Why: "Microsoft's Get Report Definition API needs read and write permission on the report, even though Countermark only reads. Right answers then need Read and Build permission on the report's semantic model.",
			Fix: "Ask for Contributor (or higher) on the report's workspace, and Build on its semantic model."}
	case errors.As(err, &rd):
		return apiCheck(name, err, "Check the report source in countermark.yaml.")
	}
	c := Check{Name: name, Code: "config", Detail: ErrText(err),
		Fix: "Check the report source in countermark.yaml. If its semantic model is in another workspace, add workspace: under it (model_workspace: with api: true)."}
	problemCheck(&c, err)
	return c
}

// signInProblem explains a sign-in Microsoft turned away because of the
// account or the directory: a personal Microsoft account on the shared
// endpoint, or an account that isn't in auth.tenant. It reports whether it
// changed the check.
func signInProblem(c *Check, err error) bool {
	var te *entra.TimeoutError
	var ae *entra.AuthError
	var ne *entra.NetworkError
	switch {
	case entra.PersonalAccount(err):
		c.Detail = "Microsoft turned away a personal Microsoft account"
		c.Why = "Without auth.tenant, Countermark signs in where Microsoft takes only work or school accounts."
		c.Fix = "Name your directory: " + entra.TenantFix + ". Or add tenant: <directory ID> under auth: in countermark.yaml. " + entra.TenantWhere
	case entra.NotInTenant(err) && errors.As(err, &ae):
		c.Detail = "your account isn't in the directory " + ae.Tenant
		c.Why = "auth.tenant names a directory your account doesn't belong to."
		c.Fix = "Set auth.tenant to the directory that holds your Azure subscription. " + entra.TenantWhere
	case errors.As(err, &ne):
		c.Code = "unreachable"
		c.Fix = "Check your network or proxy, then run doctor again."
	case errors.Is(err, entra.ErrCIUser):
		c.Code = "config"
		c.Fix = "In CI, sign in as an app: auth.method service-principal, env or azure-cli. See https://countermark.sh/docs/github-actions"
	case errors.As(err, &te) && te.Shared:
		c.Fix = signInFix("user") + " If Microsoft said only work or school accounts can sign in, name your directory: " + entra.TenantFix + ". " + entra.TenantWhere
	default:
		return false
	}
	return true
}

func signInFix(method string) string {
	switch method {
	case "service-principal":
		return "Check auth.tenant, auth.client_id and the secret or certificate."
	case "env":
		return "Set AZURE_TENANT_ID, AZURE_CLIENT_ID and AZURE_CLIENT_SECRET."
	case "azure-cli":
		return "Sign in first: az login"
	case "token":
		return "Put a current access token in the environment variable auth.token_env names, then run the command again."
	}
	return "Run the command again and finish signing in. On a machine with no browser, add --device-code. To sign in as someone else, run: " + entra.SignOutCommand
}

// signedInDetail says how, and as whom, doctor signed in.
func signedInDetail(cred *entra.Credential) string {
	d := "auth.method " + cred.Method()
	if a := cred.Account(); a != "" {
		d += ", signed in as " + a
	}
	if t := cred.TokenDetail(); t != "" {
		d += ", " + t
	}
	return d
}

func apiCheck(name string, err error, fix string) Check {
	c := Check{Name: name, Detail: ErrText(err), Fix: fix, Code: "unreachable"}
	var nf *fabric.NotFound
	var ae *entra.AuthError
	var te *entra.TimeoutError
	switch {
	case problemCheck(&c, err):
		// The network, not the setting or a role: the fix above doesn't apply.
		return c
	case errors.As(err, &ae), errors.As(err, &te):
		c.Code = "auth"
	case errors.As(err, &nf):
		c.Code = "config"
	case fabric.IsStatus(err, http.StatusUnauthorized, http.StatusForbidden):
		c.Code = "permission"
	}
	if strings.TrimSpace(c.Fix) == "" {
		c.Fix = "Check the setting named above, then run doctor again."
	}
	return c
}

// byHandMeasures is how to go on without a model's definition.
const byHandMeasures = "name its measures by hand under the model source: measures: [Revenue, Orders]"

// modelReadCheck says why a model's definition couldn't be read. When the
// permission wasn't asked for or was refused, that's the sign-in, not the
// role, so the fix says how to allow it.
func modelReadCheck(name string, err error) Check {
	switch {
	case errors.Is(err, entra.ErrWriteNotAsked):
		return Check{Name: name, Warn: true,
			Detail: "not read: Fabric requires SemanticModel.ReadWrite.All to read it, and Countermark asks for that only with your OK",
			Why:    "Countermark never writes: its Fabric client refuses any request that isn't a read. See " + ReadOnlyProof,
			Fix:    "Run countermark doctor in a terminal to be asked, or set agent.discovery: true to allow it. Or " + byHandMeasures}
	case errors.Is(err, entra.ErrConsentDeclined):
		return Check{Name: name, Warn: true, Detail: "not read: you chose not to allow SemanticModel.ReadWrite.All",
			Fix: "To go on without it, " + byHandMeasures}
	case fabric.HasCode(err, "InsufficientScopes"):
		return Check{Name: name, Code: "permission", Detail: "the sign-in doesn't include SemanticModel.ReadWrite.All",
			Why: "Fabric requires SemanticModel.ReadWrite.All to read a model's definition, even though reading changes nothing.",
			Fix: "Run countermark doctor in a terminal and allow it when asked. Or " + byHandMeasures}
	}
	return apiCheck(name, err, "Reading a model's definition needs write permission on it (Contributor or higher). Without it, "+byHandMeasures)
}

// fabricAgentChecks checks the data agent. It returns false when the rest
// can't be checked.
func fabricAgentChecks(ctx context.Context, s *fabric.Session, workspace string, add func(Check)) bool {
	it, err := s.AgentItem(ctx)
	if err != nil {
		add(apiCheck("Data agent found", err, "Check agent.name against the data agents in the workspace."))
		return false
	}
	add(Check{Name: "Data agent found", OK: true, Detail: it.DisplayName})
	agent, err := s.Agent(ctx)
	if err == nil {
		_, _, err = agent.Tool(ctx)
	}
	if err != nil {
		c := Check{Name: "Data agent answers over MCP", Code: "unreachable", Detail: ErrText(err),
			Why: "Only a published data agent can be called. It needs an F2 or higher (or P1 or higher) capacity and the Copilot and data agent tenant settings.",
			Fix: "Publish the agent in Fabric, then run doctor again."}
		if problemCheck(&c, err) {
			c.Why = ""
		}
		add(c)
	} else {
		add(Check{Name: "Data agent answers over MCP", OK: true})
	}
	def, err := s.Definition(ctx)
	switch {
	case errors.Is(err, fabric.ErrDiscoveryOff):
		add(Check{Name: "Agent definition readable", OK: true, Detail: "not read: discovery is off, sources are named by hand"})
	case errors.Is(err, entra.ErrWriteNotAsked):
		add(Check{Name: "Agent definition readable", Warn: true,
			Detail: "not read: Fabric requires Item.ReadWrite.All to read it, and Countermark asks for that only with your OK",
			Why:    "Countermark never writes: its Fabric client refuses any request that isn't a read. See " + ReadOnlyProof,
			Fix:    "Run countermark doctor in a terminal to be asked, or set agent.discovery: true to allow it. Or name the sources by hand in sources:."})
	case errors.Is(err, entra.ErrConsentDeclined):
		add(Check{Name: "Agent definition readable", Warn: true, Detail: "not read: you chose not to allow Item.ReadWrite.All",
			Fix: "Name the sources by hand in sources:, or set agent.discovery: false so it isn't asked again."})
	case err != nil && fabric.HasCode(err, "InsufficientScopes"):
		add(Check{Name: "Agent definition readable", Code: "permission", Detail: "the sign-in doesn't include Item.ReadWrite.All",
			Why: "Fabric requires Item.ReadWrite.All to read an agent's definition, even though reading changes nothing.",
			Fix: "Run countermark doctor in a terminal and allow it when asked, or name the sources by hand in sources:."})
	case err != nil && fabric.IsStatus(err, http.StatusForbidden, http.StatusUnauthorized):
		c := Check{Name: "Agent definition readable", Code: "permission", Detail: ErrText(err),
			Why: "Auto-discovery reads the agent's definition, which needs the Contributor role; without it, list the sources by hand.",
			Fix: "Ask for Contributor on " + workspace + ", or add `- model: <semantic model>` and `- tables: <lakehouse>` under sources: in countermark.yaml."}
		if len(s.S.Models)+len(s.S.Tables) > 0 {
			c.Warn = true
			c.Detail = "using the sources listed by hand; example queries can't be read"
		}
		add(c)
	case err != nil:
		add(apiCheck("Agent definition readable", err, ""))
	default:
		ex, skipped := def.ExampleQueries()
		d := fmt.Sprintf("%d sources, %d example queries", len(def.Sources), len(ex))
		if skipped > 0 {
			d += fmt.Sprintf(" (%d in KQL or GQL can't be checked)", skipped)
		}
		if !def.Published {
			d += ", draft only"
		}
		add(Check{Name: "Agent definition readable", OK: true, Detail: d})
	}
	return true
}
