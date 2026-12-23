// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/definitions"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/ui"
)

// DefinitionsSchema names the layout of definitions list --json.
const DefinitionsSchema = "countermark.definitions/1"

// definitionRow is one measure in definitions list.
type definitionRow struct {
	Name       string `json:"name"`
	Expr       string `json:"expr"`
	Table      string `json:"table"`
	DateColumn string `json:"date_column"`
	Filter     string `json:"filter,omitempty"`
	// Status is confirmed, suggested or unconfirmed.
	Status string `json:"status"`
	// From says where the definition came from, as people read it.
	From string `json:"from"`
}

type definitionsJSON struct {
	Schema      string          `json:"schema"`
	Engine      string          `json:"engine"`
	Measures    []definitionRow `json:"measures"`
	Confirmed   int             `json:"confirmed"`
	Suggested   int             `json:"suggested"`
	Unconfirmed int             `json:"unconfirmed"`
}

var definitionVerbs = []string{"list", "confirm", "edit", "remove", "check"}

func (a *App) definitionsCmd() *cobra.Command {
	var by, expr, table, dateColumn, filter string
	var allSuggested bool
	cmd := &cobra.Command{
		Use:   "definitions <list|confirm|edit|remove|check> [measure]",
		Short: "Lists and confirms trusted measure definitions",
		Long: "On a database with no semantic model (a lakehouse, a warehouse, a KQL database), a\n" +
			"measure's definition is a guess until someone confirms it, so its answers aren't\n" +
			"scored. definitions lists every measure with where its definition came from,\n" +
			"and confirm, edit and remove keep definitions.yaml next to countermark.yaml.\n" +
			"Confirmed definitions give right answers at High confidence. confirm, edit and\n" +
			"check run each definition read-only and make sure it returns a number.",
		Args:      cobra.RangeArgs(1, 2),
		ValidArgs: definitionVerbs,
		RunE: func(cmd *cobra.Command, args []string) error {
			verb := args[0]
			name := ""
			if len(args) == 2 {
				name = args[1]
			}
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			engine, raw, err := definedEngine(cfg)
			if err != nil {
				return err
			}
			path := definitions.PathFor(cfg.Path())
			f, err := definitions.Load(path)
			if err != nil {
				return definitionsProblem(err)
			}
			needName := func() error {
				if name != "" {
					return nil
				}
				return usage(fmt.Sprintf("definitions %s needs the measure's name", verb), "countermark definitions "+verb+" Sales")
			}
			who := func() string {
				if by != "" {
					return by
				}
				if u, err := user.Current(); err == nil && u.Username != "" {
					n := u.Username
					if i := strings.LastIndexAny(n, `\/`); i >= 0 {
						n = n[i+1:]
					}
					return n
				}
				return os.Getenv("USER")
			}
			today := time.Now().UTC().Format("2006-01-02")
			switch verb {
			case "list":
				return a.listDefinitions(engine, raw, f)
			case "confirm":
				var names []string
				if allSuggested {
					for _, d := range f.Definitions {
						if d.Source == definitions.SourceHistory {
							names = append(names, d.Name)
						}
					}
					for _, m := range measureMaps(raw) {
						if g, _ := m["grade"].(string); (g == "B" || g == "C") && !defined(f, str(m["name"])) {
							names = append(names, str(m["name"]))
						}
					}
				} else {
					if err := needName(); err != nil {
						return err
					}
					names = []string{name}
				}
				if len(names) == 0 {
					a.printer().Line("%s Nothing to confirm: every measure has a confirmed definition.", a.printer().M.Ok())
					return nil
				}
				next := *f
				next.Definitions = append([]definitions.Definition(nil), f.Definitions...)
				for _, n := range names {
					d, ok := definitionOf(f, raw, n)
					if !ok {
						return notFound(n)
					}
					d.Source, d.ConfirmedBy, d.ConfirmedAt, d.Question, d.Query, d.Queries = definitions.SourceConfirmed, who(), today, "", "", 0
					next.Put(d)
				}
				return a.saveChecked(cmd.Context(), cfg, path, &next, names, "Confirmed")
			case "edit":
				if err := needName(); err != nil {
					return err
				}
				d, ok := definitionOf(f, raw, name)
				if !ok {
					d = definitions.Definition{Name: name}
				}
				for _, s := range []struct {
					v   string
					set *string
				}{{expr, &d.Expr}, {table, &d.Table}, {dateColumn, &d.DateColumn}, {filter, &d.Filter}} {
					if s.v != "" {
						*s.set = s.v
					}
				}
				if filter == "-" {
					d.Filter = ""
				}
				d.Source, d.ConfirmedBy, d.ConfirmedAt, d.Question, d.Query, d.Queries = definitions.SourceConfirmed, who(), today, "", "", 0
				next := *f
				next.Definitions = append([]definitions.Definition(nil), f.Definitions...)
				next.Put(d)
				return a.saveChecked(cmd.Context(), cfg, path, &next, []string{d.Name}, "Saved")
			case "remove":
				if err := needName(); err != nil {
					return err
				}
				if !f.Remove(name) {
					return notFound(name)
				}
				if err := f.Save(path); err != nil {
					return writeProblem(path, err)
				}
				a.printer().Line("%s Removed the definition of %s. Its answers come from countermark.yaml again.", a.printer().M.Ok(), name)
				return nil
			case "check":
				var names []string
				for _, d := range f.Definitions {
					names = append(names, d.Name)
				}
				if len(names) == 0 {
					a.printer().Line("No definitions to check. Confirm one with: countermark definitions confirm <measure>")
					return nil
				}
				return a.checkDefinitions(cmd.Context(), cfg, names)
			}
			return usage(fmt.Sprintf("%q isn't a definitions command", verb), "countermark definitions list")
		},
	}
	fl := cmd.Flags()
	fl.StringVar(&by, "by", "", "who confirms the definition, for the record")
	fl.StringVar(&expr, "expr", "", "with edit: the expression, in the database's own language, like SUM(SalesAmount)")
	fl.StringVar(&table, "table", "", "with edit: the table it reads")
	fl.StringVar(&dateColumn, "date-column", "", "with edit: the date column periods count by")
	fl.StringVar(&filter, "filter", "", "with edit: rows every answer leaves out, like Status <> 'Cancelled'; - for none")
	fl.BoolVar(&allSuggested, "all-suggested", false, "with confirm: confirm every suggested and unconfirmed measure")
	document(fl,
		flagDoc{Name: "by", When: "your sign-in name isn't how your team knows you", Example: "countermark definitions confirm Sales --by \"Ada Lovelace\""},
		flagDoc{Name: "expr", When: "the definition Countermark found isn't how your team works the measure out", Example: "countermark definitions edit Sales --expr \"SUM(NetSalesAmount)\""},
		flagDoc{Name: "table", When: "the measure lives in another table or view", Example: "countermark definitions edit Sales --table dbo.v_sales"},
		flagDoc{Name: "date-column", When: "periods count by another date, like the ship date", Example: "countermark definitions edit Sales --date-column ShipDate"},
		flagDoc{Name: "filter", When: "every answer must leave some rows out", Example: "countermark definitions edit Sales --filter \"Status <> 'Cancelled'\""},
		flagDoc{Name: "all-suggested", When: "you've read the list and every definition is right", Example: "countermark definitions confirm --all-suggested"},
	)
	return withExamples(cmd,
		Example{"See every measure, how it's worked out and who confirmed it", "countermark definitions list"},
		Example{"Confirm a definition Countermark found", "countermark definitions confirm Sales"},
		Example{"Change a definition, then confirm it", "countermark definitions edit Sales --expr \"SUM(NetSalesAmount)\" --date-column OrderDate"},
		Example{"Check every definition still returns a number", "countermark definitions check"},
	)
}

