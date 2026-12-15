package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/countermark-dev/countermark/internal/ui"
)

// Example is one scenario in a command's help: a one-line title and a
// command you can copy.
type Example struct {
	Title   string `json:"title"`
	Command string `json:"command"`
}

// The flag annotations that hold a flag's docs. `countermark <cmd> --help`
// and the website's command pages both read them, so they can't disagree.
const (
	annWhen     = "when"
	annExample  = "example"
	annPlatform = "platform"
)

// flagDoc is what a flag's usage line doesn't say: when to use it, a real
// command that uses it, and the platform it's for, if only one.
type flagDoc struct {
	Name     string
	Platform string // "" for every platform
	When     string
	Example  string
}

// document attaches docs to flags already defined on fs. A name that isn't
// a flag is a bug, so it panics: the tests build every command.
func document(fs *pflag.FlagSet, docs ...flagDoc) {
	for _, d := range docs {
		if fs.Lookup(d.Name) == nil {
			panic("document: no flag --" + d.Name)
		}
		_ = fs.SetAnnotation(d.Name, annWhen, []string{d.When})
		_ = fs.SetAnnotation(d.Name, annExample, []string{d.Example})
		if d.Platform != "" {
			_ = fs.SetAnnotation(d.Name, annPlatform, []string{d.Platform})
		}
	}
}

func annotation(f *pflag.Flag, key string) string {
	if v := f.Annotations[key]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// withExamples sets a command's examples in cobra's Example field, as
// "# title" lines each followed by a command.
func withExamples(cmd *cobra.Command, ex ...Example) *cobra.Command {
	var b strings.Builder
	for i, e := range ex {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "# %s\n%s", e.Title, e.Command)
	}
	cmd.Example = b.String()
	return cmd
}

// examplesOf reads back the examples withExamples wrote.
func examplesOf(cmd *cobra.Command) []Example {
	var out []Example
	for _, l := range splitLines(cmd.Example) {
		switch {
		case strings.HasPrefix(l, "# "):
			out = append(out, Example{Title: strings.TrimPrefix(l, "# ")})
		case strings.TrimSpace(l) != "" && len(out) > 0 && out[len(out)-1].Command == "":
			out[len(out)-1].Command = strings.TrimSpace(l)
		}
	}
	return out
}

// commandPath is the command as you type it, without its arguments:
// "auth signout", "diff", "telemetry".
func commandPath(cmd *cobra.Command) string {
	var words []string
	for _, w := range strings.Fields(cmd.Use) {
		if strings.HasPrefix(w, "[") || strings.HasPrefix(w, "<") {
			break
		}
		words = append(words, w)
	}
	return strings.Join(words, " ")
}

// flagType is the value a flag takes, as help shows it.
func flagType(f *pflag.Flag) string {
	switch t := f.Value.Type(); t {
	case "bool":
		return ""
	case "int", "int64":
		return "int"
	case "stringSlice":
		return "list"
	default:
		return t
	}
}

// flagDefault is the default worth showing: none for off switches, zero,
// empty strings and empty lists.
func flagDefault(f *pflag.Flag) string {
	d := f.DefValue
	if d == "[]" || d == "" || (f.Value.Type() == "bool" && d == "false") || (flagType(f) == "int" && d == "0") {
		return ""
	}
	return d
}

// helpWidth keeps help readable: no wider than 80 columns, whatever the
// terminal, less the printer's two-space margin.
func helpWidth(m ui.Mode) int {
	w := m.Width
	if w <= 0 || w > 80 {
		w = 80
	}
	return w - 2
}

