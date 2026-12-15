package cli

import (
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// commands returns every command people can run, as the help shows them.
func commands(t *testing.T) (*cobra.Command, []*cobra.Command) {
	t.Helper()
	root := (&App{}).root()
	var out []*cobra.Command
	for _, c := range root.Commands() {
		if !c.Hidden && c.Name() != "help" {
			out = append(out, c)
		}
	}
	if len(out) < 11 {
		t.Fatalf("only %d commands", len(out))
	}
	return root, out
}

// shellWords splits a command line into words, keeping quoted parts whole.
func shellWords(s string) []string {
	var out []string
	cur, quote, any := "", byte(0), false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur += string(c)
			}
		case c == '"' || c == '\'':
			quote, any = c, true
		case c == ' ':
			if cur != "" || any {
				out = append(out, cur)
			}
			cur, any = "", false
		default:
			cur += string(c)
		}
	}
	if cur != "" || any {
		out = append(out, cur)
	}
	return out
}

// parses checks that an example is a real command: each countermark
// command in it runs with --help added, which parses every flag.
func parses(t *testing.T, where, line string) {
	t.Helper()
	for _, part := range strings.Split(line, "&&") {
		w := shellWords(strings.TrimSpace(part))
		if len(w) == 0 || w[0] != "countermark" {
			t.Errorf("%s: %q isn't a countermark command", where, part)
			continue
		}
		if r := cm(t, append(w[1:], "--help")...); r.code != 0 {
			t.Errorf("%s: %q doesn't parse: %s", where, part, r.err)
		}
	}
}

func checkFlags(t *testing.T, where string, fs *pflag.FlagSet) {
	t.Helper()
	fs.VisitAll(func(f *pflag.Flag) {
		if f.Hidden || f.Name == "help" {
			return
		}
		when, ex := annotation(f, annWhen), annotation(f, annExample)
		if when == "" || ex == "" {
			t.Errorf("%s --%s needs a when and an example: document(...) next to the flag", where, f.Name)
			return
		}
		if !strings.Contains(ex, "--"+f.Name) {
			t.Errorf("%s --%s: its example %q doesn't use it", where, f.Name, ex)
		}
		parses(t, where+" --"+f.Name, ex)
	})
}

// Every command has 2 to 4 examples, and every flag says when to use it
// with a real example. The website's command pages read the same strings.
func TestEveryCommandAndFlagIsDocumented(t *testing.T) {
	root, cmds := commands(t)
	checkFlags(t, "global", root.PersistentFlags())
	for _, c := range cmds {
		name := commandPath(c)
		ex := examplesOf(c)
		if len(ex) < 2 || len(ex) > 4 {
			t.Errorf("%s has %d examples; give it 2 to 4 with withExamples", name, len(ex))
		}
		for _, e := range ex {
			if e.Title == "" || e.Command == "" {
				t.Errorf("%s: example %+v needs a title and a command", name, e)
				continue
			}
			if !strings.HasPrefix(e.Command, "countermark "+name) {
				t.Errorf("%s: example %q doesn't run %s", name, e.Command, name)
			}
			parses(t, name, e.Command)
		}
		checkFlags(t, name, c.LocalNonPersistentFlags())
	}
}

var spaces = regexp.MustCompile(`\s+`)

// flat joins wrapped help lines back up, so a check can find a sentence
// whatever the width.
func flat(s string) string {
	s = strings.ReplaceAll(s, " \\\n", " ")
	return spaces.ReplaceAllString(s, " ")
}

func TestHelpShowsExamplesAndWhenToUseEachFlag(t *testing.T) {
	_, cmds := commands(t)
	for _, c := range cmds {
		name := commandPath(c)
		r := cm(t, append(strings.Fields(name), "--help")...)
		if r.code != 0 {
			t.Fatalf("%s --help: exit %d %s", name, r.code, r.err)
		}
		out := flat(r.out)
		for _, want := range []string{"countermark " + name + " " + c.Short, "Usage", "Examples", "Global flags"} {
			if !strings.Contains(out, want) {
				t.Errorf("%s --help doesn't show %q:\n%s", name, want, r.out)
			}
		}
		for _, e := range examplesOf(c) {
			if !strings.Contains(out, e.Title) || !strings.Contains(out, e.Command) {
				t.Errorf("%s --help doesn't show the example %q:\n%s", name, e.Command, r.out)
			}
		}
		c.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			if f.Hidden {
				return
			}
			if !strings.Contains(out, "--"+f.Name) || !strings.Contains(out, "When: "+annotation(f, annWhen)) {
				t.Errorf("%s --help doesn't show --%s with when to use it:\n%s", name, f.Name, r.out)
			}
			if p := annotation(f, annPlatform); p != "" && !strings.Contains(out, p+" flags") {
				t.Errorf("%s --help doesn't group --%s under %s:\n%s", name, f.Name, p, r.out)
			}
		})
		for _, l := range strings.Split(r.out, "\n") {
			if len(l) > 80 {
				t.Errorf("%s --help has a line wider than 80 columns:\n%s", name, l)
			}
		}
	}
}

func TestWrapCommandKeepsFlagsWithValues(t *testing.T) {
	got := wrapCommand(`countermark init --yes --agent fabric:SalesAgent --workspace "Sales Analytics"`, 60)
	want := []string{`countermark init --yes --agent fabric:SalesAgent \`, `  --workspace "Sales Analytics"`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestReferenceCarriesHelp(t *testing.T) {
	cmds, global := Reference()
	for _, f := range global {
		if f.When == "" || f.Example == "" {
			t.Errorf("global --%s has no when or example in the reference", f.Name)
		}
	}
	for _, c := range cmds {
		if len(c.Examples) < 2 {
			t.Errorf("%s has %d examples in the reference", c.Name, len(c.Examples))
		}
		for _, f := range c.Flags {
			if f.When == "" || f.Example == "" {
				t.Errorf("%s --%s has no when or example in the reference", c.Name, f.Name)
			}
		}
	}
}
