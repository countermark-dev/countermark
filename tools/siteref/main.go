// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Command siteref writes the facts the website's reference pages are built
// from: commands and flags, config keys, exit codes, failure causes, the
// usage data event, every message doctor and the other commands can print,
// a full demo run with the badge for its score, every CLI screen from the
// golden tests, the install scripts, and the release stages in the README's
// platform table.
//
// The website copies its output at build time and fails CI when its copy
// differs, so the docs can't drift from the code.
//
//	go run ./tools/siteref -out <dir>
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/countermark-dev/countermark/internal/cli"
	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover/edgecases"
	"github.com/countermark-dev/countermark/internal/report"
	"github.com/countermark-dev/countermark/internal/score"
	"github.com/countermark-dev/countermark/internal/telemetry"
	"github.com/countermark-dev/countermark/internal/ui"
)

func main() {
	out := flag.String("out", "site-reference", "folder to write into")
	root := flag.String("root", ".", "the countermark repo")
	flag.Parse()
	if err := write(*root, *out); err != nil {
		fmt.Fprintln(os.Stderr, "siteref:", err)
		os.Exit(1)
	}
}

type reference struct {
	Commands  []cli.CommandRef `json:"commands"`
	Global    []cli.Flag       `json:"global_flags"`
	ExitCodes []exitCode       `json:"exit_codes"`
	Config    json.RawMessage  `json:"config_schema"`
	Causes    []cause          `json:"causes"`
	Usage     usage            `json:"usage_data"`
	Messages  []message        `json:"messages"`
}

type exitCode struct {
	Code    int    `json:"code"`
	Name    string `json:"name"`
	Meaning string `json:"meaning"`
}

type cause struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Title string `json:"title"`
	Why   string `json:"why"`
	Fix   string `json:"fix"`
}

type usage struct {
	Allowed  []string       `json:"allowed_fields"`
	Endpoint string         `json:"endpoint"`
	Timeout  string         `json:"timeout"`
	Example  map[string]any `json:"example"`
	Bands    []string       `json:"score_bands"`
}

func write(root, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	var ref reference
	ref.Commands, ref.Global = cli.Reference()
	var err error
	if ref.ExitCodes, err = exitCodes(filepath.Join(root, "internal", "cli", "app.go")); err != nil {
		return err
	}
	ref.Config = json.RawMessage(config.Schema)
	ref.Causes = causes()
	ref.Usage = usageData()
	if ref.Messages, err = messages(filepath.Join(root, "internal")); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(out, "reference.json"), ref); err != nil {
		return err
	}
	rows, err := readmePlatforms(filepath.Join(root, "README.md"))
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(out, "readme-platforms.json"), rows); err != nil {
		return err
	}
	cases, err := edgecases.Load(filepath.Join(root, "testdata", "edge-cases"))
	if err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(out, "edge-cases.json"), edgeCaseRows(cases)); err != nil {
		return err
	}
	if err := demoRun(out); err != nil {
		return fmt.Errorf("demo run: %w", err)
	}
	if err := screens(root, out); err != nil {
		return err
	}
	for _, f := range []string{"install.sh", "install.ps1"} {
		b, err := os.ReadFile(filepath.Join(root, "install", f))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, f), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// screens copies the golden files of every CLI screen, in colour and plain,
// for the "Reading the output" page.
func screens(root, out string) error {
	dir := filepath.Join(out, "screens")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	files, err := filepath.Glob(filepath.Join(root, "testdata", "golden", "ui", "*.txt"))
	if err != nil {
		return fmt.Errorf("finding golden screens: %w", err)
	}
	if len(files) == 0 {
		return errors.New("no golden screens found")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.Base(f)), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func writeJSON(path string, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0o644)
}

// exitCodes reads the Exit constants and their comments from app.go.
func exitCodes(path string) ([]exitCode, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var out []exitCode
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			v := s.(*ast.ValueSpec)
			if len(v.Names) != 1 || !strings.HasPrefix(v.Names[0].Name, "Exit") || len(v.Values) != 1 {
				continue
			}
			lit, ok := v.Values[0].(*ast.BasicLit)
			if !ok {
				continue
			}
			n, _ := strconv.Atoi(lit.Value)
			out = append(out, exitCode{Code: n, Name: v.Names[0].Name, Meaning: strings.TrimSpace(v.Comment.Text())})
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no exit codes in %s", path)
	}
	return out, nil
}

