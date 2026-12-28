package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// The scan in this file reads the text that tells people what to type -- the
// messages and help in this package, and the markdown they follow -- and
// requires every flag shown on a tsuku command to be one that command has.
//
// It exists because `tsuku verify` told users to run
// `tsuku install <tool> --reinstall` for two releases while no such flag was
// registered, so the advice failed with an unknown-flag error at exactly the
// moment the user needed it. It covers whole files rather than the messages
// known to have been wrong, because the next stale suggestion will be
// somewhere else.
//
// docs/designs, docs/prds, docs/briefs and docs/plans are left out on purpose.
// They record what was planned at the time, so a flag that was later renamed or
// never built is not a mistake there. The groups below are the pages people
// follow; the rest of docs is not read either.
//
// A flag that stands apart from its command ("use `--force` to overwrite it",
// "the `--mode` flag of `tsuku run`") is not checked, except in a table row:
// nothing in the text says for certain which command it belongs to. A command
// is only recognized by the program's name, so `verify --integrity` and
// `"$BINARY" install --force` aren't checked either. Nor is a command tsuku
// doesn't have when it stands in the middle of a sentence without quotes or a
// code span, where "tsuku" is more likely the subject.

// flagAdviceGroup is a set of files the scan reads together. Each group has to
// yield at least one checked flag, so a moved folder or a changed format can't
// make the scan pass by looking at nothing.
type flagAdviceGroup struct {
	name string // path relative to the repository root
	ext  string // for a directory: the files to read
}

var flagAdviceGroups = []flagAdviceGroup{
	{name: "cmd/tsuku", ext: ".go"},
	{name: "README.md"},
	{name: "CONTRIBUTING.md"},
	{name: "docs/ENVIRONMENT.md"},
	{name: "docs/guides", ext: ".md"},
	{name: "recipes/README.md"},
	{name: "plugins", ext: ".md"},
}

// flagAdvice is one flag the text shows on a tsuku command.
type flagAdvice struct {
	file    string
	line    int
	command string // "tsuku cache cleanup"
	flag    string // "--max-age", or "-y"
	missing bool   // tsuku has no such command
	known   bool   // the command has the flag
}

func (a flagAdvice) String() string {
	if a.missing {
		return fmt.Sprintf("%s:%d: there is no command '%s' to take the flag %s (write a placeholder as tsuku <command>)", a.file, a.line, a.command, a.flag)
	}
	return fmt.Sprintf("%s:%d: '%s' has no flag %s (write a placeholder as --<flag>)", a.file, a.line, a.command, a.flag)
}

// scanFlagAdvice reads one group below root and returns every flag it checked.
func scanFlagAdvice(root string, group flagAdviceGroup) ([]flagAdvice, error) {
	var found []flagAdvice
	err := filepath.WalkDir(filepath.Join(root, group.name), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, group.ext) || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		found = append(found, flagAdviceInText(filepath.ToSlash(rel), string(data))...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("%s: found no tsuku command with a flag; the scan is not looking at anything", group.name)
	}
	return found, nil
}

// adviceLine is a line of text after joining the lines it continues on.
// starts holds the offset in text at which each physical line begins, so a
// finding can name the line the flag is really on.
type adviceLine struct {
	text   string
	first  int
	starts []int
	fenced bool // inside a fenced code block
}

func (l adviceLine) lineAt(offset int) int {
	n := l.first
	for _, start := range l.starts {
		if offset >= start {
			n++
		}
	}
	return n
}

var fencePattern = regexp.MustCompile("^\\s*(```+)([^`]*)$")

