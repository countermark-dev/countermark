// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/platform"
)

// kqlEmulatorDB is the database the Kusto emulator starts with.
const kqlEmulatorDB = "NetDefaultDB"

// kqlSetup sends what Countermark never sends, to set up the emulator:
// control commands to make a table and a function and load rows, and
// queries that stand in for the ones people ran. It talks to the emulator
// directly, outside the product and its guard.
func kqlSetup(t *testing.T, endpoint, path, csl, app string) error {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"db": kqlEmulatorDB, "csl": csl, "properties": map[string]any{"Options": map[string]any{"request_app_name": app}}})
	req, err := http.NewRequest(http.MethodPost, endpoint+path, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-ms-app", app)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("%.120s: %d %s", csl, res.StatusCode, body)
	}
	return nil
}

// kqlAgent is a stand-in HTTP agent that answers from the tests file gen
// wrote, with its KQL: right, except every seventh test, which leaves a
// filter out. It reads the file again when it has no tests yet, since
// doctor asks before gen writes it. It never connects to the database.
func kqlAgent() *httptest.Server {
	var mu sync.Mutex
	index := map[string]model.Test{}
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		if len(index) == 0 {
			if tests, err := gen.ReadTests(gen.DefaultTestsPath); err == nil {
				for _, x := range tests {
					for _, q := range append([]string{x.Question}, x.Phrasings...) {
						index[gen.NormQuestion(q)] = x
					}
				}
			}
		}
		mu.Unlock()
		var in struct{ Question string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		out := map[string]string{"answer": "I couldn't find that in the sales data."}
		mu.Lock()
		x, ok := index[gen.NormQuestion(in.Question)]
		mu.Unlock()
		if ok {
			n, _ := strconv.Atoi(strings.TrimLeft(strings.TrimPrefix(x.ID, "t-"), "0"))
			switch {
			case len(x.Expected.List) > 0:
				out = map[string]string{"answer": strings.Join(x.Expected.List, ", ") + ".", "kql": x.QueryText}
			case x.Expected.Num == nil:
				out = map[string]string{"answer": "I don't have enough information to answer that."}
			case n%7 == 3:
				out = map[string]string{"answer": "About " + strconv.FormatFloat(*x.Expected.Num*1.12+1, 'f', 2, 64) + "."}
			default:
				out = map[string]string{"answer": "It was " + strconv.FormatFloat(*x.Expected.Num, 'f', -1, 64) + ".", "kql": x.QueryText}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	}))
}

