// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/countermark-dev/countermark/internal/config"
	"github.com/countermark-dev/countermark/internal/discover"
	"github.com/countermark-dev/countermark/internal/discover/dbread"
	"github.com/countermark-dev/countermark/internal/engines/sqlm"
	"github.com/countermark-dev/countermark/internal/model"
)

// CSV, Parquet and Excel files, as a source of right answers, through the
// DuckDB command line.
//
//	engine:
//	  files:
//	    tables:
//	      orders: data/orders.parquet          # a file or a glob, like data/*.csv
//	      targets: { path: plan.xlsx, sheet: Targets }
//	    measures:
//	      - { name: revenue, expr: SUM(amount), table: orders, date_column: order_date }
//
// Countermark runs duckdb with an in-memory database. Before each query it
// limits DuckDB to the folders of the files listed and locks that setting,
// so a query can read nothing else and write nowhere outside them, and
// every query is one SELECT, checked before it's sent.
const kindFiles = "files"

// FilesRunner runs the duckdb command with a script on stdin and returns what
// it printed. Tests replace it.
var FilesRunner = runDuckDB

func init() { engineOpeners[kindFiles] = openFiles }

// fileTable is one table under engine.files.tables.
type fileTable struct {
	Name   string
	Path   string // as written in countermark.yaml
	Abs    string // absolute, with forward slashes, for the folders DuckDB may read
	Format string // csv, parquet or excel
	Sheet  string
}

// read is the table as DuckDB reads it. The path is as written in
// countermark.yaml, so saved tests don't hold the full path of your folders.
func (t fileTable) read() string {
	p := sqlQuote(filepath.ToSlash(t.Path))
	switch t.Format {
	case "parquet":
		return "read_parquet(" + p + ")"
	case "excel":
		if t.Sheet != "" {
			return "read_xlsx(" + p + ", sheet = " + sqlQuote(t.Sheet) + ")"
		}
		return "read_xlsx(" + p + ")"
	}
	return "read_csv(" + p + ")"
}

func sqlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func formatOf(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".csv", ".tsv", ".txt":
		return "csv"
	case ".parquet", ".pq":
		return "parquet"
	case ".xlsx":
		return "excel"
	}
	if strings.HasSuffix(strings.ToLower(path), ".csv.gz") {
		return "csv"
	}
	return ""
}