// edgeCase is one row of the /docs/edge-cases page.
type edgeCase struct {
	*edgecases.Case
	// Databases lists the databases a discovery case runs on in CI.
	Databases []string `json:"databases,omitempty"`
	// Differs names the databases whose own rules change the right answer.
	Differs []string `json:"differs_on,omitempty"`
}

func edgeCaseRows(cases []*edgecases.Case) []edgeCase {
	out := make([]edgeCase, 0, len(cases))
	for _, c := range cases {
		row := edgeCase{Case: c}
		switch {
		case c.Kind == "discovery" && c.Dialect == "kql":
			// KQL cases run in memory, through the KQL reader and writer.
		case c.Kind == "discovery":
			row.Databases = []string{"Postgres 17", "SQL Server", "DuckDB"}
		}
		for db := range c.Expect.On {
			name := map[string]string{"sqlserver": "SQL Server", "postgres": "Postgres 17", "duckdb": "DuckDB"}[db]
			if name == "" {
				name = db
			}
			row.Differs = append(row.Differs, name)
		}
		sort.Strings(row.Differs)
		out = append(out, row)
	}
	return out
}

func causes() []cause {
	examples := []score.Cause{
		{Key: score.CauseWrongMeasure, Agent: "<measure the agent used>", Right: "<measure the question needs>"},
		{Key: score.CauseFiscal},
		{Key: score.CauseFilterValue, Agent: "<value the agent used>", Right: "<value in the data>"},
		{Key: score.CauseMissedFilter, Right: "<column>"},
		{Key: score.CausePeriod, Agent: "<period answered>", Right: "<period asked>"},
		{Key: score.CauseChangeCount},
		{Key: score.CauseUnits, Agent: "<unit given>", Right: "<unit expected>"},
		{Key: score.CauseDoubleCount},
		{Key: score.CauseRounding},
		{Key: score.CauseFlip, Agent: "<answers>", Right: "<runs>"},
		{Key: score.CauseNoAccess},
		{Key: score.CauseDefinition, Agent: "<definition the agent used>", Right: "<definition the evidence supports>"},
		{Key: score.CauseMisreported, Agent: "<number in the reply>", Right: "<number its query gives>"},
		{Key: score.CauseUnknown},
	}
	var out []cause
	for _, c := range examples {
		why, fix := c.Explain()
		out = append(out, cause{Key: c.Key, Label: c.Label(), Title: c.Long(), Why: why, Fix: fix})
	}
	return out
}

func usageData() usage {
	dir, _ := os.MkdirTemp("", "siteref")
	defer os.RemoveAll(dir)
	c := &telemetry.Client{Version: "0.1.0", Dir: dir, Getenv: func(k string) string {
		if k == "CI" {
			return "true"
		}
		return ""
	}}
	p := c.Payload(telemetry.Event{Command: "run", Platform: "fabric", Tests: 176, ScoreBand: score.Band(81), RunTime: 372 * time.Second, ErrorCode: ""})
	p["api_key"] = "<project key, set in release builds>"
	p["distinct_id"] = "<random install ID>"
	p["properties"].(map[string]any)["install_id"] = "<random install ID>"
	p["properties"].(map[string]any)["os"] = "linux"
	p["properties"].(map[string]any)["arch"] = "amd64"
	return usage{
		Allowed:  append([]string(nil), telemetry.AllowedFields...),
		Endpoint: telemetry.DefaultEndpoint,
		Timeout:  telemetry.Timeout.String(),
		Example:  p,
		Bands:    []string{score.Band(100), score.Band(84), score.Band(69), score.Band(0)},
	}
}

// demoRun runs `countermark demo --full --json` in a scratch folder and
// keeps its JSON. The landing page's numbers come from it.
func demoRun(out string) error {
	dir, err := os.MkdirTemp("", "siteref-demo")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var stdout, stderr bytes.Buffer
	plain := ui.Plain
	app := &cli.App{
		Build:    cli.Build{Version: "0.1.0"},
		Out:      &stdout,
		Err:      &stderr,
		Mode:     &plain,
		CacheDir: dir,
		Getenv: func(k string) string {
			if k == "NO_COLOR" || k == "DO_NOT_TRACK" {
				return "1"
			}
			return ""
		},
	}
	if code := app.Run([]string{"demo", "--full", "--json", "--no-open", "--out", filepath.Join(dir, "report.html")}); code != 0 {
		return fmt.Errorf("exit %d: %s", code, stderr.String())
	}
	var v map[string]any
	if err := json.Unmarshal(stdout.Bytes(), &v); err != nil {
		return err
	}
	delete(v, "duration_seconds") // changes every run
	delete(v, "run_id")           // made from the clock
	if err := writeJSON(filepath.Join(out, "demo-full.json"), v); err != nil {
		return err
	}
	s, ok := v["score"].(float64)
	if !ok {
		return fmt.Errorf("no score in the demo's JSON")
	}
	// The badge `countermark run --badge` writes for this score.
	return os.WriteFile(filepath.Join(out, "badge.svg"), report.Badge(int(s)), 0o644)
}

