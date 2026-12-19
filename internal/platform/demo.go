// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"context"
	"fmt"
	"strings"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/demo"
	"github.com/countermark-dev/countermark/internal/model"
)

// The built-in sample, as a platform. `agent: {kind: demo}` in countermark.yaml
// connects to it, so every command can be tried without an account.
//
//	agent:
//	  kind: demo
//	  size: full     # quick or full
//	  fixed: true    # the sample agent without its mistakes
func init() {
	Register(config.KindDemo, "Sample agent", openDemo)
}

func openDemo(ctx context.Context, cfg *config.Config) (*Conn, error) {
	size := demo.Quick
	if cfg.Agent.DataOnly {
		// engine: demo is for trying an agent you built, like the example
		// agents in testdata/, which know the full sample's questions.
		size = demo.Full
	}
	switch strings.ToLower(cfg.Agent.String("size")) {
	case "":
	case "quick":
		size = demo.Quick
	case "full":
		size = demo.Full
	default:
		return nil, fmt.Errorf("agent.size is %q. Use quick or full", cfg.Agent.String("size"))
	}
	fixed := strings.EqualFold(cfg.Agent.String("fixed"), "true")
	eng := demo.NewEngine()
	return &Conn{
		Label: "Fabric data agent (sample)", Engine: eng, ComputedBy: demo.ComputedBy, Sources: demo.Sources(size),
		Now: demo.Clock, Currency: "$",
		Options: func(o *model.GenOptions) {
			d := demo.Options(size)
			o.Plan, o.Now = d.Plan, d.Now
			if cfg.Agent.DataOnly {
				o.Seed, o.Phrasings = d.Seed, d.Phrasings
			}
		},
		Agent: func(ctx context.Context, tests []model.Test) (model.AgentClient, error) {
			return demo.NewAgent(tests, demo.Plan(tests, size.Mistakes, demo.Headline), fixed), nil
		},
		Explain: demo.Explainer(),
		Doctor: func(ctx context.Context) []Check {
			return []Check{
				{Name: "Sample agent reachable", OK: true, Detail: "built in"},
				{Name: "Sample model readable", OK: true, Detail: fmt.Sprintf("%d measures", len(demo.Catalog().Measures))},
				{Name: "Sample engine answers queries", OK: true},
			}
		},
	}, nil
}
