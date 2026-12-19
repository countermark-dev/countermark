// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package readonly keeps Countermark to reading. Every query it sends to a
// customer's platform goes through Check first, its own and the ones an
// agent wrote (Cortex Analyst's SQL is run again to check it). A query that
// could change anything is refused before it's sent.
//
// The HTTP calls the CLI makes are listed in http_test.go. A new call, or a
// call with a different method or path, fails that test until someone has
// checked it only reads and added it to the list.
package readonly

import (
	"fmt"
	"strings"
	"unicode"
)

// First words a query may start with. All of them only read: SQL SELECT and
// WITH, SHOW and DESCRIBE, Snowflake's LIST (the files on a stage), and DAX
// queries, which start with DEFINE or EVALUATE and can't change anything.
var starts = map[string]bool{
	"SELECT": true, "WITH": true, "SHOW": true, "DESCRIBE": true, "DESC": true, "LIST": true,
	"EVALUATE": true, "DEFINE": true,
}

// Words that change data, tables, permissions or settings, in the SQL
// dialects Countermark sends. Found anywhere outside quotes and comments,
// they stop the query. A table or column with one of these names has to be
// quoted, which SQL needs for most of them anyway.
var writes = map[string]bool{
	"INSERT": true, "UPDATE": true, "DELETE": true, "MERGE": true, "UPSERT": true,
	"CREATE": true, "ALTER": true, "DROP": true, "UNDROP": true, "TRUNCATE": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "COPY": true, "PUT": true, "CALL": true, "EXEC": true, "EXECUTE": true,
	"OPTIMIZE": true, "VACUUM": true, "REFRESH": true, "RESTORE": true, "CLONE": true, "UNSET": true,
}

// Error says why a query was refused.
type Error struct {
	Query string
	Why   string
}

func (e *Error) Error() string {
	return "refused to send a query that might not only read: " + e.Why
}

// Check returns an *Error unless query only reads.
func Check(query string) error {
	plain, err := strip(query, true)
	if err != nil {
		return &Error{Query: query, Why: err.Error()}
	}
	return check(query, plain)
}

// CheckSelect is the stricter check for databases a person points
// Countermark at directly: SQL Server, Postgres, BigQuery and files. The
// query must be one SELECT (WITH may come first). SELECT ... INTO, which
// makes a table, is refused. It reads the query twice, once with a backslash
// escaping a quote and once without, since standard SQL has no backslash
// escape, and refuses it if either reading finds a problem.
func CheckSelect(query string) error {
	for _, backslash := range []bool{true, false} {
		plain, err := strip(query, backslash)
		if err != nil {
			return &Error{Query: query, Why: err.Error()}
		}
		if err := check(query, plain); err != nil {
			return err
		}
		words := wordsOf(plain)
		if words[0] != "SELECT" && words[0] != "WITH" {
			return &Error{Query: query, Why: fmt.Sprintf("it starts with %s, not SELECT or WITH", words[0])}
		}
		for _, w := range words {
			if selectOnly[w] {
				return &Error{Query: query, Why: fmt.Sprintf("it has %s in it", w)}
			}
		}
	}
	return nil
}

// selectOnly are words CheckSelect also refuses: INTO makes a table from a
// SELECT, and the others run code or reach other servers in SQL Server and
// Postgres.
var selectOnly = map[string]bool{
	"INTO": true, "OPENROWSET": true, "OPENQUERY": true, "OPENDATASOURCE": true,
	"DBLINK": true, "DBLINK_EXEC": true, "LO_IMPORT": true, "LO_EXPORT": true,
	"PG_READ_FILE": true, "PG_READ_BINARY_FILE": true, "PG_TERMINATE_BACKEND": true,
	"PG_CANCEL_BACKEND": true, "SET_CONFIG": true, "SETVAL": true, "NEXTVAL": true,
}

func check(query, plain string) error {
	body := strings.TrimSpace(plain)
	body = strings.TrimRight(body, "; \t\r\n")
	if strings.Contains(body, ";") {
		return &Error{Query: query, Why: "it has more than one statement"}
	}
	words := wordsOf(body)
	if len(words) == 0 {
		return &Error{Query: query, Why: "it's empty"}
	}
	if !starts[words[0]] {
		return &Error{Query: query, Why: fmt.Sprintf("it starts with %s, not SELECT, WITH, SHOW, DESCRIBE, LIST, EVALUATE or DEFINE", words[0])}
	}
	for _, w := range words[1:] {
		if writes[w] {
			return &Error{Query: query, Why: fmt.Sprintf("it has %s in it", w)}
		}
	}
	return nil
}

// strip blanks out comments, strings and quoted names, so only the query's
// own words are left.
// With backslash set, a backslash escapes the next character in a string,
// as in Databricks and Snowflake SQL.
func strip(q string, backslash bool) (string, error) {
	var b strings.Builder
	r := []rune(q)
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '-' && i+1 < len(r) && r[i+1] == '-', c == '/' && i+1 < len(r) && r[i+1] == '/':
			for i < len(r) && r[i] != '\n' {
				i++
			}
			b.WriteRune(' ')
		case c == '/' && i+1 < len(r) && r[i+1] == '*':
			end := strings.Index(string(r[i+2:]), "*/")
			if end < 0 {
				return "", fmt.Errorf("a comment isn't closed")
			}
			i += 2 + len([]rune(string(r[i+2:])[:end])) + 1
			b.WriteRune(' ')
		case c == '\'' || c == '"' || c == '`' || c == '[':
			closer := c
			if c == '[' {
				closer = ']'
			}
			j := i + 1
			for ; j < len(r); j++ {
				if r[j] == closer {
					// A doubled quote is an escaped quote, not the end.
					if j+1 < len(r) && r[j+1] == closer && c != '[' {
						j++
						continue
					}
					break
				}
				if backslash && r[j] == '\\' && c != '[' && j+1 < len(r) {
					j++
				}
			}
			if j >= len(r) {
				return "", fmt.Errorf("a quote isn't closed")
			}
			i = j
			b.WriteRune(' ')
		default:
			b.WriteRune(c)
		}
	}
	return b.String(), nil
}

func wordsOf(s string) []string {
	f := strings.FieldsFunc(s, func(c rune) bool { return !(unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' || c == '$') })
	for i := range f {
		f[i] = strings.ToUpper(f[i])
	}
	return f
}
