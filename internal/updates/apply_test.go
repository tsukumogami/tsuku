package updates

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

func TestMaybeAutoApplyDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{HomeDir: dir}
	userCfg := userconfig.DefaultConfig()
	f := false
	userCfg.Updates.AutoApply = &f

	called := false
	installFn := func(_, _, _ string) error {
		called = true
		return nil
	}

	MaybeAutoApply(cfg, userCfg, nil, installFn, nil)
	if called {
		t.Error("installFn should not be called when auto-apply is disabled")
	}
}

func TestMaybeAutoApplyNilUserConfig(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{HomeDir: dir}

	// Should not panic
	MaybeAutoApply(cfg, nil, nil, func(_, _, _ string) error { return nil }, nil)
}

func TestMaybeAutoApplyNoPendingEntries(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{HomeDir: dir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	userCfg := userconfig.DefaultConfig()

	called := false
	MaybeAutoApply(cfg, userCfg, nil, func(_, _, _ string) error {
		called = true
		return nil
	}, nil)
	if called {
		t.Error("installFn should not be called with no pending entries")
	}
}

func TestMaybeAutoApplySuccessfulUpdate(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write a pending cache entry
	entry := &UpdateCheckEntry{
		Tool:            "test-tool",
		ActiveVersion:   "1.0.0",
		Requested:       "1",
		LatestWithinPin: "1.1.0",
		LatestOverall:   "2.0.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}

	// Write state.json so the manager can load it
	stateDir := filepath.Join(dir, "tools")
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"installed":{"test-tool":{"active_version":"1.0.0","versions":{"1.0.0":{"requested":"1"}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{HomeDir: dir, ToolsDir: stateDir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	userCfg := userconfig.DefaultConfig()

	var installedTool, installedVersion string
	results := MaybeAutoApply(cfg, userCfg, nil, func(toolName, version, constraint string) error {
		installedTool = toolName
		installedVersion = version
		return nil
	}, nil)

	if installedTool != "test-tool" {
		t.Errorf("installed tool = %q, want %q", installedTool, "test-tool")
	}
	if installedVersion != "1.1.0" {
		t.Errorf("installed version = %q, want %q", installedVersion, "1.1.0")
	}
	if len(results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(results))
	}
	if results[0].Err != nil {
		t.Errorf("expected nil error, got %v", results[0].Err)
	}
	if results[0].NewVersion != "1.1.0" {
		t.Errorf("result version = %q, want %q", results[0].NewVersion, "1.1.0")
	}

	// Cache entry should be removed
	remaining, _ := ReadEntry(cacheDir, "test-tool")
	if remaining != nil {
		t.Error("cache entry should be removed after successful apply")
	}
}

// TestMaybeAutoApplyFailureRemovesCacheEntry verifies that a failed
// install attempt removes the cache entry (preventing repeated attempts).
//
// The event a failure publishes is covered by
// TestMaybeAutoApplyPublishesFailureOnce.
func TestMaybeAutoApplyFailureRemovesCacheEntry(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	entry := &UpdateCheckEntry{
		Tool:            "fail-tool",
		ActiveVersion:   "1.0.0",
		Requested:       "",
		LatestWithinPin: "2.0.0",
		LatestOverall:   "2.0.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}

	stateDir := filepath.Join(dir, "tools")
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{"installed":{"fail-tool":{"active_version":"1.0.0","versions":{"1.0.0":{"requested":""}}}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{HomeDir: dir, ToolsDir: stateDir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	userCfg := userconfig.DefaultConfig()

	MaybeAutoApply(cfg, userCfg, nil, func(_, _, _ string) error {
		return fmt.Errorf("download failed: network error")
	}, nil)

	// Cache entry should be removed (prevents repeated attempts)
	remaining, _ := ReadEntry(cacheDir, "fail-tool")
	if remaining != nil {
		t.Error("cache entry should be removed after failed apply")
	}
}

// eventLog records the events published on a bus.
type eventLog struct{ events []installevents.Event }

func (l *eventLog) Handle(e installevents.Event) { l.events = append(l.events, e) }

// TestMaybeAutoApplyPublishesFailureOnce covers who publishes a failure:
// install.Manager for its own, marked on the error, and MaybeAutoApply for
// every other one.
func TestMaybeAutoApplyPublishesFailureOnce(t *testing.T) {
	stepErr := errors.New("step 1 failed")
	cases := []struct {
		name      string
		err       error
		published bool
	}{
		{"success", nil, false},
		{"a step fails", stepErr, true},
		{"the manager published it", &installevents.PublishedError{Tool: "bg-tool", Err: stepErr}, false},
		{"the manager published it, wrapped", fmt.Errorf("x: %w", &installevents.PublishedError{Tool: "bg-tool", Err: stepErr}), false},
		{"the manager published a dependency's failure", fmt.Errorf("x: %w", &installevents.PublishedError{Tool: "dep", Err: stepErr}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, userCfg := setupBackgroundApplyTest(t, "bg-tool")
			published := &eventLog{}
			bus := installevents.NewBus(nil)
			bus.Subscribe("log", published)

			results := MaybeAutoApply(cfg, userCfg, nil, func(_, _, _ string) error { return tc.err }, bus)

			if len(results) != 1 || !errors.Is(results[0].Err, tc.err) {
				t.Errorf("results = %+v, want one with error %v", results, tc.err)
			}
			if !tc.published {
				if len(published.events) != 0 {
					t.Errorf("published %+v, want nothing", published.events)
				}
				return
			}
			if len(published.events) != 1 {
				t.Fatalf("published %d events, want 1: %+v", len(published.events), published.events)
			}
			e, ok := published.events[0].(installevents.UpdateFailed)
			if !ok {
				t.Fatalf("published %T, want UpdateFailed", published.events[0])
			}
			if e.Tool != "bg-tool" || e.AttemptedVersion != "1.1.0" || e.FromVersion != "1.0.0" ||
				e.ActiveAfter != "1.0.0" || e.Source != installevents.SourceAuto || !errors.Is(e.Err, tc.err) {
				t.Errorf("published %+v", e)
			}
		})
	}
}

func TestMaybeAutoApplySkipsErrorEntries(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Entry with Error field set (check failed)
	entry := &UpdateCheckEntry{
		Tool:            "error-tool",
		ActiveVersion:   "1.0.0",
		LatestWithinPin: "1.1.0",
		Error:           "network timeout",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{HomeDir: dir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	userCfg := userconfig.DefaultConfig()

	called := false
	MaybeAutoApply(cfg, userCfg, nil, func(_, _, _ string) error {
		called = true
		return nil
	}, nil)

	if called {
		t.Error("installFn should not be called for entries with Error")
	}
}

func TestMaybeAutoApplySkipsAlreadyCurrent(t *testing.T) {
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Entry where LatestWithinPin == ActiveVersion (already up to date)
	entry := &UpdateCheckEntry{
		Tool:            "current-tool",
		ActiveVersion:   "1.0.0",
		LatestWithinPin: "1.0.0",
		LatestOverall:   "2.0.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{HomeDir: dir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	userCfg := userconfig.DefaultConfig()

	called := false
	MaybeAutoApply(cfg, userCfg, nil, func(_, _, _ string) error {
		called = true
		return nil
	}, nil)

	if called {
		t.Error("installFn should not be called when already at latest within pin")
	}
}

// setupProjectAutoApplyTest creates a temp directory with cache entry and state for project pin tests.
func setupProjectAutoApplyTest(t *testing.T, tool, activeVersion, requested, latestWithinPin, latestOverall, stateJSON string) (*config.Config, *userconfig.Config) {
	t.Helper()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	entry := &UpdateCheckEntry{
		Tool: tool, ActiveVersion: activeVersion, Requested: requested,
		LatestWithinPin: latestWithinPin, LatestOverall: latestOverall,
		CheckedAt: time.Now(), ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "tools")
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(stateJSON), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{HomeDir: dir, ToolsDir: stateDir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	return cfg, userconfig.DefaultConfig()
}

func TestMaybeAutoApplyProjectExactPinSuppresses(t *testing.T) {
	cfg, userCfg := setupProjectAutoApplyTest(t, "node", "20.16.0", "20", "20.17.0", "22.0.0",
		`{"installed":{"node":{"active_version":"20.16.0","versions":{"20.16.0":{"requested":"20"}}}}}`)

	projCfg := &project.ConfigResult{
		Config: &project.ProjectConfig{
			Tools: map[string]project.ToolRequirement{"node": {Version: "20.16.0"}},
		},
	}

	installed := false
	MaybeAutoApply(cfg, userCfg, projCfg, func(_, _, _ string) error {
		installed = true
		return nil
	}, nil)

	if installed {
		t.Error("exact project pin should suppress auto-update, but install was called")
	}
}

func TestMaybeAutoApplyProjectPrefixPinNarrows(t *testing.T) {
	cfg, userCfg := setupProjectAutoApplyTest(t, "node", "20.16.0", "", "22.0.0", "22.0.0",
		`{"installed":{"node":{"active_version":"20.16.0","versions":{"20.16.0":{"requested":""}}}}}`)

	projCfg := &project.ConfigResult{
		Config: &project.ProjectConfig{
			Tools: map[string]project.ToolRequirement{"node": {Version: "20"}},
		},
	}

	installed := false
	MaybeAutoApply(cfg, userCfg, projCfg, func(_, _, _ string) error {
		installed = true
		return nil
	}, nil)

	if installed {
		t.Error("project pin '20' should block node 22.0.0 update, but install was called")
	}
}

func TestMaybeAutoApplyProjectPrefixPinAllows(t *testing.T) {
	cfg, userCfg := setupProjectAutoApplyTest(t, "node", "20.16.0", "20", "20.17.0", "22.0.0",
		`{"installed":{"node":{"active_version":"20.16.0","versions":{"20.16.0":{"requested":"20"}}}}}`)

	projCfg := &project.ConfigResult{
		Config: &project.ProjectConfig{
			Tools: map[string]project.ToolRequirement{"node": {Version: "20"}},
		},
	}

	var installedVersion string
	MaybeAutoApply(cfg, userCfg, projCfg, func(_, version, _ string) error {
		installedVersion = version
		return nil
	}, nil)

	if installedVersion != "20.17.0" {
		t.Errorf("project pin '20' should allow 20.17.0 update, got installed=%q", installedVersion)
	}
}

func TestMaybeAutoApplyProjectNilConfigUnchanged(t *testing.T) {
	cfg, userCfg := setupProjectAutoApplyTest(t, "ripgrep", "13.0.0", "", "14.0.0", "14.0.0",
		`{"installed":{"ripgrep":{"active_version":"13.0.0","versions":{"13.0.0":{"requested":""}}}}}`)

	var installedVersion string
	MaybeAutoApply(cfg, userCfg, nil, func(_, version, _ string) error {
		installedVersion = version
		return nil
	}, nil)

	if installedVersion != "14.0.0" {
		t.Errorf("nil project config should allow update, got installed=%q", installedVersion)
	}
}

func TestMaybeAutoApplyProjectUndeclaredToolUnchanged(t *testing.T) {
	cfg, userCfg := setupProjectAutoApplyTest(t, "ripgrep", "13.0.0", "", "14.0.0", "14.0.0",
		`{"installed":{"ripgrep":{"active_version":"13.0.0","versions":{"13.0.0":{"requested":""}}}}}`)

	projCfg := &project.ConfigResult{
		Config: &project.ProjectConfig{
			Tools: map[string]project.ToolRequirement{"python": {Version: "3.12"}},
		},
	}

	var installedVersion string
	MaybeAutoApply(cfg, userCfg, projCfg, func(_, version, _ string) error {
		installedVersion = version
		return nil
	}, nil)

	if installedVersion != "14.0.0" {
		t.Errorf("undeclared tool should use global pin, got installed=%q", installedVersion)
	}
}

// setupBackgroundApplyTest creates a minimal temp directory with one pending cache entry
// and state for background apply integration tests.
func setupBackgroundApplyTest(t *testing.T, toolName string) (*config.Config, *userconfig.Config) {
	t.Helper()
	dir := t.TempDir()
	cacheDir := filepath.Join(dir, "cache", "updates")
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		t.Fatal(err)
	}
	entry := &UpdateCheckEntry{
		Tool:            toolName,
		ActiveVersion:   "1.0.0",
		Requested:       "",
		LatestWithinPin: "1.1.0",
		LatestOverall:   "1.1.0",
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(24 * time.Hour),
	}
	if err := WriteEntry(cacheDir, entry); err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(dir, "tools")
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		t.Fatal(err)
	}
	stateJSON := `{"installed":{"` + toolName + `":{"active_version":"1.0.0","versions":{"1.0.0":{"requested":""}}}}}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(stateJSON), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{HomeDir: dir, ToolsDir: stateDir}
	t.Setenv("TSUKU_AUTO_UPDATE", "")
	t.Setenv("CI", "")
	return cfg, userconfig.DefaultConfig()
}

// TestBackgroundApplySuccessNoNoticeFromApplyDirectly documents the
// post-refactor behavior: apply.go no longer writes notices directly,
// so MaybeAutoApply with a stub installFn (one that doesn't go through
// the real Manager.Install pipeline that publishes events) produces no
// notice. The actual success-notice-writing is covered by
// internal/notices/subscriber_test.go::TestSubscriber_Updated and the
// e2e integration test in test/functional/.
func TestBackgroundApplySuccessNoNoticeFromApplyDirectly(t *testing.T) {
	cfg, userCfg := setupBackgroundApplyTest(t, "bg-success-tool")
	noticesDir := notices.NoticesDir(cfg.HomeDir)

	var reporters []*progress.InboxReporter
	installFn := func(toolName, version, constraint string) error {
		reporter := progress.NewInboxReporter(toolName, noticesDir)
		reporters = append(reporters, reporter)
		return nil // success, no warnings; stub doesn't invoke Manager
	}

	MaybeAutoApply(cfg, userCfg, nil, installFn, nil)

	for _, r := range reporters {
		r.Stop()
	}

	n, err := notices.ReadNotice(noticesDir, "bg-success-tool")
	if err != nil {
		t.Fatalf("ReadNotice error: %v", err)
	}
	if n != nil {
		t.Errorf("apply.go no longer writes notices directly; got %+v", n)
	}
}

// TestBackgroundApplyFallbackWarningIsStored verifies the integration between
// MaybeAutoApply and InboxReporter on the warning path: InboxReporter.Stop()
// stores the accumulated messages under KindVersionFallback.
func TestBackgroundApplyFallbackWarningIsStored(t *testing.T) {
	cfg, userCfg := setupBackgroundApplyTest(t, "bg-fallback-tool")
	noticesDir := notices.NoticesDir(cfg.HomeDir)

	var reporters []*progress.InboxReporter
	installFn := func(toolName, version, constraint string) error {
		reporter := progress.NewInboxReporter(toolName, noticesDir)
		reporters = append(reporters, reporter)
		reporter.Warn("version_fallback: installed 1.0.9 instead of 1.1.0 (no asset for 1.1.0)")
		return nil // success, but with a version-fallback warning
	}

	MaybeAutoApply(cfg, userCfg, nil, installFn, nil)

	// Mirror cmd_apply_updates.go: stop reporters after MaybeAutoApply.
	for _, r := range reporters {
		r.Stop()
	}

	n, err := notices.ReadNotice(noticesDir, "bg-fallback-tool")
	if err != nil {
		t.Fatalf("ReadNotice error: %v", err)
	}
	if n == nil {
		t.Fatal("expected a notice on disk after background apply with warnings, got nil")
	}
	if n.Kind != notices.KindVersionFallback {
		t.Errorf("notice Kind = %q, want %q", n.Kind, notices.KindVersionFallback)
	}
	if len(n.Messages) == 0 {
		t.Fatal("expected Messages to be populated, got empty")
	}
	if !strings.HasPrefix(n.Messages[0], "version_fallback:") {
		t.Errorf("Messages[0] = %q, want prefix %q", n.Messages[0], "version_fallback:")
	}
}
