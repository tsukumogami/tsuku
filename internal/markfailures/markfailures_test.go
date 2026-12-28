package markfailures

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/batch"
)

func TestLoadFailureMap_LegacyBatchFormat(t *testing.T) {
	dir := t.TempDir()
	content := `{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:neovim","category":"missing_dep","blocked_by":["tree-sitter","luv"]},{"package_id":"homebrew:tmux","category":"install_failed"}]}`
	writeJSONL(t, dir, "homebrew-2026-01-01T00-00-00Z.jsonl", content)

	fm, err := LoadFailureMap(dir)
	if err != nil {
		t.Fatal(err)
	}

	// neovim: missing_dep with blocked_by
	neo, ok := fm.BySource["homebrew:neovim"]
	if !ok {
		t.Fatal("expected neovim in failure map")
	}
	if neo.TotalFailures != 1 {
		t.Errorf("neovim.TotalFailures = %d, want 1", neo.TotalFailures)
	}
	if !neo.HasMissingDep {
		t.Error("neovim.HasMissingDep should be true")
	}
	if len(neo.BlockedBy) != 2 {
		t.Errorf("neovim.BlockedBy = %v, want [tree-sitter luv]", neo.BlockedBy)
	}

	// tmux: install_failed
	tmux, ok := fm.BySource["homebrew:tmux"]
	if !ok {
		t.Fatal("expected tmux in failure map")
	}
	if tmux.TotalFailures != 1 {
		t.Errorf("tmux.TotalFailures = %d, want 1", tmux.TotalFailures)
	}
	if !tmux.HasOtherFailure {
		t.Error("tmux.HasOtherFailure should be true")
	}
	if tmux.HasMissingDep {
		t.Error("tmux.HasMissingDep should be false")
	}
}

func TestLoadFailureMap_PerRecipeFormat(t *testing.T) {
	dir := t.TempDir()
	lines := `{"schema_version":1,"recipe":"gitui","platform":"darwin-arm64","category":"generation_failed"}
{"schema_version":1,"recipe":"gitui","platform":"darwin-x86_64","category":"generation_failed"}`
	writeJSONL(t, dir, "batch-2026-01-01T00-00-00Z.jsonl", lines)

	fm, err := LoadFailureMap(dir)
	if err != nil {
		t.Fatal(err)
	}

	gitui, ok := fm.ByName["gitui"]
	if !ok {
		t.Fatal("expected gitui in failure map")
	}
	if gitui.TotalFailures != 2 {
		t.Errorf("gitui.TotalFailures = %d, want 2", gitui.TotalFailures)
	}
	if !gitui.HasOtherFailure {
		t.Error("gitui.HasOtherFailure should be true")
	}
}

func TestLoadFailureMap_MultipleFiles(t *testing.T) {
	dir := t.TempDir()
	// Two separate batch runs, same package
	writeJSONL(t, dir, "homebrew-run1.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:ffmpeg","category":"install_failed"}]}`)
	writeJSONL(t, dir, "homebrew-run2.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:ffmpeg","category":"install_failed"}]}`)

	fm, err := LoadFailureMap(dir)
	if err != nil {
		t.Fatal(err)
	}

	ff := fm.BySource["homebrew:ffmpeg"]
	if ff == nil {
		t.Fatal("expected ffmpeg in failure map")
		return
	}
	if ff.TotalFailures != 2 {
		t.Errorf("ffmpeg.TotalFailures = %d, want 2", ff.TotalFailures)
	}
}

func TestLoadFailureMap_EmptyDir(t *testing.T) {
	dir := t.TempDir()
	fm, err := LoadFailureMap(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(fm.BySource)+len(fm.ByName) != 0 {
		t.Errorf("expected empty maps, got %d + %d entries", len(fm.BySource), len(fm.ByName))
	}
}

func TestLoadFailureMap_DeduplicatesBlockedBy(t *testing.T) {
	dir := t.TempDir()
	// Same blocked_by dep appears in two records
	writeJSONL(t, dir, "f1.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:vim","category":"missing_dep","blocked_by":["python@3.14"]}]}`)
	writeJSONL(t, dir, "f2.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:vim","category":"missing_dep","blocked_by":["python@3.14"]}]}`)

	fm, err := LoadFailureMap(dir)
	if err != nil {
		t.Fatal(err)
	}

	vim := fm.BySource["homebrew:vim"]
	if vim == nil {
		t.Fatal("expected vim in failure map")
		return
	}
	if len(vim.BlockedBy) != 1 {
		t.Errorf("vim.BlockedBy = %v, want [python@3.14]", vim.BlockedBy)
	}
}

