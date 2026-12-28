package functional

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestCIJobRunsEveryScenario checks that the Functional Tests job runs the
// whole suite and nothing else, on every event that starts it.
//
// The job once ran `make test-functional-critical` on most pull requests under
// the same check name, so a green check didn't mean the other scenarios had
// run, and a regression in one of them showed up only on main.
func TestCIJobRunsEveryScenario(t *testing.T) {
	path := filepath.Join("..", "..", ".github", "workflows", "test.yml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the workflow: %v", err)
	}

	_, rest, found := strings.Cut(string(data), "\n  functional-tests:\n")
	if !found {
		t.Fatalf("%s has no functional-tests job; this check would pass vacuously", path)
	}
	// Comments may name either target or a filter; only what runs counts.
	comments := regexp.MustCompile(`(?m)^\s*#.*$`)
	// The job ends at the next line indented by two spaces or fewer.
	job := rest
	if end := regexp.MustCompile(`(?m)^ {0,2}\S`).FindStringIndex(rest); end != nil {
		job = rest[:end[0]]
	}
	job = comments.ReplaceAllString(job, "")

	want := []string{"make test-functional"}
	if got := regexp.MustCompile(`make [\w-]+`).FindAllString(job, -1); !slices.Equal(got, want) {
		t.Errorf("the Functional Tests job runs %q, want only %q", got, want)
	}
	// On a line of its own, no shell condition, early exit or `|| true` fits
	// around it.
	if !regexp.MustCompile(`(?m)^ +run: make test-functional$`).MatchString(job) {
		t.Error("the Functional Tests job has no step that is exactly `run: make test-functional`")
	}
	if strings.Contains(job, "continue-on-error") {
		t.Error("the Functional Tests job sets continue-on-error, so it can pass although scenarios failed")
	}
	if regexp.MustCompile(`(?m)^ {6,}(- )?if:`).MatchString(job) {
		t.Error("a step of the Functional Tests job has an `if:`, so the job can pass without running the suite")
	}
	workflow := comments.ReplaceAllString(string(data), "")
	for _, filter := range []string{"TSUKU_TEST_TAGS", "TSUKU_TEST_PATHS"} {
		if strings.Contains(workflow, filter) {
			t.Errorf("the workflow sets %s, which leaves scenarios out", filter)
		}
	}
}

// makefileStartProblems returns what keeps a change to the Makefile alone from
// running the Go jobs of the workflow. It reads text, not YAML: a trigger, a
// filter or a condition in another form than today's is reported too.
func makefileStartProblems(workflow string) []string {
	workflow = regexp.MustCompile(`(?m)^\s*(#.*)?\n`).ReplaceAllString(workflow, "")
	var problems []string
	for _, list := range []struct{ name, pattern string }{
		{"push", `(?m)^  push:\n    branches: \[main\]\n    paths:\n((?:      - .*\n)+)  \S`},
		{"pull_request", `(?m)^  pull_request:\n    types: \[opened, synchronize, reopened, .*\]\n    branches: \[main\]\n    paths:\n((?:      - .*\n)+)  \S`},
		{"the code filter", `(?m)^            code:\n((?:              - .*\n)+)            \S`},
	} {
		m := regexp.MustCompile(list.pattern).FindStringSubmatch(workflow)
		switch {
		case m == nil:
			problems = append(problems, list.name+" has another form than this test knows")
		case !strings.Contains(m[1], " - 'Makefile'\n"):
			problems = append(problems, list.name+" doesn't list 'Makefile'")
		case strings.Contains(m[1], "!"):
			problems = append(problems, list.name+" has an exclusion")
		}
	}
	condition := regexp.QuoteMeta("    if: ${{ github.event_name == 'workflow_dispatch' || needs.matrix.outputs.code == 'true' }}\n")
	for _, job := range []string{"unit-tests", "lint-tests", "functional-tests"} {
		if !regexp.MustCompile(`(?m)^  ` + job + `:\n(?:    .*\n)*?` + condition).MatchString(workflow) {
			problems = append(problems, job+" doesn't run for the code filter alone")
		}
	}
	return problems
}