// A message is one problem the CLI can print: a failed doctor check, a
// config error, or an error with its fix.
type message struct {
	Area  string   `json:"area"`
	File  string   `json:"file"`
	Kind  string   `json:"kind"` // check, config, problem, file
	Title string   `json:"title"`
	What  string   `json:"what,omitempty"`
	Why   []string `json:"why,omitempty"`
	Fix   []string `json:"fix,omitempty"`
}

// Placeholder stands for a value only known when the CLI runs.
const Placeholder = "…"

func messages(root string) ([]message, error) {
	consts, err := stringConsts(root)
	if err != nil {
		return nil, err
	}
	notes, err := constNotes(root)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	var out []message
	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); strings.HasSuffix(n, "test") || n == "exampleagent" || n == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(filepath.Dir(root), path)
		rel = filepath.ToSlash(rel)
		s := scanner{file: f, funcs: funcs(f), consts: consts, notes: notes}
		ast.Inspect(f, func(n ast.Node) bool {
			var m message
			var ok bool
			switch v := n.(type) {
			case *ast.CompositeLit:
				m, ok = s.message(v)
			case *ast.CallExpr:
				m, ok = s.netProblem(v)
			default:
				return true
			}
			if !ok {
				return true
			}
			m.File, m.Area = rel, area(rel)
			key := m.Area + "|" + m.Kind + "|" + m.Title + "|" + m.What + "|" + strings.Join(m.Why, "|") + "|" + strings.Join(m.Fix, "|")
			if !seen[key] {
				seen[key] = true
				out = append(out, m)
			}
			return true
		})
		return nil
	})
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Area != out[j].Area {
			return out[i].Area < out[j].Area
		}
		return out[i].File < out[j].File
	})
	return out, err
}

type scanner struct {
	file   *ast.File
	funcs  map[string]*ast.FuncDecl
	consts map[string]string // "pkg.Name" for every string constant in the tree
	notes  map[string]string // "pkg.Name": the comment after a constant
}

// constNotes collects the comment after each package-level constant, like
// the one after netx.Refused ("nothing is listening at the address"): the
// cause a network problem of that kind gives.
func constNotes(root string) (map[string]string, error) {
	out := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, sp := range g.Specs {
				v := sp.(*ast.ValueSpec)
				if v.Comment == nil {
					continue
				}
				for _, n := range v.Names {
					out[f.Name.Name+"."+n.Name] = strings.TrimSpace(v.Comment.Text())
				}
			}
		}
		return nil
	})
	return out, err
}

// netProblem reads a network problem as the netx package makes it: a call
// out(Kind, what, fix) in Explain. Its cause is the note on its kind.
func (s scanner) netProblem(call *ast.CallExpr) (message, bool) {
	id, ok := call.Fun.(*ast.Ident)
	if s.file.Name.Name != "netx" || !ok || id.Name != "out" || len(call.Args) != 3 {
		return message{}, false
	}
	m := message{Kind: "problem", Title: strings.Join(s.alts(call.Args[1]), " / "), Fix: s.alts(call.Args[2])}
	if why := s.kindNote(call.Args[0]); why != "" {
		m.Why = []string{why}
	}
	return m, m.Title != "" && m.Title != Placeholder
}

// kindNote is the cause a netx kind constant's note gives, as a sentence.
func (s scanner) kindNote(e ast.Expr) string {
	id, ok := e.(*ast.Ident)
	if !ok {
		return ""
	}
	n := s.notes[s.file.Name.Name+"."+id.Name]
	if n == "" {
		return ""
	}
	return strings.ToUpper(n[:1]) + n[1:] + "."
}