// joinAdviceLines splits text into lines, joining a command that goes on after
// a backslash and, in markdown prose, a code span that wraps.
func joinAdviceLines(text string, markdown bool) []adviceLine {
	lines := strings.Split(text, "\n")
	var out []adviceLine
	fence := ""
	for i := 0; i < len(lines); i++ {
		if markdown {
			if m := fencePattern.FindStringSubmatch(lines[i]); m != nil {
				switch {
				case fence == "":
					fence = m[1]
					continue
				case strings.HasPrefix(m[1], fence) && strings.TrimSpace(m[2]) == "":
					fence = ""
					continue
				}
			}
		}
		l := adviceLine{text: lines[i], first: i + 1, fenced: fence != ""}
		for i+1 < len(lines) {
			body, continued := strings.CutSuffix(strings.TrimRight(l.text, " \t"), `\`)
			if !continued {
				wrapped := markdown && !l.fenced && strings.Count(l.text, "`")%2 == 1
				if !wrapped || strings.TrimSpace(lines[i+1]) == "" {
					break
				}
				body = l.text
			}
			i++
			l.text = body + " "
			l.starts = append(l.starts, len(l.text))
			l.text += lines[i]
		}
		out = append(out, l)
	}
	return out
}

// tsukuWord matches the program's name where a command can start. The name may
// carry a path or the suffix of a build: tsuku-test, or a release's platform.
// A colon is not allowed in the path, which keeps the repository's URL from
// reading as a command. In Go source the name can follow an escape:
// "Run:\n\ttsuku ...".
var tsukuWord = regexp.MustCompile("(^|[\\s`'\"(=|&;]|\\\\[nt])((?:[^\\s:`'\"(=|&;]*/)?tsuku(?:-test|-(?:linux|darwin)-(?:amd64|arm64))?)(?:[\\s`]|$)")

// goAdviceStart matches the text before a command that a Go message prints on a
// line of its own or after a label: "  tsuku ...", "\ttsuku ...", "Run: tsuku ...".
var goAdviceStart = regexp.MustCompile("([`'\":]|\\\\[nt])\\s*$")

// flagAdviceInText returns every flag that text shows on a tsuku command.
func flagAdviceInText(file, text string) []flagAdvice {
	markdown := strings.HasSuffix(file, ".md")
	var found []flagAdvice
	for _, l := range joinAdviceLines(text, markdown) {
		add := func(cmd adviceCommand, words []adviceWord) {
			for _, w := range words {
				for _, flag := range flagNames(cmd.cobra, w.text) {
					found = append(found, flagAdvice{
						file:    file,
						line:    l.lineAt(w.offset),
						command: cmd.name,
						flag:    flag,
						missing: cmd.cobra == nil,
						known:   cmd.cobra != nil && hasFlag(cmd.cobra, flag),
					})
				}
			}
		}

		var firstCommand *adviceCommand
		for pos := 0; pos < len(l.text); {
			m := tsukuWord.FindStringSubmatchIndex(l.text[pos:])
			if m == nil {
				break
			}
			start, end := pos+m[4], pos+m[5]
			words := commandWords(l.text, start, end)
			// Prose uses the program's name too ("tsuku looks for --x"). Text
			// that isn't written as a command is only checked when the words
			// after the name are one.
			written := l.fenced || strings.TrimSpace(l.text[:start]) == "" ||
				strings.ContainsAny(l.text[start-1:start], "`'\"") ||
				!markdown && goAdviceStart.MatchString(l.text[:start])
			cmd, ok := resolveCommand(words)
			if (ok || written) && !cmd.placeholder {
				add(cmd, words)
				if firstCommand == nil {
					firstCommand = &cmd
				}
			}
			pos = end
		}

		// A table row names a command and lists its flags, each in a code span
		// of its own. They belong to the first command in the row.
		if markdown && !l.fenced && firstCommand != nil && strings.HasPrefix(strings.TrimSpace(l.text), "|") {
			for _, m := range bareFlagSpan.FindAllStringSubmatchIndex(l.text, -1) {
				add(*firstCommand, commandWords(l.text, m[2], m[2]))
			}
		}
	}
	return found
}

// bareFlagSpan matches a code span that begins with a flag.
var bareFlagSpan = regexp.MustCompile("`(-[^`]*)`")

