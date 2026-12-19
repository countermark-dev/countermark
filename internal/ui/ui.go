// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Izusoft Technologies and the Countermark contributors

// Package ui draws every terminal screen. Colour only ever means something:
// green pass, red fail, amber unclear or warning, blue paths and links, grey
// hints, bold white for the one number that matters. Plain mode turns on when
// stdout isn't a terminal, when CI=true, with NO_COLOR or with --no-color.
package ui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"
	"golang.org/x/term"
)

// Mode is how output is drawn.
type Mode struct {
	Color   bool // ANSI colours and Unicode symbols
	Animate bool // spinners and redrawing lines
	Width   int
}

// Plain is no colour, no animation.
var Plain = Mode{Width: 80}

// Rich is colour and animation, for golden tests of the terminal screens.
var Rich = Mode{Color: true, Width: 80}

// Detect works out the mode for a file, usually os.Stdout.
func Detect(f *os.File, noColor bool) Mode {
	tty := f != nil && term.IsTerminal(int(f.Fd()))
	_, noColorEnv := os.LookupEnv("NO_COLOR")
	ci := strings.EqualFold(os.Getenv("CI"), "true") || os.Getenv("CI") == "1"
	m := Mode{Width: 80}
	if tty {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 20 {
			m.Width = w
		}
	}
	if !tty || ci {
		return m
	}
	m.Animate = true
	if noColor || noColorEnv || os.Getenv("TERM") == "dumb" {
		return m
	}
	m.Color = enableVT(f)
	return m
}

const (
	reset  = "\x1b[0m"
	bold   = "\x1b[1m"
	green  = "\x1b[32m"
	red    = "\x1b[31m"
	amber  = "\x1b[33m"
	blue   = "\x1b[34m"
	grey   = "\x1b[90m"
	white  = "\x1b[97m"
	invGrn = "\x1b[42;30m"
	invAmb = "\x1b[43;30m"
	invBlu = "\x1b[44;97m"
)

func (m Mode) paint(code, s string) string {
	if !m.Color || s == "" {
		return s
	}
	return code + s + reset
}

// Green is for pass, done and ready.
func (m Mode) Green(s string) string { return m.paint(green, s) }

// Red is for fail and error.
func (m Mode) Red(s string) string { return m.paint(red, s) }

// Amber is for unclear and warnings.
func (m Mode) Amber(s string) string { return m.paint(amber, s) }

// Blue is for links and file paths.
func (m Mode) Blue(s string) string { return m.paint(blue, s) }

// Grey is for hints.
func (m Mode) Grey(s string) string { return m.paint(grey, s) }

// Bold is for headings.
func (m Mode) Bold(s string) string { return m.paint(bold, s) }

// Number is bold white: the one number that matters.
func (m Mode) Number(s string) string { return m.paint(bold+white, s) }

// Ok is the pass symbol. Each symbol below has a plain fallback.
func (m Mode) Ok() string {
	if m.Color {
		return m.Green("✓")
	}
	return "[ok]"
}

// Status is a check's state as a symbol and a word, so a screen reader
// reads the word: "✓ ok" in colour, "[ok]" in plain text.
func (m Mode) Status(state string) string {
	switch state {
	case "ok":
		if m.Color {
			return m.Green("✓ ok")
		}
	case "fail":
		if m.Color {
			return m.Red("✗ fail")
		}
	case "warn":
		if m.Color {
			return m.Amber("! warn")
		}
	}
	return "[" + state + "]"
}

func (m Mode) FailSym() string {
	if m.Color {
		return m.Red("✗")
	}
	return "[fail]"
}

func (m Mode) Warn() string {
	if m.Color {
		return m.Amber("!")
	}
	return "[warn]"
}

func (m Mode) Unclear() string {
	if m.Color {
		return m.Amber("?")
	}
	return "[unclear]"
}

func (m Mode) StepSym() string {
	if m.Color {
		return "◆"
	}
	return "*"
}

func (m Mode) Arrow() string {
	if m.Color {
		return "→"
	}
	return "->"
}

func (m Mode) Logo() string {
	if m.Color {
		return m.Green("◉")
	}
	return ""
}

// Bar draws a progress bar: ▰▰▰▱▱ or [###--].
func (m Mode) Bar(done, total, width int) string {
	if total <= 0 {
		total = 1
	}
	if done > total {
		done = total
	}
	fill := done * width / total
	if m.Color {
		return strings.Repeat("▰", fill) + strings.Repeat("▱", width-fill)
	}
	return "[" + strings.Repeat("#", fill) + strings.Repeat("-", width-fill) + "]"
}

// Grade draws a grade badge. A and B count in the score; C is shown but kept out.
func (m Mode) Grade(g string) string {
	if !m.Color {
		return g
	}
	switch g {
	case "A":
		return invGrn + " A " + reset
	case "B":
		return invBlu + " B " + reset
	default:
		return invAmb + " C " + reset
	}
}

// Pad pads s to width, ignoring colour codes.
func Pad(s string, width int) string {
	n := VisibleLen(s)
	if n >= width {
		return s + " "
	}
	return s + strings.Repeat(" ", width-n)
}

// VisibleLen counts the characters a person sees.
func VisibleLen(s string) int {
	n, in := 0, false
	for _, r := range s {
		switch {
		case r == '\x1b':
			in = true
		case in && r == 'm':
			in = false
		case !in:
			n++
		}
	}
	return n
}