// stringConsts collects every package-level string constant, so a message
// that names one, like config.DefaultPath, shows its text.
func stringConsts(root string) (map[string]string, error) {
	out := map[string]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, sp := range g.Specs {
				v := sp.(*ast.ValueSpec)
				for i, n := range v.Names {
					if i >= len(v.Values) {
						continue
					}
					if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if u, err := strconv.Unquote(lit.Value); err == nil {
							out[f.Name.Name+"."+n.Name] = u
						}
					}
				}
			}
		}
		return nil
	})
	return out, err
}

func funcs(f *ast.File) map[string]*ast.FuncDecl {
	m := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
			m[fd.Name.Name] = fd
		}
	}
	// A method in the same file, like Target.check, when no function has
	// its name: messages call them for their fixes.
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && m[fd.Name.Name] == nil {
			m[fd.Name.Name] = fd
		}
	}
	return m
}

func typeName(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.SelectorExpr:
		if x, ok := t.X.(*ast.Ident); ok {
			return x.Name + "." + t.Sel.Name
		}
	}
	return ""
}

func (s scanner) message(lit *ast.CompositeLit) (message, bool) {
	fields := map[string]ast.Expr{}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if k, ok := kv.Key.(*ast.Ident); ok {
			fields[k.Name] = kv.Value
		}
	}
	str := func(name string) string {
		if e, ok := fields[name]; ok {
			return strings.Join(s.alts(e), " / ")
		}
		return ""
	}
	pkg := s.file.Name.Name
	switch tn := typeName(lit.Type); {
	case tn == "platform.Check" || (tn == "Check" && pkg == "platform"):
		if ok, has := fields["OK"]; has {
			if id, isID := ok.(*ast.Ident); isID && id.Name == "true" {
				return message{}, false
			}
		}
		if fields["Fix"] == nil && fields["Why"] == nil {
			return message{}, false
		}
		m := message{Kind: "check", Title: str("Name"), What: str("Detail")}
		if w := str("Why"); w != "" {
			m.Why = []string{w}
		}
		if e, ok := fields["Fix"]; ok {
			m.Fix = s.alts(e)
		}
		if c := str("Command"); c != "" {
			m.Fix = append(m.Fix, "Run: "+c)
		}
		return m, m.Title != ""
	case tn == "config.Error" || (tn == "Error" && pkg == "config"):
		m := message{Kind: "config", Title: str("What")}
		if e, ok := fields["Fix"]; ok {
			m.Fix = s.alts(e)
		}
		return m, m.Title != "" && m.Title != Placeholder
	case tn == "ui.Problem" || (tn == "Problem" && pkg == "ui"):
		m := message{Kind: "problem", Title: str("What")}
		if e, ok := fields["Why"].(*ast.CompositeLit); ok {
			for _, w := range e.Elts {
				m.Why = append(m.Why, strings.Join(s.alts(w), " / "))
			}
		}
		// Fixes is a list, or a call to a function in the same file that
		// returns one, like gaveUpFixes: then every list it can return.
		var fixLists []*ast.CompositeLit
		switch e := fields["Fixes"].(type) {
		case *ast.CompositeLit:
			fixLists = append(fixLists, e)
		case *ast.CallExpr:
			if id, ok := e.Fun.(*ast.Ident); ok && s.funcs[id.Name] != nil {
				ast.Inspect(s.funcs[id.Name].Body, func(n ast.Node) bool {
					if r, ok := n.(*ast.ReturnStmt); ok && len(r.Results) == 1 {
						if l, ok := r.Results[0].(*ast.CompositeLit); ok {
							fixLists = append(fixLists, l)
						}
					}
					return true
				})
			}
		}
		for _, e := range fixLists {
			for _, f := range e.Elts {
				fl, ok := f.(*ast.CompositeLit)
				if !ok {
					continue
				}
				text, cmd := "", ""
				for _, el := range fl.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch kv.Key.(*ast.Ident).Name {
					case "Text":
						text = strings.Join(s.alts(kv.Value), " / ")
					case "Command":
						cmd = strings.Join(s.alts(kv.Value), " / ")
					}
				}
				m.Fix = append(m.Fix, strings.TrimSpace(text+" "+cmd))
			}
		}
		return m, m.Title != "" && m.Title != Placeholder
	case tn == "Problem" && pkg == "netx":
		m := message{Kind: "problem", Title: str("What")}
		if e, ok := fields["Fix"]; ok {
			m.Fix = s.alts(e)
		}
		if why := s.kindNote(fields["Kind"]); why != "" {
			m.Why = []string{why}
		}
		return m, strings.Trim(m.Title, Placeholder+". ") != ""
	case tn == "model.FileError" || (tn == "FileError" && pkg == "model"):
		m := message{Kind: "file", Title: str("Problem")}
		if e, ok := fields["Fix"]; ok {
			m.Fix = s.alts(e)
		}
		return m, m.Title != "" && m.Title != Placeholder
	}
	return message{}, false
}

