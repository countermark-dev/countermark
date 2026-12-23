// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/ui"
)

// DiscoverSchema names the layout of discover --json. Fields are only ever
// added within one schema.
const DiscoverSchema = "countermark.discover/1"

// found is one discovery: what was read, what was proposed, and which
// proposals a measure in countermark.yaml already covers.
type found struct {
	Result *discover.Result
	// Catalog is what discovery read, history included, so gen
	// --from-history doesn't read it again.
	Catalog *discover.Catalog
	// Kept are proposals left out because a measure a person wrote has the
	// same name or definition.
	Kept []string
	// Already are proposals discovery added to countermark.yaml before.
	Already []string
	Queries int // prober queries sent
}

// discoverJSON is discover --json.
type discoverJSON struct {
	Schema    string              `json:"schema"`
	Engine    string              `json:"engine"`
	Read      discoverRead        `json:"read"`
	Proposals []discover.Proposal `json:"proposals"`
	Sentences []string            `json:"sentences"`
	Declined  []discover.Decline  `json:"declined"`
	Kept      []string            `json:"kept_yours"`
	Already   []string            `json:"already_in_config"`
	Written   []string            `json:"written"`
}

type discoverRead struct {
	Tables   int            `json:"tables"`
	Views    int            `json:"views"`
	Routines int            `json:"routines"`
	Queries  int            `json:"queries"`
	Parsed   int            `json:"statements_read"`
	Skipped  int            `json:"statements_skipped"`
	Why      map[string]int `json:"skipped_because,omitempty"`
	Unread   []string       `json:"unread"`
	Denied   []string       `json:"denied"`
	Probes   int            `json:"probe_queries"`
}

func (a *App) discoverCmd() *cobra.Command {
	var yes bool
	var drop, examples string
	cmd := &cobra.Command{
		Use:   "discover",
		Short: "Finds measures in your database, for countermark.yaml",
		Long: "Reads your database's tables, keys, views, routines and, where your sign-in can\n" +
			"already read it, query history, and proposes measures from what your team\n" +
			"already wrote. It only reads, asks for no extra permission and uses no\n" +
			"language model. Measures you wrote always win.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			drops, err := parseDrops(drop)
			if err != nil {
				return err
			}
			var shown []discover.Def
			if examples != "" {
				if shown, err = readExamples(examples); err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "usage", Err: err, Problem: &ui.Problem{
						What: "Can't read the agent's examples in " + examples, Why: []string{sentence(err.Error())},
						Fixes: []ui.Fix{{Label: "Fix", Text: "write them as a data agent's fewshots.json, or a list of {question, query}"}}}}
				}
			}
			conn, err := a.connect(ctx, cfg)
			if err != nil {
				return err
			}
			defer func() { _ = conn.Close() }()
			if conn.Discovery == nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What:  "discover needs a database Countermark reads directly",
					Why:   []string{"It works with SQL Server, Azure SQL, Postgres, BigQuery, KQL and files, named under engine: in " + cfg.Path() + "."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark init --agent http --workspace http://localhost:8000/ask --engine postgres"}}}}
			}
			d := *conn.Discovery
			if len(shown) > 0 {
				read, lang := d.Read, ""
				if strings.EqualFold(d.Engine, "kql") {
					lang = "kql"
				}
				d.Read = func(ctx context.Context, run dbread.Exec) (*discover.Catalog, error) {
					cat, err := read(ctx, run)
					if err != nil {
						return nil, err
					}
					for _, e := range shown {
						e.Lang = lang
						cat.Defs = append(cat.Defs, e)
					}
					return cat, nil
				}
			}
			f, err := a.discover(ctx, &d)
			if err != nil {
				return err
			}
			return a.offer(ctx, cfg.Path(), &d, f, yes, drops, true)
		},
	}
	fl := cmd.Flags()
	fl.BoolVar(&yes, "yes", false, "add every proposal without asking, for scripts and CI")
	fl.StringVar(&drop, "drop", "", "proposals to leave out, by number: 2,4")
	fl.StringVar(&examples, "examples", "", "the agent's example queries, as a data agent's fewshots.json: where one computes a measure, it's the definition")
	document(fl,
		flagDoc{Name: "yes", When: "in CI or a script, where nobody can answer", Example: "countermark discover --yes"},
		flagDoc{Name: "drop", When: "with --yes, to leave out proposals you've already looked at", Example: "countermark discover --yes --drop 2,4"},
		flagDoc{Name: "examples", When: "your agent has example queries its builders wrote, like a Fabric data agent's", Example: "countermark discover --examples fewshots.json"},
	)
	return withExamples(cmd,
		Example{"See what Countermark finds, and choose what to keep", "countermark discover"},
		Example{"Add every proposal, for CI", "countermark discover --yes"},
		Example{"Print the proposals and their evidence as JSON, writing nothing", "countermark discover --json"},
	)
}

