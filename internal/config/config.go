// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package config loads, checks and fills in defaults for countermark.yaml.
package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/countermark-dev/countermark/internal/fsx"
	"github.com/countermark-dev/countermark/internal/model"
	"github.com/countermark-dev/countermark/internal/score"
)

// DefaultPath is where Countermark looks for its config.
const DefaultPath = "countermark.yaml"

// Schema is the JSON schema for countermark.yaml, for editors.
//
//go:embed schema.json
var Schema []byte

// Agent kinds.
const (
	KindFabric = "fabric"
	KindGenie  = "genie"
	KindCortex = "cortex"
	// KindCortexAgent is a Snowflake Cortex Agent object. cortex is Cortex Analyst.
	KindCortexAgent = "cortex-agent"
	KindHTTP        = "http"
	KindMCP         = "mcp"
	KindFoundry     = "foundry"
	KindDemo        = "demo"
)

// Kinds lists every agent kind in the order people see them.
var Kinds = []string{KindFabric, KindGenie, KindCortex, KindCortexAgent, KindFoundry, KindHTTP, KindMCP, KindDemo}

// Config is countermark.yaml.
type Config struct {
	Version int                       `yaml:"version"`
	Agent   Agent                     `yaml:"agent"`
	Sources []Source                  `yaml:"sources,omitempty"`
	Engine  map[string]map[string]any `yaml:"engine,omitempty"`
	Auth    Auth                      `yaml:"auth,omitempty"`
	Gen     Gen                       `yaml:"gen,omitempty"`
	Score   Score                     `yaml:"score,omitempty"`
	Run     Run                       `yaml:"run,omitempty"`
	Report  Report                    `yaml:"report,omitempty"`

	path string
}

// Agent says which agent is tested. Fields beyond kind and name depend on the kind.
type Agent struct {
	Kind      string         `yaml:"kind"`
	Name      string         `yaml:"name,omitempty"`
	Workspace string         `yaml:"workspace,omitempty"`
	Settings  map[string]any `yaml:",inline"`
	// DataOnly is set when the platform is opened only to work out right
	// answers for another agent (an engine: entry). It's never in the file.
	DataOnly bool `yaml:"-"`
}

// Source is "auto" or a map with one key, like `file: tests/questions.xlsx`.
type Source struct {
	Auto     bool
	Kind     string // "file", "model", "examples", "tables", ...
	Value    any
	Settings map[string]any
	line     int
}

// UnmarshalYAML reads "auto" or a one-key map.
func (s *Source) UnmarshalYAML(n *yaml.Node) error {
	s.line = n.Line
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value != "auto" {
			return lineErr(n.Line, fmt.Sprintf("source %q isn't known", n.Value), "use auto, or a map like `- file: tests/questions.xlsx`")
		}
		s.Auto = true
		return nil
	case yaml.MappingNode:
		var m map[string]any
		if err := n.Decode(&m); err != nil {
			return err
		}
		// report comes first: a report source also has model: and workspace: keys.
		for _, k := range []string{"report", "file", "model", "examples", "tables", "metric_view", "semantic_view", "verified_queries", "space", "dashboard"} {
			if v, ok := m[k]; ok {
				s.Kind, s.Value = k, v
				delete(m, k)
				s.Settings = m
				return nil
			}
		}
		return lineErr(n.Line, "this source has no kind", "start it with file:, model:, examples:, tables: or report:")
	}
	return lineErr(n.Line, "a source must be auto or a map", "see https://countermark.sh/docs/sources")
}

// MarshalYAML writes the short form back.
func (s Source) MarshalYAML() (any, error) {
	if s.Auto {
		return "auto", nil
	}
	m := map[string]any{s.Kind: s.Value}
	for k, v := range s.Settings {
		m[k] = v
	}
	return m, nil
}

// File returns the path for a file source.
func (s Source) File() string {
	if s.Kind != "file" {
		return ""
	}
	v, _ := s.Value.(string)
	return v
}

// Auth is how to sign in.
type Auth struct {
	Method   string         `yaml:"method,omitempty"` // user | service-principal | keypair | token | oauth | env | azure-cli | databricks-cli
	Settings map[string]any `yaml:",inline"`
}

