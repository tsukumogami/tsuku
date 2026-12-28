package functional

import (
	"os"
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