// readFileTables reads engine.files.tables, sorted by name.
func readFileTables(raw any) ([]fileTable, error) {
	m, ok := raw.(map[string]any)
	if !ok || len(m) == 0 {
		return nil, &config.Error{What: "engine.files has no tables",
			Fix: "add tables: with a name and a file for each, like tables: { orders: data/orders.parquet }"}
	}
	var out []fileTable
	for name, v := range m {
		if !tableName.MatchString(name) {
			return nil, &config.Error{What: "engine.files.tables has the name " + name,
				Fix: "use letters, numbers and _ only, starting with a letter, like orders"}
		}
		t := fileTable{Name: name}
		switch x := v.(type) {
		case string:
			t.Path = x
		case map[string]any:
			for k := range x {
				if k != "path" && k != "sheet" {
					return nil, &config.Error{What: "engine.files.tables." + name + " has " + k, Fix: "use path, and sheet for an Excel file"}
				}
			}
			t.Path = strings.TrimSpace(fmt.Sprint(x["path"]))
			if s, ok := x["sheet"]; ok {
				t.Sheet = strings.TrimSpace(fmt.Sprint(s))
			}
			if x["path"] == nil {
				t.Path = ""
			}
		default:
			return nil, &config.Error{What: "engine.files.tables." + name + " isn't a file",
				Fix: "write a path, like " + name + ": data/" + name + ".csv, or { path: ..., sheet: ... }"}
		}
		t.Path = strings.TrimSpace(t.Path)
		if t.Path == "" {
			return nil, &config.Error{What: "engine.files.tables." + name + " has no path", Fix: "add the file, like data/" + name + ".csv"}
		}
		t.Format = formatOf(t.Path)
		if t.Format == "" {
			return nil, &config.Error{What: "engine.files.tables." + name + " is " + t.Path,
				Fix: "use a .csv, .tsv, .parquet or .xlsx file, or a glob of them"}
		}
		if t.Sheet != "" && t.Format != "excel" {
			return nil, &config.Error{What: "engine.files.tables." + name + " has a sheet but isn't an Excel file", Fix: "remove sheet, or use an .xlsx file"}
		}
		abs, err := filepath.Abs(t.Path)
		if err != nil {
			return nil, &config.Error{What: "engine.files.tables." + name + ": " + err.Error(), Fix: "check the path"}
		}
		t.Abs = filepath.ToSlash(abs)
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// folderOf is the folder DuckDB may read for a table: the file's folder, or
// for a glob the folder before the first wildcard.
func folderOf(abs string) string {
	p := abs
	if i := strings.IndexAny(p, "*?["); i >= 0 {
		p = p[:i]
		if j := strings.LastIndex(p, "/"); j >= 0 {
			return p[:j+1]
		}
	}
	return filepath.ToSlash(filepath.Dir(p)) + "/"
}

// duckDB runs queries through the duckdb command.
type duckDB struct {
	command string
	tables  []fileTable
	excel   bool

	// sess, while set, is one duckdb kept open for discovery's queries.
	mu   sync.Mutex
	sess *duckSession
}

// session returns the open session, if any.
func (d *duckDB) session() *duckSession {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sess
}

// openSession keeps one duckdb open until the returned func is called.
// Countermark's own queries use it meanwhile; an agent's query, which
// names tables rather than files, still gets a duckdb of its own.
func (d *duckDB) openSession(ctx context.Context) (func(), error) {
	s, err := startDuckSession(ctx, d.command, d.setup(""))
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	d.sess = s
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		d.sess = nil
		d.mu.Unlock()
		s.Close()
	}, nil
}

// describe is DuckDB's description of a query's columns.
func (d *duckDB) describe(ctx context.Context, q string) ([]map[string]any, error) {
	if s := d.session(); s != nil {
		return s.describe(ctx, q)
	}
	raw, err := FilesRunner(ctx, d.command, d.setup("")+"DESCRIBE "+q+";\n")
	if err != nil {
		return nil, err
	}
	var desc []map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(raw), &desc); err != nil {
		return nil, fmt.Errorf("duckdb printed something Countermark can't read: %w", err)
	}
	return desc, nil
}

// setup comes before every query: load the Excel reader if needed, let
// DuckDB read only the folders of the files, lock the settings, then name
// each table for a query that doesn't read the files itself, so a query an
// agent wrote against the table names runs too. Countermark's own queries
// read the files, so a missing file fails only the queries that use it.
func (d *duckDB) setup(q string) string {
	var b strings.Builder
	if d.excel {
		b.WriteString("LOAD excel;\n")
	}
	seen := map[string]bool{}
	var dirs []string
	for _, t := range d.tables {
		f := folderOf(t.Abs)
		if !seen[f] {
			seen[f] = true
			dirs = append(dirs, sqlQuote(f))
		}
	}
	b.WriteString("SET allowed_directories = [" + strings.Join(dirs, ", ") + "];\n")
	b.WriteString("SET enable_external_access = false;\nSET autoinstall_known_extensions = false;\nSET lock_configuration = true;\n")
	if q != "" && !d.readsFiles(q) {
		// The agent's own queries name the tables, not the files: give
		// each table its name, in the in-memory database only.
		for _, t := range d.tables {
			b.WriteString("CREATE TEMP VIEW " + sqlm.DuckDB.Ident(t.Name) + " AS SELECT * FROM " + t.read() + ";\n")
		}
	}
	return b.String()
}

// readsFiles reports whether a query reads one of the files directly, the
// way Countermark's own queries do.
func (d *duckDB) readsFiles(q string) bool {
	for _, t := range d.tables {
		if strings.Contains(q, t.read()) {
			return true
		}
	}
	return false
}