// Gen controls question writing.
type Gen struct {
	Max       int    `yaml:"max,omitempty"`
	Phrasings int    `yaml:"phrasings,omitempty"`
	Seed      *int64 `yaml:"seed,omitempty"`
	Tests     string `yaml:"tests,omitempty"`
	// HistoryMax is the most questions gen --from-history takes from
	// query history: 40.
	HistoryMax int `yaml:"history_max,omitempty"`
}

// Score controls scoring.
type Score struct {
	HeadlineGrades []model.Grade `yaml:"headline_grades,omitempty"`
	Tolerance      string        `yaml:"tolerance,omitempty"`
	Gate           int           `yaml:"gate,omitempty"`
	// MinConsistency fails the run when the flip rate (the percent of
	// questions whose runs gave different answers) is above it. Only with
	// run.repeat above 1. Unset means no check; 0 allows no flips.
	MinConsistency *int `yaml:"min_consistency,omitempty"`
	// FailOnAmbiguous fails the run when an answer matches another
	// definition of a measure (the ambiguous outcome) rather than the one
	// in countermark.yaml.
	FailOnAmbiguous bool `yaml:"fail_on_ambiguous,omitempty"`
	// FailOnPhrasing fails the run when any question is phrasing-sensitive:
	// another phrasing of it got a different answer. Only with
	// run.phrasings above 0.
	FailOnPhrasing bool `yaml:"fail_on_phrasing,omitempty"`
}

// Run controls asking.
type Run struct {
	Concurrency int      `yaml:"concurrency,omitempty"`
	Timeout     Duration `yaml:"timeout,omitempty"`
	Retries     int      `yaml:"retries,omitempty"`
	// TimeoutIsDefault is true when run.timeout wasn't set, so a platform
	// whose agents are slower can use a longer one.
	TimeoutIsDefault bool `yaml:"-"`
	// RatePerMinute caps questions per minute. 0 uses the platform's default.
	RatePerMinute int `yaml:"rate_per_minute,omitempty"`
	// Repeat asks each question this many times, 1 to 5. A question passes
	// only when every run is right.
	Repeat int `yaml:"repeat,omitempty"`
	// Phrasings also asks up to this many of each test's other phrasings,
	// once each, and reports questions whose phrasings got different
	// answers. 0, the default, asks only the main question.
	Phrasings int `yaml:"phrasings,omitempty"`
}

// Report says where reports go.
type Report struct {
	Out   string `yaml:"out,omitempty"`
	Badge string `yaml:"badge,omitempty"`
	// Credit puts a small "Tested with Countermark" link at the bottom of the
	// HTML report and the pull request comment. On unless set to false.
	Credit *bool `yaml:"credit,omitempty"`
}

// ShowCredit reports whether the "Tested with Countermark" link is on.
func (r Report) ShowCredit() bool { return r.Credit == nil || *r.Credit }

// Duration reads "60s", "2m" or a number of seconds.
type Duration struct{ time.Duration }

// UnmarshalYAML reads a duration.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if v, err := strconv.Atoi(n.Value); err == nil {
		d.Duration = time.Duration(v) * time.Second
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return lineErr(n.Line, fmt.Sprintf("%q isn't a duration", n.Value), "write it like 60s or 2m")
	}
	d.Duration = v
	return nil
}

// MarshalYAML writes "60s".
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// IsZero lets omitempty drop it.
func (d Duration) IsZero() bool { return d.Duration == 0 }

// Error is a problem with the config, in the three-line format.
type Error struct {
	Path string
	Line int
	What string
	Fix  string
}

func (e *Error) Error() string {
	where := e.Path
	if e.Line > 0 {
		where = fmt.Sprintf("%s line %d", e.Path, e.Line)
	}
	return fmt.Sprintf("%s: %s", where, e.What)
}

func lineErr(line int, what, fix string) error { return &Error{Line: line, What: what, Fix: fix} }

// userKinds are the agent kinds people can test: all but the sample.
func userKinds() []string {
	var out []string
	for _, k := range Kinds {
		if k != KindDemo {
			out = append(out, k)
		}
	}
	return out
}

