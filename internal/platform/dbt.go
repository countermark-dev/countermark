// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/engines/metricflow"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/sources"
	"github.com/countermark-dev/countermark/internal/sources/file"
)

// dbt MetricFlow, as a source of right answers. It's engine: only, for an
// agent you built: dbt has no agent of its own to test.
//
//	engine:
//	  dbt:
//	    project_dir: analytics   # the dbt project; . by default
//	    command: mf              # the MetricFlow command line
//	    fiscal_start: 7          # the month the fiscal year starts in
//
// Countermark runs only mf query, which reads. It needs target/
// semantic_manifest.json, which dbt parse writes.
const kindDBT = "dbt"

// DBTRunner runs mf. Tests replace it.
var DBTRunner metricflow.Runner = metricflow.Exec

func init() { engineOpeners[kindDBT] = openDBT }

func openDBT(ctx context.Context, cfg *config.Config) (*Conn, error) {
	dir := cfg.Agent.String("project_dir")
	if dir == "" {
		dir = "."
	}
	cmd := cfg.Agent.String("command")
	if cmd == "" {
		cmd = "mf"
	}
	fiscal := 0
	if v := cfg.Agent.String("fiscal_start"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 12 {
			return nil, &config.Error{What: fmt.Sprintf("engine.dbt.fiscal_start is %s", v), Fix: "use a month number from 1 to 12"}
		}
		fiscal = n
	}
	e := &metricflow.Engine{Dir: dir, Command: cmd, Run: DBTRunner, FiscalStart: fiscal, Metric: cfg.Agent.String("metric")}
	var files []model.TruthSource
	auto := false
	for _, src := range cfg.Sources {
		switch {
		case src.Kind == "file":
			files = append(files, file.New(src.File()))
		case src.Auto:
			auto = true
		default:
			return nil, &config.Error{What: fmt.Sprintf("a %s source doesn't work with engine: dbt", src.Kind),
				Fix: "use auto (the project's metrics) or a question file"}
		}
	}
	var once sync.Once
	var cat *model.Catalog
	var catErr error
	read := func(ctx context.Context) (*model.Catalog, error) {
		once.Do(func() { cat, catErr = readDBT(ctx, e) })
		return cat, catErr
	}
	srcs := files
	if auto {
		srcs = append([]model.TruthSource{&sources.Model{KindName: "dbt-metrics", Label: "dbt:" + dir, Read: read}}, files...)
	}
	return &Conn{
		Label:      "dbt MetricFlow",
		Engine:     e,
		ComputedBy: "dbt MetricFlow (mf query)",
		Sources:    srcs,
		Doctor: func(ctx context.Context) []Check {
			return dbtDoctor(ctx, e, read, auto)
		},
	}, nil
}

// readDBT reads the manifest, picks the metric for samples, and finds the
// dates with data.
func readDBT(ctx context.Context, e *metricflow.Engine) (*model.Catalog, error) {
	cat, err := metricflow.ReadManifest(e.Dir, e.FiscalStart)
	if err != nil {
		return nil, &config.Error{What: err.Error(), Fix: "run dbt parse in " + e.Dir + ", or set engine.dbt.project_dir"}
	}
	if e.Metric == "" {
		e.Metric = cat.Measures[0].Name
	} else if !hasMeasure(cat, e.Metric) {
		return nil, &config.Error{What: "engine.dbt.metric " + e.Metric + " isn't in the project", Fix: "use one of its metrics, like " + cat.Measures[0].Name}
	}
	e.Metrics = nil
	for _, m := range cat.Measures {
		e.Metrics = append(e.Metrics, m.Name)
	}
	first, last, err := e.DateRange(ctx)
	if err != nil {
		cat.Calendar = nil // no dates, so no period questions
		return cat, nil
	}
	cat.Calendar.First, cat.Calendar.Last = first, last
	return cat, nil
}

func hasMeasure(cat *model.Catalog, name string) bool {
	for _, m := range cat.Measures {
		if m.Name == name {
			return true
		}
	}
	return false
}

func dbtDoctor(ctx context.Context, e *metricflow.Engine, read func(context.Context) (*model.Catalog, error), auto bool) []Check {
	var out []Check
	ver, err := e.Run(ctx, e.Dir, e.Command, "--version")
	if err != nil {
		var nf *metricflow.NotFound
		c := Check{Name: "MetricFlow installed", Code: "config", Detail: ErrText(err),
			Fix: "Install it with pip install dbt-metricflow, or set engine.dbt.command to its path."}
		if !errors.As(err, &nf) {
			c.Code = "unreachable"
		}
		return append(out, c)
	}
	out = append(out, Check{Name: "MetricFlow installed", OK: true, Detail: firstLine(string(ver))})
	cat, err := read(ctx)
	if err != nil {
		return append(out, Check{Name: "dbt metrics readable", Code: "config", Detail: ErrText(err),
			Fix: "Run dbt parse in the project, then try again."})
	}
	detail := fmt.Sprintf("%d metrics, %d dimensions", len(cat.Measures), len(cat.Dimensions))
	if cat.Calendar != nil {
		detail += ", dates " + cat.Calendar.First.Format("2006-01-02") + " to " + cat.Calendar.Last.Format("2006-01-02")
		out = append(out, Check{Name: "dbt metrics readable", OK: true, Detail: detail})
	} else {
		out = append(out, Check{Name: "dbt metrics readable", Warn: true, Detail: detail + ", no dates",
			Why: "mf query couldn't group " + e.Metric + " by metric_time, so there are no period questions.",
			Fix: "Check that the metric has a time dimension, and that the data warehouse is reachable from dbt."})
	}
	if !auto {
		return out
	}
	text, err := e.Compile(model.Query{Measure: e.Metric})
	if err == nil {
		_, err = e.Execute(ctx, text)
	}
	if err != nil {
		return append(out, Check{Name: "mf query answers", Code: "unreachable", Detail: ErrText(err),
			Fix: "Run the same mf query yourself to see why: " + text})
	}
	return append(out, Check{Name: "mf query answers", OK: true, Detail: e.Metric})
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return s
}
