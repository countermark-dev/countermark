// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

package sqlparse

import (
	"strings"
)

// ViewBody returns the SELECT inside a view definition. Postgres and
// DuckDB give the SELECT alone; SQL Server gives the whole CREATE VIEW.
// ok is false when the definition isn't one Countermark can read.
func ViewBody(def string) (string, bool) {
	toks, err := lex(def)
	if err != nil {
		return "", false
	}
	if len(toks) > 0 && toks[0].kind == tIdent && (toks[0].up == "SELECT" || toks[0].up == "WITH") {
		return def, true
	}
	// CREATE [OR REPLACE | OR ALTER] VIEW name [(cols)] [WITH ...] AS body
	if len(toks) == 0 || toks[0].up != "CREATE" {
		return "", false
	}
	for i := 1; i < len(toks); i++ {
		if toks[i].kind == tIdent && toks[i].up == "AS" {
			// The AS right before the body. Find where it is in the text:
			// count tokens back from the end is fragile, so search the
			// text for the first SELECT after "AS".
			up := strings.ToUpper(def)
			at := indexWord(up, "AS")
			for at >= 0 {
				rest := strings.TrimSpace(def[at+2:])
				ru := strings.ToUpper(rest)
				if strings.HasPrefix(ru, "SELECT") || strings.HasPrefix(ru, "WITH") || strings.HasPrefix(ru, "(") {
					return rest, true
				}
				n := indexWord(up[at+2:], "AS")
				if n < 0 {
					break
				}
				at += 2 + n
			}
			return "", false
		}
	}
	return "", false
}

// indexWord finds w in s as a whole word, outside nothing smarter: the
// caller has already lexed the text, so quotes can't hide a stray AS before
// the real one without the body check failing.
func indexWord(s, w string) int {
	for i := 0; i+len(w) <= len(s); i++ {
		if s[i:i+len(w)] != w {
			continue
		}
		before := i == 0 || !isWordByte(s[i-1])
		after := i+len(w) == len(s) || !isWordByte(s[i+len(w)])
		if before && after {
			return i
		}
	}
	return -1
}

func isWordByte(b byte) bool {
	return b == '_' || b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// Statements returns the SELECT statements in a routine body, and how many
// other statements it skipped. It splits on semicolons outside quotes and
// comments, and takes RETURN (SELECT ...) as its SELECT.
func Statements(body string) (selects []string, skipped int) {
	var parts []string
	var b strings.Builder
	r := []rune(body)
	for i := 0; i < len(r); i++ {
		c := r[i]
		switch {
		case c == '\'' || c == '"' || c == '[' || c == '`':
			closer := c
			if c == '[' {
				closer = ']'
			}
			b.WriteRune(c)
			for i++; i < len(r); i++ {
				b.WriteRune(r[i])
				if r[i] == closer {
					break
				}
			}
		case c == '-' && i+1 < len(r) && r[i+1] == '-':
			for i < len(r) && r[i] != '\n' {
				i++
			}
			b.WriteRune('\n')
		case c == ';':
			parts = append(parts, b.String())
			b.Reset()
		default:
			b.WriteRune(c)
		}
	}
	parts = append(parts, b.String())
	for _, p := range parts {
		s := strings.TrimSpace(p)
		if s == "" {
			continue
		}
		u := strings.ToUpper(s)
		if strings.HasSuffix(u, "END") && (len(u) == 3 || !isWordByte(u[len(u)-4])) {
			s = strings.TrimSpace(s[:len(s)-3])
			u = strings.ToUpper(s)
			if s == "" {
				continue
			}
		}
		for _, pre := range []string{"BEGIN", "AS", "RETURN"} {
			if strings.HasPrefix(u, pre+" ") || strings.HasPrefix(u, pre+"\n") || strings.HasPrefix(u, pre+"(") {
				s = strings.TrimSpace(s[len(pre):])
				u = strings.ToUpper(s)
			}
		}
		if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
			s = strings.TrimSpace(s[1 : len(s)-1])
			u = strings.ToUpper(s)
		}
		if strings.HasPrefix(u, "SELECT") {
			selects = append(selects, s)
		} else if u != "END" {
			skipped++
		}
	}
	return selects, skipped
}
