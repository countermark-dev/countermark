// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/bigquery"
	"github.com/countermark-dev/countermark/internal/config"
)

func TestOpenBigQueryRefusesBadSettings(t *testing.T) {
	base := `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  bigquery:
`
	for _, tc := range []struct{ yml, want string }{
		{"    dataset: sales\n", "no project"},
		{"    project: p\n    maximum_bytes_billed: lots\n", "maximum_bytes_billed"},
		{"    project: p\n    maximum_bytes_billed: 0\n", "maximum_bytes_billed"},
		{"    project: p\n    auth: { method: azure-cli }\n", "doesn't work with BigQuery"},
	} {
		_, err := openData(context.Background(), parseConfig(t, base+tc.yml), "an HTTP agent")
		var ce *config.Error
		if !errors.As(err, &ce) || !strings.Contains(ce.What, tc.want) {
			t.Errorf("%q: %v", tc.want, err)
		}
	}
}

type failingTokens struct{}

func (failingTokens) Token(context.Context) (string, error) {
	return "", &bigquery.SignInError{Err: errors.New("could not find default credentials")}
}

func TestBigQueryDoctorNamesAMissingSignIn(t *testing.T) {
	BigQueryEnv.Endpoint, BigQueryEnv.Tokens = "http://127.0.0.1:1", failingTokens{}
	t.Cleanup(func() { BigQueryEnv.Endpoint, BigQueryEnv.Tokens = "", nil })
	c, err := openData(context.Background(), parseConfig(t, `version: 1
agent: { kind: http, url: "http://127.0.0.1:1/ask", body: { question: "{{question}}" }, answer: $.answer }
sources:
  - auto
engine:
  bigquery:
    project: p
    dataset: sales
`), "an HTTP agent")
	if err != nil {
		t.Fatal(err)
	}
	for _, ch := range c.Doctor(context.Background()) {
		if ch.Name == "Signed in to Google" {
			if ch.OK || ch.Code != "auth" || !strings.Contains(ch.Fix, "application-default login") {
				t.Fatalf("%+v", ch)
			}
			return
		}
	}
	t.Fatal("no sign-in check")
}

func TestExplainBigQuery(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{&bigquery.APIError{Status: 403, Reason: "accessDenied"}, "permission"},
		{&bigquery.APIError{Status: 404, Reason: "notFound"}, "config"},
		{&bigquery.APIError{Status: 400, Reason: "invalidQuery"}, "config"},
		{&bigquery.APIError{Status: 400, Reason: "bytesBilledLimitExceeded"}, "config"},
		{&bigquery.APIError{Status: 401}, "auth"},
		{&bigquery.APIError{Status: 403}, "permission"},
		{&bigquery.SignInError{Err: errors.New("no credentials")}, "auth"},
	} {
		c := Check{}
		explainBigQuery(&c, tc.err)
		if c.Code != tc.code || c.Fix == "" {
			t.Errorf("%v: %+v", tc.err, c)
		}
	}
}