// TestMakefileStartsGoJobs checks that a change to the Makefile alone runs the Go
// jobs: the Makefile decides which scenarios the Functional Tests job runs.
func TestMakefileStartsGoJobs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "test.yml"))
	if err != nil {
		t.Fatalf("reading the workflow: %v", err)
	}
	workflow := string(data)
	for _, problem := range makefileStartProblems(workflow) {
		t.Error(problem)
	}

	// The nth place that has old gets new instead.
	planted := func(old, new string, n int) string {
		parts := strings.SplitAfterN(workflow, old, n+1)
		if len(parts) != n+1 {
			t.Fatalf("the workflow has %q fewer than %d times", old, n)
		}
		parts[n-1] = strings.TrimSuffix(parts[n-1], old) + new
		return strings.Join(parts, "")
	}
	for _, tt := range []struct{ workflow, want string }{
		{planted("- 'Makefile'\n", "- 'other'\n", 1), "push doesn't list 'Makefile'"},
		{planted("- 'Makefile'\n", "- 'other'\n", 2), "pull_request doesn't list 'Makefile'"},
		{planted("- 'Makefile'\n", "- 'other'\n", 3), "the code filter doesn't list 'Makefile'"},
		{planted("outputs.code == 'true'", "outputs.go == 'true'", 1), "unit-tests doesn't run for the code filter alone"},
		{planted("outputs.code == 'true'", "outputs.go == 'true'", 2), "lint-tests doesn't run for the code filter alone"},
		{planted("outputs.code == 'true'", "outputs.go == 'true'", 3), "functional-tests doesn't run for the code filter alone"},
		{planted("outputs.code == 'true'", "outputs.code == 'true' && github.event_name == 'push'", 3), "functional-tests doesn't run for the code filter alone"},
		{planted("- 'Makefile'\n", "- 'Makefile'\n      - '!Makefile'\n", 1), "push has an exclusion"},
		{planted("- 'Makefile'\n", "- 'Makefile'\n              - '!Makefile'\n", 3), "the code filter has an exclusion"},
		{planted("  pull_request:\n", "  pull_request:\n    paths-ignore: ['Makefile']\n", 1), "pull_request has another form than this test knows"},
		{planted("\n  pull_request:\n", "\n    paths-ignore: ['Makefile']\n  pull_request:\n", 1), "push has another form than this test knows"},
		{planted("[opened, synchronize, reopened, ", "[", 1), "pull_request has another form than this test knows"},
	} {
		if got := makefileStartProblems(tt.workflow); !slices.Equal(got, []string{tt.want}) {
			t.Errorf("problems = %q, want %q", got, tt.want)
		}
	}
}

// fullSuiteCall is what `make test-functional` has to run: every scenario.
const fullSuiteCall = "test -v ./test/functional/..."

