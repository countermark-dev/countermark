// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package readonly

import (
	"fmt"
	"regexp"
	"strings"
)

// The KQL guard, for Kusto: Fabric Eventhouse and KQL databases, Azure
// Data Explorer and Azure Monitor Log Analytics. It is stricter than the
// SQL one. A query is let statements followed by exactly one query, and:
//
//   - nothing may start with a dot: that is a control command, which can
//     change data, tables and policies;
//   - no set statements, and no other statement but let;
//   - no externaldata or external_table, which read outside the database;
//   - no cluster(), which reaches another cluster;
//   - evaluate only with a plugin on the allowlist of plugins that work on
//     the rows already in the query and call nothing outside it;
//   - no character outside plain ASCII outside quotes and comments, so a
//     look-alike letter can't hide a word from the check.
//
// Countermark's own discovery sends a few .show commands. They never go
// through CheckKQL: CheckKQLShow allows only the exact commands listed in
// kqlShow, which Countermark writes itself.

// kqlPurePlugins are the evaluate plugins a query may use. Each works on
// the rows the query already has and reaches nothing outside the database.
// Any plugin not here is refused: http_request, http_request_post,
// sql_request, cosmosdb_sql_request, mysql_request, postgresql_request,
// azure_digital_twins_query_request, python, r, the ai_ plugins and the
// storage schema plugins among them.
var kqlPurePlugins = map[string]bool{
	"active_users_count": true, "activity_counts_metrics": true, "activity_engagement": true, "activity_metrics": true,
	"autocluster": true, "bag_unpack": true, "basket": true, "dcount_intersect": true, "diffpatterns": true,
	"diffpatterns_text": true, "funnel_sequence": true, "funnel_sequence_completion": true, "ipv4_lookup": true,
	"ipv6_lookup": true, "narrow": true, "new_activity_metrics": true, "pivot": true, "preview": true,
	"rolling_percentile": true, "rows_near": true, "schema_merge": true, "sequence_detect": true,
	"session_count": true, "sliding_window_counts": true,
}

// kqlRefused are words a query may not have outside quotes and comments.
var kqlRefused = map[string]string{
	"externaldata":   "it reads external data (externaldata)",
	"external_table": "it reads an external table",
}

// kqlStatements are statements other than let and the query. Each is
// refused: set changes request settings, and the others aren't needed to
// read a measure.
var kqlStatements = map[string]bool{
	"set": true, "declare": true, "alias": true, "restrict": true, "pattern": true,
}

type kqlKind int

const (
	kqlIdent   kqlKind = iota
	kqlNumber          // 12, 1.5, 30d
	kqlString          // any string literal
	kqlBracket         // ['name'] or ["name"]
	kqlPunct
)

type kqlTok struct {
	kind kqlKind
	text string // the identifier or punctuation; empty for strings
}