// ErrNotFound means there's no config file.
var ErrNotFound = errors.New("no countermark.yaml")

// Load reads, expands and checks a config file, then fills in defaults.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		fix := "create one: countermark init"
		if path != DefaultPath {
			fix = "create it: countermark init --config " + path + ", or check the path in --config"
		}
		return nil, &Error{Path: path, What: "there's no config file here", Fix: fix}
	}
	if err != nil {
		return nil, &Error{Path: path, What: err.Error(), Fix: "check the file can be read"}
	}
	c, err := Parse(b)
	if err != nil {
		var ce *Error
		if errors.As(err, &ce) {
			ce.Path = path
			return nil, ce
		}
		return nil, &Error{Path: path, What: err.Error(), Fix: "see https://countermark.sh/docs/config"}
	}
	c.path = path
	return c, nil
}

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Parse reads config from bytes. ${ENV} references are left as they are:
// they're expanded only when a value is used, so secrets never end up in
// memory dumps of the config or in error messages.
func Parse(b []byte) (*Config, error) {
	var c Config
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, friendlyYAML(err)
	}
	c.Defaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return &c, nil
}

var yamlLine = regexp.MustCompile(`line (\d+): (.*)`)

// yamlType matches yaml.v3's "cannot unmarshal !!str `lots` into int".
var yamlType = regexp.MustCompile("cannot unmarshal !!\\w+ `([^`]*)` into (\\S+)")

// typeWords says a Go type the way a person would.
func typeWords(t string) string {
	switch {
	case strings.HasPrefix(t, "int"), strings.HasPrefix(t, "uint"), strings.HasPrefix(t, "float"):
		return "a number"
	case t == "bool":
		return "true or false"
	case t == "config.Duration":
		return "a time like 90s or 3m"
	case strings.HasPrefix(t, "[]"):
		return "a list"
	case strings.HasPrefix(t, "config."), strings.HasPrefix(t, "map["):
		return "a block of settings, with each one on its own line below it"
	}
	return "a different kind of value"
}

func friendlyYAML(err error) error {
	var ce *Error
	if errors.As(err, &ce) {
		return ce
	}
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		n, _ := strconv.Atoi(m[1])
		what := m[2]
		if strings.Contains(what, "not found in type") {
			field := strings.Fields(what)[1]
			return lineErr(n, fmt.Sprintf("%s isn't a setting Countermark knows", field), "check the spelling against https://countermark.sh/docs/config")
		}
		if m := yamlType.FindStringSubmatch(what); m != nil {
			return lineErr(n, fmt.Sprintf("%q should be %s", m[1], typeWords(m[2])), "check the value at that line against https://countermark.sh/docs/config")
		}
		if strings.Contains(what, "found character that cannot start any token") || strings.Contains(what, "found a tab character") {
			return lineErr(n, "YAML doesn't allow tabs", "indent with spaces instead of tabs")
		}
		return lineErr(n, what, "check the YAML at that line")
	}
	if strings.Contains(msg, "EOF") {
		return lineErr(0, "the file is empty", "create one: countermark init")
	}
	return lineErr(0, msg, "see https://countermark.sh/docs/config")
}

// Defaults fills in every setting that's missing.
func (c *Config) Defaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	if len(c.Sources) == 0 {
		c.Sources = []Source{{Auto: true}}
	}
	if c.Gen.Max == 0 {
		c.Gen.Max = 200
	}
	if c.Gen.Phrasings == 0 {
		c.Gen.Phrasings = 3
	}
	if c.Gen.Seed == nil {
		s := int64(7)
		c.Gen.Seed = &s
	}
	if c.Gen.Tests == "" {
		c.Gen.Tests = "tests/countermark.tests.yaml"
	}
	if c.Gen.HistoryMax == 0 {
		c.Gen.HistoryMax = 40
	}
	if len(c.Score.HeadlineGrades) == 0 {
		c.Score.HeadlineGrades = []model.Grade{model.GradeA, model.GradeB}
	}
	if c.Score.Tolerance == "" {
		c.Score.Tolerance = "0.5%"
	}
	if c.Run.Concurrency == 0 {
		c.Run.Concurrency = 4
	}
	if c.Run.Timeout.Duration == 0 {
		c.Run.Timeout.Duration = 60 * time.Second
		c.Run.TimeoutIsDefault = true
	}
	if c.Run.Retries == 0 {
		c.Run.Retries = 5
	}
	if c.Run.Repeat == 0 {
		c.Run.Repeat = 1
	}
	if c.Report.Out == "" {
		c.Report.Out = "./countermark-report.html"
	}
	if c.Report.Badge == "" {
		c.Report.Badge = "./countermark-badge.svg"
	}
	if c.Auth.Method == "" {
		c.Auth.Method = "user"
	}
}