// parseDrops reads --drop 2,4.
func parseDrops(s string) (map[int]bool, error) {
	out := map[int]bool{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || n < 1 {
			return nil, &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
				What: fmt.Sprintf("--drop %s isn't a list of numbers", s), Why: []string{"Each proposal has a number, from 1."},
				Fixes: []ui.Fix{{Label: "Fix", Text: "for example:", Command: "countermark discover --yes --drop 2,4"}}}}
		}
		out[n] = true
	}
	return out, nil
}

// discover reads the catalog and works out the proposals, with progress on
// stderr.
func (a *App) discover(ctx context.Context, d *platform.Discovery) (*found, error) {
	p := ui.Printer{W: a.Err, M: a.mode()}
	quiet := a.Quiet || a.JSON
	if !quiet {
		p.Line("Reading %s: tables, keys, views, routines and query history", d.Label)
	}
	if d.Session != nil {
		if done, err := d.Session(ctx); err == nil {
			defer done()
		}
	}
	cat, err := d.Read(ctx, d.Run)
	if err != nil {
		return nil, discoverProblem(d, err)
	}
	if !quiet {
		p.Line("Found %s, %s, %s and %s. Checking them, one count at a time", count(len(cat.Tables), "table"),
			count(countDefs(cat, "view"), "view"), count(countDefs(cat, "routine"), "routine"), count(countDefs(cat, "history"), "query"))
	}
	var prober discover.Prober = &dbread.Prober{D: d.D, Run: d.Run}
	opt := discover.Options{Quote: d.D.Ident}
	if d.Prober != nil {
		prober, opt = d.Prober(), discover.Options{}
	}
	res, err := discover.Propose(ctx, cat, prober, opt)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, discoverProblem(d, err)
	}
	if d.Finish != nil {
		d.Finish(res)
	}
	f := &found{Result: res, Catalog: cat, Queries: sent(prober)}
	var kept []discover.Proposal
	for _, pr := range res.Proposals {
		if mine, graded := yours(d, pr); mine != "" {
			if graded {
				f.Already = append(f.Already, mine)
			} else {
				f.Kept = append(f.Kept, mine)
			}
			continue
		}
		kept = append(kept, pr)
	}
	res.Proposals = kept
	return f, nil
}

// sent counts the queries a prober sent.
func sent(p discover.Prober) int {
	switch x := p.(type) {
	case *dbread.Prober:
		return x.Queries
	case *dbread.KQLProber:
		return x.Queries
	}
	return 0
}

// yours names the measure in countermark.yaml that covers a proposal: the
// same name, or the same table, expression and filter. graded says it has a
// grade, so discovery added it before, and a person didn't write it.
func yours(d *platform.Discovery, p discover.Proposal) (name string, graded bool) {
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	for _, m := range d.Measures {
		if strings.EqualFold(m.Name, p.Name) ||
			(strings.EqualFold(lastName(m.Table), lastName(p.Table)) && norm(m.Expr) == norm(p.Expr) && norm(m.Filter) == norm(p.Filter)) {
			return m.Name, m.Grade != ""
		}
	}
	return "", false
}