// kqlLex splits a KQL query into tokens, dropping comments and the inside
// of strings. It fails on a string that isn't closed and on any character
// outside plain ASCII outside quotes and comments.
func kqlLex(q string) ([]kqlTok, error) {
	var out []kqlTok
	b := []byte(q)
	n := len(b)
	str := func(i int, verbatim bool) (int, error) {
		quote := b[i]
		for j := i + 1; j < n; j++ {
			switch {
			case !verbatim && b[j] == '\\':
				j++
			case b[j] == quote:
				if verbatim && j+1 < n && b[j+1] == quote {
					j++
					continue
				}
				return j + 1, nil
			case !verbatim && (b[j] == '\n' || b[j] == '\r'):
				return 0, fmt.Errorf("a string isn't closed on its line")
			}
		}
		return 0, fmt.Errorf("a quote isn't closed")
	}
	for i := 0; i < n; {
		c := b[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '/' && i+1 < n && b[i+1] == '/':
			for i < n && b[i] != '\n' {
				i++
			}
		case c == '`' && i+2 < n && b[i+1] == '`' && b[i+2] == '`':
			end := strings.Index(q[i+3:], "```")
			if end < 0 {
				return nil, fmt.Errorf("a ``` string isn't closed")
			}
			i += 3 + end + 3
			out = append(out, kqlTok{kind: kqlString})
		case c == '\'' || c == '"':
			j, err := str(i, false)
			if err != nil {
				return nil, err
			}
			i = j
			out = append(out, kqlTok{kind: kqlString})
		case c == '@' && i+1 < n && (b[i+1] == '\'' || b[i+1] == '"'):
			j, err := str(i+1, true)
			if err != nil {
				return nil, err
			}
			i = j
			out = append(out, kqlTok{kind: kqlString})
		case c == '[' && i+1 < n && (b[i+1] == '\'' || b[i+1] == '"'):
			j, err := str(i+1, false)
			if err != nil {
				return nil, err
			}
			if j >= n || b[j] != ']' {
				return nil, fmt.Errorf("a quoted name isn't closed with ]")
			}
			i = j + 1
			out = append(out, kqlTok{kind: kqlBracket})
		case isKQLIdentStart(c):
			j := i + 1
			for j < n && isKQLIdentByte(b[j]) {
				j++
			}
			word := q[i:j]
			// h"..." and H@'...' are obfuscated strings.
			if (word == "h" || word == "H") && j < n && (b[j] == '\'' || b[j] == '"' || b[j] == '@' && j+1 < n && (b[j+1] == '\'' || b[j+1] == '"')) {
				var err error
				if b[j] == '@' {
					j, err = str(j+1, true)
				} else {
					j, err = str(j, false)
				}
				if err != nil {
					return nil, err
				}
				i = j
				out = append(out, kqlTok{kind: kqlString})
				continue
			}
			i = j
			out = append(out, kqlTok{kind: kqlIdent, text: word})
		case c >= '0' && c <= '9':
			j := i + 1
			for j < n && (b[j] >= '0' && b[j] <= '9' || isKQLIdentByte(b[j]) || b[j] == '.' && j+1 < n && b[j+1] >= '0' && b[j+1] <= '9') {
				j++
			}
			i = j
			out = append(out, kqlTok{kind: kqlNumber})
		case c >= 0x80:
			return nil, fmt.Errorf("it has a character outside plain ASCII outside quotes")
		case c < 0x20 || c == 0x7f:
			return nil, fmt.Errorf("it has a control character")
		default:
			p := string(c)
			if i+1 < n {
				switch two := q[i : i+2]; two {
				case "==", "!=", "<>", "<=", ">=", "=~", "!~", "..", "=>":
					p = two
				}
			}
			i += len(p)
			out = append(out, kqlTok{kind: kqlPunct, text: p})
		}
	}
	return out, nil
}

func isKQLIdentStart(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func isKQLIdentByte(c byte) bool { return isKQLIdentStart(c) || c >= '0' && c <= '9' }

// kqlSplit splits tokens into statements at semicolons outside brackets.
func kqlSplit(toks []kqlTok) [][]kqlTok {
	var out [][]kqlTok
	depth, start := 0, 0
	for i, t := range toks {
		if t.kind != kqlPunct {
			continue
		}
		switch t.text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			if depth > 0 {
				depth--
			}
		case ";":
			if depth == 0 {
				out = append(out, toks[start:i])
				start = i + 1
			}
		}
	}
	return append(out, toks[start:])
}