func TestRun_MarkPendingAsFailed(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, "f.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:tmux","category":"install_failed"}]}`)

	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "tmux", Source: "homebrew:tmux", Priority: 2, Status: batch.StatusPending, Confidence: "auto", FailureCount: 0},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.MarkedFailed != 1 {
		t.Errorf("MarkedFailed = %d, want 1", result.MarkedFailed)
	}
	if queue.Entries[0].Status != batch.StatusFailed {
		t.Errorf("status = %s, want failed", queue.Entries[0].Status)
	}
	if queue.Entries[0].FailureCount != 1 {
		t.Errorf("failure_count = %d, want 1", queue.Entries[0].FailureCount)
	}
	if queue.Entries[0].NextRetryAt == nil {
		t.Error("next_retry_at should be set")
	}
}

func TestRun_MarkPendingAsBlocked(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, "f.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:neovim","category":"missing_dep","blocked_by":["tree-sitter"]}]}`)

	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "neovim", Source: "homebrew:neovim", Priority: 1, Status: batch.StatusPending, Confidence: "auto", FailureCount: 0},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.MarkedBlocked != 1 {
		t.Errorf("MarkedBlocked = %d, want 1", result.MarkedBlocked)
	}
	if queue.Entries[0].Status != batch.StatusBlocked {
		t.Errorf("status = %s, want blocked", queue.Entries[0].Status)
	}
}

func TestRun_ExpireBackoff(t *testing.T) {
	dir := t.TempDir()
	// No failure data needed for expiry test, but we need at least an
	// empty dir (LoadFailureMap returns empty map on no files)

	pastTime := time.Now().Add(-2 * time.Hour)
	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "tmux", Source: "homebrew:tmux", Priority: 2, Status: batch.StatusFailed, Confidence: "auto", FailureCount: 1, NextRetryAt: &pastTime},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.Retried != 1 {
		t.Errorf("Retried = %d, want 1", result.Retried)
	}
	if queue.Entries[0].Status != batch.StatusPending {
		t.Errorf("status = %s, want pending", queue.Entries[0].Status)
	}
}

func TestRun_DoNotExpireActiveBackoff(t *testing.T) {
	dir := t.TempDir()

	futureTime := time.Now().Add(24 * time.Hour)
	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "tmux", Source: "homebrew:tmux", Priority: 2, Status: batch.StatusFailed, Confidence: "auto", FailureCount: 1, NextRetryAt: &futureTime},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.Retried != 0 {
		t.Errorf("Retried = %d, want 0", result.Retried)
	}
	if queue.Entries[0].Status != batch.StatusFailed {
		t.Errorf("status = %s, want failed", queue.Entries[0].Status)
	}
}

func TestRun_Idempotency(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, "f.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:tmux","category":"install_failed"}]}`)

	// Entry already has failure_count matching JSONL data
	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "tmux", Source: "homebrew:tmux", Priority: 2, Status: batch.StatusPending, Confidence: "auto", FailureCount: 1},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Should NOT be re-marked because failure_count already matches
	if result.MarkedFailed != 0 {
		t.Errorf("MarkedFailed = %d, want 0 (idempotency)", result.MarkedFailed)
	}
	if queue.Entries[0].Status != batch.StatusPending {
		t.Errorf("status = %s, want pending (unchanged)", queue.Entries[0].Status)
	}
}

func TestRun_SkipsSuccessEntries(t *testing.T) {
	dir := t.TempDir()
	writeJSONL(t, dir, "f.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:wget","category":"install_failed"}]}`)

	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "wget", Source: "homebrew:wget", Priority: 2, Status: batch.StatusSuccess, Confidence: "auto", FailureCount: 0},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	if result.MarkedFailed != 0 {
		t.Errorf("MarkedFailed = %d, want 0", result.MarkedFailed)
	}
	if queue.Entries[0].Status != batch.StatusSuccess {
		t.Errorf("status = %s, want success (unchanged)", queue.Entries[0].Status)
	}
}