// wrap breaks text into lines of at most width columns, at spaces.
func wrap(text string, width int) []string {
	var lines []string
	line := ""
	for _, w := range splitLong(strings.Fields(text), width) {
		switch {
		case line == "":
			line = w
		case len(line)+1+len(w) <= width:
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

// splitLong breaks a word too long for a line, like a URL, after a slash.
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

// wrapCommand breaks a long command at spaces outside quotes, ending each
// broken line with a backslash, as a shell reads it.
func wrapCommand(cmd string, width int) []string {
	if len(cmd) <= width {
		return []string{cmd}
	}
	var words []string
	cur, quote := "", byte(0)
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ' ':
			words = append(words, cur)
			cur = ""
			continue
		}
		cur += string(c)
	}
	words = append(words, cur)
	// Keep a flag next to its value.
	var joined []string
	for i := 0; i < len(words); i++ {
		w := words[i]
		if strings.HasPrefix(w, "--") && !strings.Contains(w, "=") && i+1 < len(words) && !strings.HasPrefix(words[i+1], "-") {
			w += " " + words[i+1]
			i++
		}
		joined = append(joined, w)
	}
	words = joined
	var lines []string
	line := ""
	for _, w := range words {
		indent := ""
		if len(lines) > 0 {
			indent = "  "
		}
		if line != "" && len(indent)+len(line)+1+len(w)+2 > width {
			lines = append(lines, indent+line+" \\")
			line = w
			continue
		}
		if line == "" {
			line = w
		} else {
			line += " " + w
		}
	}
	indent := ""
	if len(lines) > 0 {
		indent = "  "
	}
	return append(lines, indent+line)
}

// commandHelp prints one command's help in the house style: what it does,
// usage, examples, and every flag with when to use it.
func (a *App) commandHelp(cmd *cobra.Command) {
	p := a.printer()
	m := p.M
	width := helpWidth(m)
	p.Blank()
	p.Line("%s", m.Bold("countermark "+commandPath(cmd))+"  "+m.Grey(cmd.Short))
	if cmd.Long != "" {
		p.Blank()
		for _, l := range wrap(strings.ReplaceAll(cmd.Long, "\n", " "), width) {
			p.Line("%s", l)
		}
	}
	p.Blank()
	p.Line("%s", m.Bold("Usage"))
	p.Line("  %s", cmd.UseLine())
	if ex := examplesOf(cmd); len(ex) > 0 {
		p.Blank()
		p.Line("%s", m.Bold("Examples"))
		for i, e := range ex {
			if i > 0 {
				p.Blank()
			}
			for _, l := range wrap(e.Title, width-2) {
				p.Line("  %s", m.Grey(l))
			}
			for _, l := range wrapCommand(e.Command, width-4) {
				p.Line("    %s", l)
			}
		}
	}
	groups, order := flagGroups(cmd.LocalFlags())
	for _, g := range order {
		p.Blank()
		title := "Flags"
		if g != "" {
			title = g + " flags"
		}
		p.Line("%s", m.Bold(title))
		printFlags(p, groups[g], width)
	}
	p.Blank()
	p.Line("%s", m.Grey("Global flags: --config --json --no-color --debug --quiet --device-code"))
	p.Line("%s", m.Grey("More examples: countermark.sh/docs/commands/"+strings.ReplaceAll(commandPath(cmd), " ", "-")))
	p.Blank()
}

// flagGroups splits flags into the ones for every platform ("") and one
// group per platform, in that order.
func flagGroups(fs *pflag.FlagSet) (map[string][]*pflag.Flag, []string) {
	groups := map[string][]*pflag.Flag{}
	var platforms []string
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		g := annotation(f, annPlatform)
		if _, ok := groups[g]; !ok && g != "" {
			platforms = append(platforms, g)
		}
		groups[g] = append(groups[g], f)
	})
	if len(groups[""]) > 0 {
		return groups, append([]string{""}, platforms...)
	}
	return groups, platforms
}

// printFlags prints flags in two columns: the flag, then what it does and,
// on the next line, when to use it.
func printFlags(p ui.Printer, flags []*pflag.Flag, width int) {
	m := p.M
	names := make([]string, len(flags))
	col := 0
	for i, f := range flags {
		n := "--" + f.Name
		if f.Shorthand != "" {
			n = "-" + f.Shorthand + ", " + n
		}
		if t := flagType(f); t != "" {
			n += " " + t
		}
		names[i] = n
		if len(n) > col && len(n) <= 22 {
			col = len(n)
		}
	}
	col += 3
	text := width - 2 - col
	for i, f := range flags {
		desc := f.Usage
		if d := flagDefault(f); d != "" {
			desc += " (default " + d + ")"
		}
		lines := wrap(desc, text)
		var when []string
		if w := annotation(f, annWhen); w != "" {
			when = wrap("When: "+w, text)
		}
		first := names[i]
		if len(first)+3 > col {
			p.Line("  %s", first)
			first = ""
		}
		for j, l := range append(lines, when...) {
			lead := ""
			if j == 0 {
				lead = first
			}
			if j >= len(lines) {
				l = m.Grey(l)
			}
			p.Line("  %s%s", ui.Pad(lead, col), l)
		}
	}
}
