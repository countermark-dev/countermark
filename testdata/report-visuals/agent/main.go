// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command agent is a stand-in HTTP agent for the report visuals live test
// in testdata/report-visuals. It answers from a tests file: every question
// right, except every fourth test, which it answers 15% too high, so a run
// has something to fail. It never connects to Fabric or any database.
//
//	go run ./testdata/report-visuals/agent -tests tests/countermark.tests.yaml
//
// It listens on 127.0.0.1:8001 and answers POST /ask {"question": "..."}
// with {"answer": "..."}. The tests file may not exist yet when it starts,
// so doctor can check the agent before gen writes it: the file is read again
// whenever it changes.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
)

// book holds the answers, read again when the tests file changes.
type book struct {
	path    string
	mu      sync.Mutex
	mod     time.Time
	answers map[string]string
}

func (b *book) answer(q string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	fi, err := os.Stat(b.path)
	if err != nil {
		return "I have no tests file yet, so I can't answer questions."
	}
	if !fi.ModTime().Equal(b.mod) || b.answers == nil {
		tests, err := gen.ReadTests(b.path)
		if err != nil {
			return "I can't read my tests file."
		}
		b.answers = map[string]string{}
		for i, t := range tests {
			a := "I don't know that one."
			if t.Expected.Num != nil {
				v := *t.Expected.Num
				if i%4 == 3 {
					v *= 1.15
				}
				a = fmt.Sprintf("It was %.2f.", v)
			}
			for _, p := range append([]string{t.Question}, t.Phrasings...) {
				b.answers[p] = a
			}
		}
		b.mod = fi.ModTime()
		log.Printf("read %d tests from %s", len(tests), b.path)
	}
	if a, ok := b.answers[q]; ok {
		return a
	}
	return "I can only answer the questions in the tests file."
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8001", "where to listen")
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
		_ = json.NewEncoder(w).Encode(map[string]string{"answer": b.answer(in.Question)})
	})
	log.Printf("answering from %s on http://%s/ask", *path, *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
