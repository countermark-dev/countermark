// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/model"
)

// The example from the docs page "countermark.yaml" must load as it is.
const designExample = `version: 1
agent:
  kind: fabric # fabric | genie | cortex | http | mcp
  name: SalesAgent
  workspace: Northwind Sales
sources:
  - auto # everything init found
  - file: tests/finance-questions.xlsx
engine:
  powerbi: { model: Sales }
auth:
  method: user # user | service-principal | keypair | env
gen:
  max: 200
  phrasings: 3
  seed: 7
score:
  headline_grades: [A, B]
  tolerance: 0.5%
  gate: 75
run:
  concurrency: 4
  timeout: 60s
report:
  out: ./countermark-report.html
  badge: ./countermark-badge.svg
`

func TestDesignExampleLoads(t *testing.T) {
	c, err := Parse([]byte(designExample))
	if err != nil {
		t.Fatal(err)
	}
	if c.Agent.Kind != "fabric" || c.Agent.Name != "SalesAgent" || c.Agent.Workspace != "Northwind Sales" {
		t.Errorf("agent = %+v", c.Agent)
	}
	if len(c.Sources) != 2 || !c.Sources[0].Auto || c.Sources[1].File() != "tests/finance-questions.xlsx" {
		t.Errorf("sources = %+v", c.Sources)
	}
	if c.Engine["powerbi"]["model"] != "Sales" {
		t.Errorf("engine = %v", c.Engine)
	}
	if c.Score.Gate != 75 || c.Tolerance().Rel != 0.005 {
		t.Errorf("score = %+v", c.Score)
	}
	if c.Run.Timeout.Duration != 60*time.Second {
		t.Errorf("timeout = %v", c.Run.Timeout)
	}
}