func TestRun_MixedFailuresPreferBlocked(t *testing.T) {
	dir := t.TempDir()
	// Package has both missing_dep and install_failed. Missing_dep with
	// blocked_by takes precedence.
	writeJSONL(t, dir, "f.jsonl",
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:vim","category":"missing_dep","blocked_by":["python@3.14"]},{"package_id":"homebrew:vim","category":"install_failed"}]}`)

	queue := &batch.UnifiedQueue{
		Entries: []batch.QueueEntry{
			{Name: "vim", Source: "homebrew:vim", Priority: 1, Status: batch.StatusPending, Confidence: "auto", FailureCount: 0},
		},
	}

	result, err := Run(queue, dir, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Should be blocked, not failed, because missing_dep takes precedence
	if result.MarkedBlocked != 1 {
		t.Errorf("MarkedBlocked = %d, want 1", result.MarkedBlocked)
	}
	if queue.Entries[0].Status != batch.StatusBlocked {
		t.Errorf("status = %s, want blocked", queue.Entries[0].Status)
	}
}

func TestComputeRetryAt(t *testing.T) {
	now := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		failures int
		wantDur  time.Duration
	}{
		{1, 1 * time.Hour},       // 2^0 = 1h
		{2, 2 * time.Hour},       // 2^1 = 2h
		{3, 4 * time.Hour},       // 2^2 = 4h
		{5, 16 * time.Hour},      // 2^4 = 16h
		{8, 128 * time.Hour},     // 2^7 = 128h, last value under the cap
		{9, 7 * 24 * time.Hour},  // 2^8 = 256h, capped at 7 days
		{20, 7 * 24 * time.Hour}, // capped at 7 days
		// 2^22 hours no longer fits in a time.Duration. A float-based
		// calculation overflows here and lands about 292 years in the past.
		{22, 7 * 24 * time.Hour},
		{23, 7 * 24 * time.Hour},
		{24, 7 * 24 * time.Hour},
		{611, 7 * 24 * time.Hour},
		{893, 7 * 24 * time.Hour},
		{math.MaxInt32, 7 * 24 * time.Hour},
		{0, 1 * time.Hour},  // no recorded failure: treated as the first
		{-1, 1 * time.Hour}, // defensive: never a negative delay
	}

	for _, tt := range tests {
		got := computeRetryAt(now, tt.failures)
		want := now.Add(tt.wantDur)
		if !got.Equal(want) {
			t.Errorf("computeRetryAt(now, %d) = %v, want %v (delta %v)",
				tt.failures, got, want, got.Sub(want))
		}
	}
}

func writeJSONL(t *testing.T, dir, name, content string) {
	t.Helper()
	err := os.WriteFile(filepath.Join(dir, name), []byte(content+"\n"), 0644)
	if err != nil {
		t.Fatal(err)
	}
}

// runWith writes failure records and runs markfailures over the given entries.
func runWith(t *testing.T, records string, entries ...batch.QueueEntry) *batch.UnifiedQueue {
	t.Helper()
	dir := t.TempDir()
	writeJSONL(t, dir, "failures.jsonl", records)
	queue := &batch.UnifiedQueue{Entries: entries}
	if _, err := Run(queue, dir, nil); err != nil {
		t.Fatal(err)
	}
	return queue
}

// A legacy record's package_id is the entry's source. An entry whose name
// differs from its source's identifier must still receive its failures.
func TestRun_LegacyFailureMatchedBySource(t *testing.T) {
	q := runWith(t,
		`{"schema_version":1,"ecosystem":"github","failures":[{"package_id":"github:github/hub","category":"generation_failed"}]}`,
		batch.QueueEntry{Name: "hub", Source: "github:github/hub", Priority: 1, Status: batch.StatusPending, Confidence: "curated"},
	)
	if got := q.Entries[0].Status; got != batch.StatusFailed {
		t.Errorf("hub status = %s, want failed", got)
	}
	if got := q.Entries[0].FailureCount; got != 1 {
		t.Errorf("hub failure_count = %d, want 1", got)
	}
}

// A failure belongs to the entry whose source produced it, not to an entry
// that happens to be named after the source's identifier.
func TestRun_LegacyFailureNotMatchedByBareName(t *testing.T) {
	q := runWith(t,
		`{"schema_version":1,"ecosystem":"homebrew","failures":[{"package_id":"homebrew:go-task","category":"install_failed"},{"package_id":"homebrew:jq","category":"install_failed"}]}`,
		batch.QueueEntry{Name: "task", Source: "homebrew:go-task", Priority: 1, Status: batch.StatusPending, Confidence: "curated"},
		batch.QueueEntry{Name: "go-task", Source: "github:go-task/task", Priority: 3, Status: batch.StatusPending, Confidence: "auto"},
		// A stale record from before this entry was re-pointed to GitHub.
		batch.QueueEntry{Name: "jq", Source: "github:jqlang/jq", Priority: 1, Status: batch.StatusPending, Confidence: "curated"},
	)
	if got := q.Entries[0].Status; got != batch.StatusFailed {
		t.Errorf("task (homebrew:go-task) status = %s, want failed", got)
	}
	if got := q.Entries[1].Status; got != batch.StatusPending {
		t.Errorf("go-task (github:go-task/task) status = %s, want pending: the record is for homebrew:go-task", got)
	}
	if got := q.Entries[2].Status; got != batch.StatusPending {
		t.Errorf("jq (github:jqlang/jq) status = %s, want pending: the record is for homebrew:jq", got)
	}
}

// Per-recipe records carry only the recipe name, and add to the legacy
// records for the same entry.
func TestRun_PerRecipeAndLegacyRecordsCombine(t *testing.T) {
	q := runWith(t,
		`{"schema_version":1,"ecosystem":"github","failures":[{"package_id":"github:BurntSushi/ripgrep","category":"install_failed"}]}
{"schema_version":1,"recipe":"rg","platform":"linux-x86_64","category":"install_failed"}
{"schema_version":1,"recipe":"rg","platform":"darwin-arm64","category":"missing_dep","blocked_by":["pcre2"]}`,
		batch.QueueEntry{Name: "rg", Source: "github:BurntSushi/ripgrep", Priority: 1, Status: batch.StatusPending, Confidence: "curated"},
	)
	if got := q.Entries[0].FailureCount; got != 3 {
		t.Errorf("rg failure_count = %d, want 3 (1 legacy + 2 per-recipe)", got)
	}
	if got := q.Entries[0].Status; got != batch.StatusBlocked {
		t.Errorf("rg status = %s, want blocked (a per-recipe record names a missing dep)", got)
	}
}
