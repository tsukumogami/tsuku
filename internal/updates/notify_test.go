package updates

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

func TestDisplayNotifications_Suppressed(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()

	// Force suppression via quiet
	clearSuppressEnv(t)
	mockTTY(t, true)

	results := []ApplyResult{{Tool: "test", OldVersion: "1.0", NewVersion: "2.0"}}

	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w

	DisplayNotifications(cfg, userCfg, true, results)

	w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	os.Stderr = old

	if buf.Len() > 0 {
		t.Errorf("expected no output when suppressed, got %q", buf.String())
	}
}

func TestDisplayNotifications_ApplyResults(t *testing.T) {
	dir := t.TempDir()
	setupCacheDirs(t, dir)
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()

	clearSuppressEnv(t)
	mockTTY(t, true)

	results := []ApplyResult{
		{Tool: "node", OldVersion: "20.14.0", NewVersion: "20.15.0"},
		{Tool: "broken", OldVersion: "1.0.0", NewVersion: "2.0.0", Err: fmt.Errorf("download failed")},
	}

	output := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, results)
	})

	if !bytes.Contains(output, []byte("Updated node 20.14.0 -> 20.15.0")) {
		t.Errorf("expected success line, got %q", output)
	}
	if !bytes.Contains(output, []byte("Update failed: broken -> 2.0.0")) {
		t.Errorf("expected failure line, got %q", output)
	}
}

func TestDisplayNotifications_UnshownNotices(t *testing.T) {
	dir := t.TempDir()
	noticesDir := notices.NoticesDir(dir)
	setupCacheDirs(t, dir)
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()

	clearSuppressEnv(t)
	mockTTY(t, true)

	// Write an unshown notice
	notice := &notices.Notice{
		Tool:             "ripgrep",
		AttemptedVersion: "14.0.0",
		Error:            "checksum mismatch",
		Timestamp:        time.Now(),
		Shown:            false,
	}
	_ = notices.WriteNotice(noticesDir, notice)

	output := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})

	if !bytes.Contains(output, []byte("Update failed: ripgrep -> 14.0.0")) {
		t.Errorf("expected notice output, got %q", output)
	}

	// Notice should be marked shown
	after, _ := notices.ReadUnshownNotices(noticesDir)
	if len(after) != 0 {
		t.Error("notice should be marked shown after display")
	}
}

func TestDisplayNotifications_SuccessNotice(t *testing.T) {
	dir := t.TempDir()
	noticesDir := notices.NoticesDir(dir)
	setupCacheDirs(t, dir)
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()

	clearSuppressEnv(t)
	mockTTY(t, true)

	// Write a success notice (empty Error = success)
	notice := &notices.Notice{
		Tool:             "tsuku",
		AttemptedVersion: "0.8.0",
		Error:            "",
		Timestamp:        time.Now(),
		Shown:            false,
	}
	_ = notices.WriteNotice(noticesDir, notice)

	output := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})

	if !bytes.Contains(output, []byte("tsuku has been updated to 0.8.0")) {
		t.Errorf("expected success notice, got %q", output)
	}
}

// renderToolNotice should select per-verb phrasing for success notices.
// Empty Verb falls back to today's "updated to" wording for backward
// compatibility with notice files written before the field existed.
func TestRenderToolNotice_SuccessPhrasing(t *testing.T) {
	cases := []struct {
		name string
		verb string
		want string
	}{
		{"install", notices.VerbInstall, "niwa has been installed (1.0.0)"},
		{"update", notices.VerbUpdate, "niwa has been updated to 1.0.0"},
		{"rollback", notices.VerbRollback, "niwa has been rolled back to 1.0.0"},
		{"legacy empty verb", "", "niwa has been updated to 1.0.0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := notices.Notice{
				Tool:             "niwa",
				AttemptedVersion: "1.0.0",
				Verb:             tc.verb,
			}
			output := captureStderr(t, func() {
				renderToolNotice(n)
			})
			if !bytes.Contains(output, []byte(tc.want)) {
				t.Errorf("verb=%q output = %q, want substring %q", tc.verb, output, tc.want)
			}
		})
	}
}