// Validate checks values, with a fix for each problem.
// authKeys are every setting Countermark reads under auth:.
var authKeys = []string{"tenant", "tenant_id", "client_id", "client_secret", "certificate", "certificate_password",
	"token", "user", "username", "account", "private_key", "private_key_file", "private_key_path",
	"private_key_passphrase", "passphrase", "profile", "password", "token_env", "sql_token_env", "kusto_token_env", "token_env_by_source"}

// agentKeys are the settings read under agent:, for some kind of agent.
var agentKeys = []string{"kind", "name", "workspace", "endpoint", "application", "version", "protocol", "body", "answer",
	"query", "dialect", "stream", "url", "method", "headers", "server", "command", "env", "tool", "argument", "arguments",
	"account", "warehouse", "role", "space", "discovery", "measures", "fiscal_start_month", "impersonate", "model_file",
	"agent", "fixed", "size", "max", "currency"}

// closest is the known key within two edits of k, or "".
func closest(k string, known []string) string {
	best, bestD := "", 3
	for _, w := range known {
		if d := editDistance(k, w); d < bestD {
			best, bestD = w, d
		}
	}
	return best
}

func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func contains(list []string, k string) bool {
	for _, w := range list {
		if w == k {
			return true
		}
	}
	return false
}

// unknownKeys catches misspelt settings under auth: (which are all known)
// and under agent: (only when they're close to a known one, since agents
// you built can take settings of their own).
func (c *Config) unknownKeys() error {
	for k := range c.Auth.Settings {
		if contains(authKeys, k) {
			continue
		}
		fix := "check the spelling against https://countermark.sh/docs/config"
		if w := closest(k, append(authKeys, "method")); w != "" {
			fix = "did you mean auth." + w + "?"
		}
		return lineErr(0, "auth."+k+" isn't a setting Countermark knows", fix)
	}
	for k := range c.Agent.Settings {
		if contains(agentKeys, k) {
			continue
		}
		if w := closest(k, agentKeys); w != "" && len(k) > 3 {
			return lineErr(0, "agent."+k+" isn't a setting Countermark knows", "did you mean agent."+w+"?")
		}
	}
	return nil
}

