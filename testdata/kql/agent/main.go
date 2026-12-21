// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command agent is a stand-in HTTP agent for the KQL live test in
// testdata/kql. It answers from the tests file Countermark wrote: every
// question right, with the test's own KQL, except a fixed few it answers
// wrong, so a run has fails to find. It never connects to a database.
//
// The wrong ones: every test whose number, t-NNN, leaves 3 when divided
// by 8 (t-003, t-011, t-019 and so on) and has a number for an answer. It
// answers those 10% too high, plus 1, with no KQL. A test whose right
// answer is a list gets the list. A test with no right answer gets "I
// don't have enough information to answer that."
//
//	kql-agent -tests tests/countermark.tests.yaml
//
// It listens on 127.0.0.1:8002 and answers POST /ask {"question": "..."}
// with {"answer": "...", "kql": "..."}. The tests file may not exist yet
// when it starts, so doctor can check the agent before gen writes it: the
// file is read again whenever it changes.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// wrong reports whether the agent answers test id wrong: t-NNN with
// NNN % 8 == 3.
func wrong(id string) bool {
	n, err := strconv.Atoi(strings.TrimLeft(strings.TrimPrefix(id, "t-"), "0"))
	return err == nil && n%8 == 3
}

// reply is the agent's answer to one test.
func reply(t model.Test) map[string]string {
	r := map[string]string{}
	switch {
	case len(t.Expected.List) > 0:
		r["answer"] = strings.Join(t.Expected.List, ", ") + "."
	case t.Expected.Num == nil:
		return map[string]string{"answer": "I don't have enough information to answer that."}
	case wrong(t.ID):
		return map[string]string{"answer": "About " + strconv.FormatFloat(*t.Expected.Num*1.1+1, 'f', 2, 64) + "."}
	default:
		r["answer"] = "It was " + strconv.FormatFloat(*t.Expected.Num, 'f', -1, 64) + "."
	}
	if t.QueryText != "" {
		r["kql"] = t.QueryText
	}
	return r
}

// book holds the answers, read again when the tests file changes.
type book struct {
	path    string
	mu      sync.Mutex
	mod     time.Time
	answers map[string]map[string]string
}

func (b *book) answer(q string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	fi, err := os.Stat(b.path)
	if err != nil {
		return map[string]string{"answer": "I have no tests file yet, so I can't answer questions."}
	}
	if !fi.ModTime().Equal(b.mod) || b.answers == nil {
		tests, err := gen.ReadTests(b.path)
		if err != nil {
			log.Printf("can't read %s: %v", b.path, err)
			return map[string]string{"answer": "I can't read my tests file."}
		}
		b.answers = map[string]map[string]string{}
		bad := 0
		for _, t := range tests {
			r := reply(t)
			if len(t.Expected.List) == 0 && t.Expected.Num != nil && wrong(t.ID) {
				bad++
			}
			for _, p := range append([]string{t.Question}, t.Phrasings...) {
				b.answers[gen.NormQuestion(p)] = r
			}
		}
		b.mod = fi.ModTime()
		log.Printf("read %d tests from %s, %d of them answered wrong on purpose", len(tests), b.path, bad)
	}
	if a, ok := b.answers[gen.NormQuestion(q)]; ok {
		return a
	}
	return map[string]string{"answer": "I couldn't find that in the sales data."}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8002", "where to listen")
	path := flag.String("tests", gen.DefaultTestsPath, "the tests file gen writes")
	flag.Parse()
	b := &book{path: *path}
	mux := http.NewServeMux()
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Question string `json:"question"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "send {\"question\": \"...\"}", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(b.answer(in.Question))
	})
	log.Printf("answering from %s on http://%s/ask", *path, *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