func lastName(t string) string {
	if i := strings.LastIndex(t, "."); i >= 0 {
		return t[i+1:]
	}
	return t
}

func countDefs(c *discover.Catalog, kind string) int {
	n := 0
	for _, d := range c.Defs {
		if d.Kind == kind {
			n++
		}
	}
	return n
}

// discoverProblem says why reading the database failed, and the fix.
func discoverProblem(d *platform.Discovery, err error) error {
	var ce *config.Error
	if errors.As(err, &ce) {
		return &ExitError{Code: ExitConfig, ErrCode: "config", Err: err, Problem: &ui.Problem{What: capital(ce.What), Fixes: []ui.Fix{{Label: "Fix", Text: ce.Fix}}}}
	}
	return &ExitError{Code: ExitUnreachable, ErrCode: "unreachable", Err: err, Problem: &ui.Problem{
		What: "Couldn't read the tables and views in " + d.Label,
		Why:  []string{sentence(platform.ErrText(err))},
		Fixes: []ui.Fix{{Label: "Fix", Text: "check the connection and that the sign-in can read the tables:", Command: "countermark doctor"},
			{Label: "Then", Text: "try again:", Command: "countermark discover"}}}}
}

// offer shows the proposals, asks once, and writes the ones kept.
// next says whether to print the next command; init prints its own.
func (a *App) offer(ctx context.Context, path string, d *platform.Discovery, f *found, yes bool, drops map[int]bool, next bool) error {
	res := f.Result
	sentences := make([]string, len(res.Proposals))
	for i, pr := range res.Proposals {
		sentences[i] = discover.Sentence(pr)
	}
	interactive := !yes && !a.JSON && !a.Quiet && a.canAsk()
	if !a.JSON && !a.Quiet {
		a.showFound(f, sentences)
	}
	write := yes
	if interactive && len(res.Proposals) > 0 {
		fmt.Fprintf(a.Out, "Add %s to %s? Press Enter for yes, n for no, or type the numbers to leave out (like 2 4): ",
			allOf(len(res.Proposals)), path)
		line, err := bufio.NewReader(a.Stdin).ReadString('\n')
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		switch ans := strings.ToLower(strings.TrimSpace(line)); ans {
		case "", "y", "yes":
			write = true
		case "n", "no":
			write = false
		default:
			more, err := parseDrops(ans)
			if err != nil {
				return err
			}
			for k := range more {
				drops[k] = true
			}
			write = true
		}
	}
	for n := range drops {
		if n > len(res.Proposals) {
			return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
				What: fmt.Sprintf("There's no proposal %d", n), Why: []string{fmt.Sprintf("Discovery made %s.", count(len(res.Proposals), "proposal"))},
				Fixes: []ui.Fix{{Label: "Fix", Text: "see the numbers:", Command: "countermark discover"}}}}
		}
	}
	var nodes []*yaml.Node
	for i, pr := range res.Proposals {
		if !drops[i+1] {
			nodes = append(nodes, pr.YAML())
		}
	}
	var written []string
	if write && len(nodes) > 0 {
		var err error
		written, err = config.AddMeasures(path, d.Engine, nodes)
		if err != nil {
			return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{What: "Can't write " + path, Why: []string{sentence(err.Error())},
				Fixes: []ui.Fix{{Label: "Fix", Text: "make sure the file can be written to, then try again:", Command: "countermark discover"}}}}
		}
	}
	if a.JSON {
		j := discoverJSON{Schema: DiscoverSchema, Engine: d.Engine, Proposals: nonNilP(res.Proposals), Sentences: sentences,
			Declined: nonNilD(res.Declined), Kept: nonNilS(f.Kept), Already: nonNilS(f.Already), Written: nonNilS(written),
			Read: discoverRead{Tables: res.Tables, Views: res.Views, Routines: res.Routines, Queries: res.Queries, Parsed: res.Parsed,
				Skipped: res.Skipped, Why: res.Why, Unread: nonNilS(res.Unread), Denied: nonNilS(res.Denied), Probes: f.Queries}}
		enc := json.NewEncoder(a.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(j)
	}
	if a.Quiet {
		ui.Printer{W: a.Out, M: ui.Plain}.Raw("proposals=%d written=%d declined=%d kept_yours=%d", len(res.Proposals), len(written), len(res.Declined), len(f.Kept))
		return nil
	}
	p := a.printer()
	switch {
	case len(written) > 0:
		p.Line("%s Added %s to %s.", p.M.Ok(), count(len(written), "measure"), p.M.Blue(path))
		if next {
			p.Line("%s Next: %s", p.M.Arrow(), p.M.Bold("countermark gen"))
		}
	case len(res.Proposals) == 0:
		p.Line("%s Nothing to add.", p.M.Ok())
	case !write && !interactive && !yes:
		p.Line("%s Nothing written: there's no terminal to ask in.", p.M.Warn())
		p.Line("%s To add them: %s", p.M.Arrow(), p.M.Bold("countermark discover --yes"))
	default:
		p.Line("%s Nothing written.", p.M.Ok())
	}
	p.Blank()
	return nil
}