// definedEngine is the engine definitions apply to, and its measures as
// countermark.yaml lists them.
func definedEngine(cfg *config.Config) (string, any, error) {
	for name, settings := range cfg.Engine {
		switch strings.ToLower(name) {
		case "sqlserver", "postgres", "bigquery", "files", "kql":
			return name, settings["measures"], nil
		}
	}
	return "", nil, &ExitError{Code: ExitConfig, ErrCode: "config", Problem: &ui.Problem{
		What:  "Definitions need a database Countermark reads directly",
		Why:   []string{"They work with engine: sqlserver (including Fabric SQL endpoints), postgres, bigquery, files and kql in " + cfg.Path() + ". A semantic model has its own definitions."},
		Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark init --agent http --workspace http://localhost:8000/ask --engine sqlserver"}}}}
}

func measureMaps(raw any) []map[string]any {
	var out []map[string]any
	list, _ := raw.([]any)
	for _, item := range list {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func str(v any) string {
	if v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func defined(f *definitions.File, name string) bool {
	_, ok := f.Find(name)
	return ok
}

// definitionOf is a measure's definition: from definitions.yaml, or as
// countermark.yaml lists it.
func definitionOf(f *definitions.File, raw any, name string) (definitions.Definition, bool) {
	if i, ok := f.Find(name); ok {
		return f.Definitions[i], true
	}
	for _, m := range measureMaps(raw) {
		if strings.EqualFold(str(m["name"]), name) {
			d := definitions.Definition{Name: str(m["name"]), Expr: str(m["expr"]), Table: str(m["table"]),
				DateColumn: str(m["date_column"]), Filter: str(m["filter"])}
			if dims, ok := m["dimensions"].([]any); ok {
				for _, x := range dims {
					d.Dimensions = append(d.Dimensions, str(x))
				}
			}
			return d, true
		}
	}
	return definitions.Definition{}, false
}

func (a *App) listDefinitions(engine string, raw any, f *definitions.File) error {
	var rows []definitionRow
	for _, d := range f.Definitions {
		st := "confirmed"
		if d.Source == definitions.SourceHistory {
			st = "suggested"
		}
		rows = append(rows, definitionRow{Name: d.Name, Expr: d.Expr, Table: d.Table, DateColumn: d.DateColumn, Filter: d.Filter, Status: st, From: d.Label()})
	}
	for _, m := range measureMaps(raw) {
		n := str(m["name"])
		if defined(f, n) {
			continue
		}
		row := definitionRow{Name: n, Expr: str(m["expr"]), Table: str(m["table"]), DateColumn: str(m["date_column"]), Filter: str(m["filter"]),
			Status: "confirmed", From: "Written in countermark.yaml"}
		if g := str(m["grade"]); g == "B" || g == "C" {
			row.Status, row.From = "unconfirmed", "Suggested by discovery"
			if ev := str(m["evidence"]); ev != "" {
				row.From += ": " + ev
			}
		}
		rows = append(rows, row)
	}
	c := definitions.Count(raw, f)
	if a.JSON {
		if rows == nil {
			rows = []definitionRow{}
		}
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(definitionsJSON{Schema: DefinitionsSchema, Engine: engine, Measures: rows,
			Confirmed: c.Confirmed, Suggested: c.Suggested, Unconfirmed: c.Unconfirmed})
	}
	p := a.printer()
	if len(rows) == 0 {
		p.Line("No measures yet. Find some with: countermark discover")
		return nil
	}
	for _, r := range rows {
		mark := p.M.Ok()
		if r.Status != "confirmed" {
			mark = p.M.Warn()
		}
		how := r.Expr + " on " + r.Table + ", dated by " + r.DateColumn
		if r.Filter != "" {
			how += ", where " + r.Filter
		}
		p.Line("%s %s = %s", mark, r.Name, how)
		p.Line("    %s (%s)", r.From, r.Status)
	}
	p.Blank()
	p.Line("%d confirmed, %d suggested, %d unconfirmed. Only confirmed definitions give High confidence answers.", c.Confirmed, c.Suggested, c.Unconfirmed)
	if c.Unconfirmed+c.Suggested > 0 {
		p.Line("Confirm one with: countermark definitions confirm <measure>")
	}
	return nil
}

// saveChecked writes next, runs each named definition read-only, and puts
// the old file back if any of them doesn't return a number.
func (a *App) saveChecked(ctx context.Context, cfg *config.Config, path string, next *definitions.File, names []string, done string) error {
	before, readErr := os.ReadFile(path)
	if err := next.Save(path); err != nil {
		return definitionsProblem(err)
	}
	if err := a.checkDefinitions(ctx, cfg, names); err != nil {
		if readErr == nil {
			_ = os.WriteFile(path, before, 0o644) // #nosec G703 -- definitions.yaml beside the config the user named, put back as it was
		} else {
			_ = os.Remove(path)
		}
		return err
	}
	p := a.printer()
	for _, n := range names {
		p.Line("%s %s %s in %s.", p.M.Ok(), done, n, path)
	}
	return nil
}

// checkDefinitions runs each named measure over all its rows, read-only,
// and makes sure it returns one number.
func (a *App) checkDefinitions(ctx context.Context, cfg *config.Config, names []string) error {
	conn, err := a.connect(ctx, cfg)
	if err != nil {
		return err
	}
	if conn.Close != nil {
		defer func() { _ = conn.Close() }()
	}
	if conn.Engine == nil {
		return usage("there's no database to check definitions on", "countermark doctor")
	}
	p := a.printer()
	for _, n := range names {
		v, err := checkOne(ctx, conn.Engine, n)
		if err != nil {
			return &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: &ui.Problem{
				What:  "The definition of " + n + " doesn't return a number",
				Why:   []string{capital(err.Error())},
				Fixes: []ui.Fix{{Label: "Fix", Text: "change it, then try again:", Command: "countermark definitions edit " + n + " --expr \"SUM(Amount)\""}}}}
		}
		if !a.JSON && !a.Quiet {
			p.Line("%s %s returns %s over every row.", p.M.Ok(), n, model.FormatPlain(v))
		}
	}
	return nil
}

func checkOne(ctx context.Context, eng model.QueryEngine, name string) (float64, error) {
	text, err := eng.Compile(model.Query{Measure: name})
	if err != nil {
		return 0, err
	}
	res, err := eng.Execute(ctx, text)
	if err != nil {
		return 0, err
	}
	if res == nil || len(res.Rows) != 1 || len(res.Rows[0]) == 0 {
		return 0, fmt.Errorf("the query returned %s, not one number", rowsWord(res))
	}
	v := res.Rows[0][len(res.Rows[0])-1]
	if v.Num == nil {
		if v.Text == "" {
			return 0, fmt.Errorf("the query returned nothing (no rows match, or every value is empty)")
		}
		return 0, fmt.Errorf("the query returned %q, not a number", v.Text)
	}
	return *v.Num, nil
}

func rowsWord(res *model.ResultTable) string {
	if res == nil || len(res.Rows) == 0 {
		return "no rows"
	}
	return fmt.Sprintf("%d rows", len(res.Rows))
}

func notFound(name string) error {
	return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
		What:  "There's no measure named " + name,
		Why:   []string{"Measures come from countermark.yaml and definitions.yaml."},
		Fixes: []ui.Fix{{Label: "Fix", Text: "see the names with:", Command: "countermark definitions list"}}}}
}

func usage(what, fix string) error {
	return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{What: capital(what),
		Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: fix}}}}
}

func definitionsProblem(err error) error {
	pr := &ui.Problem{What: "Problem in " + definitions.FileName, Why: []string{sentence(err.Error())}}
	var de *definitions.Error
	if errors.As(err, &de) {
		pr.Why = []string{sentence(de.What)}
		if de.Fix != "" {
			pr.Fixes = []ui.Fix{{Label: "Fix", Text: de.Fix}}
		}
	}
	return &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: pr}
}

func writeProblem(path string, err error) error {
	return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{What: "Can't write " + path, Why: []string{sentence(err.Error())},
		Fixes: []ui.Fix{{Label: "Fix", Text: "make sure the file can be written to, then try again"}}}}
}
