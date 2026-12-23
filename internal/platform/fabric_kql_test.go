// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// A data agent over a semantic model, a lakehouse and a KQL database: the
// KQL database is found through Items - Get KQL Database and read with the
// KQL engine, in table mode, with read-only queries only.
func TestFabricKQLSource(t *testing.T) {
	f, _ := fakeFabric(t)
	ctx := context.Background()
	conn, err := Open(ctx, fabricConfig(t, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	srcs, err := conn.TruthSources(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2027, 2, 3, 0, 0, 0, 0, time.UTC)
	out, err := gen.Generate(ctx, gen.Input{Sources: srcs, Engine: conn.Engine, ComputedBy: conn.ComputedBy, Now: now,
		Tolerance: score.DefaultTolerance, Options: model.GenOptions{Max: 200, Phrasings: 1, Seed: 7, Now: now}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, fl := range out.Failed {
		t.Errorf("failed %q: %v\n%s", fl.Test.Question, fl.Err, fl.Test.QueryText)
	}
	kql := 0
	for _, tt := range out.Tests {
		if tt.Source != "table:Logs" {
			continue
		}
		kql++
		if !strings.HasPrefix(tt.QueryText, "// on: Logs\nLogs") || tt.Grade != model.GradeC {
			t.Errorf("KQL test %q: grade %s, query %q", tt.Question, tt.Grade, tt.QueryText)
		}
		if tt.Expected.Num == nil || *tt.Expected.Num != fabrictest.KQLCount {
			t.Errorf("KQL test %q: answer %+v", tt.Question, tt.Expected)
		}
		// run works the answer out again through the same engine.
		res, err := conn.Engine.Execute(ctx, tt.QueryText)
		if err != nil || len(res.Rows) != 1 {
			t.Errorf("run: %+v %v", res, err)
		}
	}
	if kql == 0 {
		t.Fatalf("no questions from the KQL database: %v", out.PerSource)
	}
	reqs := f.Kusto.Requests()
	if len(reqs) == 0 {
		t.Fatal("nothing was sent to Kusto")
	}
	for _, r := range reqs {
		if r.DB != "Logs" {
			t.Errorf("sent to database %q", r.DB)
		}
		switch r.Path {
		case "/v2/rest/query":
			if r.Properties["request_readonly"] != true || r.Header.Get("x-ms-readonly") != "true" {
				t.Errorf("a query without the read-only properties: %+v", r)
			}
		case "/v1/rest/mgmt":
			if !strings.HasPrefix(r.CSL, ".show database ['Logs'] schema") {
				t.Errorf("sent the command %q", r.CSL)
			}
		default:
			t.Errorf("sent %s %s", r.Method, r.Path)
		}
	}

	// A KQL query with no target line goes nowhere: there's a lakehouse too.
	if _, err := conn.Engine.Execute(ctx, "// on: Nope\nLogs | count"); err == nil || !strings.Contains(err.Error(), "// on: Logs") {
		t.Errorf("unknown target: %v", err)
	}

	// doctor lists the KQL database with its own sign-in line.
	checks := conn.Doctor(ctx)
	for _, name := range []string{"KQL database Logs signed in", "KQL database Logs answers"} {
		c := checkNamed(checks, name)
		if c == nil || !c.OK {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if c := checkNamed(checks, "KQL database Logs answers"); c != nil && !strings.Contains(c.Detail, "1 table") {
		t.Errorf("answers: %+v", c)
	}
}

// The KQL database's queries take the token kusto_token_env names, or the
// one token_env_by_source names for it. With neither, doctor says which
// setting to add, and the token for Fabric is never sent to Kusto.
func TestFabricKQLTokens(t *testing.T) {
	fabricTok := fakeAccessToken(`,"upn":"someone@contoso.com"`)
	kustoTok := fakeAccessToken(`,"upn":"kusto@contoso.com"`)
	logsTok := fakeAccessToken(`,"upn":"logs@contoso.com"`)
	t.Setenv("CM_TEST_FABRIC_TOKEN", fabricTok)
	t.Setenv("CM_TEST_KUSTO_TOKEN", kustoTok)
	t.Setenv("CM_TEST_LOGS_TOKEN", logsTok)
	for _, tc := range []struct {
		name, auth, want, kustoGets string
		ok                          bool
	}{
		{"no variable for Kusto", "", "Set auth.kusto_token_env", "", false},
		{"kusto_token_env", "  kusto_token_env: CM_TEST_KUSTO_TOKEN\n", "CM_TEST_KUSTO_TOKEN (auth.kusto_token_env)", kustoTok, true},
		{"token_env_by_source", "  kusto_token_env: CM_TEST_KUSTO_TOKEN\n  token_env_by_source:\n    Logs: CM_TEST_LOGS_TOKEN\n",
			"CM_TEST_LOGS_TOKEN (auth.token_env_by_source.Logs)", logsTok, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := fakeFabric(t)
			f.Token = fabricTok
			f.Kusto.Token = tc.kustoGets
			FabricEnv.Tokens = nil
			conn, err := Open(context.Background(), fabricConfig(t, "auth:\n  method: token\n  token_env: CM_TEST_FABRIC_TOKEN\n"+tc.auth))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			checks := conn.Doctor(context.Background())
			c := checkNamed(checks, "KQL database Logs signed in")
			if c == nil || c.OK != tc.ok || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("sign-in: %+v", c)
			}
			if !tc.ok && (c.Code != "auth" || !strings.Contains(c.Fix, "token_env_by_source")) {
				t.Errorf("fix: %+v", c)
			}
			if tc.ok {
				if a := checkNamed(checks, "KQL database Logs answers"); a == nil || !a.OK {
					t.Errorf("answers: %+v", a)
				}
			}
			for _, r := range f.Kusto.Requests() {
				if r.Header.Get("Authorization") == "Bearer "+fabricTok {
					t.Error("the token for Fabric was sent to Kusto")
				}
			}
			for _, ch := range checks {
				for _, tok := range []string{fabricTok, kustoTok, logsTok} {
					if strings.Contains(ch.Detail+ch.Fix+ch.Why, tok) {
						t.Errorf("%s shows a token", ch.Name)
					}
				}
			}
		})
	}
}