type adviceWord struct {
	text   string
	offset int
}

// commandWords splits the command whose name is text[start:end] into the words
// after that name. It stops where the shell or the surrounding text ends the
// command, so a flag of the next program in a pipeline is never read as
// tsuku's, and at a bare `--`, after which the words belong to the tool that
// `tsuku run` starts.
func commandWords(text string, start, end int) []adviceWord {
	stops := "`|;&)"
	if start > 0 && (text[start-1] == '\'' || text[start-1] == '"') {
		stops += text[start-1 : start]
	}

	var words []adviceWord
	for i := end; i < len(text); {
		if text[i] == ' ' || text[i] == '\t' {
			i++
			continue
		}
		if text[i] == '#' {
			break
		}
		wordStart := i
		for i < len(text) && text[i] != ' ' && text[i] != '\t' {
			if strings.IndexByte(stops, text[i]) >= 0 {
				// `2>&1` redirects; it doesn't end the command.
				if text[i] != '&' || text[i-1] != '>' {
					break
				}
			}
			// A quoted value is one word, whatever is in it.
			if (text[i] == '"' || text[i] == '\'') && (i == wordStart || text[i-1] == '=') {
				if n := strings.IndexByte(text[i+1:], text[i]); n >= 0 {
					i += n + 1
				}
			}
			i++
		}
		word := text[wordStart:i]
		if word == "--" {
			break
		}
		if word != "" {
			words = append(words, adviceWord{text: word, offset: wordStart})
		}
		if i < len(text) && strings.IndexByte(stops, text[i]) >= 0 {
			break
		}
	}
	return words
}

type adviceCommand struct {
	cobra *cobra.Command // nil when tsuku has no such command
	name  string
	// placeholder marks a word that stands for any command, as in
	// `tsuku <command> --help`. Its flags can't be checked.
	placeholder bool
}

// resolveCommand looks the command up the way the program does, subcommands
// and leading global flags included.
func resolveCommand(words []adviceWord) (adviceCommand, bool) {
	args := make([]string, len(words))
	for i, w := range words {
		args[i] = w.text
	}
	cmd, _, err := rootCmd.Find(args)
	if err != nil {
		name := args[slices.IndexFunc(args, func(arg string) bool { return !strings.HasPrefix(arg, "-") })]
		// Every command starts with a small letter; <command>, [command],
		// COMMAND, $cmd and ... don't.
		placeholder := name[0] < 'a' || name[0] > 'z'
		return adviceCommand{name: "tsuku " + name, placeholder: placeholder}, false
	}
	return adviceCommand{cobra: cmd, name: cmd.CommandPath()}, true
}

var (
	// A real flag has a letter or digit right after its dashes. A placeholder
	// such as --<flag>, --... or --$name does not, which is what tells the two
	// apart. An opening bracket marks an optional flag: [--json].
	longFlag  = regexp.MustCompile(`^\[?(--[A-Za-z0-9][A-Za-z0-9_-]*)`)
	shortFlag = regexp.MustCompile(`^\[?-([A-Za-z]+)`)
)

// flagNames returns the flags a word names: one for --name or --name=value, and
// one per letter for a group of short flags, up to the first that takes a value.
func flagNames(cmd *cobra.Command, word string) []string {
	if m := longFlag.FindStringSubmatch(word); m != nil {
		return []string{m[1]}
	}
	m := shortFlag.FindStringSubmatch(word)
	if m == nil {
		return nil
	}
	var names []string
	for _, letter := range m[1] {
		name := "-" + string(letter)
		names = append(names, name)
		if cmd != nil && takesValue(cmd, letter) {
			break
		}
	}
	return names
}