// TestKQLIntegrationRun is the live flow on the Kusto emulator, through
// the commands: init with discovery, doctor, gen, run against a stand-in
// agent, report and verify. It needs the emulator at
// COUNTERMARK_TEST_KUSTO; CI starts one.
func TestKQLIntegrationRun(t *testing.T) {
	endpoint := strings.TrimRight(os.Getenv("COUNTERMARK_TEST_KUSTO"), "/")
	if endpoint == "" {
		t.Skip("COUNTERMARK_TEST_KUSTO isn't set")
	}
	var err error
	for i := 0; i < 90; i++ {
		if err = kqlSetup(t, endpoint, "/v1/rest/mgmt", ".show cluster", "countermark-test-harness"); err == nil {
			break
		}
		time.Sleep(2 * time.Second)
	}
	if err != nil {
		t.Fatalf("the Kusto emulator didn't answer: %v", err)
	}
	mgmt := func(cmd string) {
		t.Helper()
		if err := kqlSetup(t, endpoint, "/v1/rest/mgmt", cmd, "countermark-test-harness"); err != nil {
			t.Fatal(err)
		}
	}
	mgmt(".drop table sales ifexists")
	mgmt(".create table sales (id:long, sale_date:datetime, region:string, channel:string, amount:real)")
	regions := []string{"North", "South", "East", "West"}
	channels := []string{"Web", "Store", "Phone"}
	start := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var rows strings.Builder
	for i := 1; i <= 900; i++ {
		d := start.AddDate(0, 0, (i*7)%730)
		fmt.Fprintf(&rows, "%d,%s,%s,%s,%.2f\n", i, d.Format("2006-01-02"), regions[i%4], channels[(i/4)%3], 20+float64((i*37)%500)+float64(i%100)/100)
	}
	mgmt(".ingest inline into table sales <|\n" + rows.String())
	mgmt(`.create-or-alter function WebSales() { sales | where channel == "Web" | summarize web_sales = sum(amount) by bin(sale_date, 1d) }`)
	if err := kqlSetup(t, endpoint, "/v1/rest/mgmt", `.create-or-alter materialized-view WebSalesDaily on table sales { sales | where channel == "Web" | summarize web_sales = sum(amount) by region, bin(sale_date, 1d) }`, "countermark-test-harness"); err != nil {
		t.Logf("the emulator made no materialized view: %v", err)
	}
	for i := 0; i < 3; i++ {
		for _, q := range []string{
			`sales | where channel == "Web" | summarize web_sales = sum(amount) by region`,
			`sales | where channel == "Web" and sale_date >= datetime(2025-01-01) | summarize web_sales = sum(amount)`,
		} {
			if err := kqlSetup(t, endpoint, "/v2/rest/query", q, "Kusto.Explorer"); err != nil {
				t.Fatal(err)
			}
		}
	}

	platform.KQLEnv.Tokens = kqlNoToken{}
	t.Cleanup(func() { platform.KQLEnv.Tokens = nil })
	t.Chdir(t.TempDir())
	agent := kqlAgent()
	defer agent.Close()

	r := cm(t, "init", "--yes", "--agent", "http", "--workspace", agent.URL+"/ask", "--engine", "kql", "--data", endpoint+"/"+kqlEmulatorDB, "--auth", "azure-cli")
	t.Logf("init:\n%s%s", r.out, r.err)
	if r.code != 0 {
		t.Fatalf("init: %d", r.code)
	}
	b, err := os.ReadFile("countermark.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "measures:") {
		t.Fatalf("init wrote no measures:\n%s", b)
	}
	// The agent says what its query is written in, so a wrong answer's
	// own KQL is checked.
	answer := regexp.MustCompile(`(?m)^(\s*)answer: \$\.answer$`)
	if !answer.Match(b) {
		t.Fatalf("no answer: $.answer in countermark.yaml:\n%s", b)
	}
	b = answer.ReplaceAll(b, []byte("${1}answer: $$.answer\n${1}query: $$.kql\n${1}dialect: kql"))
	if err := os.WriteFile("countermark.yaml", b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("countermark.yaml:\n%s", b)

	if r := cm(t, "doctor"); r.code != 0 {
		t.Fatalf("doctor: %d\n%s%s", r.code, r.out, r.err)
	} else {
		t.Logf("doctor:\n%s", r.out)
	}
	if r := cm(t, "gen"); r.code != 0 {
		t.Fatalf("gen: %d\n%s%s", r.code, r.out, r.err)
	} else {
		t.Logf("gen:\n%s", r.out)
	}
	r = cm(t, "run")
	t.Logf("run: exit %d\n%s%s", r.code, r.out, r.err)
	if r.code != 0 && r.code != ExitBelowGate {
		t.Fatalf("run: %d", r.code)
	}
	// The agent is right on most tests and wrong on some, so both show.
	counts := regexp.MustCompile(`pass=(\d+) fail=(\d+)`).FindStringSubmatch(r.out)
	if counts == nil || counts[1] == "0" || counts[2] == "0" {
		t.Errorf("run should pass some tests and fail some: %v", counts)
	}
	if r := cm(t, "report", "--format", "json"); r.code != 0 {
		t.Fatalf("report: %d %s", r.code, r.err)
	}
	reports, _ := filepath.Glob("*.json")
	if len(reports) != 1 {
		t.Fatalf("json reports: %v", reports)
	}
	code, v := verifyJSON(t, reports[0])
	t.Logf("verify: exit %d, same %v, checks %+v", code, v.Same, v.Checks)
	if code != 0 || !v.Same {
		t.Fatalf("verify: %d %+v", code, v)
	}
	for _, c := range []string{"config", "tests", "data", "score"} {
		if s := status(v, c); s != "same" {
			t.Errorf("verify %s: %s", c, s)
		}
	}
}
