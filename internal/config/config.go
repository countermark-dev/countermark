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
		for _, k := range []string{"file", "model", "examples", "tables", "metric_view", "semantic_view", "verified_queries", "space"} {
			if v, ok := m[k]; ok {
				s.Kind, s.Value = k, v
				delete(m, k)
				s.Settings = m
				return nil
			}
		}
		return lineErr(n.Line, "this source has no kind", "start it with file:, model:, examples: or tables:")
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
}

// Score controls scoring.
type Score struct {
	HeadlineGrades []model.Grade `yaml:"headline_grades,omitempty"`
	Tolerance      string        `yaml:"tolerance,omitempty"`
	Gate           int           `yaml:"gate,omitempty"`
}

// Run controls asking.
type Run struct {
	Concurrency int      `yaml:"concurrency,omitempty"`
	Timeout     Duration `yaml:"timeout,omitempty"`
	Retries     int      `yaml:"retries,omitempty"`
	// RatePerMinute caps questions per minute. 0 uses the platform's default.
	RatePerMinute int `yaml:"rate_per_minute,omitempty"`
}

// Report says where reports go.
type Report struct {
	Out   string `yaml:"out,omitempty"`
	Badge string `yaml:"badge,omitempty"`
}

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

// ErrNotFound means there's no config file.
var ErrNotFound = errors.New("no countermark.yaml")

// Load reads, expands and checks a config file, then fills in defaults.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &Error{Path: path, What: "there's no config file here", Fix: "create one: countermark init"}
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
	}
	if c.Run.Retries == 0 {
		c.Run.Retries = 5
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
func (c *Config) Validate() error {
	if c.Version != 1 {
		return lineErr(0, fmt.Sprintf("version %d isn't supported by this Countermark", c.Version), "set version: 1, or update: countermark self-update")
	}
	if c.Agent.Kind == "" {
		return lineErr(0, "agent.kind is missing", "set it to one of: "+strings.Join(Kinds[:5], ", "))
	}
	known := false
	for _, k := range Kinds {
		if c.Agent.Kind == k {
			known = true
		}
	}
	if !known {
		return lineErr(0, fmt.Sprintf("agent kind %q isn't one Countermark knows", c.Agent.Kind), "use one of: "+strings.Join(Kinds[:5], ", "))
	}
	if c.Gen.Max < 1 || c.Gen.Max > 5000 {
		return lineErr(0, fmt.Sprintf("gen.max is %d", c.Gen.Max), "use a number from 1 to 5000")
	}
	if c.Gen.Phrasings < 1 || c.Gen.Phrasings > 3 {
		return lineErr(0, fmt.Sprintf("gen.phrasings is %d", c.Gen.Phrasings), "use 1, 2 or 3")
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
	if c.Run.Concurrency < 1 || c.Run.Concurrency > 64 {
		return lineErr(0, fmt.Sprintf("run.concurrency is %d", c.Run.Concurrency), "use a number from 1 to 64")
	}
	switch c.Auth.Method {
	case "user", "service-principal", "keypair", "token", "oauth", "env", "azure-cli", "databricks-cli":
	default:
		return lineErr(0, fmt.Sprintf("auth.method %q isn't known", c.Auth.Method), "use user, service-principal, keypair, token, oauth, env, azure-cli or databricks-cli")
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

// MissingEnv lists, in order, the environment variables that the agent and
// auth settings name with ${NAME} but that aren't set. Engine settings are
// left out: only gen and the refresh of relative tests read them, and they
// report their own.
func (c *Config) MissingEnv() []string {
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			for _, m := range envRef.FindAllStringSubmatch(t, -1) {
				if _, ok := os.LookupEnv(m[1]); !ok {
					seen[m[1]] = true
				}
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
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

// minimal drops settings that equal the defaults, so init writes a short file.
func minimal(c *Config) *Config {
	d := &Config{Agent: c.Agent}
	d.Defaults()
	out := *c
	if out.Gen.Max == d.Gen.Max && out.Gen.Phrasings == d.Gen.Phrasings && out.Gen.Tests == d.Gen.Tests && *out.Gen.Seed == *d.Gen.Seed {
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