// renderToolNotice should select per-verb framing for failure notices.
func TestRenderToolNotice_FailurePhrasing(t *testing.T) {
	cases := []struct {
		name string
		verb string
		want string
	}{
		{"install", notices.VerbInstall, "Install failed: niwa -> 1.0.0: boom"},
		{"update", notices.VerbUpdate, "Update failed: niwa -> 1.0.0: boom"},
		{"rollback", notices.VerbRollback, "Rollback failed: niwa -> 1.0.0: boom"},
		{"remove", notices.VerbRemove, "Remove failed: niwa 1.0.0: boom"},
		{"legacy empty verb", "", "Update failed: niwa -> 1.0.0: boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			n := notices.Notice{
				Tool:             "niwa",
				AttemptedVersion: "1.0.0",
				Error:            "boom",
				Verb:             tc.verb,
			}
			output := captureStderr(t, func() {
				renderToolNotice(n)
			})
			if !bytes.Contains(output, []byte(tc.want)) {
				t.Errorf("verb=%q output = %q, want substring %q", tc.verb, output, tc.want)
			}
		})
	}
}

// Successful Remove notices are not rendered — Removed events drive
// RemoveNotice on disk, so renderToolNotice should produce no output
// for Verb=remove with empty Error.
func TestRenderToolNotice_RemoveSuccessNotRendered(t *testing.T) {
	n := notices.Notice{
		Tool:             "niwa",
		AttemptedVersion: "1.0.0",
		Verb:             notices.VerbRemove,
	}
	output := captureStderr(t, func() {
		renderToolNotice(n)
	})
	if len(bytes.TrimSpace(output)) != 0 {
		t.Errorf("successful Remove notice must not render; got %q", output)
	}
}

// Self-update phrasing is special: the binary itself was updated.
func TestRenderSelfUpdateNotice(t *testing.T) {
	successOut := captureStderr(t, func() {
		renderSelfUpdateNotice(notices.Notice{Tool: SelfToolName, AttemptedVersion: "1.0.0"})
	})
	if !bytes.Contains(successOut, []byte("tsuku has been updated to 1.0.0")) {
		t.Errorf("self-update success: got %q", successOut)
	}

	failOut := captureStderr(t, func() {
		renderSelfUpdateNotice(notices.Notice{
			Tool:             SelfToolName,
			AttemptedVersion: "1.0.0",
			Error:            "network down",
		})
	})
	if !bytes.Contains(failOut, []byte("tsuku self-update failed: network down")) {
		t.Errorf("self-update failure: got %q", failOut)
	}
	if !bytes.Contains(failOut, []byte("Run 'tsuku self-update' to retry")) {
		t.Errorf("self-update failure should include retry hint; got %q", failOut)
	}
}

func TestDisplayNotifications_AvailableSummary(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write cache entries with available updates
	for _, name := range []string{"node", "ripgrep", "jq"} {
		entry := &UpdateCheckEntry{
			Tool:            name,
			ActiveVersion:   "1.0.0",
			LatestWithinPin: "1.1.0",
			CheckedAt:       time.Now(),
			ExpiresAt:       time.Now().Add(24 * time.Hour),
		}
		_ = WriteEntry(cacheDir, entry)
	}

	cfg := &config.Config{HomeDir: dir}
	// Disable auto-apply so available summary shows
	f := false
	userCfg := userconfig.DefaultConfig()
	userCfg.Updates.AutoApply = &f
	clearSuppressEnv(t)
	mockTTY(t, true)

	output := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})

	if !bytes.Contains(output, []byte("3 updates available")) {
		t.Errorf("expected '3 updates available', got %q", output)
	}
}

