package httplog

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLogRedacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"q":"hi","client_secret":"s3cret"}` {
			t.Errorf("body changed on the way: %s", b)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"access_token":"eyJabc.def","answer":"42"}`)
	}))
	defer srv.Close()
	var log bytes.Buffer
	c := Client(&log, time.Second, true)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/x", strings.NewReader(`{"q":"hi","client_secret":"s3cret"}`))
	req.Header.Set("Authorization", "Bearer eyJabc.def")
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if string(body) != `{"access_token":"eyJabc.def","answer":"42"}` {
		t.Fatalf("the caller got %s", body)
	}
	out := log.String()
	for _, secret := range []string{"s3cret", "eyJabc"} {
		if strings.Contains(out, secret) {
			t.Fatalf("log has %q:\n%s", secret, out)
		}
	}
	for _, want := range []string{"--> POST", "<-- 200 OK", `"answer":"42"`, `"q":"hi"`, "Authorization: [redacted]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log is missing %q:\n%s", want, out)
		}
	}
	if got := Redact("grant_type=refresh_token&refresh_token=abc&client_id=x"); strings.Contains(got, "abc") || !strings.Contains(got, "client_id=x") {
		t.Fatal(got)
	}
}

func TestRedactedHidesValues(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"Revenue in Germany was 48213.75\"}]}}\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"tables":[{"rows":[{"[v]":48213.75,"Customer[Country]":"Germany"},{"[v]":99.5,"Customer[Country]":"France"}]}]}],"errorCode":"Ok"}`)
	}))
	defer srv.Close()
	var log bytes.Buffer
	c := Client(&log, time.Second, false)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/q?api-version=2025-05-01&filter=Germany", strings.NewReader(`{"queries":[{"query":"EVALUATE ROW(\"v\", [Revenue])"}]}`))
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "48213.75") {
		t.Fatalf("the caller got %s", body)
	}
	res, err = c.Get(srv.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	_ = res.Body.Close()
	out := log.String()
	for _, v := range []string{"48213", "99.5", "Germany", "France", "Revenue", "EVALUATE"} {
		if strings.Contains(out, v) {
			t.Fatalf("log has %q:\n%s", v, out)
		}
	}
	for _, want := range []string{"api-version=2025-05-01", "filter=%3C7+chars%3E", `"[v]":"<number>"`, `"errorCode":"Ok"`, "<1 more>", "<-- (stream) event: message", `"jsonrpc":"2.0"`, "<string, 31 chars>"} {
		if !strings.Contains(out, want) {
			t.Fatalf("log is missing %q:\n%s", want, out)
		}
	}
}

func TestShape(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":[1,2,3],"b":null,"c":true}`:      `{"a":["<number>","<2 more>"],"b":null,"c":"<bool>"}`,
		"grant_type=device_code&client_id=abc": "client_id=<3 chars>&grant_type=<11 chars>",
		"plain text, not json":                 "<text, 20 bytes>",
	} {
		if got := Shape([]byte(in)); got != want {
			t.Errorf("Shape(%s) = %s, want %s", in, got, want)
		}
	}
}