var verb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)

// alts renders an expression as the text it can print. A value only known
// at run time becomes the placeholder. A call to a function in the same file
// that returns text becomes each text it can return.
func (s scanner) alts(e ast.Expr) []string {
	out := s.render(e, 0)
	for i := range out {
		out[i] = tidy(out[i])
	}
	return dedupe(out)
}

func (s scanner) render(e ast.Expr, depth int) []string {
	switch v := e.(type) {
	case *ast.BasicLit:
		if v.Kind == token.STRING {
			if u, err := strconv.Unquote(v.Value); err == nil {
				return []string{u}
			}
		}
		return []string{v.Value}
	case *ast.ParenExpr:
		return s.render(v.X, depth)
	case *ast.Ident:
		if c, ok := s.consts[s.file.Name.Name+"."+v.Name]; ok {
			return []string{c}
		}
	case *ast.SelectorExpr:
		if c, ok := s.consts[typeName(v)]; ok {
			return []string{c}
		}
	case *ast.BinaryExpr:
		if v.Op != token.ADD {
			return []string{Placeholder}
		}
		var out []string
		for _, x := range s.render(v.X, depth) {
			for _, y := range s.render(v.Y, depth) {
				out = append(out, x+y)
			}
		}
		if len(out) > 6 {
			out = out[:6]
		}
		return out
	case *ast.CallExpr:
		if typeName(v.Fun) == "fmt.Sprintf" && len(v.Args) > 0 {
			if lit, ok := v.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				f, _ := strconv.Unquote(lit.Value)
				f = verb.ReplaceAllString(f, Placeholder)
				return []string{strings.ReplaceAll(f, "%%", "%")}
			}
		}
		name := ""
		switch f := v.Fun.(type) {
		case *ast.Ident:
			name = f.Name
		case *ast.SelectorExpr:
			if _, isPkg := s.consts[typeName(f)]; !isPkg {
				name = f.Sel.Name
			}
		}
		if name != "" && depth < 2 {
			if fd := s.funcs[name]; fd != nil {
				var out []string
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					if _, ok := n.(*ast.FuncLit); ok {
						return false
					}
					r, ok := n.(*ast.ReturnStmt)
					if !ok || len(r.Results) == 0 {
						return true
					}
					out = append(out, s.render(r.Results[len(r.Results)-1], depth+1)...)
					return true
				})
				if len(out) > 0 {
					return out
				}
			}
		}
	}
	return []string{Placeholder}
}

var manyPlaceholders = regexp.MustCompile(`(…\s*){2,}`)

func tidy(s string) string {
	s = manyPlaceholders.ReplaceAllString(s, Placeholder+" ")
	return strings.TrimSpace(s)
}

func dedupe(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) > 1 {
		// Drop the bare placeholder when there's real text too.
		var keep []string
		for _, s := range out {
			if s != Placeholder {
				keep = append(keep, s)
			}
		}
		out = keep
	}
	return out
}

// area names the part of the product a file belongs to, as the
// troubleshooting page groups them.
func area(rel string) string {
	base := filepath.Base(rel)
	switch {
	case strings.Contains(rel, "/fabric/") || strings.HasPrefix(base, "fabric") || strings.HasPrefix(base, "powerbi"):
		return "Fabric and Power BI"
	case strings.Contains(rel, "/databricks/") || strings.HasPrefix(base, "genie") || strings.HasPrefix(base, "databricks"):
		return "Databricks Genie"
	case strings.HasPrefix(base, "cortex_agent"):
		return "Snowflake Cortex Agents"
	case strings.Contains(rel, "/snowflake/") || strings.HasPrefix(base, "cortex") || strings.HasPrefix(base, "snowflake"):
		return "Snowflake Cortex Analyst"
	case strings.Contains(rel, "/foundry/") || strings.HasPrefix(base, "foundry"):
		return "Microsoft Foundry"
	case strings.HasPrefix(base, "sqlserver"):
		return "SQL Server and Azure SQL"
	case strings.HasPrefix(base, "bigquery") || strings.Contains(rel, "/bigquery/"):
		return "BigQuery"
	case strings.HasPrefix(base, "postgres"):
		return "Postgres"
	case strings.HasPrefix(base, "kql") || strings.Contains(rel, "/kusto/"):
		return "KQL"
	case base == "files.go":
		return "CSV, Parquet and Excel files"
	case base == "sqlsource.go":
		return "Databases you read directly"
	case strings.Contains(rel, "/entra/"):
		return "Microsoft sign-in"
	case strings.Contains(rel, "/httpagent/") || base == "http.go":
		return "HTTP agents"
	case strings.Contains(rel, "/mcpagent/") || strings.Contains(rel, "/mcp/") || base == "mcp.go":
		return "MCP agents"
	case strings.Contains(rel, "/netx/"):
		return "Network and proxies"
	case strings.Contains(rel, "/config/"):
		return "countermark.yaml"
	case strings.Contains(rel, "/sources/") || base == "fileerror.go":
		return "Test files"
	case strings.Contains(rel, "/cli/"):
		return "Commands"
	}
	return "Other"
}