func TestDisplayNotifications_AvailableSummary_SentinelDedup(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	entry := &UpdateCheckEntry{
		Tool:            "node",
		ActiveVersion:   "1.0.0",
		LatestWithinPin: "1.1.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	_ = WriteEntry(cacheDir, entry)

	cfg := &config.Config{HomeDir: dir}
	f := false
	userCfg := userconfig.DefaultConfig()
	userCfg.Updates.AutoApply = &f
	clearSuppressEnv(t)
	mockTTY(t, true)

	// First call should show summary
	output1 := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})
	if !bytes.Contains(output1, []byte("1 update available")) {
		t.Errorf("first call should show summary, got %q", output1)
	}

	// Second call should be deduped (sentinel is fresh)
	output2 := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})
	if bytes.Contains(output2, []byte("update available")) {
		t.Errorf("second call should be deduped, got %q", output2)
	}
}

// A check result written after the summary was shown must make it show again.
// Timestamps are set explicitly: Linux file mtimes come from a coarse clock, so
// a result written right after the sentinel can carry the same mtime.
func TestDisplayNotifications_AvailableSummary_NewResultReshows(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	writeResult := func(tool string) {
		t.Helper()
		entry := &UpdateCheckEntry{
			Tool:            tool,
			ActiveVersion:   "1.0.0",
			LatestWithinPin: "1.1.0",
			CheckedAt:       time.Now(),
			ExpiresAt:       time.Now().Add(24 * time.Hour),
		}
		if err := WriteEntry(cacheDir, entry); err != nil {
			t.Fatal(err)
		}
	}
	setMtime := func(path string, mtime time.Time) {
		t.Helper()
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	writeResult("node")

	cfg := &config.Config{HomeDir: dir}
	f := false
	userCfg := userconfig.DefaultConfig()
	userCfg.Updates.AutoApply = &f
	clearSuppressEnv(t)
	mockTTY(t, true)
	display := func() []byte {
		return captureStderr(t, func() {
			DisplayNotifications(cfg, userCfg, false, nil)
		})
	}

	if out := display(); !bytes.Contains(out, []byte("1 update available")) {
		t.Fatalf("first call should show summary, got %q", out)
	}
	if out := display(); bytes.Contains(out, []byte("update available")) {
		t.Fatalf("second call should be deduped, got %q", out)
	}

	// The summary was shown an hour ago; a new check cycle then writes a result.
	base := time.Now().Add(-time.Hour)
	setMtime(filepath.Join(cacheDir, "node.json"), base.Add(-time.Minute))
	setMtime(filepath.Join(cacheDir, NotifiedSentinel), base)
	if out := display(); bytes.Contains(out, []byte("update available")) {
		t.Fatalf("call before the new result should be deduped, got %q", out)
	}

	writeResult("ripgrep")
	setMtime(filepath.Join(cacheDir, "ripgrep.json"), base.Add(time.Minute))
	if out := display(); !bytes.Contains(out, []byte("2 updates available")) {
		t.Errorf("a new result should show the summary again, got %q", out)
	}
	if out := display(); bytes.Contains(out, []byte("update available")) {
		t.Errorf("call after the re-shown summary should be deduped, got %q", out)
	}
}

func TestIsSentinelStale(t *testing.T) {
	base := time.Now().Add(-time.Hour)
	before := base.Add(-time.Minute)
	after := base.Add(time.Minute)

	tests := []struct {
		name          string
		noSentinel    bool
		noCacheDir    bool
		files         map[string]time.Time // name -> mtime, written in the cache dir
		cacheDirMtime *time.Time           // cache dir mtime, set after the files
		want          bool
	}{
		{
			name:       "missing sentinel",
			noSentinel: true,
			files:      map[string]time.Time{"node.json": before},
			want:       true,
		},
		{
			name:  "result older than sentinel",
			files: map[string]time.Time{"node.json": before},
			want:  false,
		},
		{
			name:  "result newer than sentinel",
			files: map[string]time.Time{"node.json": before, "jq.json": after},
			want:  true,
		},
		{
			// The APFS case from #2768: creating the sentinel leaves the
			// directory's mtime just after the sentinel's.
			name:          "cache dir newer than sentinel, results older",
			files:         map[string]time.Time{"node.json": before},
			cacheDirMtime: &after,
			want:          false,
		},
		{
			name: "only non-result files newer than sentinel",
			files: map[string]time.Time{
				"node.json":          before,
				OOCFilePrefix + "jq": after,
				LockFile:             after,
				SentinelFile:         after,
				"jq.json.tmp":        after,
			},
			want: false,
		},
		{
			name:       "missing cache dir",
			noCacheDir: true,
			want:       false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			cacheDir := filepath.Join(dir, "updates")
			// The sentinel lives outside the cache dir in the missing-dir case,
			// so it can still exist.
			sentinelPath := filepath.Join(dir, NotifiedSentinel)
			if !tt.noCacheDir {
				if err := os.MkdirAll(cacheDir, 0755); err != nil {
					t.Fatal(err)
				}
				sentinelPath = filepath.Join(cacheDir, NotifiedSentinel)
			}
			if !tt.noSentinel {
				if err := os.WriteFile(sentinelPath, nil, 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(sentinelPath, base, base); err != nil {
					t.Fatal(err)
				}
			}
			for name, mtime := range tt.files {
				path := filepath.Join(cacheDir, name)
				if err := os.WriteFile(path, []byte("{}"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, mtime, mtime); err != nil {
					t.Fatal(err)
				}
			}
			if tt.cacheDirMtime != nil {
				if err := os.Chtimes(cacheDir, *tt.cacheDirMtime, *tt.cacheDirMtime); err != nil {
					t.Fatal(err)
				}
			}

			if got := isSentinelStale(cacheDir, sentinelPath); got != tt.want {
				t.Errorf("isSentinelStale() = %v, want %v", got, tt.want)
			}
		})
	}
}

// The self-update cache entry must never produce an out-of-channel notice.
// tsuku has no pin, and the entry's active version is the binary version at
// check time, so after an update it went stale and announced an older
// release as available ("tsuku 0.15.1 available (pinned to latest)" while
// running 0.15.6).
func TestRenderOutOfChannelNotifications_SkipsSelfEntry(t *testing.T) {
	cacheDir := t.TempDir()
	now := time.Now()
	for _, e := range []*UpdateCheckEntry{
		{Tool: SelfToolName, ActiveVersion: "0.14.0", LatestOverall: "0.15.1", CheckedAt: now},
		{Tool: "jq", ActiveVersion: "1.6.0", Requested: "1", LatestWithinPin: "1.7.0", LatestOverall: "2.0.0", CheckedAt: now},
	} {
		if err := WriteEntry(cacheDir, e); err != nil {
			t.Fatal(err)
		}
	}

	output := captureStderr(t, func() {
		renderOutOfChannelNotifications(cacheDir, now)
	})

	if bytes.Contains(output, []byte("tsuku")) {
		t.Errorf("self entry should not produce an out-of-channel notice, got %q", output)
	}
	if !bytes.Contains(output, []byte("jq 2.0.0 available (pinned to 1)")) {
		t.Errorf("expected jq out-of-channel notice, got %q", output)
	}
}

// setupCacheDirs creates the cache/updates directory.
func setupCacheDirs(t *testing.T, homeDir string) {
	t.Helper()
	cacheDir := filepath.Join(homeDir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
}

// captureStderr captures stderr output during fn execution.
func captureStderr(t *testing.T, fn func()) []byte {
	t.Helper()
	old := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	fn()
	w.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	os.Stderr = old
	return buf.Bytes()
}

// Background auto-apply successes (KindAutoApplyResult) must be grouped under a
// single "Background updates applied:" header with indented per-tool lines,
// instead of bare lines that read like the current command's own output (#2422).
func TestDisplayNotifications_BackgroundSuccessGrouped(t *testing.T) {
	dir := t.TempDir()
	noticesDir := notices.NoticesDir(dir)
	setupCacheDirs(t, dir)
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()

	clearSuppressEnv(t)
	mockTTY(t, true)

	_ = notices.WriteNotice(noticesDir, &notices.Notice{
		Tool: "bun", AttemptedVersion: "1.3.14", Verb: notices.VerbUpdate,
		Kind: notices.KindAutoApplyResult, Timestamp: time.Now(), Shown: false,
	})
	_ = notices.WriteNotice(noticesDir, &notices.Notice{
		Tool: "ripgrep", AttemptedVersion: "14.0.0", Verb: notices.VerbInstall,
		Kind: notices.KindAutoApplyResult, Timestamp: time.Now(), Shown: false,
	})

	output := captureStderr(t, func() {
		DisplayNotifications(cfg, userCfg, false, nil)
	})

	if !bytes.Contains(output, []byte("Background updates applied:")) {
		t.Errorf("expected grouped header, got %q", output)
	}
	if !bytes.Contains(output, []byte("  bun -> 1.3.14")) {
		t.Errorf("expected indented update line, got %q", output)
	}
	if !bytes.Contains(output, []byte("  ripgrep installed (14.0.0)")) {
		t.Errorf("expected indented install line, got %q", output)
	}
	// Bare per-tool phrasing must NOT appear for grouped background successes.
	if bytes.Contains(output, []byte("bun has been updated to")) {
		t.Errorf("background success should not use the bare banner phrasing, got %q", output)
	}

	after, _ := notices.ReadUnshownNotices(noticesDir)
	if len(after) != 0 {
		t.Errorf("grouped notices should be marked shown, %d remain", len(after))
	}
}

// Warnings are printed with the outcome they belong to, and a notice that holds
// nothing else isn't listed as an applied update.
func TestDisplayNotifications_Warnings(t *testing.T) {
	cases := []struct {
		name   string
		notice notices.Notice
		want   string
	}{
		{
			"success",
			notices.Notice{AttemptedVersion: "2.0.0", Verb: notices.VerbUpdate, Kind: notices.KindAutoApplyResult},
			"\nBackground updates applied:\n  tool -> 2.0.0\n    Warning: first / line\n    Warning: second\n",
		},
		{
			"failure with a version still active",
			notices.Notice{AttemptedVersion: "2.0.0", Verb: notices.VerbUpdate, Kind: notices.KindAutoApplyResult, Error: "boom", ActiveVersion: "1.0.0"},
			"\nUpdate failed: tool -> 2.0.0: boom\n  tool 1.0.0 is still active. Run 'tsuku notices' for details.\n  Warning: first / line\n  Warning: second\n",
		},
		{
			"failure that couldn't go back",
			notices.Notice{AttemptedVersion: "2.0.0", Verb: notices.VerbUpdate, Kind: notices.KindAutoApplyResult, Error: "boom", ActiveVersion: "2.0.0"},
			"\nUpdate failed: tool -> 2.0.0: boom\n  Run 'tsuku notices' for details, 'tsuku rollback tool' to revert.\n  Warning: first / line\n  Warning: second\n",
		},
		{
			"warnings only",
			notices.Notice{Kind: notices.KindAutoApplyResult},
			"\nWarning: tool\n  first / line\n  second\n",
		},
		{
			"version fallback",
			notices.Notice{AttemptedVersion: "2.0.0", Verb: notices.VerbUpdate, Kind: notices.KindVersionFallback},
			"\nWarning: tool (2.0.0)\n  first / line\n  second\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			setupCacheDirs(t, dir)
			clearSuppressEnv(t)
			mockTTY(t, true)

			n := tc.notice
			n.Tool, n.Timestamp, n.Messages = "tool", time.Now(), []string{"first\nline\n", "second"}
			if err := notices.WriteNotice(notices.NoticesDir(dir), &n); err != nil {
				t.Fatal(err)
			}
			show := func() string {
				return string(captureStderr(t, func() {
					DisplayNotifications(&config.Config{HomeDir: dir}, userconfig.DefaultConfig(), false, nil)
				}))
			}
			if got := show(); got != tc.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tc.want)
			}
			if again := show(); again != "" {
				t.Errorf("shown a second time:\n%s", again)
			}
		})
	}
}