// hasFlag reports whether a flag is one of the command's own or a global one.
func hasFlag(cmd *cobra.Command, flag string) bool {
	// Cobra adds --help and --version when a command runs, not before. The first
	// call also merges the global flags into cmd.Flags().
	cmd.InitDefaultHelpFlag()
	cmd.InitDefaultVersionFlag()

	if name, ok := strings.CutPrefix(flag, "--"); ok {
		return cmd.Flag(name) != nil
	}
	return cmd.Flags().ShorthandLookup(strings.TrimPrefix(flag, "-")) != nil
}

// takesValue reports whether a short flag of the command is followed by a
// value. The global ones are all switches.
func takesValue(cmd *cobra.Command, letter rune) bool {
	f := cmd.Flags().ShorthandLookup(string(letter))
	return f != nil && f.NoOptDefVal == ""
}

// TestFlagAdviceNamesRegisteredFlags runs the scan on this repository.
func TestFlagAdviceNamesRegisteredFlags(t *testing.T) {
	for _, group := range flagAdviceGroups {
		t.Run(group.name, func(t *testing.T) {
			found, err := scanFlagAdvice(filepath.Join("..", ".."), group)
			if err != nil {
				t.Fatal(err)
			}
			for _, a := range found {
				if !a.known {
					t.Error(a)
				}
			}
			t.Logf("checked %d flags", len(found))
		})
	}

	// Part of this test, not one of its own: a pull request that changes only
	// the workflow runs nothing but this test.
	t.Run("workflow", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(docFlagWorkflow)))
		if err != nil {
			t.Fatal(err)
		}
		testName, _, _ := strings.Cut(t.Name(), "/")
		for _, problem := range docFlagWorkflowProblems(string(data), flagAdviceGroups, testName) {
			t.Error(problem)
		}
	})
}

// docFlagWorkflow runs the test above for a change to the documents alone.
const docFlagWorkflow = ".github/workflows/doc-flag-tests.yml"

// docFlagWorkflowProblems compares the workflow with what the test reads: push and
// pull_request have to list exactly the groups' documents and the workflow
// itself, and the job has to name the test.
//
// It reads text, not YAML, and knows only the lines the workflow needs. Any other
// line in a trigger, and any other key of the job or its steps, could keep the
// test from running, so it is reported rather than skipped. What the job's script
// does isn't checked.
func docFlagWorkflowProblems(workflow string, groups []flagAdviceGroup, testName string) []string {
	want := []string{"'" + docFlagWorkflow + "'"}
	for _, group := range groups {
		switch group.ext {
		case ".go": // a Go change runs the test in test.yml
		case "":
			want = append(want, "'"+group.name+"'")
		default:
			want = append(want, "'"+group.name+"/**/*"+group.ext+"'")
		}
	}
	workflow = regexp.MustCompile(`(?m)^\s*(#.*)?\n`).ReplaceAllString(workflow, "")

	triggers, jobs, _ := strings.Cut(workflow, "\njobs:\n")
	var problems []string
	for _, trigger := range []string{"push", "pull_request"} {
		block := regexp.MustCompile(`(?m)^  ` + trigger + `:\n((?:    .*\n)+)`).FindStringSubmatch(triggers)
		if block == nil {
			problems = append(problems, trigger+": not found")
			continue
		}
		list, found := strings.CutPrefix(block[1], "    branches: [main]\n    paths:\n")
		if !found {
			problems = append(problems, trigger+": has to start with `branches: [main]` and a list of paths")
			continue
		}
		var got []string
		for _, line := range strings.Split(strings.TrimSuffix(list, "\n"), "\n") {
			if path, found := strings.CutPrefix(line, "      - "); found {
				got = append(got, path)
			} else {
				problems = append(problems, fmt.Sprintf("%s: unknown line %q", trigger, strings.TrimSpace(line)))
			}
		}
		for _, path := range want {
			if !slices.Contains(got, path) {
				problems = append(problems, fmt.Sprintf("%s: %s doesn't start the test that reads it", trigger, path))
			}
		}
		for _, path := range got {
			if !slices.Contains(want, path) {
				problems = append(problems, fmt.Sprintf("%s: %s starts the test, which doesn't read it", trigger, path))
			}
		}
	}
	if !strings.Contains(workflow, "\n          TEST: "+testName+"\n") {
		problems = append(problems, "the job doesn't run "+testName)
	}
	known := []string{"name", "runs-on", "timeout-minutes", "steps", "uses", "with", "env", "run"}
	for _, m := range regexp.MustCompile(`(?m)^(?:    |      - |        )([^\s-][^:]*):`).FindAllStringSubmatch(jobs, -1) {
		if !slices.Contains(known, m[1]) {
			problems = append(problems, "unknown key in the job: "+m[1])
		}
	}
	return problems
}