func (c *Config) Validate() error {
	if err := c.unknownKeys(); err != nil {
		return err
	}
	if c.Version != 1 {
		return lineErr(0, fmt.Sprintf("version %d isn't supported by this Countermark", c.Version), "set version: 1, or update: countermark self-update")
	}
	if c.Agent.Kind == "" {
		return lineErr(0, "agent.kind is missing", "set it to one of: "+strings.Join(userKinds(), ", "))
	}
	known := false
	for _, k := range Kinds {
		if c.Agent.Kind == k {
			known = true
		}
	}
	if !known {
		fix := "use one of: " + strings.Join(userKinds(), ", ")
		if w := closest(c.Agent.Kind, userKinds()); w != "" {
			fix = "did you mean " + w + "? The kinds are: " + strings.Join(userKinds(), ", ")
		}
		return lineErr(0, fmt.Sprintf("agent kind %q isn't one Countermark knows", c.Agent.Kind), fix)
	}
	if c.Gen.Max < 1 || c.Gen.Max > 5000 {
		return lineErr(0, fmt.Sprintf("gen.max is %d", c.Gen.Max), "use a number from 1 to 5000")
	}
	if c.Gen.Phrasings < 1 || c.Gen.Phrasings > 3 {
		return lineErr(0, fmt.Sprintf("gen.phrasings is %d", c.Gen.Phrasings), "use 1, 2 or 3")
	}
	if c.Gen.HistoryMax < 1 || c.Gen.HistoryMax > 1000 {
		return lineErr(0, fmt.Sprintf("gen.history_max is %d", c.Gen.HistoryMax), "use a number from 1 to 1000")
	}
	for _, g := range c.Score.HeadlineGrades {
		if !g.Valid() {
			return lineErr(0, fmt.Sprintf("score.headline_grades has %q", g), "use A, B or C")
		}
	}
	if _, err := score.ParseTolerance(c.Score.Tolerance); err != nil {
		return lineErr(0, err.Error(), "write it like 0.5% (relative) or 2 (absolute)")
	}
	if c.Score.Gate < 0 || c.Score.Gate > 100 {
		return lineErr(0, fmt.Sprintf("score.gate is %d", c.Score.Gate), "use a number from 0 to 100")
	}
	if c.Run.Repeat < 1 || c.Run.Repeat > score.MaxRepeat {
		return lineErr(0, fmt.Sprintf("run.repeat is %d", c.Run.Repeat), fmt.Sprintf("use a number from 1 to %d", score.MaxRepeat))
	}
	if c.Run.Phrasings < 0 || c.Run.Phrasings > score.MaxPhrasings {
		return lineErr(0, fmt.Sprintf("run.phrasings is %d", c.Run.Phrasings), fmt.Sprintf("use a number from 0 to %d", score.MaxPhrasings))
	}
	if m := c.Score.MinConsistency; m != nil && (*m < 0 || *m > 100) {
		return lineErr(0, fmt.Sprintf("score.min_consistency is %d", *m), "use a percent from 0 to 100")
	}
	if c.Run.Concurrency < 1 || c.Run.Concurrency > 64 {
		return lineErr(0, fmt.Sprintf("run.concurrency is %d", c.Run.Concurrency), "use a number from 1 to 64")
	}
	switch c.Auth.Method {
	case "user", "service-principal", "keypair", "token", "oauth", "env", "azure-cli", "databricks-cli", "password", "google":
	default:
		return lineErr(0, fmt.Sprintf("auth.method %q isn't known", c.Auth.Method), "use user, service-principal, keypair, token, oauth, env, azure-cli, databricks-cli, password or google")
	}
	if err := tokenEnvValues(c); err != nil {
		return err
	}
	for _, s := range c.Sources {
		if s.Kind == "file" && s.File() == "" {
			return lineErr(s.line, "a file source needs a path", "write it like `- file: tests/questions.xlsx`")
		}
	}
	if err := noSecrets(c); err != nil {
		return err
	}
	return nil
}

// tokenEnvValues refuses a token written where auth.method token wants the
// name of the environment variable that holds it.
func tokenEnvValues(c *Config) error {
	isToken := func(v string) bool {
		v = strings.TrimSpace(v)
		if len(v) > 7 && strings.EqualFold(v[:7], "bearer ") {
			v = strings.TrimSpace(v[7:])
		}
		return strings.HasPrefix(v, "eyJ") && strings.Count(v, ".") == 2
	}
	refuse := func(setting string) error {
		return lineErr(0, setting+" holds a token, not the name of an environment variable",
			"put the token in an environment variable and write the variable's name, like token_env: CM_TOKEN")
	}
	check := func(path string, m map[string]any) error {
		for _, k := range []string{"token_env", "sql_token_env", "kusto_token_env"} {
			if v, ok := m[k].(string); ok && isToken(v) {
				return refuse(path + k)
			}
		}
		// token_env_by_source maps a source's name to a variable's name.
		if by, ok := m["token_env_by_source"].(map[string]any); ok {
			for src, v := range by {
				if s, ok := v.(string); ok && isToken(s) {
					return refuse(path + "token_env_by_source." + src)
				}
			}
		}
		return nil
	}
	if err := check("auth.", c.Auth.Settings); err != nil {
		return err
	}
	for name, m := range c.Engine {
		if a, ok := m["auth"].(map[string]any); ok {
			if err := check("engine."+name+".auth.", a); err != nil {
				return err
			}
		}
	}
	return nil
}