// CheckKQL returns an *Error unless query is let statements and one KQL
// query that only reads, with nothing that reaches outside the database.
func CheckKQL(query string) error {
	refuse := func(why string) error { return &Error{Query: query, Why: why} }
	toks, err := kqlLex(query)
	if err != nil {
		return refuse(err.Error())
	}
	queries := 0
	for _, st := range kqlSplit(toks) {
		if len(st) == 0 {
			continue
		}
		first := st[0]
		switch {
		case first.kind == kqlPunct && first.text == ".":
			return refuse("it's a control command: it starts with a dot")
		case first.kind == kqlIdent && strings.EqualFold(first.text, "let"):
		case first.kind == kqlIdent && kqlStatements[strings.ToLower(first.text)]:
			return refuse("it has a " + strings.ToLower(first.text) + " statement; only let statements may come before the query")
		default:
			queries++
		}
	}
	switch {
	case queries == 0:
		return refuse("it has no query")
	case queries > 1:
		return refuse("it has more than one query")
	}
	for i, t := range toks {
		prev := kqlTok{kind: kqlPunct, text: ";"}
		if i > 0 {
			prev = toks[i-1]
		}
		if t.kind == kqlPunct && t.text == "." {
			// A dot reads a member, after a name, a call or a quoted name.
			// Anywhere else it starts a control command.
			if !(prev.kind == kqlIdent || prev.kind == kqlBracket || prev.kind == kqlPunct && (prev.text == ")" || prev.text == "]")) {
				return refuse("it has a control command: a dot where a query can't have one")
			}
			continue
		}
		if t.kind != kqlIdent {
			continue
		}
		w := strings.ToLower(t.text)
		member := prev.kind == kqlPunct && prev.text == "." // like $left.cluster
		if why, ok := kqlRefused[w]; ok {
			return refuse(why)
		}
		if w == "cluster" && !member && i+1 < len(toks) && toks[i+1].kind == kqlPunct && toks[i+1].text == "(" {
			return refuse("it reaches another cluster (cluster())")
		}
		if w == "evaluate" {
			name, ok := kqlPlugin(toks[i+1:])
			if !ok {
				return refuse("it has evaluate without a plugin Countermark can name")
			}
			if !kqlPurePlugins[strings.ToLower(name)] {
				return refuse("it calls the plugin " + name + ", which isn't on the list of plugins that only work on the query's own rows")
			}
		}
	}
	return nil
}

// kqlPlugin is the plugin named after evaluate, past any hints like
// hint.distribution = per_node.
func kqlPlugin(toks []kqlTok) (string, bool) {
	i := 0
	for i+3 < len(toks) && toks[i].kind == kqlIdent && strings.EqualFold(toks[i].text, "hint") &&
		toks[i+1].kind == kqlPunct && toks[i+1].text == "." && toks[i+2].kind == kqlIdent &&
		toks[i+3].kind == kqlPunct && toks[i+3].text == "=" {
		i += 5 // hint . name = value
	}
	if i >= len(toks) || toks[i].kind != kqlIdent {
		return "", false
	}
	return toks[i].text, true
}

// kqlShow are the only control commands Countermark sends, for discovery
// and doctor. Each only reads. They are written by Countermark itself,
// never taken from countermark.yaml, an agent or a user.
var kqlShow = map[string]bool{
	".show tables":             true,
	".show functions":          true,
	".show materialized-views": true,
	".show queries":            true,
}

// kqlSchema is .show database ['name'] schema as json, for a database name
// made only of letters, digits, spaces, dots, dashes and underscores, the
// characters Kusto allows in a database name.
var kqlSchema = regexp.MustCompile(`^\.show database \['([A-Za-z0-9_ .\-]{1,260})'\] schema as json$`)

var kqlDBName = regexp.MustCompile(`^[A-Za-z0-9_ .\-]{1,260}$`)

// KQLSchemaCommand writes .show database ['db'] schema as json. It fails
// for a database name with a character Kusto doesn't allow in one.
func KQLSchemaCommand(db string) (string, error) {
	if !kqlDBName.MatchString(db) {
		return "", &Error{Query: db, Why: "the database name has a character Kusto doesn't allow in one"}
	}
	return ".show database ['" + db + "'] schema as json", nil
}

// CheckKQLShow returns an *Error unless cmd is exactly one of the .show
// commands Countermark sends.
func CheckKQLShow(cmd string) error {
	if kqlShow[cmd] || kqlSchema.MatchString(cmd) {
		return nil
	}
	return &Error{Query: cmd, Why: "it isn't one of the .show commands Countermark sends"}
}
