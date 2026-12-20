// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/platform"
	"github.com/countermark-dev/countermark/internal/ui"
)

func (a *App) genCmd() *cobra.Command {
	var max, phrasings, historyMax int
	var seed int64
	var only []string
	var refresh, useDiscovery, fromHistory bool
	cmd := &cobra.Command{
		Use:   "gen",
		Short: "Writes tests and gets right answers",
		Long:  "Reads your sources of truth, writes questions with real values, and gets each\nright answer from your platform. Test IDs stay the same between runs.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			cfg, err := a.loadConfig()
			if err != nil {
				return err
			}
			conn, err := a.connect(ctx, cfg)
			if err != nil {
				return err
			}
			var discovered *discover.Catalog
			if useDiscovery {
				if conn, discovered, err = a.withDiscovered(ctx, cfg, conn); err != nil {
					return err
				}
			}
			defer func() { _ = conn.Close() }()
			var hist *gen.HistoryInput
			if fromHistory {
				if hist, err = historyInput(conn, discovered); err != nil {
					return err
				}
				hist.Max = cfg.Gen.HistoryMax
				if cmd.Flags().Changed("history-max") {
					if historyMax < 1 || historyMax > 1000 {
						return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
							What:  fmt.Sprintf("--history-max is %d", historyMax),
							Fixes: []ui.Fix{{Label: "Fix", Text: "use a number from 1 to 1000"}}}}
					}
					hist.Max = historyMax
				}
			}

			opt := model.GenOptions{Max: cfg.Gen.Max, Phrasings: cfg.Gen.Phrasings, Seed: *cfg.Gen.Seed, Now: conn.Now}
			if conn.Options != nil {
				conn.Options(&opt)
			}
			if cmd.Flags().Changed("max") {
				opt.Max = max
			}
			if cmd.Flags().Changed("phrasings") {
				opt.Phrasings = phrasings
			}
			if cmd.Flags().Changed("seed") {
				opt.Seed = seed
			}
			all, err := a.sources(cmd.Context(), cfg, conn)
			if err != nil {
				return err
			}
			sources, err := pickSources(all, only)
			if err != nil {
				return err
			}
			path := cfg.Gen.Tests
			var existing []model.Test
			if !refresh {
				existing, err = gen.ReadTests(path)
				if err != nil {
					return &ExitError{Code: ExitConfig, ErrCode: "tests", Err: err, Problem: &ui.Problem{
						What: "Can't read " + path, Why: []string{err.Error()},
						Fixes: []ui.Fix{{Label: "Fix", Text: "write it again from scratch:", Command: "countermark gen --refresh"}}}}
				}
			}

			var steps gen.Steps
			if !a.Quiet && !a.JSON {
				steps = ui.NewSteps(a.Out, a.mode(), "Writing tests for "+displayName(cfg.Agent.Name, conn.Label), "using "+conn.Label)
			}
			out, err := gen.Generate(ctx, gen.Input{
				Sources: sources, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Options: opt, Tolerance: cfg.Tolerance(),
				Existing: existing, Now: conn.Now, ValueSampler: conn.Sampler, History: hist,
			}, steps)
			if err != nil {
				if ctx.Err() != nil {
					return &ExitError{Code: ExitInterrupted, ErrCode: "interrupted", Problem: &ui.Problem{
						What: "Stopped", Why: []string{"Nothing was written. " + path + " is as it was."}, Warn: true,
						Fixes: []ui.Fix{{Label: "Fix", Text: "write the tests when you're ready:", Command: "countermark gen"}}}}
				}
				if fe := fileProblem(err); fe != nil {
					return fe
				}
				return &ExitError{Code: ExitUnreachable, ErrCode: "gen", Err: err, Problem: &ui.Problem{
					What: "Can't write the tests", Why: []string{sentence(err.Error())},
					Fixes: []ui.Fix{{Label: "Fix", Text: "check every connection and permission:", Command: "countermark doctor"}}}}
			}
			if len(only) > 0 {
				keepOthers(out, existing, sources)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err}
			}
			if err := gen.WriteTests(path, out.Tests); err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "write", Err: err, Problem: &ui.Problem{What: "Can't write " + path, Why: []string{err.Error()},
					Fixes: []ui.Fix{{Label: "Fix", Text: "make sure that folder can be written to, then:", Command: "countermark gen"}}}}
			}
			a.event.Tests = out.Count()
			a.genSummary(out, path)
			return nil
		},
	}
	f := cmd.Flags()
	f.IntVar(&max, "max", 200, "most tests to write from the model")
	f.IntVar(&phrasings, "phrasings", 3, "ways to ask each question")
	f.Int64Var(&seed, "seed", 7, "seed for picking questions; the same seed writes the same tests")
	f.StringSliceVar(&only, "only", nil, "only these sources: model, examples, file, tables, report")
	f.BoolVar(&refresh, "refresh", false, "ignore the existing test file and write it again")
	f.BoolVar(&useDiscovery, "discover", false, "also use the measures discovery finds in your database, in memory, without writing them to countermark.yaml")
	f.BoolVar(&fromHistory, "from-history", false, "ask first what your team's queries ask most: filter values, periods and groupings from query history")
	f.IntVar(&historyMax, "history-max", gen.DefaultHistoryMax, "with --from-history: most questions taken from query history")
	document(f,
		flagDoc{Name: "max", When: "fewer tests for a quick, cheaper run; more for a big model", Example: "countermark gen --max 50"},
		flagDoc{Name: "phrasings", When: "1 for a fast first run; more to check the agent copes with other wording", Example: "countermark gen --phrasings 1"},
		flagDoc{Name: "seed", When: "you want a different set of questions from the same sources", Example: "countermark gen --seed 42"},
		flagDoc{Name: "only", When: "one source changed and only its tests need writing again", Example: "countermark gen --only file"},
		flagDoc{Name: "discover", When: "to try discovered measures before adding them with countermark discover", Example: "countermark gen --discover"},
		flagDoc{Name: "from-history", When: "to test the questions people actually ask, on a database whose query history your sign-in can read", Example: "countermark gen --from-history"},
		flagDoc{Name: "history-max", When: "to take more or fewer questions from history; the rest are the usual questions", Example: "countermark gen --from-history --history-max 20"},
		flagDoc{Name: "refresh", When: "the test file is broken, or you want to start from scratch", Example: "countermark gen --refresh"},
	)
	return withExamples(cmd,
		Example{"Write the tests and get each right answer", "countermark gen"},
		Example{"Write a small set for a first try", "countermark gen --max 20 --phrasings 1"},
		Example{"Write again only the tests from your test file", "countermark gen --only file"},
		Example{"Throw the test file away and write it again", "countermark gen --refresh"},
	)
}

