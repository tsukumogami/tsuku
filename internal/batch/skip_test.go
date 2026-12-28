package batch

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The batch only creates recipes. The validation jobs install them.
func TestRun_installsNothing(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "tsuku")
	script := "#!/bin/sh\necho \"$1 $2\" >> '" + calls + "'\n"
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	queue := &UnifiedQueue{Entries: []QueueEntry{
		{Name: "testpkg", Source: "homebrew:testpkg", Priority: 1, Status: StatusPending},
	}}
	orch := NewOrchestrator(Config{BatchSize: 10, MaxTier: 3, OutputDir: dir, TsukuBin: bin}, queue)
	result, err := orch.Run()
	if err != nil {
		t.Fatal(err)
	}
	if result.Succeeded != 1 || len(result.Recipes) != 1 {
		t.Errorf("succeeded %d with %d recipes, want 1 and 1", result.Succeeded, len(result.Recipes))
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "create testpkg\n" {
		t.Errorf("tsuku was called with %q, want only create", got)
	}
}

// A create that hangs is recorded as failed, and the next entry has its turn.
func TestRun_createHasATimeLimit(t *testing.T) {
	old := createTimeout
	createTimeout = time.Second
	defer func() { createTimeout = old }()
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsuku")
	script := "#!/bin/sh\n[ \"$2\" = hangs ] || exit 0\nmkdir -p \"${6%/*}\"\necho half > \"$6\"\nexec sleep 30\n"
	if err := os.WriteFile(bin, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	queue := &UnifiedQueue{Entries: []QueueEntry{
		{Name: "hangs", Source: "homebrew:hangs", Priority: 1, Status: StatusPending},
		{Name: "tool", Source: "homebrew:tool", Priority: 1, Status: StatusPending},
	}}
	orch := NewOrchestrator(Config{BatchSize: 10, MaxTier: 3, OutputDir: dir, TsukuBin: bin}, queue)
	result, err := orch.Run()
	if err != nil {
		t.Fatal(err)
	}
	if result.Succeeded != 1 || result.Failed != 1 || len(result.Failures) != 1 {
		t.Fatalf("got %d succeeded, %d failed, records %v; want one of each", result.Succeeded, result.Failed, result.Failures)
	}
	if f := result.Failures[0]; f.PackageID != "homebrew:hangs" || !strings.Contains(f.Message, "time limit") {
		t.Errorf("record %+v, want homebrew:hangs with the time limit", f)
	}
	left, err := filepath.Glob(filepath.Join(dir, "*", "hangs.toml"))
	if err != nil || len(left) != 0 {
		t.Errorf("the half written recipe is still there: %v, %v", left, err)
	}
}

func TestRun_skipsEntriesThatCannotLeadToARecipe(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "tsuku")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	later := nowFunc().Add(time.Hour)
	queue := &UnifiedQueue{Entries: []QueueEntry{
		{Name: "user/tap/tool", Source: "homebrew:user/tap/tool", Priority: 1, Status: StatusPending},
		{Name: "@scope/tool", Source: "npm:@scope/tool", Priority: 3, Status: StatusFailed, FailureCount: 2, NextRetryAt: &later},
		{Name: "excluded", Source: "npm:excluded", Priority: 1, Status: StatusPending},
		{Name: "user/tap/done", Source: "homebrew:user/tap/done", Priority: 1, Status: StatusSuccess},
		{Name: "tool", Source: "homebrew:tool", Priority: 1, Status: StatusPending},
	}}
	before := append([]QueueEntry(nil), queue.Entries...)
	orch := NewOrchestrator(Config{
		BatchSize: 10, MaxTier: 3, OutputDir: dir, TsukuBin: bin,
		ExcludedRecipes: map[string]bool{"excluded": true, "other": true},
		// A probe of a half-open ecosystem doesn't take a skipped entry either.
		BreakerState: map[string]string{"npm": "half-open"},
	}, queue)
	var log strings.Builder
	orch.log = &log
	result, err := orch.Run()
	if err != nil {
		t.Fatal(err)
	}
	if result.Total != 1 || result.Succeeded != 1 || result.Skipped != 3 || result.Refused != 0 {
		t.Errorf("total %d, succeeded %d, skipped %d, refused %d; want 1, 1, 3, 0",
			result.Total, result.Succeeded, result.Skipped, result.Refused)
	}
	want := "skipped 3 entries: 2 whose name can't be a recipe's file name, 1 excluded from validation\n"
	if log.String() != want {
		t.Errorf("log = %q, want %q", log.String(), want)
	}
	if !reflect.DeepEqual(queue.Entries[:4], before[:4]) {
		t.Errorf("skipped entries changed: %+v", queue.Entries[:4])
	}
	if !strings.Contains(result.Summary(), "3 queue entries were skipped") {
		t.Errorf("the summary doesn't count the skipped entries:\n%s", result.Summary())
	}
}

func TestIsRecipeFileName(t *testing.T) {
	for name, want := range map[string]bool{
		"tool": true, "7zip": true, "gtk+": true, "icu4c@78": true, "a.b_c-d": true,
		strings.Repeat("d", 128): true, strings.Repeat("d", 129): false,
		"": false, "user/tap/tool": false, "@scope/tool": false, "de..mo": false, "-demo": false, "demo\n": false,
	} {
		if got := IsRecipeFileName(name); got != want {
			t.Errorf("IsRecipeFileName(%q) = %v, want %v", name, got, want)
		}
	}
}

// batch-import.py leaves out a recipe whose name doesn't fit its own pattern,
// so the batch has to skip exactly the same names.
func TestRecipeFileNameIsBatchImportsPattern(t *testing.T) {
	data, err := os.ReadFile("../../.github/scripts/batch-import.py")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?m)^NAME = re\.compile\(r"(.*)"\)$`).FindSubmatch(data)
	if match == nil {
		t.Fatal("found no NAME in batch-import.py")
	}
	if want := "^(?:" + string(match[1]) + ")$"; recipeFileName.String() != want {
		t.Errorf("the pattern is %s, batch-import.py has %s", recipeFileName, want)
	}
	if !strings.Contains(string(data), `require(NAME.fullmatch(name) and ".." not in name, "not a recipe's name")`) {
		t.Error("batch-import.py checks a recipe's name another way than IsRecipeFileName")
	}
}
