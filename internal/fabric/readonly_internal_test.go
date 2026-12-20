// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package fabric

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/countermark-dev/countermark/internal/entra"
)

// Only reads leave the client: anything but GET, or a POST to an endpoint
// that isn't a read, is refused before it's sent.
func TestClientRefusesWrites(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	c := NewClient(entra.Static("t"))
	c.FabricURL, c.PowerBIURL, c.HTTP = srv.URL, srv.URL, srv.Client()
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/v1/workspaces/w/items/i/updateDefinition"},
		{http.MethodPost, "/v1/workspaces/w/dataAgents/i/staging/publish"},
		{http.MethodPost, "/v1/workspaces/w/items"},
		{http.MethodPost, "/v1/workspaces/w/items/i/updateDefinition?x=/getDefinition"},
		{http.MethodPatch, "/v1/workspaces/w/items/i"},
		{http.MethodDelete, "/v1/workspaces/w/items/i"},
		{http.MethodPut, "/v1/workspaces/w/items/i"},
	} {
		_, err := c.call(context.Background(), entra.ScopeFabric, tc.method, srv.URL+tc.path, nil)
		if err == nil || !strings.Contains(err.Error(), "only reads from Fabric") {
			t.Errorf("%s %s: %v", tc.method, tc.path, err)
		}
	}
	if n := hits.Load(); n != 0 {
		t.Fatalf("%d requests reached the server", n)
	}
	for _, u := range []string{"/v1/workspaces", "/v1/workspaces/w/items/i/getDefinition", "/v1.0/myorg/groups/g/datasets/d/executeQueries"} {
		m := http.MethodPost
		if u == "/v1/workspaces" {
			m = http.MethodGet
		}
		if err := readOnly(m, srv.URL+u); err != nil {
			t.Errorf("%s %s refused: %v", m, u, err)
		}
	}
}