// historyInput is what gen --from-history reads: the connection's history,
// or the catalog gen --discover already read, so the database is read once.
func historyInput(conn *platform.Conn, discovered *discover.Catalog) (*gen.HistoryInput, error) {
	if conn.History == nil {
		why := "Query history is read on Postgres, SQL Server, Azure SQL, BigQuery and KQL (Azure Data Explorer and Fabric Eventhouse), and matched to the measures under engine: in countermark.yaml."
		if conn.Discovery != nil {
			why = "There are no measures in countermark.yaml to match the history to."
		}
		return nil, &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
			What:  "gen --from-history needs a database Countermark reads directly, with measures",
			Why:   []string{why},
			Fixes: []ui.Fix{{Label: "Fix", Text: "find measures first:", Command: "countermark discover"}, {Label: "Or", Text: "leave out --from-history"}}}}
	}
	in := &gen.HistoryInput{Source: conn.History.Source, Measures: conn.History.Measures, Note: conn.History.Note}
	if discovered != nil {
		in.Source = history.Catalog(discovered)
	}
	return in, nil
}

func displayName(name, label string) string {
	if name != "" {
		return name
	}
	return label
}

// pickSources keeps the sources named in --only.
func pickSources(all []model.TruthSource, only []string) ([]model.TruthSource, error) {
	if len(only) == 0 {
		return all, nil
	}
	alias := map[string]string{"model": "semantic-model", "examples": "example-queries", "file": "file", "tables": "table",
		"metric_view": "metric-view", "semantic_view": "semantic-view", "verified": "verified-queries", "dashboards": "dashboard", "report": "report"}
	want := map[string]bool{}
	for _, o := range only {
		k := strings.ToLower(strings.TrimSpace(o))
		if v, ok := alias[k]; ok {
			k = v
		}
		want[k] = true
	}
	var out []model.TruthSource
	for _, s := range all {
		if want[labelKind(s)] {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		var kinds []string
		for _, s := range all {
			kinds = append(kinds, labelKind(s))
		}
		return nil, &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
			What:  fmt.Sprintf("No source matches --only %s", strings.Join(only, ",")),
			Why:   []string{"The sources here are: " + strings.Join(kinds, ", ") + "."},
			Fixes: []ui.Fix{{Label: "Fix", Text: "name one of those sources, or leave out --only"}}}}
	}
	return out, nil
}

