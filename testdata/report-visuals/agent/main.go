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
// with {"answer": "..."}.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8001", "where to listen")
	path := flag.String("tests", gen.DefaultTestsPath, "the tests file gen wrote")
	flag.Parse()
	tests, err := gen.ReadTests(*path)
	if err != nil {
		log.Fatal(err)
	}
	answers := map[string]string{}
	for i, t := range tests {
		a := "I don't know that one."
		if t.Expected.Num != nil {
			v := *t.Expected.Num
			if i%4 == 3 {
				v *= 1.15
			}
			a = fmt.Sprintf("It was %.2f.", v)
		}
		for _, q := range append([]string{t.Question}, t.Phrasings...) {
			answers[q] = a
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Question string `json:"question"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "send {\"question\": \"...\"}", http.StatusBadRequest)
			return
		}
		a, ok := answers[in.Question]
		if !ok {
			a = "I can only answer the questions in the tests file."
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"answer": a})
	})
	log.Printf("answering %d tests on http://%s/ask", len(tests), *addr)
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}
