// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package sqlparse reads one SELECT statement into a small tree: what it
// selects, the table it reads, its joins, its filters and its GROUP BY.
// Discovery uses it on view and routine definitions and on query history.
//
// It is strict on purpose. It knows a small part of SQL, the part an
// aggregate query over one table and its joins needs, and returns
// ErrUnsupported for anything else: WITH, UNION, subqueries, window
// functions and so on. A statement it can't read with certainty is skipped
// and counted by the caller. It never guesses.
package sqlparse

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ErrUnsupported is returned for SQL outside what the parser reads.
var ErrUnsupported = errors.New("not a statement Countermark can read with certainty")

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tQuoted // a quoted name: "x", [x] or `x`
	tNumber
	tString
	tParam // $1, @p1, ?, :name
	tOp
)

type token struct {
	kind tokKind
	text string // for tIdent, as written; for tQuoted and tString, unquoted
	up   string // tIdent upper-cased
	// pos and end are where the token starts and ends in the text. Only
	// the KQL lexer sets them.
	pos, end int
}

const maxTokens = 20000

// lex splits sql into tokens. Comments are dropped.
func lex(sql string) ([]token, error) {
	var out []token
	r := []rune(sql)
	for i := 0; i < len(r); {
		if len(out) > maxTokens {
			return nil, fmt.Errorf("%w: too long", ErrUnsupported)
		}
		c := r[i]
		switch {
		case unicode.IsSpace(c):
			i++
		case c == '-' && i+1 < len(r) && r[i+1] == '-':
			for i < len(r) && r[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(r) && r[i+1] == '*':
			j := i + 2
			for j+1 < len(r) && !(r[j] == '*' && r[j+1] == '/') {
				j++
			}
			if j+1 >= len(r) {
				return nil, fmt.Errorf("%w: a comment isn't closed", ErrUnsupported)
			}
			i = j + 2
		case c == '\'':
			var b strings.Builder
			j := i + 1
			for ; j < len(r); j++ {
				if r[j] == '\'' {
					if j+1 < len(r) && r[j+1] == '\'' {
						b.WriteRune('\'')
						j++
						continue
					}
					break
				}
				if r[j] == '\\' {
					// A backslash means different things in different
					// dialects. Don't guess.
					return nil, fmt.Errorf("%w: a backslash in a string", ErrUnsupported)
				}
				b.WriteRune(r[j])
			}
			if j >= len(r) {
				return nil, fmt.Errorf("%w: a quote isn't closed", ErrUnsupported)
			}
			out = append(out, token{kind: tString, text: b.String()})
			i = j + 1
		case c == '"' || c == '`' || c == '[':
			closer := c
			if c == '[' {
				closer = ']'
			}
			var b strings.Builder
			j := i + 1
			for ; j < len(r); j++ {
				if r[j] == closer {
					if j+1 < len(r) && r[j+1] == closer {
						b.WriteRune(closer)
						j++
						continue
					}
					break
				}
				b.WriteRune(r[j])
			}
			if j >= len(r) || b.Len() == 0 {
				return nil, fmt.Errorf("%w: a quoted name isn't closed", ErrUnsupported)
			}
			out = append(out, token{kind: tQuoted, text: b.String()})
			i = j + 1
		case unicode.IsDigit(c) || (c == '.' && i+1 < len(r) && unicode.IsDigit(r[i+1])):
			j := i
			dot := false
			for j < len(r) && (unicode.IsDigit(r[j]) || (r[j] == '.' && !dot)) {
				if r[j] == '.' {
					dot = true
				}
				j++
			}
			if j < len(r) && (r[j] == 'e' || r[j] == 'E') {
				k := j + 1
				if k < len(r) && (r[k] == '+' || r[k] == '-') {
					k++
				}
				if k < len(r) && unicode.IsDigit(r[k]) {
					for k < len(r) && unicode.IsDigit(r[k]) {
						k++
					}
					j = k
				}
			}
			if j < len(r) && (unicode.IsLetter(r[j]) || r[j] == '_') {
				return nil, fmt.Errorf("%w: a number runs into a name", ErrUnsupported)
			}
			out = append(out, token{kind: tNumber, text: string(r[i:j])})
			i = j
		case c == '$' || c == '@' || c == '?' || (c == ':' && i+1 < len(r) && (unicode.IsLetter(r[i+1]) || r[i+1] == '_')):
			if c == '@' && i+1 < len(r) && r[i+1] == '@' {
				return nil, fmt.Errorf("%w: a server variable", ErrUnsupported)
			}
			j := i + 1
			for j < len(r) && (unicode.IsLetter(r[j]) || unicode.IsDigit(r[j]) || r[j] == '_') {
				j++
			}
			if c != '?' && j == i+1 {
				return nil, fmt.Errorf("%w: a stray %c", ErrUnsupported, c)
			}
			out = append(out, token{kind: tParam, text: string(r[i:j])})
			i = j
		case unicode.IsLetter(c) || c == '_':
			j := i
			for j < len(r) && (unicode.IsLetter(r[j]) || unicode.IsDigit(r[j]) || r[j] == '_' || r[j] == '$') {
				j++
			}
			s := string(r[i:j])
			out = append(out, token{kind: tIdent, text: s, up: strings.ToUpper(s)})
			i = j
		default:
			two := ""
			if i+1 < len(r) {
				two = string(r[i : i+2])
			}
			switch two {
			case "<>", "!=", "<=", ">=", "||", "::":
				out = append(out, token{kind: tOp, text: two})
				i += 2
				continue
			}
			switch c {
			case '=', '<', '>', '+', '-', '*', '/', '%', '(', ')', ',', '.', ';':
				out = append(out, token{kind: tOp, text: string(c)})
				i++
			default:
				return nil, fmt.Errorf("%w: the character %q", ErrUnsupported, c)
			}
		}
	}
	return append(out, token{kind: tEOF}), nil
}