// run runs one checked query. DESCRIBE first gives the column names in
// order and their types: DuckDB prints DECIMAL and HUGEINT as JSON strings.
func (d *duckDB) run(ctx context.Context, text string) (*model.ResultTable, error) {
	q := strings.TrimRight(strings.TrimSpace(text), ";")
	if s := d.session(); s != nil && d.readsFiles(q) {
		return s.run(ctx, q)
	}
	out, err := FilesRunner(ctx, d.command, d.setup(q)+"DESCRIBE "+q+";\n"+q+";\n")
	if err != nil {
		return nil, err
	}
	return parseDuckJSON(out)
}

func parseDuckJSON(out []byte) (*model.ResultTable, error) {
	dec := json.NewDecoder(bytes.NewReader(out))
	dec.UseNumber()
	var desc []map[string]any
	if err := dec.Decode(&desc); err != nil {
		return nil, fmt.Errorf("duckdb printed something Countermark can't read: %w", err)
	}
	var rows []map[string]any
	if err := dec.Decode(&rows); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("duckdb printed something Countermark can't read: %w", err)
	}
	return duckTable(desc, rows)
}

// duckTable is a result from DuckDB's description of a query and its rows.
func duckTable(desc, rows []map[string]any) (*model.ResultTable, error) {
	t := &model.ResultTable{}
	var numeric []bool
	for _, c := range desc {
		t.Columns = append(t.Columns, fmt.Sprint(c["column_name"]))
		numeric = append(numeric, duckNumeric(fmt.Sprint(c["column_type"])))
	}
	for _, r := range rows {
		row := make([]model.Value, len(t.Columns))
		for i, c := range t.Columns {
			row[i] = duckValue(r[c], numeric[i])
		}
		t.Rows = append(t.Rows, row)
		if len(t.Rows) > sqlm.MaxRows {
			return nil, fmt.Errorf("the query returned more than %d rows", sqlm.MaxRows)
		}
	}
	return t, nil
}

func duckValue(v any, numeric bool) model.Value {
	switch x := v.(type) {
	case json.Number:
		if f, err := x.Float64(); err == nil {
			return model.Value{Num: &f}
		}
		return model.Value{Text: x.String()}
	case string:
		if numeric {
			if f, err := strconv.ParseFloat(x, 64); err == nil {
				return model.Value{Num: &f}
			}
		}
		return model.Value{Text: x}
	}
	return sqlm.Value(v)
}

func duckNumeric(typ string) bool {
	t := strings.ToUpper(typ)
	if strings.HasPrefix(t, "DECIMAL") || strings.HasPrefix(t, "NUMERIC") {
		return true
	}
	switch t {
	case "TINYINT", "SMALLINT", "INTEGER", "BIGINT", "HUGEINT", "UTINYINT", "USMALLINT", "UINTEGER", "UBIGINT", "UHUGEINT",
		"FLOAT", "DOUBLE", "REAL":
		return true
	}
	return false
}

// runDuckDB runs duckdb with an in-memory database and the script on stdin.
func runDuckDB(ctx context.Context, command, script string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, command, "-json", "-bail", ":memory:")
	cmd.Stdin = strings.NewReader(script)
	// DuckDB 2 changes its output when it thinks an AI agent runs it.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AI_AGENT=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var nf *exec.Error
		if errors.As(err, &nf) || errors.Is(err, os.ErrNotExist) {
			return nil, &duckNotFound{command: command}
		}
		msg := strings.TrimSpace(errb.String())
		if msg == "" {
			msg = strings.TrimSpace(out.String())
		}
		if len(msg) > 600 {
			msg = msg[:600]
		}
		return nil, &duckError{msg: msg}
	}
	return out.Bytes(), nil
}

type duckNotFound struct{ command string }

func (e *duckNotFound) Error() string { return e.command + " isn't installed or isn't on PATH" }

// duckError is what DuckDB printed for a failed query.
type duckError struct{ msg string }

func (e *duckError) Error() string { return "duckdb: " + e.msg }

