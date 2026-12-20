// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command agent is a stand-in HTTP agent for the Pagila discovery run in
// testdata/pagila. It answers the questions in a tests file the way the
// sample agent in `countermark demo` answers its own: most right, some by
// another definition the database also supports, some wrong, and a few
// with no number. Every other question that has another definition gets
// that definition's answer. Which answer the rest get depends only on
// their id, so every run gives the same replies.
//
//	go run ./testdata/pagila/agent -tests tests/countermark.tests.yaml
//
// It listens on 127.0.0.1:8000 and answers POST /ask {"question": "..."}
// with {"answer": "...", "sql": "..."}. It never connects to a database.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"hash/fnv"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/gen"
	"github.com/countermark-dev/countermark/internal/model"
)

// reply is what the agent says to one question.
type reply struct {
	Answer string `json:"answer"`
	SQL    string `json:"sql,omitempty"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8000", "where to listen")
	path := flag.String("tests", gen.DefaultTestsPath, "the tests file gen wrote")
	flag.Parse()
	tests, err := gen.ReadTests(*path)
	if err != nil {
		log.Fatal(err)
	}
	if len(tests) == 0 {
		log.Fatalf("%s has no tests: run countermark gen first", *path)
	}
	sort.Slice(tests, func(i, j int) bool { return tests[i].ID < tests[j].ID })
	other := map[string]bool{}
	n := 0
	for _, t := range tests {
		if _, ok := definition(t); ok {
			other[t.ID] = n%2 == 0
			n++
		}
	}
	index := map[string]model.Test{}
	for _, t := range tests {
		for _, q := range append([]string{t.Question}, t.Phrasings...) {
			index[gen.NormQuestion(q)] = t
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/ask", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "use POST", http.StatusMethodNotAllowed)
			return
		}
		var in struct {
			Question string `json:"question"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, "send {\"question\": \"...\"}", http.StatusBadRequest)
			return
		}
		out := reply{Answer: "I couldn't find anything about that in the rental data."}
		if t, ok := index[gen.NormQuestion(in.Question)]; ok {
			out = answer(t, other[t.ID])
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "Pagila stand-in agent on http://%s/ask, answering %d tests\n", *addr, len(tests))
	log.Fatal(srv.ListenAndServe())
}

// answer picks the reply for one test: by the other definition when
// byOther is set, else from its id.
func answer(t model.Test, byOther bool) reply {
	h := fnv.New32a()
	h.Write([]byte(t.ID))
	n := h.Sum32() % 12
	if alt, ok := definition(t); ok && byOther {
		// Right by the other definition: the report calls this ambiguous.
		return reply{Answer: "It was " + number(*alt.Value) + ".", SQL: alt.QueryText}
	}
	if len(t.Expected.List) > 0 {
		if n == 11 {
			return reply{Answer: "I can't rank those from the data I have access to."}
		}
		return reply{Answer: strings.Join(t.Expected.List, ", ") + ".", SQL: t.QueryText}
	}
	if t.Expected.Num == nil {
		return reply{Answer: "I don't have enough information to answer that."}
	}
	v := *t.Expected.Num
	switch n {
	case 9, 10:
		// Wrong: as if a filter was left out.
		return reply{Answer: "About " + number(math.Round(v*1.12)) + "."}
	case 11:
		return reply{Answer: "I don't have enough information to answer that."}
	}
	return reply{Answer: "It was " + number(v) + ".", SQL: t.QueryText}
}

// definition finds the answer another definition of the measure gives.
func definition(t model.Test) (model.Alternate, bool) {
	for _, a := range t.Alternates {
		if a.Cause == "definition" && a.Value != nil && a.Less == nil && t.Expected.Num != nil && *a.Value != *t.Expected.Num {
			return a, true
		}
	}
	return model.Alternate{}, false
}

// number writes v with thousands separators, and cents when it has them.
func number(v float64) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', 2, 64)
	whole, cents, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if cents != "00" {
		out += "." + cents
	}
	if v < 0 {
		out = "-" + out
	}
	return out
}