// TestDocFlagWorkflow_CatchesDrift changes one side at a time and requires the
// comparison to name the difference.
func TestDocFlagWorkflow_CatchesDrift(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(docFlagWorkflow)))
	if err != nil {
		t.Fatal(err)
	}
	const testName = "TestFlagAdviceNamesRegisteredFlags"
	push, pullRequest, found := strings.Cut(string(data), "\n  pull_request:\n")
	if !found {
		t.Fatal("the workflow has no pull_request trigger")
	}
	pullRequest = "\n  pull_request:\n" + pullRequest
	add := func(s, line string) string {
		return strings.Replace(s, "      - 'README.md'\n", "      - 'README.md'\n"+line+"\n", 1)
	}
	const newPath = "      - 'docs/new.md'"
	badHead := func(trigger string) string {
		return trigger + ": has to start with `branches: [main]` and a list of paths"
	}
	drop := func(s string) string { return strings.Replace(s, "      - 'README.md'\n", "", 1) }
	added := append(slices.Clone(flagAdviceGroups), flagAdviceGroup{name: "docs/new", ext: ".md"})

	tests := []struct {
		name     string
		workflow string
		groups   []flagAdviceGroup
		testName string
		want     []string
	}{
		{"group only in the test", push + pullRequest, added, testName, []string{
			"push: 'docs/new/**/*.md' doesn't start the test that reads it",
			"pull_request: 'docs/new/**/*.md' doesn't start the test that reads it",
		}},
		{"path only in push", add(push, newPath) + pullRequest, flagAdviceGroups, testName, []string{"push: 'docs/new.md' starts the test, which doesn't read it"}},
		{"path only in pull_request", push + add(pullRequest, newPath), flagAdviceGroups, testName, []string{"pull_request: 'docs/new.md' starts the test, which doesn't read it"}},
		{"path without quotes", add(push, "      - docs/new.md") + pullRequest, flagAdviceGroups, testName, []string{"push: docs/new.md starts the test, which doesn't read it"}},
		{"path after a comment", add(push, "      # more\n\n"+newPath) + pullRequest, flagAdviceGroups, testName, []string{"push: 'docs/new.md' starts the test, which doesn't read it"}},
		{"documents excluded", push + add(pullRequest, `      - "!docs/guides/**"`), flagAdviceGroups, testName, []string{`pull_request: "!docs/guides/**" starts the test, which doesn't read it`}},
		{"path gone from push", drop(push) + pullRequest, flagAdviceGroups, testName, []string{"push: 'README.md' doesn't start the test that reads it"}},
		{"path gone from pull_request", push + drop(pullRequest), flagAdviceGroups, testName, []string{"pull_request: 'README.md' doesn't start the test that reads it"}},
		{"renamed test", push + pullRequest, flagAdviceGroups, "TestRenamed", []string{"the job doesn't run TestRenamed"}},
		{"job skipped on drafts", push + strings.Replace(pullRequest, "    runs-on:", "    if: ${{ !github.event.pull_request.draft }}\n    runs-on:", 1), flagAdviceGroups, testName, []string{"unknown key in the job: if"}},
		{"job waits for another", push + strings.Replace(pullRequest, "    runs-on:", "    needs: other\n    runs-on:", 1), flagAdviceGroups, testName, []string{"unknown key in the job: needs"}},
		{"step may fail", push + strings.Replace(pullRequest, "        env:", "        continue-on-error: true\n        env:", 1), flagAdviceGroups, testName, []string{"unknown key in the job: continue-on-error"}},
		{"documents ignored after the paths", push + "\n    paths-ignore: ['docs/guides/**']" + pullRequest, flagAdviceGroups, testName, []string{`push: unknown line "paths-ignore: ['docs/guides/**']"`}},
		{"documents ignored before the paths", push + strings.Replace(pullRequest, "    paths:\n", "    paths-ignore:\n      - 'docs/guides/**'\n    paths:\n", 1), flagAdviceGroups, testName, []string{badHead("pull_request")}},
		{"paths on one line", strings.Replace(push, "    paths:\n", "    paths: ['README.md']\n", 1) + pullRequest, flagAdviceGroups, testName, []string{badHead("push")}},
		{"another branch", strings.Replace(push, "[main]", "[release]", 1) + pullRequest, flagAdviceGroups, testName, []string{badHead("push")}},
		{"other pull request events", push + strings.Replace(pullRequest, "    branches:", "    types: [closed]\n    branches:", 1), flagAdviceGroups, testName, []string{badHead("pull_request")}},
		{"no push", strings.Replace(push, "\n  push:\n", "\n  workflow_dispatch:\n", 1) + pullRequest, flagAdviceGroups, testName, []string{"push: not found"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := docFlagWorkflowProblems(tt.workflow, tt.groups, tt.testName); !slices.Equal(got, tt.want) {
				t.Errorf("problems = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestFlagAdviceScan_CatchesPlantedFlags plants a wrong flag in every group,
// for each command people are most often told to run, and requires the scan to
// name the file and the line.
func TestFlagAdviceScan_CatchesPlantedFlags(t *testing.T) {
	for _, group := range flagAdviceGroups {
		file := group.name
		if group.ext != "" {
			file += "/nested/planted" + group.ext
		}
		for _, command := range []string{"install", "update", "remove", "verify"} {
			t.Run(group.name+" "+command, func(t *testing.T) {
				root := t.TempDir()
				path := filepath.Join(root, filepath.FromSlash(file))
				if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
					t.Fatal(err)
				}
				text := "First line.\n\nRun `tsuku " + command + " jq --quiet --planted` now.\n"
				if err := os.WriteFile(path, []byte(text), 0644); err != nil {
					t.Fatal(err)
				}

				found, err := scanFlagAdvice(root, group)
				if err != nil {
					t.Fatal(err)
				}
				want := fmt.Sprintf("%s:3: 'tsuku %s' has no flag --planted (write a placeholder as --<flag>)", file, command)
				if got := unknownAdvice(found); !slices.Equal(got, []string{want}) {
					t.Errorf("findings = %q, want %q", got, want)
				}
			})
		}
	}
}

// TestFlagAdviceScan_FailsOnEmptyGroup covers the ways a group can stop holding
// anything: its path is gone, or its text no longer shows a flag.
func TestFlagAdviceScan_FailsOnEmptyGroup(t *testing.T) {
	for _, group := range flagAdviceGroups {
		t.Run(group.name, func(t *testing.T) {
			root := t.TempDir()
			if _, err := scanFlagAdvice(root, group); err == nil {
				t.Error("scan of a missing path passed")
			}

			path := filepath.Join(root, filepath.FromSlash(group.name))
			if group.ext != "" {
				path = filepath.Join(path, "file"+group.ext)
			}
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("Run `tsuku install jq`.\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := scanFlagAdvice(root, group); err == nil {
				t.Error("scan of a file without flags passed")
			}
		})
	}
}

func unknownAdvice(found []flagAdvice) []string {
	var out []string
	for _, a := range found {
		if !a.known {
			out = append(out, a.String())
		}
	}
	return out
}

// TestFlagAdviceScan_NamesMissingCommand covers a command that was renamed or
// removed while the text still shows it.
func TestFlagAdviceScan_NamesMissingCommand(t *testing.T) {
	got := unknownAdvice(flagAdviceInText("x.md", "Run `tsuku frobnicate --json`."))
	want := []string{"x.md:1: there is no command 'tsuku frobnicate' to take the flag --json (write a placeholder as tsuku <command>)"}
	if !slices.Equal(got, want) {
		t.Errorf("findings = %q, want %q", got, want)
	}
}

// TestFlagAdviceInText covers how the scan reads a command. Each case lists
// every flag the scan has to check, as "line command flag", with a leading "!"
// on the ones it has to report.
func TestFlagAdviceInText(t *testing.T) {
	fenced := func(s string) string { return "```bash\n" + s + "\n```\n" }

	tests := []struct {
		name string
		file string // x.md when empty
		text string
		want []string
	}{
		{
			name: "own, global and built-in flags",
			text: fenced("tsuku install jq --reinstall --quiet -y -q --help\ntsuku --version"),
			want: []string{"2 tsuku install --reinstall", "2 tsuku install --quiet", "2 tsuku install -y", "2 tsuku install -q", "2 tsuku install --help", "3 tsuku --version"},
		},
		{
			name: "a flag of another command",
			text: fenced("tsuku remove jq --reinstall"),
			want: []string{"!2 tsuku remove --reinstall"},
		},
		{
			name: "subcommand",
			text: fenced("tsuku cache cleanup --max-age 7d --downloads"),
			want: []string{"2 tsuku cache cleanup --max-age", "!2 tsuku cache cleanup --downloads"},
		},
		{
			name: "global flag before the command",
			text: fenced("tsuku --quiet install jq --reinstall --nope"),
			want: []string{"2 tsuku install --quiet", "2 tsuku install --reinstall", "!2 tsuku install --nope"},
		},
		{
			name: "commands joined by a pipe or &&",
			text: fenced("tsuku eval jq --os linux | tsuku install --plan - --os linux && tsuku verify jq --integrity --plan x"),
			want: []string{"2 tsuku eval --os", "2 tsuku install --plan", "!2 tsuku install --os", "2 tsuku verify --integrity", "!2 tsuku verify --plan"},
		},
		{
			name: "flags of other programs",
			text: fenced("curl --fail x | sh -s -- --no-hooks; tsuku info jq --json 2>&1 | jq --raw-output .name\ngit clone https://github.com/tsukumogami/tsuku --depth 1"),
			want: []string{"2 tsuku info --json"},
		},
		{
			name: "after a redirect",
			text: fenced("tsuku info jq 2>&1 --nope"),
			want: []string{"!2 tsuku info --nope"},
		},
		{
			name: "arguments for the tool that run starts",
			text: fenced("tsuku run --mode auto jq -- --arg foo bar"),
			want: []string{"2 tsuku run --mode"},
		},
		{
			name: "command substitution and comment",
			text: fenced("apk add $(tsuku info --deps-only jq) --no-cache\ntsuku install jq --fresh  # not --cached"),
			want: []string{"2 tsuku info --deps-only", "3 tsuku install --fresh"},
		},
		{
			name: "line breaks after a backslash",
			text: fenced("tsuku eval jq --os linux | \\\n  tsuku install \\\n    --plan - \\\n    --nope"),
			want: []string{"2 tsuku eval --os", "4 tsuku install --plan", "!5 tsuku install --nope"},
		},
		{
			name: "code span that is never closed",
			text: "A stray ` here.\n\ntsuku verify jq --nope",
			want: []string{"!3 tsuku verify --nope"},
		},
		{
			name: "command at the end of a sentence",
			text: "Then run tsuku list. The option --nope is not one of its flags.",
		},
		{
			name: "a row in a code block is not a table",
			text: fenced("| tsuku list | `--nope` |"),
		},
		{
			name: "code span that wraps",
			text: "Run `tsuku install jq\n--nope` and `tsuku verify\njq --integrity`.",
			want: []string{"!2 tsuku install --nope", "3 tsuku verify --integrity"},
		},
		{
			name: "placeholders",
			text: fenced("tsuku install <tool> --<flag> --... --$name [--json] [--nope]"),
			want: []string{"2 tsuku install --json", "!2 tsuku install --nope"},
		},
		{
			name: "values",
			text: fenced("tsuku install jq --env A=\"--x | --y\" --env '--z' --from=github:jqlang/jq"),
			want: []string{"2 tsuku install --env", "2 tsuku install --env", "2 tsuku install --from"},
		},
		{
			name: "grouped short flags",
			text: fenced("tsuku install jq -qy -yx\ntsuku plan export jq -oplan.json"),
			want: []string{"2 tsuku install -q", "2 tsuku install -y", "2 tsuku install -y", "!2 tsuku install -x", "3 tsuku plan export -o"},
		},
		{
			name: "other names of the binary",
			text: fenced("./tsuku verify --nope\nA=1 /opt/bin/tsuku verify --nope\n./tsuku-test verify --nope\n./tsuku-linux-amd64 verify --nope"),
			want: []string{"!2 tsuku verify --nope", "!3 tsuku verify --nope", "!4 tsuku verify --nope", "!5 tsuku verify --nope"},
		},
		{
			name: "a command that doesn't exist",
			text: "Run `tsuku frobnicate --json`, but tsuku itself never adds --json.",
			want: []string{"!1 tsuku frobnicate --json"},
		},
		{
			name: "placeholder for the command",
			text: fenced("tsuku <command> --help\ntsuku [command] --nope\ntsuku COMMAND --nope\ntsuku $cmd --nope\ntsuku ... --nope\ntsuku --quiet <command>"),
		},
		{
			name: "table row",
			text: "| `tsuku plan export <tool>` | For `tsuku install --plan` | `-o`, `--nope`, `--output FILE` |\n| `X` | `--other` |",
			want: []string{"1 tsuku install --plan", "1 tsuku plan export -o", "!1 tsuku plan export --nope", "1 tsuku plan export --output"},
		},
		{
			name: "fence inside a longer fence",
			text: "````\n```\nA=1 tsuku frobnicate --a\n```\nA=1 tsuku frobnicate --b\n````\nThen tsuku says --c.",
			want: []string{"!3 tsuku frobnicate --a", "!5 tsuku frobnicate --b"},
		},
		{
			name: "messages in Go source",
			file: "x.go",
			text: "sb.WriteString(\"Run 'tsuku install <tool> --reinstall' to restore it, not --nope\")\nfmt.Print(\"  tsuku update --all\\n\", \"--nope\")\n// tsuku on its own, for --help",
			want: []string{"1 tsuku install --reinstall", "2 tsuku update --all"},
		},
		{
			name: "commands that a Go message prints after an escape, a label or spaces",
			file: "x.go",
			text: "\"Try:\\ntsuku install jq --nope\"\n\"\\ttsuku verify jq --nope\"\n\"Run: tsuku frobnicate --a\"\n\"  tsuku frobnicate --b\"\n// the program tsuku has no --c",
			want: []string{"!1 tsuku install --nope", "!2 tsuku verify --nope", "!3 tsuku frobnicate --a", "!4 tsuku frobnicate --b"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := tt.file
			if file == "" {
				file = "x.md"
			}
			var got []string
			for _, a := range flagAdviceInText(file, tt.text) {
				s := fmt.Sprintf("%d %s %s", a.line, a.command, a.flag)
				if !a.known {
					s = "!" + s
				}
				got = append(got, s)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("checked flags:\n got %q\nwant %q", got, tt.want)
			}
		})
	}
}
