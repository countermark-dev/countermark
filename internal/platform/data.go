// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/countermark-dev/countermark/internal/config"
	mdefs "github.com/countermark-dev/countermark/internal/definitions"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// Agents you built (http, mcp, foundry) don't come with a data platform, so
// the right answers come from the sources in countermark.yaml: question files
// on their own, or a platform named under engine: for models, views and
// tables.
//
//	engine:
//	  powerbi: { workspace: Northwind Sales }   # or fabric
//	  databricks: { workspace: https://adb-....azuredatabricks.net, warehouse: 1234abcd }
//	  snowflake: { account: myorg-myaccount, warehouse: COMPUTE_WH, auth: { method: keypair, ... } }
//	  demo: {}                                  # the built-in sample data
//
// The platform is opened as if it were the agent, with agent.DataOnly set:
// its agent isn't checked or asked. Its sign-in is engine.<name>.auth, or the
// top-level auth: when that has none.
var engineKinds = map[string]string{
	"powerbi":    config.KindFabric,
	"fabric":     config.KindFabric,
	"databricks": config.KindGenie,
	"snowflake":  config.KindCortex,
	"demo":       config.KindDemo,
	"dbt":        kindDBT,
	"sqlserver":  kindSQLServer,
	"files":      kindFiles,
	"postgres":   kindPostgres,
	"bigquery":   kindBigQuery,
	"kql":        kindKQL,
}

// definedKinds are the engines whose measures definitions.yaml can define:
// the databases Countermark reads directly.
var definedKinds = map[string]bool{kindSQLServer: true, kindFiles: true, kindPostgres: true, kindBigQuery: true, kindKQL: true}

// engineOpeners open the engine: platforms that have no agent to test.
var engineOpeners = map[string]Opener{}

