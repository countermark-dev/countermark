// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package report

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/countermark-dev/countermark/internal/model"
)

// gateReply is a real Fabric data agent reply from the live test, when the
// CI service principal couldn't read the semantic model.
const gateReply = "I couldn’t retrieve the sales data because access to the underlying artifact was denied. Please grant access to artifact `63acb575-33f9-47b8-b441-104dc2eb0145`."

func TestUnclearReply(t *testing.T) {
	cases := []struct {
		name, in string
		full     bool
		want     string
	}{
		{"real reply, IDs hidden", gateReply, false,
			"I couldn’t retrieve the sales data because access to the underlying artifact was denied. Please grant access to artifact `[id]`."},
		{"full keeps it", gateReply, true, gateReply},
		{"numbers hidden", "Revenue was about $7,302,460.64 in 2024, up 4.5%.", false, "Revenue was about $# in #, up #%."},
		{"hex run hidden", "Run 1a2b3c4d5e failed.", false, "Run [id] failed."},
		{"plain words kept", "I can't find a measure called decade.", false, "I can't find a measure called decade."},
		{"spacing folded", "Line one.\n\n  Line two.", false, "Line one. Line two."},
		{"empty", "", false, ""},
	}
	for _, c := range cases {
		if got := UnclearReply(c.in, c.full); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestUnclearReplyIsCut(t *testing.T) {
	got := UnclearReply(strings.Repeat("word ", 200), false)
	if !strings.HasSuffix(got, "...") || len([]rune(got)) > MaxReply+3 {
		t.Errorf("not cut to %d characters: %d", MaxReply, len([]rune(got)))
	}
}

// unclearRun is a run whose only answer was unclear, with the real reply.
func unclearRun(t *testing.T) *model.Run {
	t.Helper()
	r := fullDemo(t)
	c := *r
	c.Tests = nil
	c.Results = nil
	for _, test := range r.Tests {
		if test.Status != model.StatusActive {
			continue
		}
		for _, res := range r.Results {
			if res.TestID == test.ID {
				res.Verdict, res.Reply, res.Got, res.GotText = model.Unclear, gateReply, model.Answer{}, ""
				c.Tests, c.Results = []model.Test{test}, []model.Result{res}
				return &c
			}
		}
	}
	t.Fatal("no answered test in the demo run")
	return nil
}

func TestReportsKeepUnclearReplies(t *testing.T) {
	for _, full := range []bool{false, true} {
		in := Input{Run: unclearRun(t), Currency: "$", Sample: true, FullReplies: full}
		want := UnclearReply(gateReply, full)

		var j bytes.Buffer
		if err := Write(&j, JSON, in); err != nil {
			t.Fatal(err)
		}
		var rep JSONReport
		if err := json.Unmarshal(j.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		if len(rep.Tests) != 1 || rep.Tests[0].Verdict != "unclear" || rep.Tests[0].Reply != want {
			t.Errorf("full=%v: JSON test = %+v, want reply %q", full, rep.Tests, want)
		}
		if !full && strings.Contains(j.String(), "63acb575") {
			t.Error("the redacted JSON report has the artifact ID")
		}

		var h bytes.Buffer
		if err := Write(&h, HTML, in); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(h.String(), "access to the underlying artifact was denied") {
			t.Errorf("full=%v: the HTML report doesn't show the reply", full)
		}

		var x bytes.Buffer
		if err := Write(&x, JUnit, in); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(x.String(), "Agent said: ") {
			t.Errorf("full=%v: JUnit doesn't show the reply", full)
		}
	}
}
