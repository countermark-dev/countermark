// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package pyread reads the Python an agent wrote, usually pandas, and works
// out what it asks of the data: which columns it adds up, how it filters and
// which period it covers. It parses the code. It never runs it.
package pyread

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokKind int

const (
	tEOF tokKind = iota
	tName
	tNum
	tStr
	tOp
	tNewline
	tIndent
	tDedent
)

type token struct {
	kind  tokKind
	text  string // the source text; for strings, the decoded value
	start int
	end   int
	fstr  bool // an f-string: its value isn't known
}

func (t token) String() string {
	switch t.kind {
	case tEOF:
		return "end of code"
	case tNewline:
		return "end of line"
	case tIndent:
		return "indent"
	case tDedent:
		return "dedent"
	}
	return fmt.Sprintf("%q", t.text)
}

// Operators, longest first so "**=" wins over "**" and "*".
var operators = []string{
	"**=", "//=", ">>=", "<<=", "...",
	"->", ":=", "**", "//", "==", "!=", "<=", ">=", "<<", ">>",
	"+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "@=",
	"+", "-", "*", "/", "%", "@", "&", "|", "^", "~", "<", ">",
	"(", ")", "[", "]", "{", "}", ",", ":", ".", ";", "=",
}

// lex splits Python source into tokens, with NEWLINE, INDENT and DEDENT the
// way Python's own tokenizer makes them.
func lex(src string) ([]token, error) {
	var toks []token
	indents := []int{0}
	depth := 0
	i := 0
	atLineStart := true
	for i < len(src) {
		if atLineStart && depth == 0 {
			// Measure the indent of a line that has code on it.
			col, j := 0, i
			for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
				if src[j] == '\t' {
					col += 8 - col%8
				} else {
					col++
				}
				j++
			}
			if j >= len(src) {
				break // only spaces left
			}
			if src[j] == '#' || src[j] == '\n' || src[j] == '\r' {
				// Blank or comment-only lines don't count.
				for j < len(src) && src[j] != '\n' {
					j++
				}
				i = j + 1
				continue
			}
			if src[j] == '\\' && j+1 < len(src) && (src[j+1] == '\n' || src[j+1] == '\r') {
				i = j
				atLineStart = false
				continue
			}
			switch top := indents[len(indents)-1]; {
			case col > top:
				indents = append(indents, col)
				toks = append(toks, token{kind: tIndent, start: j, end: j})
			case col < top:
				for col < indents[len(indents)-1] {
					indents = indents[:len(indents)-1]
					toks = append(toks, token{kind: tDedent, start: j, end: j})
				}
				if col != indents[len(indents)-1] {
					return nil, fmt.Errorf("the indent at offset %d doesn't match any outer block", j)
				}
			}
			i = j
			atLineStart = false
		}
		c := src[i]
		switch {
		case c == ' ' || c == '\t' || c == '\f':
			i++
		case c == '\r':
			i++
		case c == '\n':
			if depth == 0 {
				toks = append(toks, token{kind: tNewline, start: i, end: i + 1})
				atLineStart = true
			}
			i++
		case c == '#':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case c == '\\':
			// Line continuation.
			j := i + 1
			if j < len(src) && src[j] == '\r' {
				j++
			}
			if j >= len(src) || src[j] != '\n' {
				return nil, fmt.Errorf("a stray backslash at offset %d", i)
			}
			i = j + 1
		case isDigit(c) || (c == '.' && i+1 < len(src) && isDigit(src[i+1])):
			j := lexNumber(src, i)
			toks = append(toks, token{kind: tNum, text: src[i:j], start: i, end: j})
			i = j
		default:
			r, size := utf8.DecodeRuneInString(src[i:])
			if r == '_' || unicode.IsLetter(r) {
				j := i + size
				for j < len(src) {
					r2, s2 := utf8.DecodeRuneInString(src[j:])
					if r2 != '_' && !unicode.IsLetter(r2) && !unicode.IsDigit(r2) {
						break
					}
					j += s2
				}
				word := src[i:j]
				if j < len(src) && (src[j] == '\'' || src[j] == '"') && isStringPrefix(word) {
					tok, err := lexString(src, i, j)
					if err != nil {
						return nil, err
					}
					toks = append(toks, tok)
					i = tok.end
					continue
				}
				toks = append(toks, token{kind: tName, text: word, start: i, end: j})
				i = j
				continue
			}
			if c == '\'' || c == '"' {
				tok, err := lexString(src, i, i)
				if err != nil {
					return nil, err
				}
				toks = append(toks, tok)
				i = tok.end
				continue
			}
			op := ""
			for _, o := range operators {
				if strings.HasPrefix(src[i:], o) {
					op = o
					break
				}
			}
			if op == "" {
				return nil, fmt.Errorf("an unexpected %q at offset %d", r, i)
			}
			switch op {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth == 0 {
					return nil, fmt.Errorf("an unmatched %q at offset %d", op, i)
				}
				depth--
			}
			toks = append(toks, token{kind: tOp, text: op, start: i, end: i + len(op)})
			i += len(op)
		}
	}
	if depth != 0 {
		return nil, fmt.Errorf("a bracket is never closed")
	}
	if n := len(toks); n > 0 && toks[n-1].kind != tNewline && toks[n-1].kind != tDedent {
		toks = append(toks, token{kind: tNewline, start: len(src), end: len(src)})
	}
	for len(indents) > 1 {
		indents = indents[:len(indents)-1]
		toks = append(toks, token{kind: tDedent, start: len(src), end: len(src)})
	}
	toks = append(toks, token{kind: tEOF, start: len(src), end: len(src)})
	return toks, nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func lexNumber(src string, i int) int {
	j := i
	if src[j] == '0' && j+1 < len(src) && strings.ContainsRune("xXoObB", rune(src[j+1])) {
		j += 2
		for j < len(src) && (isHex(src[j]) || src[j] == '_') {
			j++
		}
		return j
	}
	for j < len(src) && (isDigit(src[j]) || src[j] == '_') {
		j++
	}
	if j < len(src) && src[j] == '.' {
		j++
		for j < len(src) && (isDigit(src[j]) || src[j] == '_') {
			j++
		}
	}
	if j < len(src) && (src[j] == 'e' || src[j] == 'E') {
		k := j + 1
		if k < len(src) && (src[k] == '+' || src[k] == '-') {
			k++
		}
		if k < len(src) && isDigit(src[k]) {
			j = k
			for j < len(src) && isDigit(src[j]) {
				j++
			}
		}
	}
	if j < len(src) && (src[j] == 'j' || src[j] == 'J') {
		j++
	}
	return j
}