// Columns counts the terminal columns s takes, ignoring colour codes. Wide
// characters, like most CJK, take two.
func Columns(s string) int {
	n, in := 0, false
	for _, r := range s {
		switch {
		case r == '\x1b':
			in = true
		case in:
			if r == 'm' {
				in = false
			}
		default:
			n += runewidth.RuneWidth(r)
		}
	}
	return n
}

// Wrap breaks text into lines of at most width columns, at spaces. A word
// too long for a line, like a URL, is broken after a slash. Colour codes
// don't count towards the width.
func Wrap(text string, width int) []string {
	var lines []string
	line := ""
	for _, w := range splitLong(strings.Fields(text), width) {
		switch {
		case line == "":
			line = w
		case Columns(line)+1+Columns(w) <= width:
			line += " " + w
		default:
			lines = append(lines, line)
			line = w
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}

// splitLong breaks a word too long for a line after a slash.
func splitLong(words []string, width int) []string {
	var out []string
	for _, w := range words {
		for len(w) > width {
			i := strings.LastIndex(w[:width], "/")
			if i <= 0 {
				break
			}
			out = append(out, w[:i+1])
			w = w[i+1:]
		}
		out = append(out, w)
	}
	return out
}

// Fit cuts s to at most n terminal columns, keeping its colour codes, and
// ends it with an ellipsis when it was cut. A live view uses it so no line
// wraps: a wrapped line takes two rows, and redrawing would then move the
// cursor up too few rows and leave old lines behind.
func Fit(s string, n int) string {
	if n < 2 || Columns(s) <= n {
		return s
	}
	var b strings.Builder
	w, in, colour := 0, false, false
	for _, r := range s {
		if r == '\x1b' {
			in, colour = true, true
			b.WriteRune(r)
			continue
		}
		if in {
			b.WriteRune(r)
			if r == 'm' {
				in = false
			}
			continue
		}
		rw := runewidth.RuneWidth(r)
		if w+rw > n-1 {
			break
		}
		b.WriteRune(r)
		w += rw
	}
	b.WriteString("…")
	if colour {
		b.WriteString("\x1b[0m")
	}
	return b.String()
}

// Truncate cuts s to n characters with an ellipsis.
func Truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// Duration writes 6m 12s, 9s or 320 ms.
func Duration(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	default:
		d = d.Round(time.Second)
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	}
}

// DurationCompact writes 6m41s for plain mode.
func DurationCompact(d time.Duration) string {
	return strings.ReplaceAll(Duration(d), " ", "")
}

// Printer writes lines with a two-space margin.
type Printer struct {
	W io.Writer
	M Mode
}

// Line prints one indented line.
func (p Printer) Line(format string, a ...any) {
	fmt.Fprintln(p.W, p.clean("  "+fmt.Sprintf(format, a...)))
}

// Blank prints an empty line.
func (p Printer) Blank() { fmt.Fprintln(p.W) }

// Raw prints a line with no margin (plain mode lines).
func (p Printer) Raw(format string, a ...any) { fmt.Fprintln(p.W, p.clean(fmt.Sprintf(format, a...))) }

// plainText swaps the few non-ASCII marks used in copy for ASCII ones.
var plainText = strings.NewReplacer("·", "-", "≠", "!=", "…", "...", "→", "->", "▲", "+", "▼", "-")

// clean trims trailing spaces and, in plain mode, keeps output ASCII.
func (p Printer) clean(s string) string {
	s = strings.TrimRight(s, " ")
	if !p.M.Color {
		s = plainText.Replace(s)
	}
	return s
}

// Problem is an error or warning in the three-line format:
// what happened, why it matters, and the exact command that fixes it.
type Problem struct {
	What  string
	Why   []string
	Fixes []Fix
	Note  string // a closing line, like "88 of 140 answers saved. Nothing was lost."
	Warn  bool
}

// Fix is one way out.
type Fix struct {
	Label   string // "Fix", "Or"
	Text    string // "run slower:"
	Command string // "countermark run --concurrency 1"
}

// Problem prints a problem block.
func (p Printer) Problem(pr Problem) {
	m := p.M
	sym := m.FailSym()
	if pr.Warn {
		sym = m.Warn()
	}
	if m.Color {
		p.Line("%s %s", sym, m.Bold(pr.What))
	} else {
		p.Raw("%s %s", sym, pr.What)
	}
	if len(pr.Why) > 0 {
		if m.Color {
			p.Blank()
		}
		for _, w := range pr.Why {
			if m.Color {
				p.Line("%s", w)
			} else {
				p.Raw("  %s", w)
			}
		}
	}
	if len(pr.Fixes) > 0 && m.Color {
		p.Blank()
	}
	for _, f := range pr.Fixes {
		label := f.Label
		if label == "" {
			label = "Fix"
		}
		line := fmt.Sprintf("%s %s: %s", m.Arrow(), label, strings.TrimSpace(f.Text+" "+m.Blue(f.Command)))
		if m.Color {
			p.Line("%s", line)
		} else {
			p.Raw("  %s", line)
		}
	}
	if pr.Note != "" {
		if m.Color {
			p.Blank()
			p.Line("%s", pr.Note)
		} else {
			p.Raw("  %s", pr.Note)
		}
	}
}