func (a *App) genSummary(out *gen.Output, path string) {
	added, changed, removed := 0, 0, 0
	for _, c := range out.Changes {
		switch c.What {
		case "added":
			added++
		case "changed":
			changed++
		case "removed":
			removed++
		}
	}
	m := a.mode()
	if a.JSON {
		type failure struct {
			ID       string `json:"id,omitempty"`
			Question string `json:"question"`
			Error    string `json:"error"`
		}
		fails := []failure{}
		for _, f := range out.Failed {
			fails = append(fails, failure{ID: f.Test.ID, Question: f.Test.Question, Error: f.Err.Error()})
		}
		_ = json.NewEncoder(a.Out).Encode(struct {
			Schema    string        `json:"schema"`
			Tests     int           `json:"tests"`
			Added     int           `json:"added"`
			Changed   int           `json:"changed"`
			Removed   int           `json:"removed"`
			Failed    int           `json:"failed"`
			Conflicts int           `json:"conflicts"`
			File      string        `json:"file"`
			Failures  []failure     `json:"failures"`
			Skipped   []gen.Skipped `json:"skipped,omitempty"`
			History   *historyJSON  `json:"from_history,omitempty"`
		}{GenSchema, out.Count(), added, changed, removed, len(out.Failed), out.Conflicts, path, fails, out.Skipped, historyOf(out)})
		return
	}
	if a.Quiet || !m.Animate {
		if !a.Quiet {
			// Results go to stdout; why some were left out goes to stderr.
			for _, f := range out.Failed {
				fmt.Fprintf(a.Err, "warning: no right answer, left out: %s (%v)\n", f.Test.Question, f.Err)
			}
			for _, line := range skipLines(out.Skipped) {
				fmt.Fprintf(a.Err, "warning: %s\n", line)
			}
			for _, k := range skippedItems(out.Skipped) {
				fmt.Fprintf(a.Err, "note: skipped %s in %s: %s\n", k.Item, gen.Describe(k.Source), k.Reason)
			}
		}
		line := fmt.Sprintf("tests=%d added=%d changed=%d removed=%d failed=%d conflicts=%d", out.Count(), added, changed, removed, len(out.Failed), out.Conflicts)
		if out.History != nil {
			line += fmt.Sprintf(" from_history=%d", out.FromHistory)
		}
		ui.Printer{W: a.Out, M: ui.Plain}.Raw("%s file=%s", line, path)
		if !a.Quiet && out.History != nil {
			if out.History.Note != "" {
				fmt.Fprintf(a.Err, "note: %s\n", out.History.Note)
			}
			if out.FromHistory == 0 {
				fmt.Fprintf(a.Err, "warning: %s\n", noHistoryNote(out.History))
			}
		}
		return
	}
	p := a.printer()
	p.Blank()
	p.Line("%s Wrote %s tests to %s", m.Ok(), m.Number(fmt.Sprint(out.Count())), m.Blue(path))
	if added+changed+removed > 0 && len(out.Changes) != out.Count() {
		p.Line("  %s", m.Grey(fmt.Sprintf("%d new · %d changed · %d removed", added, changed, removed)))
	}
	if h := out.History; h != nil {
		if out.FromHistory > 0 {
			p.Line("  %s", m.Grey(fmt.Sprintf("%d from query history, %s. No query text was kept.", out.FromHistory,
				model.HistoryNote(h.Queries))))
		} else {
			p.Line("%s %s", m.Warn(), noHistoryNote(h))
		}
		if h.Note != "" {
			p.Line("  %s", m.Grey(h.Note))
		}
	}
	if out.Conflicts > 0 {
		p.Line("%s %d source %s, kept out of the score. The report shows %s.", m.Warn(), out.Conflicts,
			pluralWord(out.Conflicts, "conflict", "conflicts"), pluralWord(out.Conflicts, "it", "them"))
	}
	if n := len(out.Failed); n > 0 {
		p.Line("%s %d %s couldn't get a right answer and %s left out. First: %s", m.Warn(), n,
			pluralWord(n, "question", "questions"), pluralWord(n, "was", "were"), out.Failed[0].Err)
	}
	for _, line := range skipLines(out.Skipped) {
		p.Line("%s %s", m.Warn(), line)
	}
	if items := skippedItems(out.Skipped); len(items) > 0 {
		n := len(items)
		p.Line("%s %d report %s skipped, with the reason for each:", m.Warn(), n, pluralWord(n, "visual was", "visuals were"))
		for i, k := range items {
			if i == maxSkipsShown {
				p.Line("  %s", m.Grey(fmt.Sprintf("and %d more. countermark gen --json lists them all.", n-maxSkipsShown)))
				break
			}
			p.Line("  %s", m.Grey(fmt.Sprintf("%s in %s: %s", k.Item, gen.Describe(k.Source), k.Reason)))
		}
	}
	p.Line("%s Next: %s", m.Arrow(), m.Bold("countermark run"))
	p.Blank()
}