// readmePlatform is one row of the README's "What it works with" table. The
// website checks its stage and limitations against its own platform data.
type readmePlatform struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Stage       string  `json:"stage"`
	Limitations *string `json:"limitations"`
}

// readmeIDs names each platform row by the website's platform ID
// (src/data/platforms.json).
var readmeIDs = map[string]string{
	"Microsoft Fabric and Power BI data agents":    "fabric",
	"Databricks Genie":                             "databricks",
	"Microsoft Foundry (prompt and hosted agents)": "foundry",
	"Snowflake Cortex Analyst":                     "snowflake",
	"Snowflake Cortex Agents":                      "cortex-agents",
	"Your own agent over HTTP":                     "http",
	"MCP agents":                                   "mcp",
	"dbt (MetricFlow)":                             "dbt",
	"SQL Server and Azure SQL":                     "sqlserver",
	"CSV, Parquet and Excel files":                 "files",
	"Postgres":                                     "postgres",
	"BigQuery":                                     "bigquery",
	"KQL: Fabric Eventhouse and KQL databases, Azure Data Explorer, Azure Monitor Log Analytics": "kql",
}

// readmeStages are the only release stages the README may show.
var readmeStages = map[string]bool{"Generally available": true, "Public preview": true, "Planned": true}

var readmeHeader = []string{"Agent being tested", "Where the right answers come from", "Release stage", "Limitations"}

func readmePlatforms(path string) ([]readmePlatform, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows [][]string
	in := false
	for _, l := range strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n") {
		if strings.HasPrefix(l, "## ") {
			if in {
				break
			}
			in = strings.TrimSpace(l) == "## What it works with"
			continue
		}
		if in && strings.HasPrefix(strings.TrimSpace(l), "|") {
			rows = append(rows, cells(l))
		} else if in && len(rows) > 0 {
			break
		}
	}
	if len(rows) < 3 {
		return nil, fmt.Errorf("%s: no platform table under \"## What it works with\"", path)
	}
	if strings.Join(rows[0], "|") != strings.Join(readmeHeader, "|") {
		return nil, fmt.Errorf("%s: the platform table's columns are %q, want %q", path, rows[0], readmeHeader)
	}
	var out []readmePlatform
	seen := map[string]bool{}
	for _, r := range rows[2:] {
		if len(r) != len(readmeHeader) {
			return nil, fmt.Errorf("%s: platform row %q has %d cells, want %d", path, r, len(r), len(readmeHeader))
		}
		id, ok := readmeIDs[r[0]]
		if !ok {
			return nil, fmt.Errorf("%s: platform row %q isn't a known platform; name it as the website does", path, r[0])
		}
		if !readmeStages[r[2]] {
			return nil, fmt.Errorf("%s: %s shows release stage %q; use Generally available, Public preview or Planned", path, r[0], r[2])
		}
		if seen[id] {
			return nil, fmt.Errorf("%s: two rows for %s", path, r[0])
		}
		seen[id] = true
		p := readmePlatform{ID: id, Name: r[0], Stage: r[2]}
		if r[3] != "" {
			lim := r[3]
			p.Limitations = &lim
		}
		out = append(out, p)
	}
	for name, id := range readmeIDs {
		if !seen[id] {
			return nil, fmt.Errorf("%s: no row for %s", path, name)
		}
	}
	return out, nil
}

// cells splits a Markdown table row into its trimmed cells.
func cells(row string) []string {
	row = strings.TrimSpace(row)
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	parts := strings.Split(row, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}
