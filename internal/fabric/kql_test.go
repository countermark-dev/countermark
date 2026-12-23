// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric_test

import (
	"context"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/engines/kql"
	"github.com/countermark-dev/countermark/internal/entra"
	"github.com/countermark-dev/countermark/internal/fabric"
	"github.com/countermark-dev/countermark/internal/fabric/fabrictest"
	"github.com/countermark-dev/countermark/internal/kusto"
	"github.com/countermark-dev/countermark/internal/model"
)

// bySource gives one source its own token, as auth.token_env_by_source does.
type bySource struct {
	entra.Static
	source, token string
}

func (b bySource) ForSource(name string) entra.Tokens {
	if name == b.source {
		return entra.Static(b.token)
	}
	return b
}

func TestGetKQLDatabase(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	db, err := c.KQLDatabase(context.Background(), fabrictest.Workspace, fabrictest.KQLDatabase)
	if err != nil || db.QueryURI != f.Kusto.URL || db.Database != "Logs" {
		t.Fatalf("%+v %v", db, err)
	}
	if _, err := c.KQLDatabase(context.Background(), fabrictest.Workspace, "nope"); !fabric.IsStatus(err, 404) {
		t.Fatalf("got %v", err)
	}
}

// The session reads the agent's KQL database next to its model and
// lakehouse, with the tokens named for that source.
func TestSessionReadsKQLSource(t *testing.T) {
	f := fabrictest.New(t)
	f.Kusto.Token = "logs-token"
	c, _ := client(f)
	c.Tokens = bySource{Static: entra.Static(f.Token), source: "Logs", token: "logs-token"}
	var opened []string
	s := &fabric.Session{C: c, S: fabric.Settings{Workspace: "Sales Analytics", Agent: "Sales Agent", Auto: true},
		OpenKQL: func(cluster, database string, tokens entra.Tokens) (*fabric.KQLConn, error) {
			opened = append(opened, cluster+"|"+database)
			kc := &kusto.Client{Kind: kusto.KindKusto, Cluster: cluster, Database: database, Tokens: tokens, HTTP: f.Client()}
			e := &kql.Engine{Run: kc.Query}
			e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) {
				return []model.Table{{Name: "Logs", Columns: []model.Column{{Name: "Level"}, {Name: "DurationMs", Numeric: true}}}},
					map[string]bool{"Logs[DurationMs]": true}, nil
			}
			return &fabric.KQLConn{Engine: e, Scope: kc.TokenScope(), Where: cluster}, nil
		}}
	ctx := context.Background()
	srcs, err := s.Build(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var logs model.TruthSource
	for _, src := range srcs {
		n := src.(interface{ Name() string }).Name()
		names = append(names, n)
		if n == "table:Logs" {
			logs = src
		}
	}
	if strings.Join(names, ",") != "example-queries:Sales Agent,semantic-model:Sales Model,table:SalesLH,table:Logs" || logs == nil {
		t.Fatalf("sources %v", names)
	}
	if logs.Kind() != "kql-tables" || logs.Grade() != model.GradeC {
		t.Fatalf("kind %s grade %s", logs.Kind(), logs.Grade())
	}
	cat, err := logs.Discover(ctx)
	if err != nil || len(cat.Tables) != 1 || cat.Tables[0].Name != "Logs" {
		t.Fatalf("%+v %v", cat, err)
	}
	if len(opened) != 1 || opened[0] != f.Kusto.URL+"|Logs" {
		t.Fatalf("opened %v", opened)
	}

	eng := s.Engine()
	text, err := eng.Compile(model.Query{Table: "Logs", Agg: model.AggSum, Column: "DurationMs"})
	if err != nil || !strings.HasPrefix(text, "// on: Logs\nLogs") {
		t.Fatalf("%q %v", text, err)
	}
	res, err := eng.Execute(ctx, text)
	if err != nil || len(res.Rows) != 1 || *res.Rows[0][0].Num != fabrictest.KQLCount {
		t.Fatalf("%+v %v", res, err)
	}
	// Read-only checks run before anything is sent.
	if _, err := eng.Execute(ctx, "// on: Logs\n.drop table Logs"); err == nil {
		t.Fatal("a control command was run")
	}
	for _, r := range f.Kusto.Requests() {
		if r.Header.Get("Authorization") != "Bearer logs-token" {
			t.Errorf("%s sent without the source's own token", r.Path)
		}
		if strings.Contains(r.CSL, ".drop") {
			t.Errorf("sent %q", r.CSL)
		}
	}

	checks := s.CheckKQL(ctx)
	if len(checks) != 1 || checks[0].Name != "Logs" || checks[0].Err != nil || checks[0].SignInErr != nil || checks[0].Tables != 1 {
		t.Fatalf("%+v", checks)
	}
}

// With no way to open KQL, the source says so when it's read.
func TestSessionKQLWithoutOpener(t *testing.T) {
	f := fabrictest.New(t)
	c, _ := client(f)
	s := &fabric.Session{C: c, S: fabric.Settings{Workspace: "Sales Analytics", Agent: "Sales Agent", Auto: true}}
	srcs, err := s.Build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	last := srcs[len(srcs)-1]
	if _, err := last.Discover(context.Background()); err == nil || !strings.Contains(err.Error(), "KQL database Logs") {
		t.Fatalf("got %v", err)
	}
}
