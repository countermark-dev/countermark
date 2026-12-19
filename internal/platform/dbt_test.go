// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/engines/metricflow"
)

func TestDBTEngine(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"semantic_models": [{"name": "orders", "primary_entity": "order",
		"dimensions": [{"name": "region", "type": "categorical"}]}],
		"metrics": [{"name": "revenue", "type": "simple"}]}`
	if err := os.WriteFile(metricflow.ManifestPath(dir), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	var ran []string
	old := DBTRunner
	t.Cleanup(func() { DBTRunner = old })
	DBTRunner = func(ctx context.Context, d, command string, args ...string) ([]byte, error) {
		ran = append(ran, strings.Join(args, " "))
		if args[0] == "--version" {
			return []byte("mf, version 0.16.0\n"), nil
		}
		csv := "revenue\n100\n"
		for i, a := range args {
			if a == "--group-by" && args[i+1] == "metric_time__day" {
				csv = "metric_time__day,revenue\n2024-01-05 00:00:00,1\n"
			}
		}
		for i, a := range args {
			if a == "--csv" {
				return nil, os.WriteFile(args[i+1], []byte(csv), 0o644)
			}
		}
		return nil, nil
	}
	yml := `version: 1
agent:
  kind: http
  url: http://127.0.0.1:1/ask
  body: { question: "{{question}}" }
  answer: $.answer
sources:
  - auto
engine:
  dbt:
    project_dir: ` + filepath.ToSlash(dir) + `
    fiscal_start: 7
`
	cfg := parseConfig(t, yml)
	ctx := context.Background()
	c, err := openData(ctx, cfg, "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	if c.ComputedBy != "dbt MetricFlow (mf query)" || len(c.Sources) != 1 || c.Sources[0].Kind() != "dbt-metrics" {
		t.Fatalf("conn = %+v", c)
	}
	cat, err := c.Sources[0].Discover(ctx)
	if err != nil || len(cat.Measures) != 1 || cat.Calendar == nil || cat.Calendar.FiscalStart != 7 || cat.Calendar.First.Year() != 2024 {
		t.Fatalf("catalog = %+v, %v", cat, err)
	}
	checks := c.Doctor(ctx)
	for _, ch := range checks {
		if !ch.OK {
			t.Errorf("check %s: %s", ch.Name, ch.Detail)
		}
	}
	for _, r := range ran {
		if r != "--version" && !strings.HasPrefix(r, "query ") {
			t.Errorf("ran mf %s", r)
		}
	}

	bad := parseConfig(t, strings.Replace(yml, "fiscal_start: 7", "fiscal_start: 13", 1))
	if _, err := openData(ctx, bad, "an HTTP agent"); err == nil || !strings.Contains(err.Error(), "fiscal_start") {
		t.Errorf("fiscal_start 13: %v", err)
	}
}
