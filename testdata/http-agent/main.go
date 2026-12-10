// Command http-agent is a tiny HTTP agent over Countermark's sample data,
// to try `agent: {kind: http}` with:
//
//	go run ./testdata/http-agent            # listens on 127.0.0.1:8000
//	go run ./testdata/http-agent -fixed     # without its mistakes
//
// Then, in an empty folder, a countermark.yaml like:
//
//	version: 1
//	agent:
//	  kind: http
//	  url: http://127.0.0.1:8000/ask
//	  body: { question: "{{question}}" }
//	  answer: $.answer.text
//	  query: $.debug.dax
//	  dialect: dax
//	sources:
//	  - auto
//	engine:
//	  demo: {}
//
// and run `countermark gen` and `countermark run`. POST /stream answers the
// same questions as server-sent events.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/countermark-dev/countermark/internal/exampleagent"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8000", "where to listen")
	fixed := flag.Bool("fixed", false, "answer without the sample agent's mistakes")
	flag.Parse()
	a, err := exampleagent.New(context.Background(), *fixed)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: *addr, Handler: a.Handler(os.Getenv("AGENT_TOKEN")), ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "Example agent on http://%s/ask (and /stream)\n", *addr)
	log.Fatal(srv.ListenAndServe())
}