func openFiles(ctx context.Context, cfg *config.Config) (*Conn, error) {
	tables, err := readFileTables(cfg.Agent.Settings["tables"])
	if err != nil {
		return nil, err
	}
	command := cfg.Agent.String("command")
	if command == "" {
		command = "duckdb"
	}
	d := &duckDB{command: command, tables: tables}
	byName := map[string]fileTable{}
	for _, t := range tables {
		byName[strings.ToLower(t.Name)] = t
		if t.Format == "excel" {
			d.excel = true
		}
	}
	dialect := sqlm.DuckDB
	dialect.Name = "duckdb"
	dialect.Table = func(n string) string {
		if t, ok := byName[strings.ToLower(n)]; ok {
			return t.read()
		}
		return sqlm.DuckDB.Table(n)
	}
	e := &sqlm.Engine{D: dialect, Run: d.run}
	e.Tables = func(ctx context.Context) ([]model.Table, map[string]bool, error) { return fileColumns(ctx, d, tables) }

	if ms, ok := cfg.Agent.Settings["measures"].([]any); ok {
		for _, raw := range ms {
			m, _ := raw.(map[string]any)
			t := strings.TrimSpace(fmt.Sprint(m["table"]))
			if _, ok := byName[strings.ToLower(t)]; m != nil && m["table"] != nil && !ok {
				return nil, &config.Error{What: fmt.Sprintf("measure %v has table %s, which isn't under engine.files.tables", m["name"], t),
					Fix: "use one of the names under tables: " + tableNames(tables)}
			}
		}
	}

	var names []string
	for _, t := range tables {
		names = append(names, t.Path)
	}
	return openSQLSource(cfg, &sqlSource{
		name:    kindFiles,
		label:   "Files",
		where:   strings.Join(names, ", "),
		engine:  e,
		read:    filesReader(d, e, tables),
		session: d.openSession,
		signIn:  func(ctx context.Context) Check { return duckVersionCheck(ctx, d) },
		explain: explainFiles,
		connect: func(ctx context.Context) []Check { return fileChecks(ctx, e, tables) },
	})
}

func tableNames(ts []fileTable) string {
	var n []string
	for _, t := range ts {
		n = append(n, t.Name)
	}
	return strings.Join(n, ", ")
}

// duckVersionCheck checks the duckdb command runs, with the settings
// Countermark needs.
func duckVersionCheck(ctx context.Context, d *duckDB) Check {
	c := Check{Name: "DuckDB command line"}
	out, err := FilesRunner(ctx, d.command, d.setup("")+"SELECT version() AS v;\n")
	if err != nil {
		c.Detail = ErrText(err)
		explainFiles(&c, err)
		return c
	}
	var rows []map[string]any
	_ = json.Unmarshal(bytes.TrimSpace(out), &rows)
	v := ""
	if len(rows) == 1 {
		v = fmt.Sprint(rows[0]["v"])
	}
	c.OK = true
	c.Detail = strings.TrimSpace(d.command + " " + v)
	return c
}

// fileChecks counts the rows of each table, so a missing file or one
// DuckDB can't read shows by name.
func fileChecks(ctx context.Context, e *sqlm.Engine, tables []fileTable) []Check {
	var out []Check
	for _, t := range tables {
		name := "Table " + t.Name
		if !strings.ContainsAny(t.Path, "*?[") {
			if _, err := os.Stat(t.Path); err != nil {
				out = append(out, Check{Name: name, Code: "config", Detail: t.Path + " not found",
					Why: "Countermark can't find the file.",
					Fix: "Check the path under engine.files.tables. A relative path starts from the folder you run Countermark in."})
				continue
			}
		}
		r, err := e.Execute(ctx, "SELECT COUNT(*) AS v FROM "+t.read())
		if err != nil {
			c := Check{Name: name, Code: "config", Detail: ErrText(err),
				Why: "DuckDB couldn't read " + t.Path + ".",
				Fix: "Check that the file is a " + t.Format + " file DuckDB can open."}
			explainFiles(&c, err)
			out = append(out, c)
			continue
		}
		n := 0.0
		if len(r.Rows) == 1 && len(r.Rows[0]) == 1 && r.Rows[0][0].Num != nil {
			n = *r.Rows[0][0].Num
		}
		rows := "rows"
		if n == 1 {
			rows = "row"
		}
		out = append(out, Check{Name: name, OK: true, Detail: t.Path + ", " + model.Commas(n, 0) + " " + rows})
	}
	return out
}

