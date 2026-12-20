// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package platform connects a config to the agent, engine and sources of one platform.
package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/history"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/netx"
	"github.com/countermark-dev/countermark/internal/score"
)

// Check is one doctor line.
type Check struct {
	Name    string
	OK      bool
	Warn    bool
	Detail  string
	Why     string
	Fix     string
	Command string
	Note    string
	// Code is set on a failed check: "auth", "permission", "unreachable", "config".
	Code string
}

// ErrText is an error as a check shows it. With --debug it also shows the
// raw error under a plain one, such as the network error under "The
// connection to Foundry was cut off."
func ErrText(err error) string {
	if DebugLog != nil {
		if s := fmt.Sprintf("%+v", err); s != err.Error() {
			return s
		}
	}
	return err.Error()
}

// problemCheck fills a failed check from a problem said in plain words
// (see netx.Problem): its Detail, Fix and Code. It reports false, and
// leaves c alone, when err holds no such problem.
func problemCheck(c *Check, err error) bool {
	var p *netx.Problem
	if !errors.As(err, &p) {
		return false
	}
	c.OK, c.Detail, c.Fix, c.Code = false, p.What, p.Fix, problemCode(p)
	if DebugLog != nil && p.Err != nil {
		c.Detail += " (" + fmt.Sprintf("%+v", p.Err) + ")"
	}
	return true
}

// signInNetCheck is problemCheck for a failed sign-in, whose errors don't
// say network problems plainly: so a sign-in that can't reach the server
// isn't taken for a wrong password or an expired token.
func signInNetCheck(c *Check, err error) bool {
	p := netx.Explain(err, netx.Target{})
	if p == nil || !p.Network() || p.Kind == netx.TimedOut {
		return false
	}
	return problemCheck(c, p)
}

func problemCode(p *netx.Problem) string {
	switch p.Kind {
	case netx.Denied:
		return "auth"
	case netx.NotFound, netx.NotService, netx.WebPage, netx.Unreadable, netx.NoCommand:
		return "config"
	}
	return "unreachable"
}

// Conn is a connected platform.
type Conn struct {
	Kind       string
	Label      string // "Fabric data agent"
	Engine     model.QueryEngine
	ComputedBy string
	Sources    []model.TruthSource
	// LoadSources finds the sources when that needs the network. When set,
	// it's used instead of Sources.
	LoadSources func(ctx context.Context) ([]model.TruthSource, error)
	// Now is the clock for relative questions like "last quarter". Zero means time.Now.
	Now      time.Time
	Currency string
	Sampler  func(ctx context.Context, cat *model.Catalog) (map[string][]string, error)
	// Agent returns the client for the agent. tests is what will be asked.
	Agent func(ctx context.Context, tests []model.Test) (model.AgentClient, error)
	// Explain labels failure causes; nil leaves them unknown.
	Explain func(t model.Test, r model.Result) score.Cause
	// Doctor checks every connection and permission.
	Doctor func(ctx context.Context) []Check
	// Options adds platform defaults to gen options, like a fixed seed or plan.
	Options func(o *model.GenOptions)
	// AskNote, when set, says the agent may bill for each question. run
	// prints it with the number of questions, and asks to go on in a terminal.
	AskNote string
	// LeftBehind, when set, says what the run left in the platform that
	// Countermark couldn't remove. run prints it at the end; empty means
	// nothing was left.
	LeftBehind func() string
	// MinInterval is the smallest gap between questions the platform allows.
	MinInterval time.Duration
	// Timeout is the time to wait for one answer when run.timeout isn't set,
	// for platforms whose agents take longer than the general default.
	Timeout time.Duration
	Close   func() error
	// Discovery reads the database for countermark discover. Nil where
	// discovery doesn't work: it needs a database Countermark reads directly.
	Discovery *Discovery
	// History reads the queries people ran, for gen --from-history. Nil
	// where there's no history to read, or no measures to match it to.
	History *History
}

// History is what gen --from-history needs from a connection: the
// engine's query history and the measures it's matched to. Any engine can
// give one by handing over a history.Source.
type History struct {
	Label    string // "Postgres"
	Source   history.Source
	Measures []history.Measure
	// Note says what this engine's history can't give, from history.NoteFor.
	Note string
}

// Discovery is what countermark discover needs from a connection.
type Discovery struct {
	// Engine is the engine: key the measures go under, like postgres.
	Engine string
	Label  string // "Postgres"
	Read   dbread.Reader
	Run    dbread.Exec
	D      dbread.Dialect
	// Measures are the measures already in countermark.yaml, which win.
	Measures []sqlm.Measure
	// Session, when set, keeps one connection open for the many small
	// queries discovery sends, until the func it returns is called. If it
	// fails, each query opens its own.
	Session func(ctx context.Context) (func(), error)
	// Prober, when set, makes the prober in place of a SQL one over D and
	// Run, and proposals are worked out with SQL's quoting. KQL sets it.
	Prober func() discover.Prober
	// Finish, when set, rewrites the proposals for the source before they
	// are shown: KQL writes them in KQL.
	Finish func(*discover.Result)
}

// TruthSources returns the sources, loading them if needed.
func (c *Conn) TruthSources(ctx context.Context) ([]model.TruthSource, error) {
	if c.LoadSources != nil {
		return c.LoadSources(ctx)
	}
	return c.Sources, nil
}

// Opener connects to a platform.
type Opener func(ctx context.Context, cfg *config.Config) (*Conn, error)

type entry struct {
	label string
	open  Opener
}

var registry = map[string]entry{}

// DebugLog receives every HTTP request and answer when set (with secrets
// taken out). The CLI sets it for --debug.
var DebugLog io.Writer

// DebugFull keeps bodies in the debug log. Off, it has only their shape.
var DebugFull bool

// Register adds a platform. Each platform file calls it from init.
func Register(kind, label string, open Opener) { registry[kind] = entry{label, open} }

// Kinds lists the registered platform kinds, sorted.
func Kinds() []string {
	var out []string
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Label is the name people know a kind by.
func Label(kind string) string {
	if e, ok := registry[kind]; ok {
		return e.label
	}
	return kind
}

// NotSupported is returned for an agent kind this build can't connect to.
type NotSupported struct{ Kind string }

func (e *NotSupported) Error() string {
	return fmt.Sprintf("this build can't connect to %q agents yet. It supports: %s", e.Kind, strings.Join(Kinds(), ", "))
}

// Open connects to the platform in the config.
func Open(ctx context.Context, cfg *config.Config) (*Conn, error) {
	e, ok := registry[cfg.Agent.Kind]
	if !ok {
		return nil, &NotSupported{cfg.Agent.Kind}
	}
	c, err := e.open(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if c.Kind == "" {
		c.Kind = cfg.Agent.Kind
	}
	if c.Label == "" {
		c.Label = e.label
	}
	if c.Close == nil {
		c.Close = func() error { return nil }
	}
	return c, nil
}