func isHex(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isStringPrefix(w string) bool {
	switch strings.ToLower(w) {
	case "r", "u", "f", "b", "br", "rb", "fr", "rf":
		return true
	}
	return false
}

// lexString reads a string literal whose prefix starts at start and whose
// opening quote is at q.
func lexString(src string, start, q int) (token, error) {
	prefix := strings.ToLower(src[start:q])
	raw := strings.Contains(prefix, "r")
	quote := src[q : q+1]
	if strings.HasPrefix(src[q:], strings.Repeat(quote, 3)) {
		quote = strings.Repeat(quote, 3)
	}
	var b strings.Builder
	i := q + len(quote)
	for {
		if i >= len(src) {
			return token{}, fmt.Errorf("a string at offset %d is never closed", start)
		}
		if strings.HasPrefix(src[i:], quote) {
			break
		}
		c := src[i]
		if c == '\n' && len(quote) == 1 {
			return token{}, fmt.Errorf("a string at offset %d runs past the end of its line", start)
		}
		if c == '\\' && i+1 < len(src) {
			n := src[i+1]
			if raw {
				b.WriteByte(c)
				b.WriteByte(n)
				i += 2
				continue
			}
			switch n {
			case 'n':
				b.WriteByte('\n')
			case 't':
				b.WriteByte('\t')
			case 'r':
				b.WriteByte('\r')
			case '\\', '\'', '"':
				b.WriteByte(n)
			case '\n':
			default:
				b.WriteByte(c)
				b.WriteByte(n)
			}
			i += 2
			continue
		}
		b.WriteByte(c)
		i++
	}
	end := i + len(quote)
	return token{kind: tStr, text: b.String(), start: start, end: end, fstr: strings.Contains(prefix, "f")}, nil
}