func allOf(n int) string {
	switch n {
	case 1:
		return "this measure"
	case 2:
		return "both measures"
	}
	return fmt.Sprintf("all %d measures", n)
}

// showFound prints what was read, each proposal as one sentence, and what
// was left out and why.
func (a *App) showFound(f *found, sentences []string) {
	res := f.Result
	p := a.printer()
	m := p.M
	p.Blank()
	read := fmt.Sprintf("Read %s, %s, %s and %s", count(res.Tables, "table"), count(res.Views, "view"),
		count(res.Routines, "routine"), count(res.Queries, "query"))
	if res.Skipped > 0 {
		read += fmt.Sprintf(". %d SQL statements were skipped, not guessed at", res.Skipped)
	}
	p.Line("%s.", read)
	for _, u := range res.Unread {
		p.Line("%s Not read: %s", m.Warn(), u)
	}
	if len(res.Denied) > 0 {
		p.Line("%s Can't read %s: %s", m.Warn(), count(len(res.Denied), "table"), strings.Join(firstN(res.Denied, 5), ", "))
	}
	for _, k := range f.Kept {
		p.Line("%s Kept your measure %s, so discovery's version of it is left out.", m.Ok(), k)
	}
	if len(f.Already) > 0 {
		p.Line("%s Already in countermark.yaml: %s.", m.Ok(), strings.Join(f.Already, ", "))
	}
	p.Blank()
	if len(sentences) == 0 {
		p.Line("No measures to propose.")
	} else {
		p.Line("%s", m.Bold(fmt.Sprintf("Proposed (%d)", len(sentences))))
	}
	for i, s := range sentences {
		pr := res.Proposals[i]
		grade := "grade B, scored"
		if pr.Grade == "C" {
			grade = "grade C, not scored"
		}
		p.Line("%3d. %s %s", i+1, s, m.Grey("("+grade+")"))
		for _, alt := range pr.Alternatives {
			p.Line("     %s", m.Grey("Also possible: "+alt.Label+". An agent that gives this answer is marked ambiguous, not wrong."))
		}
		for _, n := range pr.Notes {
			p.Line("     %s", m.Grey("Note: "+n))
		}
	}
	if len(res.Declined) > 0 {
		p.Blank()
		p.Line("%s", m.Bold(fmt.Sprintf("Left out (%d)", len(res.Declined))))
		shown := res.Declined
		if len(shown) > 8 {
			shown = shown[:8]
		}
		for _, d := range shown {
			p.Line("  %s %s: %s", m.Unclear(), d.What, d.Why)
		}
		if len(res.Declined) > len(shown) {
			p.Line("  %s", m.Grey(fmt.Sprintf("... %d more: countermark discover --json lists them all", len(res.Declined)-len(shown))))
		}
	}
	p.Blank()
}