// EngineNames lists the names engine: takes.
func EngineNames() []string {
	var out []string
	for k := range engineKinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// openData opens the engine: platform, or only the question files when there
// is none. what names the agent kind for messages, like "an HTTP agent".
func openData(ctx context.Context, cfg *config.Config, what string) (*Conn, error) {
	if len(cfg.Engine) > 1 {
		var names []string
		for k := range cfg.Engine {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, &config.Error{What: "engine: names " + strings.Join(names, " and "), Fix: "name one data platform under engine:"}
	}
	for name, settings := range cfg.Engine {
		kind, ok := engineKinds[strings.ToLower(name)]
		if !ok {
			return nil, &config.Error{What: fmt.Sprintf("engine: %s isn't known", name), Fix: "use one of " + strings.Join(EngineNames(), ", ")}
		}
		sub := *cfg
		sub.Agent = config.Agent{Kind: kind, Settings: map[string]any{}, DataOnly: true}
		for k, v := range settings {
			switch k {
			case "workspace":
				sub.Agent.Workspace = fmt.Sprint(v)
			case "auth":
				m, ok := v.(map[string]any)
				if !ok {
					return nil, &config.Error{What: fmt.Sprintf("engine.%s.auth isn't a map", name), Fix: "write it like auth: { method: keypair, user: ..., private_key: ${SNOWFLAKE_KEY} }"}
				}
				sub.Auth = config.Auth{Settings: map[string]any{}}
				for ak, av := range m {
					if ak == "method" {
						sub.Auth.Method = fmt.Sprint(av)
					} else {
						sub.Auth.Settings[ak] = av
					}
				}
			default:
				sub.Agent.Settings[k] = v
			}
		}
		var defCounts *mdefs.Counts
		defsFile := false
		if definedKinds[kind] {
			f, err := mdefs.Load(mdefs.PathFor(cfg.Path()))
			if err != nil {
				var de *mdefs.Error
				if errors.As(err, &de) {
					return nil, &config.Error{What: de.Path + ": " + de.What, Fix: de.Fix}
				}
				return nil, err
			}
			n := mdefs.Count(sub.Agent.Settings["measures"], f)
			defCounts = &n
			defsFile = len(f.Definitions) > 0
			if defsFile {
				sub.Agent.Settings["measures"] = mdefs.Merge(sub.Agent.Settings["measures"], f.Definitions)
			}
		}
		open := engineOpeners[kind]
		if open == nil {
			e, ok := registry[kind]
			if !ok {
				return nil, &NotSupported{kind}
			}
			open = e.open
		}
		c, err := open(ctx, &sub)
		if err != nil {
			return nil, err
		}
		c.Agent, c.AskNote, c.MinInterval, c.LeftBehind = nil, "", 0, nil
		if c.Discovery != nil {
			c.Discovery.Engine = name
		}
		if kind == config.KindDemo {
			c.Doctor = demoDataDoctor
		} else if doc := c.Doctor; doc != nil {
			from := Check{Name: "Right answers from", OK: true, Detail: "engine: " + name}
			var defs []Check
			if defCounts != nil && (defsFile || defCounts.Suggested+defCounts.Unconfirmed > 0) {
				defs = append(defs, definitionsCheck(*defCounts))
			}
			// The definitions line goes next to where right answers come from,
			// before the per-table and per-measure checks.
			c.Doctor = func(ctx context.Context) []Check { return append(append([]Check{from}, defs...), doc(ctx)...) }
		}
		return c, nil
	}
	var files []model.TruthSource
	for _, src := range cfg.Sources {
		switch {
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Auto:
			return nil, &config.Error{What: "auto needs a data platform, and " + what + " has none of its own",
				Fix: "list a question file (- file: tests/questions.csv), or name the platform under engine:, like engine: { powerbi: { workspace: Sales } }"}
		default:
			return nil, &config.Error{What: fmt.Sprintf("a %s source needs a data platform to work out the right answers for %s", src.Kind, what),
				Fix: "name it under engine:, like engine: { snowflake: { account: myorg-myaccount } }, or use a question file"}
		}
	}
	if len(files) == 0 {
		return nil, &config.Error{What: "there are no sources", Fix: "add a question file under sources: (- file: tests/questions.csv), or a data platform under engine:"}
	}
	return &Conn{Sources: files, ComputedBy: "the answers in your question file",
		Doctor: func(ctx context.Context) []Check {
			return []Check{{Name: "Right answers from", OK: true, Detail: plural(len(files), "question file") + ", no data platform"}}
		}}, nil
}

func demoDataDoctor(ctx context.Context) []Check {
	return []Check{{Name: "Right answers from", OK: true, Detail: "engine: demo (the built-in sample data)"}}
}

// withData puts an agent onto the truth side.
func withData(d *Conn, label string, agent func(ctx context.Context, tests []model.Test) (model.AgentClient, error), doctor func(ctx context.Context) []Check) *Conn {
	c := *d
	c.Label = label
	c.Agent = agent
	dataDoc := d.Doctor
	c.Doctor = func(ctx context.Context) []Check {
		out := doctor(ctx)
		for _, ch := range out {
			if !ch.OK && !ch.Warn {
				return out
			}
		}
		if dataDoc != nil {
			out = append(out, dataDoc(ctx)...)
		}
		return out
	}
	return &c
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// definitionsCheck says how many measures have a definition someone
// confirmed: only those give High confidence answers.
func definitionsCheck(n mdefs.Counts) Check {
	c := Check{Name: "Measure definitions", OK: true,
		Detail: fmt.Sprintf("%d confirmed, %d suggested, %d unconfirmed", n.Confirmed, n.Suggested, n.Unconfirmed)}
	if n.Suggested+n.Unconfirmed > 0 {
		c.Warn = true
		c.Why = "Answers on suggested and unconfirmed definitions count only when one query answers the question, at Medium confidence."
		c.Fix = "Read them, then confirm the right ones: countermark definitions list"
	}
	return c
}
