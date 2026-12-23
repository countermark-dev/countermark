// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bufio"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/databricks"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/ui"
)

// agentChoices are the kinds init offers, in the order people see them.
var agentChoices = []struct{ Kind, Label, Location string }{
	{config.KindFabric, "Fabric data agent", "Workspace"},
	{config.KindGenie, "Databricks Genie space", "Workspace URL"},
	{config.KindCortex, "Snowflake Cortex Analyst", "Account"},
	{config.KindCortexAgent, "Snowflake Cortex Agent", "Account"},
	{config.KindFoundry, "Microsoft Foundry agent", "Project endpoint"},
	{config.KindHTTP, "Your own agent (HTTP)", "URL"},
	{config.KindMCP, "MCP agent", "Command or URL"},
	{config.KindDemo, "Sample agent (no account needed)", ""},
}

func (a *App) initCmd() *cobra.Command {
	var kind, name, location, auth, engine, endpoint, tenant, data string
	var sources []string
	var yes, force, noDiscovery bool
	var measures []string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Connects your agent and finds sources of truth",
		Long:  "Asks which agent to test, then writes countermark.yaml. With --yes it asks\nnothing and uses the flags, for scripts and CI.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			path := a.ConfigPath
			if path == "" {
				path = "countermark.yaml"
			}
			if _, err := os.Stat(path); err == nil && !force && onlyTenant(cmd) {
				// init --tenant on an existing file names the directory and
				// keeps everything else: the fix for a personal account.
				k, au, eng := "", "", ""
				if c, err := config.Load(path); err == nil {
					k, au = c.Agent.Kind, c.Auth.Method
					for name := range c.Engine {
						eng = name
					}
				}
				if pr := tenantProblem(k, tenant, au, eng); pr != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: pr}
				}
				if err := config.SetAuthTenant(path, tenant); err != nil {
					var ce *config.Error
					if errors.As(err, &ce) {
						return &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: &ui.Problem{What: "Problem in " + path, Why: []string{sentence(ce.What)}, Fixes: []ui.Fix{{Label: "Fix", Text: ce.Fix}}}}
					}
					return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{What: "Can't write " + path, Why: []string{err.Error()},
						Fixes: []ui.Fix{{Label: "Fix", Text: "make sure that folder can be written to, or run init in another folder"}}}}
				}
				if !a.Quiet && !a.JSON {
					p := a.printer()
					p.Blank()
					p.Line("%s Set auth.tenant in %s. Everything else is as it was.", p.M.Ok(), p.M.Blue(path))
					p.Line("%s Next: %s", p.M.Arrow(), p.M.Bold("countermark doctor"))
					p.Blank()
				}
				return nil
			}
			if _, err := os.Stat(path); err == nil && !force {
				return &ExitError{Code: ExitConfig, ErrCode: "config", Problem: &ui.Problem{
					What: path + " already exists", Why: []string{"init won't overwrite it."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check it:", Command: "countermark doctor"}, {Label: "Or", Text: "start over:", Command: "countermark init --force"}}}}
			}
			// --agent fabric:SalesAgent is short for --agent fabric --name SalesAgent.
			if k, n, ok := strings.Cut(kind, ":"); ok && !strings.Contains(kind, "://") {
				kind = k
				if name == "" {
					name = n
				}
			}
			interactive := !yes && a.canAsk()
			if interactive && (kind == "" || (name == "" && kind != config.KindDemo)) {
				w := newWizard(kind, name, location)
				final, err := tea.NewProgram(w, tea.WithInput(a.Stdin), tea.WithOutput(a.Out)).Run()
				if err != nil {
					return err
				}
				fw := final.(*wizard)
				if fw.cancelled {
					return silent(ExitInterrupted)
				}
				kind, name, location = fw.kind(), fw.name, fw.location
			}
			if kind == "" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What: "Which agent?", Why: []string{whichWhy(yes)},
					Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark init --yes --agent fabric:SalesAgent --workspace \"Northwind Sales\""}}}}
			}
			cfg := &config.Config{Agent: config.Agent{Kind: kind, Name: name, Workspace: location}, Auth: config.Auth{Method: auth}}
			// auth.method token on Microsoft Entra reads the token from an
			// environment variable, named in the file.
			// SQL takes its own token: a Fabric one is never sent there.
			if auth == "token" && (kind == config.KindFabric || kind == config.KindFoundry || engine == "powerbi" || engine == "fabric") {
				cfg.Auth.Settings = map[string]any{"token_env": tokenEnvDefault}
			}
			if auth == "token" && engine == "sqlserver" {
				if cfg.Auth.Settings == nil {
					cfg.Auth.Settings = map[string]any{}
				}
				cfg.Auth.Settings["sql_token_env"] = sqlTokenEnvDefault
			}
			var engineWorkspace string
			if endpoint != "" {
				if kind != config.KindFoundry {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--endpoint is for Foundry agents",
						Why:   []string{"Only a Foundry agent has a project endpoint."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "use --workspace for the URL or command of other agents"}}}}
				}
				// With --endpoint, --workspace is free to name the Power BI
				// workspace that holds the model.
				engineWorkspace = location
				location = endpoint
				cfg.Agent.Workspace = endpoint
			}
			if tenant == "" {
				tenant = strings.TrimSpace(a.Getenv("COUNTERMARK_TENANT"))
			}
			if tenant != "" {
				if pr := tenantProblem(kind, tenant, auth, engine); pr != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: pr}
				}
				cfg.Auth.Settings = map[string]any{"tenant": tenant}
			}
			ownAgent(cfg, location)
			if data != "" && engine == "" {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--data needs --engine",
					Why:   []string{"--data says where the data is in the database --engine names."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark init --agent http --workspace http://localhost:8000/ask --engine postgres --data sales.postgres.database.azure.com/shop"}}}}
			}
			if engine != "" {
				cfg.Engine = map[string]map[string]any{engine: {}}
				if data != "" {
					settings, err := dataSettings(engine, data)
					if err != nil {
						return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: capital(err.Error()),
							Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark init --agent http --workspace http://localhost:8000/ask --engine postgres --data sales.postgres.database.azure.com/shop"}}}}
					}
					cfg.Engine[engine] = settings
					// A database password: name the user and password by
					// environment variable, so init can connect and find
					// measures now, with no secret in the file.
					if env, ok := passwordEnv[engine]; ok && auth == "password" {
						settings["auth"] = map[string]any{"method": "password", "user": "${" + env[0] + "}", "password": "${" + env[1] + "}"}
						if cfg.Auth.Method == "password" {
							cfg.Auth.Method = "user"
						}
					}
					// KQL signs in with Microsoft Entra: the method goes
					// with the engine, so the agent keeps its own. With no
					// --auth it's user, browser sign-in, the default.
					if engine == "kql" && !kqlAuth[auth] {
						return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--auth " + auth + " doesn't work with --engine kql",
							Why:   []string{"KQL signs in with Microsoft Entra."},
							Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --auth for browser sign-in, or use --auth azure-cli (after az login), service-principal, env or token"}}}}
					}
					if engine == "kql" && auth != "" && auth != "user" {
						settings["auth"] = map[string]any{"method": auth}
						if auth == "token" {
							settings["auth"] = map[string]any{"method": auth, "kusto_token_env": kustoTokenEnvDefault}
						}
						cfg.Auth.Method = "user"
					}
					if len(cfg.Sources) == 0 && len(sources) == 0 {
						cfg.Sources = []config.Source{{Auto: true}}
					}
				}
				if engineWorkspace != "" && (engine == "powerbi" || engine == "fabric") {
					cfg.Engine[engine]["workspace"] = engineWorkspace
				}
			}
			for _, s := range sources {
				src, err := parseSourceFlag(s)
				if err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: capital(err.Error())}}
				}
				cfg.Sources = append(cfg.Sources, src)
			}
			if len(measures) > 0 {
				n := 0
				for i := range cfg.Sources {
					if cfg.Sources[i].Kind == "model" {
						cfg.Sources[i].Settings = map[string]any{"measures": measures}
						n++
					}
				}
				if n != 1 {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--measures needs exactly one --source model=NAME",
						Why:   []string{"The measures you name belong to one semantic model."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: `countermark init --agent fabric:SalesAgent --no-discovery --source model="Sales Model" --measures Revenue,Orders`}}}}
				}
			}
			if noDiscovery {
				if kind != config.KindFabric {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: "--no-discovery is for Fabric agents",
						Why:   []string{"Only Fabric asks for a write permission to read an agent's setup."},
						Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --no-discovery"}}}}
				}
				cfg.Agent.Settings = map[string]any{"discovery": false}
			}
			cfg.Defaults()
			if err := cfg.Validate(); err != nil {
				var ce *config.Error
				if errors.As(err, &ce) {
					return &ExitError{Code: ExitConfig, ErrCode: "config", Problem: &ui.Problem{What: capital(ce.What), Fixes: []ui.Fix{{Label: "Fix", Text: ce.Fix}}}}
				}
				return &ExitError{Code: ExitConfig, ErrCode: "config", Err: err}
			}
			if err := config.Write(path, cfg); err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{What: "Can't write " + path, Why: []string{err.Error()},
					Fixes: []ui.Fix{{Label: "Fix", Text: "make sure that folder can be written to, or run init in another folder"}}}}
			}
			a.event.Platform = kind
			a.afterInit(cmd, cfg, path, interactive, yes)
			return nil
		},
	}
	f := cmd.Flags()
	f.StringVar(&kind, "agent", "", "the kind of agent: fabric, genie, cortex, cortex-agent, foundry, http, mcp or demo, with its name after a colon: fabric:SalesAgent")
	f.StringVar(&name, "name", "", "the agent's name")
	f.StringVar(&location, "workspace", "", "workspace, space, account or URL, depending on the agent")
	f.StringSliceVar(&sources, "source", nil, "a source of truth: auto, model, examples, tables, metric_view (Databricks), semantic_view (Snowflake), report=PATH (a Power BI project folder) or file=PATH (repeat it)")
	f.StringVar(&endpoint, "endpoint", "", "Foundry: the project endpoint, https://<resource>.services.ai.azure.com/api/projects/<project>")
	f.StringVar(&data, "data", "", "with --engine: where the data is. server/database for sqlserver, host/database for postgres, project.dataset for bigquery, https://<cluster>/<database> or loganalytics:<workspace ID> for kql, or file paths for files")
	f.StringVar(&engine, "engine", "", "for an agent you built: where right answers come from: powerbi, databricks, snowflake, dbt, sqlserver, postgres, bigquery, kql, files or demo")
	f.StringVar(&tenant, "tenant", "", "Microsoft sign-in: your directory (tenant) ID, for a personal Microsoft account or a tenant where you're a guest. Or set COUNTERMARK_TENANT when you run init. With countermark.yaml already there, --tenant alone sets it in the file")
	f.StringVar(&auth, "auth", "user", "how to sign in: user, service-principal, keypair, token, oauth, env, azure-cli, databricks-cli or password. Each platform's docs page lists the ones it takes")
	f.BoolVar(&yes, "yes", false, "ask nothing; use the flags")
	f.BoolVar(&force, "force", false, "overwrite an existing countermark.yaml")
	f.BoolVar(&noDiscovery, "no-discovery", false, "Fabric: never read agent or model definitions, so no write permission is asked for")
	f.StringSliceVar(&measures, "measures", nil, "Fabric: the model's measures, named by hand: Revenue,Orders")
	document(f,
		flagDoc{Name: "agent", When: "always with --yes; without it, init asks", Example: `countermark init --yes --agent fabric:SalesAgent --workspace "Sales Analytics"`},
		flagDoc{Name: "name", When: "the agent's name has a colon in it, so it can't go after --agent", Example: `countermark init --agent fabric --name "Sales Agent" --workspace "Sales Analytics"`},
		flagDoc{Name: "workspace", When: "every agent but demo: a Fabric workspace, a Databricks URL, a Snowflake account, or your agent's URL or command", Example: "countermark init --agent genie:\"Sales Genie\" --workspace https://adb-1234567890123456.7.azuredatabricks.net"},
		flagDoc{Name: "source", When: "you'd rather name the sources of truth than let init find them", Example: "countermark init --agent http --workspace http://localhost:8000/ask --source file=tests/questions.xlsx"},
		flagDoc{Name: "endpoint", Platform: "Microsoft Foundry", When: "testing a Foundry agent: the project endpoint from the Foundry portal", Example: "countermark init --agent foundry:SalesAgent --endpoint https://<resource>.services.ai.azure.com/api/projects/<project> --engine powerbi"},
		flagDoc{Name: "data", When: "with --engine sqlserver, postgres, bigquery, kql or files, so init can connect and find measures", Example: "countermark init --agent http --workspace http://localhost:8000/ask --engine postgres --data sales.postgres.database.azure.com/shop"},
		flagDoc{Name: "engine", When: "an HTTP, MCP or Foundry agent: names the platform that works out the right answers", Example: "countermark init --agent http --workspace http://localhost:8000/ask --engine powerbi"},
		flagDoc{Name: "tenant", Platform: "Microsoft sign-in", When: "a personal Microsoft account, or a guest in another company's directory", Example: "countermark init --tenant contoso.onmicrosoft.com"},
		flagDoc{Name: "auth", When: "anything but your own browser sign-in: a service principal in CI, a Snowflake key pair, the Azure CLI", Example: "countermark init --agent cortex:SALES.PUBLIC.ORDERS_SV --workspace myorg-myaccount --auth keypair"},
		flagDoc{Name: "yes", When: "in scripts and CI, where nobody can answer questions", Example: "countermark init --yes --agent demo"},
		flagDoc{Name: "force", When: "to start over and replace countermark.yaml", Example: "countermark init --force --yes --agent demo"},
		flagDoc{Name: "no-discovery", Platform: "Microsoft Fabric", When: "you have only the Viewer role, or can't grant write permissions", Example: `countermark init --agent fabric:SalesAgent --workspace "Sales Analytics" --no-discovery`},
		flagDoc{Name: "measures", Platform: "Microsoft Fabric", When: "with --no-discovery, to name the semantic model's measures yourself", Example: `countermark init --agent fabric:SalesAgent --no-discovery --source model="Sales Model" --measures Revenue,Orders`},
	)
	return withExamples(cmd,
		Example{"Pick your agent and sign in, answering a few questions", "countermark init"},
		Example{"Set up a Fabric data agent without prompts, for CI", `countermark init --yes --agent fabric:SalesAgent --workspace "Sales Analytics"`},
		Example{"Set up a Databricks Genie space", "countermark init --agent genie:\"Sales Genie\" --workspace https://adb-1234567890123456.7.azuredatabricks.net"},
		Example{"Test your own HTTP agent, with right answers from Power BI", "countermark init --agent http --workspace http://localhost:8000/ask --engine powerbi"},
	)
}