func TestDefaults(t *testing.T) {
	c, err := Parse([]byte("agent: {kind: demo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != 1 || c.Gen.Max != 200 || c.Gen.Phrasings != 3 || *c.Gen.Seed != 7 ||
		c.Score.Tolerance != "0.5%" || c.Run.Concurrency != 4 || c.Run.Timeout.Duration != time.Minute ||
		c.Report.Out != "./countermark-report.html" || c.Gen.Tests != "tests/countermark.tests.yaml" ||
		!reflect.DeepEqual(c.Score.HeadlineGrades, []model.Grade{"A", "B"}) || !c.Sources[0].Auto {
		t.Errorf("defaults: %+v", c)
	}
}

func TestRepeatAndCredit(t *testing.T) {
	c, err := Parse([]byte("agent: {kind: demo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Repeat != 1 || c.Score.MinConsistency != nil || !c.Report.ShowCredit() {
		t.Errorf("defaults: repeat %d, min_consistency %v, credit %v", c.Run.Repeat, c.Score.MinConsistency, c.Report.ShowCredit())
	}
	c, err = Parse([]byte("agent: {kind: demo}\nrun: {repeat: 3}\nscore: {min_consistency: 0}\nreport: {credit: false}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Repeat != 3 || c.Score.MinConsistency == nil || *c.Score.MinConsistency != 0 || c.Report.ShowCredit() {
		t.Errorf("set: repeat %d, min_consistency %v, credit %v", c.Run.Repeat, c.Score.MinConsistency, c.Report.ShowCredit())
	}
}

func TestPhrasings(t *testing.T) {
	c, err := Parse([]byte("agent: {kind: demo}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Phrasings != 0 || c.Score.FailOnPhrasing {
		t.Errorf("defaults: phrasings %d, fail_on_phrasing %v", c.Run.Phrasings, c.Score.FailOnPhrasing)
	}
	c, err = Parse([]byte("agent: {kind: demo}\nrun: {phrasings: 2}\nscore: {fail_on_phrasing: true}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Run.Phrasings != 2 || !c.Score.FailOnPhrasing {
		t.Errorf("set: phrasings %d, fail_on_phrasing %v", c.Run.Phrasings, c.Score.FailOnPhrasing)
	}
}

func TestErrors(t *testing.T) {
	cases := map[string]string{
		"":                                                     "empty",
		"agent: {kind: fabric}\nagnet: x\n":                    "agnet isn't a setting",
		"agent: {kind: watson}\n":                              `"watson" isn't one`,
		"agent: {}\n":                                          "agent.kind is missing",
		"version: 2\nagent: {kind: http}\n":                    "version 2",
		"agent: {kind: http}\ngen: {max: 0}\n":                 "", // 0 means default
		"agent: {kind: http}\ngen: {max: 9000}\n":              "gen.max is 9000",
		"agent: {kind: http}\ngen: {phrasings: 4}\n":           "gen.phrasings is 4",
		"agent: {kind: http}\nscore: {tolerance: lots}\n":      "tolerance",
		"agent: {kind: http}\nscore: {gate: 120}\n":            "score.gate is 120",
		"agent: {kind: http}\nscore: {headline_grades: [D]}\n": `"D"`,
		"agent: {kind: http}\nrun: {timeout: soon}\n":          "isn't a duration",
		"agent: {kind: http}\nrun: {concurrency: 100}\n":       "run.concurrency is 100",
		"agent: {kind: http}\nrun: {repeat: 6}\n":              "run.repeat is 6",
		"agent: {kind: http}\nrun: {repeat: 5}\n":              "",
		"agent: {kind: http}\nscore: {min_consistency: 101}\n": "score.min_consistency is 101",
		"agent: {kind: http}\nrun: {phrasings: 11}\n":          "run.phrasings is 11",
		"agent: {kind: http}\nrun: {phrasings: -1}\n":          "run.phrasings is -1",
		"agent: {kind: http}\nrun: {phrasings: 10}\n":          "",
		"agent: {kind: http}\nreport: {credit: maybe}\n":       "should be true or false",
		"agent: {kind: http}\nauth: {method: magic}\n":         "auth.method",
		"agent: {kind: http}\nsources: [everything]\n":         `"everything" isn't known`,
		"agent: {kind: http}\nsources: [{nothing: 1}]\n":       "no kind",
		"agent: {kind: http}\nsources: [{file: ''}]\n":         "needs a path",
		"agent: {kind: http, headers: {Authorization: 'Bearer abcdefghijklmnopqrstuvwxyz123456'}}\n": "looks like a secret",
		// Built at runtime so secret scanners don't flag the fake token.
		"agent: {kind: http, token: '" + "da" + "pi" + strings.Repeat("0a1b", 8) + "'}\n": "looks like a secret",
		"agent: {kind: http, headers: {Authorization: 'Bearer ${AGENT_TOKEN}'}}\n":        "",
		// auth.method token takes a variable's name, never the token.
		"agent: {kind: fabric}\nauth: {method: token, token_env: CM_TOKEN, kusto_token_env: CM_KUSTO_TOKEN}\n":            "",
		"agent: {kind: fabric}\nauth: {method: token, token_env: '" + "ey" + "JhbGciOiJub25lIn0.eyJleHAiOjF9.fake'}\n":    "auth.token_env holds a token",
		"agent: {kind: http}\nengine: {kql: {auth: {method: token, kusto_token_env: '" + "ey" + "Jh.eyJl.fake'}}}\n":      "engine.kql.auth.kusto_token_env holds a token",
		"agent: {kind: fabric}\nauth: {method: token, token_env: CM_TOKEN, token_env_by_source: {Logs: CM_LOGS_TOKEN}}\n": "",
		"agent: {kind: fabric}\nauth: {method: token, token_env_by_source: {Logs: '" + "ey" + "Jh.eyJl.fake'}}\n":         "auth.token_env_by_source.Logs holds a token",
	}
	for in, want := range cases {
		_, err := Parse([]byte(in))
		if want == "" {
			if err != nil {
				t.Errorf("Parse(%q): unexpected error %v", in, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Parse(%q) = %v, want error containing %q", in, err, want)
			continue
		}
		var ce *Error
		if !errors.As(err, &ce) || ce.Fix == "" {
			t.Errorf("Parse(%q): error has no fix: %v", in, err)
		}
	}
}

func TestLineNumbers(t *testing.T) {
	_, err := Parse([]byte("agent:\n  kind: http\nrun:\n  timeout: soon\n"))
	var ce *Error
	if !errors.As(err, &ce) || ce.Line != 4 {
		t.Errorf("want an error on line 4, got %v", err)
	}
}

func TestLoadMissing(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "countermark.yaml"))
	var ce *Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Fix, "countermark init") {
		t.Errorf("missing file: %v", err)
	}
}

func TestWriteRoundTrip(t *testing.T) {
	c, err := Parse([]byte(designExample))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "countermark.yaml")
	if err := Write(p, c); err != nil {
		t.Fatal(err)
	}
	c2, err := Load(p)
	if err != nil {
		b, _ := os.ReadFile(p)
		t.Fatalf("%v\n%s", err, b)
	}
	if c2.Agent.Name != c.Agent.Name || c2.Score.Gate != 75 || len(c2.Sources) != 2 {
		t.Errorf("round trip lost settings: %+v", c2)
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "concurrency") {
		t.Errorf("defaults should be left out of a written file:\n%s", b)
	}
}

func TestExpand(t *testing.T) {
	t.Setenv("CM_TEST_TOKEN", "abc")
	got, err := Expand("Bearer ${CM_TEST_TOKEN}")
	if err != nil || got != "Bearer abc" {
		t.Errorf("Expand = %q, %v", got, err)
	}
	if _, err := Expand("${CM_TEST_NOT_SET_ANYWHERE}"); err == nil || !strings.Contains(err.Error(), "CM_TEST_NOT_SET_ANYWHERE") {
		t.Errorf("missing variable: %v", err)
	}
}

func TestMissingEnv(t *testing.T) {
	t.Setenv("CM_TEST_SET", "x")
	c := &Config{
		Agent: Agent{Kind: "http", Workspace: "${CM_TEST_WS_MISSING}", Settings: map[string]any{
			"url":     "https://example.com/${CM_TEST_SET}",
			"headers": map[string]any{"Authorization": "Bearer ${CM_TEST_KEY_MISSING}"},
			"list":    []any{"${CM_TEST_KEY_MISSING}"},
		}},
		Auth:   Auth{Settings: map[string]any{"secret": "${CM_TEST_AUTH_MISSING}"}},
		Engine: map[string]map[string]any{"powerbi": {"workspace": "${CM_TEST_ENGINE_MISSING}"}},
	}
	got := strings.Join(c.MissingEnv(), ",")
	if want := "CM_TEST_AUTH_MISSING,CM_TEST_KEY_MISSING,CM_TEST_WS_MISSING"; got != want {
		t.Errorf("MissingEnv = %s, want %s", got, want)
	}
}

// Every key the code reads must be in the published schema.
func TestSchemaCoversConfig(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Properties map[string]any `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(Schema, &s); err != nil {
		t.Fatalf("schema.json doesn't parse: %v", err)
	}
	ct := reflect.TypeOf(Config{})
	for i := 0; i < ct.NumField(); i++ {
		f := ct.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if tag == "" || tag == "-" {
			continue
		}
		p, ok := s.Properties[tag]
		if !ok {
			t.Errorf("schema has no %q", tag)
			continue
		}
		if f.Type.Kind() != reflect.Struct || tag == "agent" || tag == "auth" {
			continue
		}
		for j := 0; j < f.Type.NumField(); j++ {
			sub := strings.Split(f.Type.Field(j).Tag.Get("yaml"), ",")[0]
			if sub == "" || sub == "-" {
				continue
			}
			if _, ok := p.Properties[sub]; !ok {
				t.Errorf("schema has no %s.%s", tag, sub)
			}
		}
	}
}