// fileColumns lists each table's columns for table mode.
func fileColumns(ctx context.Context, d *duckDB, tables []fileTable) ([]model.Table, map[string]bool, error) {
	var out []model.Table
	numeric := map[string]bool{}
	for _, t := range tables {
		raw, err := FilesRunner(ctx, d.command, d.setup("")+"DESCRIBE SELECT * FROM "+t.read()+";\n")
		if err != nil {
			return nil, nil, err
		}
		var desc []map[string]any
		if err := json.Unmarshal(bytes.TrimSpace(raw), &desc); err != nil {
			return nil, nil, fmt.Errorf("duckdb printed something Countermark can't read: %w", err)
		}
		mt := model.Table{Name: t.Name}
		for _, c := range desc {
			col, typ := fmt.Sprint(c["column_name"]), fmt.Sprint(c["column_type"])
			num := duckNumeric(typ)
			key := keyish(col)
			if num {
				numeric[t.Name+"["+col+"]"] = true
			}
			mt.Columns = append(mt.Columns, model.Column{Name: col, Numeric: num && !key, Key: key})
		}
		out = append(out, mt)
	}
	return out, numeric, nil
}

// filesReader reads the files listed for discovery: their columns, as
// DuckDB describes them, and their row counts.
func filesReader(d *duckDB, e *sqlm.Engine, tables []fileTable) dbread.Reader {
	return func(ctx context.Context, run dbread.Exec) (*discover.Catalog, error) {
		var files []dbread.File
		for _, t := range tables {
			desc, err := d.describe(ctx, "SELECT * FROM "+t.read())
			if err != nil {
				return nil, err
			}
			f := dbread.File{Name: t.Name}
			for _, c := range desc {
				f.Columns = append(f.Columns, [2]string{fmt.Sprint(c["column_name"]), fmt.Sprint(c["column_type"])})
			}
			files = append(files, f)
		}
		return dbread.Files(dbread.Of(e.D), files)(ctx, run)
	}
}

var filesNoDuckDB = Check{Name: "DuckDB command line", Code: "config",
	Why: "Countermark reads files with the DuckDB command line, and it isn't installed or isn't on PATH.",
	Fix: "Install DuckDB from https://duckdb.org/docs/installation, or set engine.files.command to the duckdb file."}

var filesNoExcel = Check{Name: "DuckDB command line", Code: "config",
	Why: "Excel files need DuckDB's excel extension, and it isn't installed. Countermark doesn't install it for you.",
	Fix: "Run duckdb -c \"INSTALL excel\" once, then run doctor again."}

var filesOldDuckDB = Check{Name: "DuckDB command line", Code: "config",
	Why: "This DuckDB is too old to limit which folders a query can read.",
	Fix: "Update DuckDB to 1.2 or later."}

var filesDenied = Check{Name: "Table …", Code: "config",
	Why: "DuckDB was stopped from reading a file outside the folders of the files listed.",
	Fix: "List every file the measures read under engine.files.tables."}

// explainFiles fills in a failed check from what DuckDB printed.
func explainFiles(c *Check, err error) {
	from := func(e Check) { c.Code, c.Why, c.Fix = e.Code, e.Why, e.Fix }
	var nf *duckNotFound
	if errors.As(err, &nf) {
		from(filesNoDuckDB)
		return
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "excel") && (strings.Contains(msg, "not found") || strings.Contains(msg, "install")):
		from(filesNoExcel)
	case strings.Contains(msg, "allowed_directories") || strings.Contains(msg, "unrecognized configuration parameter"):
		from(filesOldDuckDB)
	case strings.Contains(msg, "disabled by configuration"):
		from(filesDenied)
	case strings.Contains(msg, "referenced column") || strings.Contains(msg, "binder error"):
		c.Code = "config"
		c.Why = "A column doesn't exist in the file."
		c.Fix = "Check date_column and dimensions against the file's columns."
	}
}