// whichWhy says why init can't ask which agent.
func whichWhy(yes bool) string {
	if yes {
		return "With --yes, init needs --agent."
	}
	return "Without a terminal to ask in, init needs --agent."
}

// onlyTenant reports whether --tenant is the only init flag given.
func onlyTenant(cmd *cobra.Command) bool {
	f := cmd.Flags()
	if !f.Changed("tenant") {
		return false
	}
	for _, n := range []string{"agent", "name", "workspace", "source", "endpoint", "engine", "data", "auth", "no-discovery", "measures"} {
		if f.Changed(n) {
			return false
		}
	}
	return true
}

// tenantProblem checks --tenant: it's for agents that sign in to Microsoft,
// and names one directory.
func tenantProblem(kind, tenant, auth, engine string) *ui.Problem {
	switch kind {
	case config.KindCortex, config.KindCortexAgent, config.KindDemo:
		return &ui.Problem{What: "--tenant is for Microsoft sign-in",
			Why: []string{"Snowflake and the sample agent don't sign in to Microsoft."}, Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --tenant and COUNTERMARK_TENANT"}}}
	case config.KindGenie:
		if auth != "azure-cli" && auth != "service-principal" {
			return &ui.Problem{What: "--tenant is for Microsoft sign-in",
				Why:   []string{"Databricks uses its own sign-in unless auth.method is azure-cli or service-principal."},
				Fixes: []ui.Fix{{Label: "Fix", Text: "add --auth azure-cli, or leave out --tenant"}}}
		}
	case config.KindHTTP, config.KindMCP:
		if engine != "powerbi" && engine != "fabric" {
			return &ui.Problem{What: "--tenant is for Microsoft sign-in",
				Why:   []string{"An agent you built signs in to Microsoft only for right answers from Power BI: --engine powerbi."},
				Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --tenant"}}}
		}
	}
	if p := entra.TenantProblem(tenant); p != "" {
		return &ui.Problem{What: strings.Replace(p, "auth.tenant", "--tenant", 1),
			Why:   []string{"It's a GUID like 72f988bf-86f1-41af-91ab-2d7cd011db47, or a domain like contoso.onmicrosoft.com."},
			Fixes: []ui.Fix{{Label: "Fix", Text: entra.TenantWhere}}}
	}
	return nil
}

// ownAgent fills in the settings of an agent you built from --workspace,
// with the defaults most agents need. Edit them in countermark.yaml.
func ownAgent(cfg *config.Config, location string) {
	switch cfg.Agent.Kind {
	case config.KindHTTP:
		cfg.Agent.Workspace = ""
		cfg.Agent.Settings = map[string]any{"url": location, "body": map[string]any{"question": "{{question}}"}, "answer": "$.answer"}
	case config.KindFoundry:
		cfg.Agent.Workspace = ""
		cfg.Agent.Settings = map[string]any{"endpoint": location}
	case config.KindMCP:
		cfg.Agent.Workspace = ""
		if strings.HasPrefix(location, "http://") || strings.HasPrefix(location, "https://") {
			cfg.Agent.Settings = map[string]any{"server": location}
		} else if location != "" {
			cfg.Agent.Settings = map[string]any{"command": location}
		}
	}
}

// splitList splits "a, b,c" into its parts.
func splitList(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parseSourceFlag(s string) (config.Source, error) {
	k, v, _ := strings.Cut(strings.TrimSpace(s), "=")
	switch k {
	case "auto":
		return config.Source{Auto: true}, nil
	case "file":
		if v == "" {
			return config.Source{}, errors.New("--source file needs a path: --source file=tests/questions.xlsx")
		}
		return config.Source{Kind: "file", Value: v}, nil
	case "report":
		if v == "" {
			return config.Source{}, errors.New("--source report needs the report's Power BI project folder: --source report=reports/Sales.Report")
		}
		name := filepath.Base(filepath.Clean(v))
		for _, ext := range []string{".Report", ".report", ".pbip"} {
			name = strings.TrimSuffix(name, ext)
		}
		return config.Source{Kind: k, Value: name, Settings: map[string]any{"path": filepath.ToSlash(v)}}, nil
	case "model", "examples", "tables", "metric_view", "semantic_view", "space", "dashboard":
		if v == "" {
			return config.Source{Kind: k, Value: true}, nil
		}
		return config.Source{Kind: k, Value: v}, nil
	}
	return config.Source{}, fmt.Errorf("--source %q isn't known. Use auto, model, examples, tables, dashboard=ID, report=PATH or file=PATH", s)
}

// afterInit tries the connection and shows what it found.
func (a *App) afterInit(cmd *cobra.Command, cfg *config.Config, path string, interactive, yes bool) {
	if a.Quiet {
		return
	}
	p := a.printer()
	m := p.M
	if a.JSON {
		fmt.Fprintf(a.Out, "{\"wrote\":%q}\n", path)
		return
	}
	conn, err := a.connect(cmd.Context(), cfg)
	if err != nil {
		p.Blank()
		p.Line("%s Wrote %s", m.Ok(), m.Blue(path))
		// A setting the flags couldn't fill, like an agent you built whose
		// data platform needs its workspace and sources named: say which.
		var ce *config.Error
		if errors.As(err, &ce) {
			p.Line("%s Not ready yet: %s", m.Warn(), ce.What)
			p.Line("  %s Fix: %s", m.Arrow(), ce.Fix)
			p.Line("%s Next: change that in %s, then run %s", m.Arrow(), m.Blue(path), m.Bold("countermark doctor"))
		} else {
			p.Line("%s Next: %s", m.Arrow(), m.Bold("countermark doctor"))
		}
		p.Blank()
		return
	}
	defer func() { _ = conn.Close() }()
	if d := conn.Discovery; d != nil && len(d.Measures) == 0 {
		// A database Countermark reads directly: find its measures now,
		// so there's nothing to write by hand.
		if f, err := a.discover(cmd.Context(), d); err != nil {
			p.Line("%s Discovery didn't finish: %s", m.Warn(), capital(err.Error()))
			var xe *ExitError
			if errors.As(err, &xe) && xe.Problem != nil {
				for _, w := range xe.Problem.Why {
					p.Line("  %s", w)
				}
			}
			p.Line("%s Fix the connection, then: %s", m.Arrow(), m.Bold("countermark discover"))
		} else if err := a.offer(cmd.Context(), path, d, f, yes, map[int]bool{}, false); err == nil {
			if c, err := config.Load(path); err == nil {
				if next, err := a.connect(cmd.Context(), c); err == nil {
					_ = conn.Close()
					conn = next
				}
			}
		}
	}
	var found []ui.FoundSource
	all, err := conn.TruthSources(cmd.Context())
	var sd *databricks.SetupDenied
	if errors.As(err, &sd) {
		// Without CAN EDIT, the space's setup can't be read. Ask for the
		// sources instead, or say how to list them.
		added := 0
		if interactive {
			in := bufio.NewReader(a.Stdin)
			for _, q := range []struct{ kind, prompt string }{
				{"metric_view", "Metric view the space uses, like main.sales.orders_mv (enter to skip): "},
				{"tables", "Tables it uses: a schema like main.sales, or one table (enter to skip): "},
			} {
				fmt.Fprint(a.Out, q.prompt)
				line, _ := in.ReadString('\n')
				if v := strings.TrimSpace(line); v != "" {
					cfg.Sources = append(cfg.Sources, config.Source{Kind: q.kind, Value: v})
					added++
				}
			}
		}
		if added > 0 {
			if werr := config.Write(path, cfg); werr == nil {
				_ = conn.Close()
				if conn, err = a.connect(cmd.Context(), cfg); err == nil {
					defer func() { _ = conn.Close() }()
					all, err = conn.TruthSources(cmd.Context())
				}
			}
		}
		if err != nil {
			p.Blank()
			p.Line("%s Wrote %s", m.Ok(), m.Blue(path))
			p.Line("%s Can't read the space's setup: that needs CAN EDIT on the space. List its sources by hand:", m.Warn())
			p.Line("  %s", m.Bold("countermark init --force --agent genie:"+quoteArg(cfg.Agent.Name)+" --workspace "+quoteArg(cfg.Agent.Workspace)+
				" --source metric_view=<catalog.schema.view> --source tables=<catalog.schema>"))
			p.Blank()
			return
		}
	}
	var dd *fabric.DefinitionDenied
	if errors.As(err, &dd) {
		// A Viewer can't read the agent's definition. Ask for the sources
		// instead, or say how to list them.
		added := 0
		if interactive {
			in := bufio.NewReader(a.Stdin)
			ask := func(prompt string) string {
				fmt.Fprint(a.Out, prompt)
				line, _ := in.ReadString('\n')
				return strings.TrimSpace(line)
			}
			if v := ask("Semantic model the agent uses (enter to skip): "); v != "" {
				src := config.Source{Kind: "model", Value: v}
				hint := "(enter to read them from its definition): "
				if dd.Off {
					hint = "(needed, as discovery is off): "
				}
				if ms := splitList(ask("Its measures, comma separated " + hint)); len(ms) > 0 {
					src.Settings = map[string]any{"measures": ms}
				}
				cfg.Sources = append(cfg.Sources, src)
				added++
			}
			if v := ask("Lakehouse or warehouse it uses (enter to skip): "); v != "" {
				cfg.Sources = append(cfg.Sources, config.Source{Kind: "tables", Value: v})
				added++
			}
		}
		if added > 0 {
			if werr := config.Write(path, cfg); werr == nil {
				_ = conn.Close()
				if conn, err = a.connect(cmd.Context(), cfg); err == nil {
					defer func() { _ = conn.Close() }()
					all, err = conn.TruthSources(cmd.Context())
				}
			}
		}
		if err != nil {
			p.Blank()
			p.Line("%s Wrote %s", m.Ok(), m.Blue(path))
			why, flags := "Can't read the agent's sources: that needs the Contributor role. List them by hand:", ""
			if dd.NotGranted {
				why = "Can't read the agent's sources: Fabric requires the Item.ReadWrite.All permission for that, and it wasn't allowed. Run init again in a terminal to be asked, or list them by hand:"
			}
			if dd.Off {
				why, flags = "Discovery is off, so the agent's sources aren't read. List them by hand:", " --no-discovery"
			}
			p.Line("%s %s", m.Warn(), why)
			p.Line("  %s", m.Bold("countermark init --force --agent "+cfg.Agent.Kind+":"+quoteArg(cfg.Agent.Name)+" --workspace "+quoteArg(cfg.Agent.Workspace)+flags+
				" --source model=\"<model>\" --measures \"<Revenue,Orders>\" --source tables=\"<lakehouse>\""))
			p.Blank()
			return
		}
	}
	if err != nil {
		p.Blank()
		p.Line("%s Wrote %s", m.Ok(), m.Blue(path))
		p.Line("%s %s", m.Warn(), capital(err.Error()))
		p.Line("%s Next: %s", m.Arrow(), m.Bold("countermark doctor"))
		p.Blank()
		return
	}
	for _, s := range all {
		kind := labelKind(s)
		detail := ""
		if cat, err := s.Discover(cmd.Context()); err == nil {
			switch {
			case strings.Contains(kind, "queries") && len(cat.Examples) > 0:
				detail = fmt.Sprintf("%d queries", len(cat.Examples))
			case kind == "table":
				detail = "table mode (not scored)"
			case kind == "dashboard":
				if sm, ok := s.(interface{ Summary() string }); ok {
					detail = sm.Summary()
				}
			case len(cat.Measures) > 0:
				detail = fmt.Sprintf("%d measures", len(cat.Measures))
			}
		}
		name := kind
		if n, ok := s.(interface{ Name() string }); ok {
			name = gen.Describe(n.Name())
		}
		found = append(found, ui.FoundSource{Grade: string(s.Grade()), Name: name, Detail: detail})
	}
	ui.InitFound(a.Out, m, "", "Found "+displayName(cfg.Agent.Name, conn.Label), found)
	p.Line("%s Wrote %s", m.Ok(), m.Blue(path))
	p.Line("%s Next: %s", m.Arrow(), m.Bold("countermark gen"))
	p.Blank()
}

// wizard is the interactive init: pick an agent, then name it.
type wizard struct {
	step      int // 0 pick kind, 1 name, 2 location
	cursor    int
	name      string
	location  string
	cancelled bool
}

func newWizard(kind, name, location string) *wizard {
	w := &wizard{name: name, location: location}
	for i, c := range agentChoices {
		if c.Kind == kind {
			w.cursor, w.step = i, 1
		}
	}
	return w
}

func (w *wizard) kind() string { return agentChoices[w.cursor].Kind }

func (w *wizard) Init() tea.Cmd { return nil }

func (w *wizard) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return w, nil
	}
	switch k.Type {
	case tea.KeyCtrlC, tea.KeyEsc:
		w.cancelled = true
		return w, tea.Quit
	}
	switch w.step {
	case 0:
		switch k.String() {
		case "up", "k":
			if w.cursor > 0 {
				w.cursor--
			}
		case "down", "j":
			if w.cursor < len(agentChoices)-1 {
				w.cursor++
			}
		case "enter":
			if w.kind() == config.KindDemo {
				return w, tea.Quit
			}
			w.step = 1
		}
	default:
		field := &w.name
		if w.step == 2 {
			field = &w.location
		}
		switch k.Type {
		case tea.KeyEnter:
			if w.step == 1 && strings.TrimSpace(w.name) != "" {
				w.step = 2
			} else if w.step == 2 {
				return w, tea.Quit
			}
		case tea.KeyBackspace:
			if r := []rune(*field); len(r) > 0 {
				*field = string(r[:len(r)-1])
			}
		case tea.KeyRunes, tea.KeySpace:
			*field += string(k.Runes)
			if k.Type == tea.KeySpace {
				*field += " "
			}
		}
	}
	return w, nil
}

var (
	wzGreen = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	wzGrey  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	wzBold  = lipgloss.NewStyle().Bold(true)
)

func (w *wizard) View() string {
	var b strings.Builder
	b.WriteString("\n  " + wzBold.Render("Which agent do you want to test?") + "\n\n")
	if w.step == 0 {
		for i, c := range agentChoices {
			if i == w.cursor {
				b.WriteString("  " + wzGreen.Render("› "+c.Label) + "\n")
			} else {
				b.WriteString("    " + c.Label + "\n")
			}
		}
		b.WriteString("\n  " + wzGrey.Render("↑/↓ to move · enter to pick · esc to stop") + "\n")
		return b.String()
	}
	c := agentChoices[w.cursor]
	b.WriteString("  " + wzGreen.Render("✓ "+c.Label) + "\n\n")
	cursor := func(on bool) string {
		if on {
			return wzGreen.Render("▏")
		}
		return ""
	}
	b.WriteString("  Agent name: " + w.name + cursor(w.step == 1) + "\n")
	if w.step == 2 && c.Location != "" {
		b.WriteString("  " + c.Location + ": " + w.location + cursor(true) + "\n")
	}
	b.WriteString("\n  " + wzGrey.Render("enter to go on · esc to stop") + "\n")
	return b.String()
}

func quoteArg(s string) string {
	if strings.ContainsAny(s, " \t'\"") {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return s
}

// passwordEnv names the environment variables init writes for a database
// user and password, with --auth password.
var passwordEnv = map[string][2]string{
	"postgres":  {"PGUSER", "PGPASSWORD"},
	"sqlserver": {"SQLSERVER_USER", "SQLSERVER_PASSWORD"},
}

// dataSettings turns --data into the engine's settings: server/database,
// host/database, project.dataset, or file paths.
func dataSettings(engine, data string) (map[string]any, error) {
	data = strings.TrimSpace(data)
	switch engine {
	case "sqlserver", "postgres":
		host, db, ok := strings.Cut(data, "/")
		host, db = strings.TrimSpace(host), strings.TrimSpace(db)
		if !ok || host == "" || db == "" || strings.Contains(db, "/") {
			what := "server/database"
			if engine == "postgres" {
				what = "host/database"
			}
			return nil, fmt.Errorf("--data %q isn't %s", data, what)
		}
		key := "server"
		if engine == "postgres" {
			key = "host"
		}
		return map[string]any{key: host, "database": db}, nil
	case "bigquery":
		parts := strings.Split(data, ".")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, fmt.Errorf("--data %q isn't project.dataset", data)
		}
		return map[string]any{"project": parts[0], "dataset": parts[1]}, nil
	case "files":
		tables := map[string]any{}
		for _, path := range splitList(data) {
			base := filepath.Base(path)
			name := strings.TrimSuffix(base, filepath.Ext(base))
			name = strings.Map(func(r rune) rune {
				if r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) {
					return unicode.ToLower(r)
				}
				return '_'
			}, name)
			if name == "" || unicode.IsDigit(rune(name[0])) {
				name = "t_" + name
			}
			if _, dup := tables[name]; dup {
				return nil, fmt.Errorf("--data names two files that would both be table %s", name)
			}
			tables[name] = path
		}
		if len(tables) == 0 {
			return nil, fmt.Errorf("--data has no file paths")
		}
		return map[string]any{"tables": tables}, nil
	case "kql":
		return kqlData(data)
	}
	return nil, fmt.Errorf("--data works with --engine sqlserver, postgres, bigquery, kql or files, not %s", engine)
}

