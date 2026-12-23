// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/history"
)

// On a Fabric Eventhouse, .show queries that comes back empty is said, in
// discovery and in gen --from-history (#135).
func TestEventhouseEmptyHistory(t *testing.T) {
	for cluster, want := range map[string]bool{
		"https://trd-abc.z0.kusto.fabric.microsoft.com": true,
		"https://x.westeurope.kusto.windows.net":        false,
		"http://localhost:8080":                         false,
	} {
		if eventhouse(cluster) != want {
			t.Errorf("eventhouse(%s) = %v", cluster, !want)
		}
	}
	cat := &discover.Catalog{}
	read := eventhouseHistory(func(context.Context, dbread.Exec) (*discover.Catalog, error) { return cat, nil })
	got, err := read(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	u := strings.Join(got.Unread, "\n")
	if !strings.Contains(u, "query history: .show queries came back empty") || !strings.Contains(u, "Fabric Eventhouse") {
		t.Fatalf("unread %q", u)
	}
	if r := history.FromSQL(got); len(r.Unread) != 1 {
		t.Errorf("gen --from-history doesn't say it: %+v", r.Unread)
	}
	// With history, or when .show queries couldn't be sent, nothing is added.
	for _, c := range []*discover.Catalog{
		{Defs: []discover.Def{{Kind: "history", Lang: "kql", SQL: "Sales | count"}}},
		{Unread: []string{".show queries: the queries people ran would add evidence"}},
	} {
		n := len(c.Unread)
		got, _ := eventhouseHistory(func(context.Context, dbread.Exec) (*discover.Catalog, error) { return c, nil })(context.Background(), nil)
		if len(got.Unread) != n {
			t.Errorf("added %q", got.Unread)
		}
	}
}