func firstN(s []string, n int) []string {
	c := append([]string(nil), s...)
	sort.Strings(c)
	if len(c) > n {
		return append(c[:n], fmt.Sprintf("and %d more", len(c)-n))
	}
	return c
}

func nonNilS(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilP(s []discover.Proposal) []discover.Proposal {
	if s == nil {
		return []discover.Proposal{}
	}
	return s
}

func nonNilD(s []discover.Decline) []discover.Decline {
	if s == nil {
		return []discover.Decline{}
	}
	return s
}

// count writes "1 table", "3 tables", "1 query", "3 queries".
func count(n int, one string) string {
	many := one + "s"
	if strings.HasSuffix(one, "y") {
		many = strings.TrimSuffix(one, "y") + "ies"
	}
	return fmt.Sprintf("%d %s", n, plural(n, one, many))
}

// withDiscovered adds the measures discovery finds to the config in memory
// and connects again with them. countermark.yaml isn't changed. It returns
// the catalog discovery read too.
func (a *App) withDiscovered(ctx context.Context, cfg *config.Config, conn *platform.Conn) (*platform.Conn, *discover.Catalog, error) {
	if conn.Discovery == nil {
		_ = conn.Close()
		return nil, nil, &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
			What:  "gen --discover needs a database Countermark reads directly",
			Why:   []string{"Discovery works with SQL Server, Azure SQL, Postgres, BigQuery, KQL and files, named under engine:."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "leave out --discover"}}}}
	}
	d := conn.Discovery
	f, err := a.discover(ctx, d)
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	if len(f.Result.Proposals) == 0 {
		return conn, f.Catalog, nil
	}
	settings := cfg.Engine[d.Engine]
	if settings == nil {
		settings = map[string]any{}
	}
	list, _ := settings["measures"].([]any)
	list = append([]any(nil), list...)
	for _, pr := range f.Result.Proposals {
		var m map[string]any
		if err := pr.YAML().Decode(&m); err != nil {
			_ = conn.Close()
			return nil, nil, err
		}
		list = append(list, m)
	}
	next := *cfg
	next.Engine = map[string]map[string]any{}
	for k, v := range cfg.Engine {
		next.Engine[k] = v
	}
	copied := map[string]any{}
	for k, v := range settings {
		copied[k] = v
	}
	copied["measures"] = list
	next.Engine[d.Engine] = copied
	_ = conn.Close()
	if !a.Quiet && !a.JSON {
		p := ui.Printer{W: a.Err, M: a.mode()}
		p.Line("Using %s found by discovery, in memory only. %s is unchanged.", count(len(f.Result.Proposals), "measure"), cfg.Path())
	}
	next2, err := a.connect(ctx, &next)
	return next2, f.Catalog, err
}

// readExamples reads an agent's example queries: a Fabric data agent's
// fewshots.json ({"fewShots": [{"question": ..., "query": ...}]}), or a
// plain list of {question, query}. Each becomes an example definition,
// named by its question.
func readExamples(path string) ([]discover.Def, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	type shot struct {
		Question string `json:"question"`
		Query    string `json:"query"`
	}
	var wrapped struct {
		FewShots []shot `json:"fewShots"`
	}
	var list []shot
	if err := json.Unmarshal(b, &wrapped); err == nil && wrapped.FewShots != nil {
		list = wrapped.FewShots
	} else if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("it isn't a fewshots.json or a list of {question, query}: %w", err)
	}
	var out []discover.Def
	for _, s := range list {
		if strings.TrimSpace(s.Query) == "" {
			continue
		}
		out = append(out, discover.Def{Kind: "example", Name: strings.TrimSpace(s.Question), SQL: s.Query})
	}
	return out, nil
}
