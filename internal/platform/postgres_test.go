// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/countermark-dev/countermark/internal/config"
)

func TestOpenPostgresRefusesBadSettings(t *testing.T) {
	t.Setenv("CM_PG_TEST", "x")
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  postgres:
`
	for _, tc := range []struct{ yml, want string }{
		{"    database: d\n    auth: { method: password, user: u, password: \"${CM_PG_TEST}\" }\n", "no host"},
		{"    host: h\n    auth: { method: password, user: u, password: \"${CM_PG_TEST}\" }\n", "no database"},
		{"    host: h\n    database: d\n    port: 99999\n    auth: { method: password, user: u, password: \"${CM_PG_TEST}\" }\n", "port"},
		{"    host: h\n    database: d\n    sslmode: maybe\n    auth: { method: password, user: u, password: \"${CM_PG_TEST}\" }\n", "sslmode"},
		{"    host: h\n    database: d\n    auth: { method: password, password: \"${CM_PG_TEST}\" }\n", "no user"},
		{"    host: h\n    database: d\n    auth: { method: password, user: u, password: hunter2 }\n", "written into the file"},
		{"    host: h\n    database: d\n    auth: { method: token, user: u, token: x }\n", "doesn't work with Postgres"},
	} {
		_, err := openData(context.Background(), parseConfig(t, base+tc.yml), "an HTTP agent")
		var ce *config.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.What, tc.want) {
			t.Errorf("%q: %v", tc.want, err)
		}
	}
}

func TestExplainPostgres(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{&pgconn.PgError{Code: "28P01"}, "auth"},
		{fmt.Errorf("failed to connect: %w", &pgconn.PgError{Code: "3D000"}), "config"},
		{&pgconn.PgError{Code: "42501"}, "permission"},
		{&pgconn.PgError{Code: "42P01"}, "config"},
		{&pgconn.PgError{Code: "42703"}, "config"},
		{errors.New("failed to connect to `user=u database=d`: dial tcp 10.0.0.1:5432: connect: connection refused"), "unreachable"},
		{errors.New("tls error: server refused TLS connection"), "config"},
	} {
		c := Check{}
		explainPostgres(&c, tc.err)
		if c.Code != tc.code || c.Fix == "" {
			t.Errorf("%v: %+v", tc.err, c)
		}
	}
}