// secretish finds values that look like a pasted secret rather than a ${ENV} reference.
var secretish = regexp.MustCompile(`(?i)^(bearer\s+\S{20,}|dapi[0-9a-f]{32}|eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]+\.|sk-[A-Za-z0-9]{20,}|ghp_[A-Za-z0-9]{30,}|-----BEGIN)`)

func noSecrets(c *Config) error {
	var walk func(path string, v any) error
	walk = func(path string, v any) error {
		switch t := v.(type) {
		case string:
			// ${NAME} references are how secrets should be written, so they
			// don't count, however long the name.
			if secretish.MatchString(strings.TrimSpace(envRef.ReplaceAllString(t, ""))) {
				return lineErr(0, fmt.Sprintf("%s looks like a secret written into the file", path),
					"put it in an environment variable and write ${NAME} instead")
			}
		case map[string]any:
			for k, vv := range t {
				if err := walk(path+"."+k, vv); err != nil {
					return err
				}
			}
		case []any:
			for i, vv := range t {
				if err := walk(fmt.Sprintf("%s[%d]", path, i), vv); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk("agent", c.Agent.Settings); err != nil {
		return err
	}
	for k, v := range c.Engine {
		if err := walk("engine."+k, v); err != nil {
			return err
		}
	}
	return walk("auth", c.Auth.Settings)
}

// Path is the file the config came from.
func (c *Config) Path() string { return c.path }

// EnvRefs lists, in order, every environment variable that the agent and
// auth settings name with ${NAME}. Engine settings are left out: only gen and
// the refresh of relative tests read them, and they report their own.
func (c *Config) EnvRefs() []string {
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			for _, m := range envRef.FindAllStringSubmatch(t, -1) {
				seen[m[1]] = true
			}
		case map[string]any:
			for _, vv := range t {
				walk(vv)
			}
		case []any:
			for _, vv := range t {
				walk(vv)
			}
		}
	}
	walk(c.Agent.Workspace)
	walk(c.Agent.Settings)
	walk(c.Auth.Settings)
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// MissingEnv lists, in order, the variables from EnvRefs that aren't set.
func (c *Config) MissingEnv() []string {
	var out []string
	for _, k := range c.EnvRefs() {
		if _, ok := os.LookupEnv(k); !ok {
			out = append(out, k)
		}
	}
	return out
}

// Expand replaces ${NAME} with the environment variable NAME. Missing variables are an error.
func Expand(s string) (string, error) {
	var missing []string
	out := envRef.ReplaceAllStringFunc(s, func(m string) string {
		name := envRef.FindStringSubmatch(m)[1]
		v, ok := os.LookupEnv(name)
		if !ok {
			missing = append(missing, name)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("environment variable %s isn't set", strings.Join(missing, ", "))
	}
	return out, nil
}

// String returns a setting of the agent as text.
func (a Agent) String(key string) string {
	v, ok := a.Settings[key]
	if !ok {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case int:
		return strconv.Itoa(t)
	}
	return fmt.Sprint(v)
}

// Tolerance parses score.tolerance.
func (c *Config) Tolerance() score.Tolerance {
	t, err := score.ParseTolerance(c.Score.Tolerance)
	if err != nil {
		return score.DefaultTolerance
	}
	return t
}

// Write saves the config with a short header.
func Write(path string, c *Config) error {
	var buf bytes.Buffer
	buf.WriteString("# Countermark config. Docs: https://countermark.sh/docs/config\n")
	buf.WriteString("# Secrets never go in this file. Use environment variables: ${AGENT_TOKEN}.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(minimal(c)); err != nil {
		return err
	}
	return fsx.WriteAtomic(path, buf.Bytes())
}

// minimal drops settings that equal the defaults, so init writes a short file.
func minimal(c *Config) *Config {
	d := &Config{Agent: c.Agent}
	d.Defaults()
	out := *c
	if out.Gen.Max == d.Gen.Max && out.Gen.Phrasings == d.Gen.Phrasings && out.Gen.Tests == d.Gen.Tests && *out.Gen.Seed == *d.Gen.Seed &&
		out.Gen.HistoryMax == d.Gen.HistoryMax {
		out.Gen = Gen{}
	}
	if out.Run.Concurrency == d.Run.Concurrency && out.Run.Timeout == d.Run.Timeout && out.Run.Retries == d.Run.Retries && out.Run.RatePerMinute == 0 {
		out.Run = Run{}
	}
	if out.Report == d.Report {
		out.Report = Report{}
	}
	if len(out.Score.HeadlineGrades) == 2 && out.Score.Tolerance == d.Score.Tolerance && out.Score.Gate == 0 {
		out.Score = Score{}
	} else if len(out.Score.HeadlineGrades) == 2 && out.Score.Tolerance == d.Score.Tolerance {
		out.Score = Score{Gate: out.Score.Gate}
	}
	if out.Auth.Method == "user" && len(out.Auth.Settings) == 0 {
		out.Auth = Auth{}
	}
	return &out
}

// SetAuthTenant adds or replaces auth.tenant in a config file. The rest of
// the file stays as it was, comments included.
func SetAuthTenant(path, tenant string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return &Error{Path: path, What: err.Error(), Fix: "check the file can be read"}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		var ce *Error
		if errors.As(friendlyYAML(err), &ce) {
			ce.Path = path
			return ce
		}
		return err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return &Error{Path: path, What: "the file has no settings in it", Fix: "start over: countermark init --force"}
	}
	root := doc.Content[0]
	auth := mapValue(root, "auth")
	if auth == nil {
		auth = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "auth"}, auth)
	}
	if auth.Kind != yaml.MappingNode {
		return &Error{Path: path, What: "auth: isn't a block of settings", Fix: "put tenant: <directory ID> on its own line under auth:"}
	}
	val := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: tenant}
	if v := mapValue(auth, "tenant"); v != nil {
		*v = *val
	} else if v := mapValue(auth, "tenant_id"); v != nil {
		*v = *val
	} else {
		auth.Content = append(auth.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tenant"}, val)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	return fsx.WriteAtomic(path, buf.Bytes())
}

// mapValue is the value node for key in a YAML map, or nil.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// AddMeasures adds measures under engine.<engine>.measures and keeps
// everything else in the file as it was. A measure whose name is already
// there is left out: what a person wrote always wins. It returns the names
// added.
func AddMeasures(path, engine string, measures []*yaml.Node) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, &Error{Path: path, What: err.Error(), Fix: "check the file can be read"}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		var ce *Error
		if errors.As(friendlyYAML(err), &ce) {
			ce.Path = path
			return nil, ce
		}
		return nil, err
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, &Error{Path: path, What: "the file has no settings in it", Fix: "start over: countermark init --force"}
	}
	block := func(parent *yaml.Node, key string, kind yaml.Kind) (*yaml.Node, error) {
		v := mapValue(parent, key)
		if v == nil {
			tag := "!!map"
			if kind == yaml.SequenceNode {
				tag = "!!seq"
			}
			v = &yaml.Node{Kind: kind, Tag: tag}
			parent.Content = append(parent.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, v)
		}
		if v.Kind == yaml.ScalarNode && v.Value == "" {
			// engine: { postgres: } leaves the block empty.
			v.Kind, v.Tag, v.Style = kind, "", 0
		}
		if v.Kind != kind {
			return nil, &Error{Path: path, What: key + ": isn't laid out as expected", Fix: "check it against https://countermark.sh/docs/config"}
		}
		return v, nil
	}
	eng, err := block(doc.Content[0], "engine", yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	one, err := block(eng, engine, yaml.MappingNode)
	if err != nil {
		return nil, err
	}
	list, err := block(one, "measures", yaml.SequenceNode)
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, m := range list.Content {
		if n := mapValue(m, "name"); n != nil {
			have[strings.ToLower(n.Value)] = true
		}
	}
	var added []string
	for _, m := range measures {
		n := mapValue(m, "name")
		if n == nil || have[strings.ToLower(n.Value)] {
			continue
		}
		have[strings.ToLower(n.Value)] = true
		list.Content = append(list.Content, m)
		added = append(added, n.Value)
	}
	if len(added) == 0 {
		return nil, nil
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return added, fsx.WriteAtomic(path, buf.Bytes())
}