// functionalTargetProblems runs `make test-functional` on a copy of the Makefile,
// as CI does for the event, and returns what keeps the target from running every
// scenario.
//
// The copy sits alone in a temporary folder, and the only `go` that make can
// find is a stand-in. It writes down how it was called and fails every
// `go test`, so no scenario runs, and a target that hides a failure shows.
// Running the target, unlike `make -n` or reading the text, also sees a filter
// that the Makefile exports.
func functionalTargetProblems(t *testing.T, makefile, event string) []string {
	t.Helper()
	makePath, err := exec.LookPath("make")
	if err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("make is missing, so nothing checks what `make test-functional` runs")
		}
		t.Skip("make is not installed")
	}
	rmPath, err := exec.LookPath("rm")
	if err != nil {
		t.Fatal(err)
	}

	dir, bin := t.TempDir(), t.TempDir()
	calls := filepath.Join(bin, "calls")
	standIn := `#!/bin/sh
{
  echo "$*"
  if [ "$1" = test ]; then
    echo "binary=$TSUKU_TEST_BINARY"
    echo "tags=$TSUKU_TEST_TAGS"
    echo "paths=$TSUKU_TEST_PATHS"
    echo "goflags=$GOFLAGS"
  fi
} >>'` + calls + `'
[ "$1" != test ]
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(standIn), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(rmPath, filepath.Join(bin, "rm")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(makefile), 0644); err != nil {
		t.Fatal(err)
	}
	// The target removes files, so it must never run in the repository.
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("%s doesn't hold the Makefile alone (%v, %v); not running make there", dir, entries, err)
	}

	cmd := exec.Command(makePath, "test-functional")
	cmd.Dir = dir
	// Nothing is inherited: this test also runs under `make test-functional`
	// and `make test-functional-critical`, whose settings would reach the
	// target. CI is set as it is in the job.
	cmd.Env = []string{"PATH=" + bin, "HOME=" + dir, "CI=true", "GITHUB_ACTIONS=true", "GITHUB_EVENT_NAME=" + event}
	out, makeErr := cmd.CombinedOutput()

	data, err := os.ReadFile(calls)
	if err != nil {
		return []string{fmt.Sprintf("the target never calls go: %s", out)}
	}
	// Each go test call is followed by the lines about its environment.
	var problems, tests []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if strings.HasPrefix(line, "test ") {
			tests = append(tests, line)
		}
		switch line {
		case "binary=":
			problems = append(problems, "TSUKU_TEST_BINARY isn't set, so the suite skips itself")
		case "tags=", "paths=", "goflags=":
		default:
			if name, value, ok := strings.Cut(line, "="); ok && slices.Contains([]string{"tags", "paths", "goflags"}, name) {
				problems = append(problems, fmt.Sprintf("%s is set to %q, which can leave scenarios out", name, value))
			}
		}
	}
	if len(tests) == 0 {
		return append(problems, fmt.Sprintf("the target never calls go test: %s", out))
	}
	if !slices.Equal(tests, []string{fullSuiteCall}) {
		problems = append(problems, fmt.Sprintf("the target runs go %q, want only %q", tests, fullSuiteCall))
	}
	if makeErr == nil {
		problems = append(problems, "the target passes although go test failed")
	}
	return problems
}

// TestMakeTargetRunsEveryScenario checks the command behind the Functional Tests
// job, which TestCIJobRunsEveryScenario holds to `make test-functional`.
func TestMakeTargetRunsEveryScenario(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	makefile := string(data)
	for _, event := range []string{"push", "pull_request"} {
		for _, problem := range functionalTargetProblems(t, makefile, event) {
			t.Errorf("%s: %s", event, problem)
		}
	}

	const command = "TSUKU_TEST_BINARY=$(CURDIR)/tsuku-test go " + fullSuiteCall + "\n"
	if strings.Count(makefile, command) != 1 {
		t.Fatalf("the Makefile doesn't hold %q once; update the planted breaks below", command)
	}
	planted := func(replacement string) string { return strings.Replace(makefile, command, replacement, 1) }
	for _, tt := range []struct{ name, makefile, want string }{
		{"tag exported at the top", "export TSUKU_TEST_TAGS = @critical\n" + makefile, `tags is set to "@critical"`},
		{"tag on pull requests only", "ifeq ($(GITHUB_EVENT_NAME),pull_request)\nexport TSUKU_TEST_TAGS = @critical\nendif\n" + makefile, `tags is set to "@critical"`},
		{"tag in the target", planted("TSUKU_TEST_TAGS=@critical " + command), `tags is set to "@critical"`},
		{"one feature file", planted("TSUKU_TEST_PATHS=features/list.feature " + command), `paths is set to "features/list.feature"`},
		{"-run in GOFLAGS", "export GOFLAGS = -run=TestNone\n" + makefile, `goflags is set to "-run=TestNone"`},
		{"-run argument", planted(strings.Replace(command, "-v", "-v -run TestNone", 1)), "the target runs go"},
		{"narrower package", planted(strings.Replace(command, "functional/...", "functional/features", 1)), "the target runs go"},
		{"no binary", planted("go " + fullSuiteCall + "\n"), "TSUKU_TEST_BINARY isn't set"},
		{"no go test", planted("true\n"), "the target never calls go test"},
		{"no go call", "test-functional:\n\ttrue\n", "the target never calls go:"},
		{"hidden failure", planted(strings.TrimSuffix(command, "\n") + " || true\n"), "the target passes although go test failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := functionalTargetProblems(t, tt.makefile, "pull_request")
			if len(got) != 1 || !strings.HasPrefix(got[0], tt.want) {
				t.Errorf("problems = %q, want one that starts with %q", got, tt.want)
			}
		})
	}
}