// kqlAuth are the sign-ins --auth may name with --engine kql. user, the
// default, is browser sign-in.
var kqlAuth = map[string]bool{"user": true, "azure-cli": true, "service-principal": true, "env": true, "token": true}

// tokenEnvDefault is the environment variable init names for auth.method
// token on Microsoft Entra.
const tokenEnvDefault = "CM_TOKEN"

// sqlTokenEnvDefault and kustoTokenEnvDefault are the variables init names
// for a token for SQL (https://database.windows.net) and for Kusto.
const (
	sqlTokenEnvDefault   = "CM_SQL_TOKEN"   // #nosec G101 -- the name of a variable, not a token
	kustoTokenEnvDefault = "CM_KUSTO_TOKEN" // #nosec G101 -- the name of a variable, not a token
)

// kqlData reads --data for --engine kql: a query URI with the database as
// its path, https://<cluster>/<database>, or loganalytics:<workspace ID>.
func kqlData(data string) (map[string]any, error) {
	bad := fmt.Errorf("--data %q isn't https://<cluster>/<database> or loganalytics:<workspace ID>", data)
	if k, ws, ok := strings.Cut(data, ":"); ok && strings.EqualFold(k, "loganalytics") {
		ws = strings.TrimSpace(ws)
		if ws == "" || strings.ContainsAny(ws, "/ ") {
			return nil, bad
		}
		return map[string]any{"kind": "loganalytics", "workspace": ws}, nil
	}
	u, err := url.Parse(data)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, bad
	}
	db := strings.Trim(u.Path, "/")
	if db == "" || strings.Contains(db, "/") {
		return nil, bad
	}
	return map[string]any{"cluster": u.Scheme + "://" + u.Host, "database": db}, nil
}
