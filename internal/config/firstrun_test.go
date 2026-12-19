// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package config

import (
	"errors"
	"strings"
	"testing"
)

// TestFirstRunMistakes: the config mistakes a new user makes get a plain
// message and a fix.
func TestFirstRunMistakes(t *testing.T) {
	base := "version: 1\nagent:\n  kind: foundry\n  name: a\n  endpoint: https://r.services.ai.azure.com/api/projects/p\n"
	for in, want := range map[string]string{
		base + "auth:\n  tennant: 72f988bf-86f1-41af-91ab-2d7cd011db47\n": "did you mean auth.tenant?",
		base + "auth:\n  colour: blue\n":                                  "auth.colour isn't a setting",
		base + "  endpiont: x\n":                                          "did you mean agent.endpoint?",
		base + "run:\n  concurrency: lots\n":                              `"lots" should be a number`,
		"version: 1\nagent: foundry\n":                                    `"foundry" should be a block of settings`,
		"version: 1\nagent:\n\tkind: foundry\n":                           "YAML doesn't allow tabs",
		"version: 1\nagent:\n  kind: foundy\n  name: a\n":                 "did you mean foundry?",
		"version: 1\nagent:\n  name: a\n":                                 "http, mcp",
	} {
		_, err := Parse([]byte(in))
		if err == nil {
			t.Errorf("%q: no error", in)
			continue
		}
		var ce *Error
		errors.As(err, &ce)
		got := err.Error()
		if ce != nil {
			got = ce.What + " | " + ce.Fix
		}
		if !strings.Contains(got, want) {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	// An agent you built can have settings of its own.
	if _, err := Parse([]byte("version: 1\nagent:\n  kind: http\n  url: http://x/ask\n  my_own_thing: 1\nsources: [{file: q.csv}]\n")); err != nil {
		t.Errorf("own agent setting refused: %v", err)
	}
}

func TestMissingConfigNamesThePath(t *testing.T) {
	_, err := Load("nope.yaml")
	var ce *Error
	if !errors.As(err, &ce) || !strings.Contains(ce.Fix, "--config nope.yaml") {
		t.Fatalf("got %v", err)
	}
}
