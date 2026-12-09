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
	c := Client(&log, time.Second)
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