// skipLines says, per source, what was read but gave no tests, and why:
// "dashboard:Sales overview: 3 widgets skipped: no number to ask about (2), ...".
// Sources that name each thing they skipped are listed one by one instead.
func skipLines(skips []gen.Skipped) []string {
	var order []string
	by := map[string][]gen.Skipped{}
	for _, s := range skips {
		if s.Item != "" {
			continue
		}
		if _, ok := by[s.Source]; !ok {
			order = append(order, s.Source)
		}
		by[s.Source] = append(by[s.Source], s)
	}
	var out []string
	for _, src := range order {
		out = append(out, src+": "+gen.SkipSummary(by[src]))
	}
	return out
}

// historyJSON is what gen --json says about query history. It holds counts
// only, never query text.
type historyJSON struct {
	Tests      int            `json:"tests"`
	Queries    int64          `json:"queries"`
	Statements int            `json:"statements_read"`
	Capped     int            `json:"capped"`
	Dropped    map[string]int `json:"left_out"`
	Unread     []string       `json:"unread,omitempty"`
	// Note says what this engine's history can't give, like filter values
	// on Postgres.
	Note string `json:"note,omitempty"`
}

func historyOf(out *gen.Output) *historyJSON {
	h := out.History
	if h == nil {
		return nil
	}
	j := &historyJSON{Tests: out.FromHistory, Queries: h.Queries, Statements: h.Statements, Capped: h.Capped, Dropped: h.Dropped, Unread: h.Unread, Note: h.Note}
	if j.Dropped == nil {
		j.Dropped = map[string]int{}
	}
	return j
}

// noHistoryNote says why history gave no questions.
func noHistoryNote(h *gen.HistoryInfo) string {
	switch {
	case h.Statements == 0 && len(h.Unread) > 0:
		return "Query history gave no questions: " + sentence(h.Unread[0])
	case h.Statements == 0:
		return "Query history gave no questions: there were no queries in it to read."
	}
	return fmt.Sprintf("Query history gave no questions: none of the %d queries read asked about a measure in countermark.yaml in a way Countermark can ask.", h.Statements)
}

// skippedItems is what sources skipped and named one by one, like report
// visuals.
func skippedItems(skips []gen.Skipped) []gen.Skipped {
	var out []gen.Skipped
	for _, s := range skips {
		if s.Item != "" {
			out = append(out, s)
		}
	}
	return out
}

// maxSkipsShown is how many skipped visuals gen lists in a terminal.
const maxSkipsShown = 10

// GenSchema names the layout of gen --json. Fields are only ever added
// within one schema.
const GenSchema = "countermark.gen/1"

func pluralWord(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// labelKind is the kind part of a source's label: semantic-model, example-queries, file, table.
func labelKind(s model.TruthSource) string {
	if n, ok := s.(interface{ Name() string }); ok {
		k, _, _ := strings.Cut(n.Name(), ":")
		return k
	}
	return s.Kind()
}

// keepOthers puts back tests from sources --only left out, which Merge
// would otherwise count as removed.
func keepOthers(out *gen.Output, existing []model.Test, picked []model.TruthSource) {
	in := map[string]bool{}
	for _, s := range picked {
		in[labelKind(s)] = true
	}
	have := map[string]bool{}
	for _, t := range out.Tests {
		have[t.ID] = true
	}
	kept := map[string]bool{}
	for _, t := range existing {
		k, _, _ := strings.Cut(t.Source, ":")
		if !in[k] && !have[t.ID] {
			out.Tests = append(out.Tests, t)
			kept[t.ID] = true
		}
	}
	// A conflict with a source left out can't be re-checked here, so keep the mark.
	old := map[string]model.Test{}
	for _, t := range existing {
		old[t.ID] = t
	}
	ids := map[string]bool{}
	for _, t := range out.Tests {
		ids[t.ID] = true
	}
	for i := range out.Tests {
		t := &out.Tests[i]
		if o, ok := old[t.ID]; ok && o.Status == model.StatusConflict && ids[o.ConflictOf] && t.Status != model.StatusConflict {
			t.Status, t.ConflictOf = o.Status, o.ConflictOf
			out.Conflicts++
		}
	}
	changes := out.Changes[:0]
	for _, c := range out.Changes {
		if !(c.What == "removed" && kept[c.ID]) {
			changes = append(changes, c)
		}
	}
	out.Changes = changes
	sort.SliceStable(out.Tests, func(i, j int) bool { return out.Tests[i].ID < out.Tests[j].ID })
}
