// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/report"
	"github.com/countermark-dev/countermark/internal/trust"
	"github.com/countermark-dev/countermark/internal/ui"
)

// provenance records what a run is made from. A fingerprint query that
// fails is kept with its error; it never stops the run.
func (a *App) provenance(ctx context.Context, cfg *config.Config, eng model.QueryEngine, tests []model.Test) *model.Provenance {
	p := &model.Provenance{Version: a.Build.Version}
	p.ConfigSHA256, _ = trust.FileSHA256(cfg.Path())
	p.TestsSHA256, _ = trust.FileSHA256(cfg.Gen.Tests)
	if eng != nil {
		p.Data = trust.Fingerprint(ctx, eng, tests)
	}
	if p.Data == nil {
		p.Data = []model.DataPrint{}
	}
	return p
}

// VerifySchema names the layout of verify --json.
const VerifySchema = "countermark.verify/1"

type verifyCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"` // same, changed, not-checked
	Detail string `json:"detail"`
}

func (a *App) verifyCmd() *cobra.Command {
	var offline bool
	cmd := &cobra.Command{
		Use:   "verify <report.json>",
		Short: "Checks a report against the config, tests and data",
		Long: "Checks a JSON report, or a saved run, against what it was made from: the\n" +
			"Countermark version, the config and test files, and the data. It works the\n" +
			"score out again from the recorded answers. It only reads.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			r, err := loadForVerify(args[0])
			if err != nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Err: err, Problem: &ui.Problem{
					What: "Can't read " + args[0], Why: []string{sentence(err.Error())},
					Fixes: []ui.Fix{{Label: "Fix", Text: "write a JSON report, then verify it:", Command: "countermark report --format json"}}}}
			}
			if r.Provenance == nil {
				return &ExitError{Code: ExitConfig, ErrCode: "usage", Problem: &ui.Problem{
					What:  args[0] + " has nothing to verify against",
					Why:   []string{"Reports from Countermark 0.3.0 on say what they were made from. This one is older."},
					Fixes: []ui.Fix{{Label: "Fix", Text: "run again to make a report verify can check:", Command: "countermark run"}}}}
			}
			var checks []verifyCheck
			add := func(name, status, detail string) { checks = append(checks, verifyCheck{name, status, detail}) }
			pv := r.Provenance
			if pv.Version == a.Build.Version {
				add("Countermark version", "same", pv.Version)
			} else {
				add("Countermark version", "changed", fmt.Sprintf("made by %s, checked with %s", pv.Version, a.Build.Version))
			}
			cfgPath := a.ConfigPath
			if cfgPath == "" {
				cfgPath = "countermark.yaml"
			}
			cfg, cfgErr := config.Load(cfgPath)
			if h, err := trust.FileSHA256(cfgPath); err != nil || h == "" {
				add("Config", "not-checked", cfgPath+" isn't here")
			} else if h == pv.ConfigSHA256 {
				add("Config", "same", cfgPath+" sha256 "+h[:12])
			} else {
				add("Config", "changed", cfgPath+" is different from when the run was made")
			}
			if cfgErr == nil {
				if h, _ := trust.FileSHA256(cfg.Gen.Tests); h == "" {
					add("Tests", "not-checked", cfg.Gen.Tests+" isn't here")
				} else if h == pv.TestsSHA256 {
					add("Tests", "same", cfg.Gen.Tests+" sha256 "+h[:12])
				} else {
					add("Tests", "changed", cfg.Gen.Tests+" is different from when the run was made")
				}
			} else {
				add("Tests", "not-checked", "the config can't be read")
			}
			switch {
			case offline:
				add("Data", "not-checked", "--offline")
			case cfgErr != nil:
				add("Data", "not-checked", "the config can't be read")
			case len(pv.Data) == 0:
				add("Data", "not-checked", "the run recorded no data fingerprint")
			default:
				conn, err := a.connect(ctx, cfg)
				if err != nil {
					return err
				}
				now := trust.Fingerprint(ctx, conn.Engine, r.Tests)
				_ = conn.Close()
				if ch := trust.CompareData(pv.Data, now); len(ch) == 0 {
					add("Data", "same", fmt.Sprintf("%s, every measure gives the same whole-table value", count(len(pv.Data), "table")))
				} else {
					var parts []string
					for _, c := range ch {
						parts = append(parts, fmt.Sprintf("%s %s was %s, now %s", c.Table, c.Measure, c.Was, c.Now))
					}
					add("Data", "changed", strings.Join(parts, "; "))
				}
			}
			if len(r.Results) > 0 {
				sc, checked, wrong := trust.Recheck(r)
				switch {
				case sc != r.Score:
					add("Score", "changed", fmt.Sprintf("the report says %d, the recorded answers give %d", r.Score, sc))
				case len(wrong) > 0:
					add("Score", "changed", strings.Join(wrong, "; "))
				default:
					add("Score", "same", fmt.Sprintf("%d, worked out again from the recorded answers; %s checked against the right answers", sc, count(checked, "verdict")))
				}
			} else {
				add("Score", "not-checked", "the saved run isn't here, so the answers can't be checked")
			}
			changed := 0
			for _, c := range checks {
				if c.Status == "changed" {
					changed++
				}
			}
			if a.JSON {
				enc := json.NewEncoder(a.Out)
				enc.SetIndent("", "  ")
				if err := enc.Encode(struct {
					Schema string        `json:"schema"`
					Same   bool          `json:"same"`
					Checks []verifyCheck `json:"checks"`
				}{VerifySchema, changed == 0, checks}); err != nil {
					return err
				}
			} else {
				p := a.printer()
				for _, c := range checks {
					sym := p.M.Ok()
					word := "same"
					switch c.Status {
					case "changed":
						sym, word = p.M.FailSym(), "changed"
					case "not-checked":
						sym, word = p.M.Warn(), "not checked"
					}
					p.Line("%s %s: %s. %s", sym, c.Name, word, c.Detail)
				}
			}
			if changed > 0 {
				return &ExitError{Code: ExitBelowGate, ErrCode: "verify"}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&offline, "offline", false, "don't connect to the data; check the files and the score only")
	document(cmd.Flags(), flagDoc{Name: "offline", When: "away from the data, or to check a report someone sent you", Example: "countermark verify countermark-results.json --offline"})
	return withExamples(cmd,
		Example{"Check a report against today's config, tests and data", "countermark verify countermark-results.json"},
		Example{"Check only the files and the score", "countermark verify countermark-results.json --offline"},
	)
}

// loadForVerify reads a JSON report and the run it names, or a saved run.
func loadForVerify(path string) (*model.Run, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var probe struct {
		Format  int             `json:"format"`
		Results json.RawMessage `json:"results"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, fmt.Errorf("it isn't JSON: %w", err)
	}
	if probe.Results != nil {
		var r model.Run
		if err := json.Unmarshal(b, &r); err != nil {
			return nil, err
		}
		return &r, nil
	}
	if probe.Format == 0 {
		return nil, errors.New("it isn't a Countermark report or saved run")
	}
	var j report.JSONReport
	if err := json.Unmarshal(b, &j); err != nil {
		return nil, err
	}
	r := &model.Run{ID: j.RunID, Version: j.Version, Score: j.Score, Provenance: j.Provenance}
	if j.RunID != "" {
		dir := filepath.Join(filepath.Dir(path), RunsDir)
		for _, d := range []string{dir, RunsDir} {
			if saved, err := (store{dir: d}).load(j.RunID); err == nil {
				if saved.Score != j.Score {
					return nil, fmt.Errorf("the report says %d but saved run %s says %d", j.Score, j.RunID, saved.Score)
				}
				return saved, nil
			}
		}
	}
	return r, nil
}
