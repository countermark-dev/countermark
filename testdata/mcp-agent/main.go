// Command mcp-agent is a tiny MCP agent over Countermark's sample data, to
// try `agent: {kind: mcp}` with. It has one tool, ask_data, whose argument
// question takes the question.
//
//	go build -o mcp-agent ./testdata/mcp-agent
//	./mcp-agent                        # stdio, for agent.command
//	./mcp-agent -http 127.0.0.1:3333   # streamable HTTP on /mcp, for agent.server
//
// A countermark.yaml for it:
//
//	version: 1
//	agent:
//	  kind: mcp
//	  command: ./mcp-agent             # or server: http://127.0.0.1:3333/mcp
//	  tool: ask_data
//	  argument: question
//	  query: $.dax
//	  dialect: dax
//	sources:
//	  - auto
//	engine:
//	  demo: {}
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/countermark-dev/countermark/internal/exampleagent"
)

func main() {
	addr := flag.String("http", "", "serve streamable HTTP here instead of stdio, like 127.0.0.1:3333")
	fixed := flag.Bool("fixed", false, "answer without the sample agent's mistakes")
	flag.Parse()
	a, err := exampleagent.New(context.Background(), *fixed)
	if err != nil {
		log.Fatal(err)
	}
	s := a.MCPServer()
	if *addr == "" {
		if err := s.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
			log.Fatal(err)
		}
		return
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil))
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(os.Stderr, "Example MCP agent on http://%s/mcp\n", *addr)
	log.Fatal(srv.ListenAndServe())
}
