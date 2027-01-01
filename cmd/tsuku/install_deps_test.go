package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/testutil"
)

// Mock implementations for testing

type mockVersionResolver struct {
	version string
	err     error
}

func (m *mockVersionResolver) ResolveVersion(ctx context.Context, constraint string) (string, error) {
	return m.version, m.err
}

type mockPlanGenerator struct {
	plan *executor.InstallationPlan
	err  error
}

func (m *mockPlanGenerator) GeneratePlan(ctx context.Context, cfg executor.PlanConfig) (*executor.InstallationPlan, error) {
	return m.plan, m.err
}

type mockPlanCacheReader struct {
	plan *install.Plan
	err  error
}

func (m *mockPlanCacheReader) GetCachedPlan(tool, version string) (*install.Plan, error) {
	return m.plan, m.err
}

func TestGetOrGeneratePlanWith_CacheHit(t *testing.T) {
	ctx := context.Background()

	// Create a valid cached plan
	cachedPlan := &install.Plan{
		StorageVersion: install.PlanStorageVersion,
		FormatVersion:  executor.PlanFormatVersion,
		Tool:           "gh",
		Version:        "2.40.0",
		Platform: install.PlanPlatform{
			OS:   "linux",
			Arch: "amd64",
		},
		GeneratedAt:   time.Now(),
		RecipeSource:  "registry",
		Deterministic: true,
		Steps:         []install.PlanStep{},
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{
		plan: &executor.InstallationPlan{}, // Should not be called
	}
	cacheReader := &mockPlanCacheReader{plan: cachedPlan}

	cfg := planRetrievalConfig{
		Tool: "gh",
		OS:   "linux",
		Arch: "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	if result == nil {
		t.Fatal("getOrGeneratePlanWith() returned nil, want plan")
		return
	}

	if result.Tool != "gh" {
		t.Errorf("result.Tool = %q, want %q", result.Tool, "gh")
	}
	if result.Version != "2.40.0" {
		t.Errorf("result.Version = %q, want %q", result.Version, "2.40.0")
	}
}

// Only a reinstall that uses the stored plan says so.
func TestGetOrGeneratePlanWith_ReinstallNamesTheStoredPlan(t *testing.T) {
	stored := &install.Plan{
		StorageVersion: install.PlanStorageVersion,
		FormatVersion:  executor.PlanFormatVersion,
		Tool:           "gh",
		Version:        "2.40.0",
		Platform:       install.PlanPlatform{OS: "linux", Arch: "amd64"},
	}
	for name, tc := range map[string]struct {
		reinstall, fresh bool
		stored           *install.Plan
		want             int
	}{
		"reinstall from the stored plan": {reinstall: true, stored: stored, want: 1},
		"reinstall with a new plan":      {reinstall: true, fresh: true, stored: stored},
		"reinstall without a plan":       {reinstall: true},
		"install from the stored plan":   {stored: stored},
	} {
		t.Run(name, func(t *testing.T) {
			reporter := &countingReporter{}
			cfg := planRetrievalConfig{Tool: "gh", OS: "linux", Arch: "amd64", Reinstall: tc.reinstall, Fresh: tc.fresh}
			_, err := getOrGeneratePlanWith(context.Background(), &mockVersionResolver{version: "2.40.0"},
				&mockPlanGenerator{plan: &executor.InstallationPlan{}}, &mockPlanCacheReader{plan: tc.stored}, cfg, reporter)
			if err != nil {
				t.Fatal(err)
			}
			if len(reporter.Logs) != tc.want {
				t.Errorf("logs = %q, want %d line(s)", reporter.Logs, tc.want)
			}
		})
	}
}

// Ctrl-C isn't taken for an install with nothing to do.
func TestGetOrGeneratePlanWith_CanceledIsNotNothingToInstall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cfg := planRetrievalConfig{Tool: "gh", NothingToInstall: func(string) bool { return true }}
	get := func() error {
		_, err := getOrGeneratePlanWith(ctx, &mockVersionResolver{version: "2.40.0"}, &mockPlanGenerator{},
			&mockPlanCacheReader{}, cfg, progress.NoopReporter{})
		return err
	}
	if err := get(); !errors.Is(err, errNothingToInstall) {
		t.Errorf("error = %v, want %v", err, errNothingToInstall)
	}
	cancel()
	if err := get(); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want %v", err, context.Canceled)
	}
}

func TestGetOrGeneratePlanWith_CacheMiss(t *testing.T) {
	ctx := context.Background()

	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: executor.Platform{
			OS:   "linux",
			Arch: "amd64",
		},
		GeneratedAt:   time.Now(),
		RecipeSource:  "registry",
		Deterministic: true,
		Steps:         []executor.ResolvedStep{},
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{plan: nil} // Cache miss

	cfg := planRetrievalConfig{
		Tool: "gh",
		OS:   "linux",
		Arch: "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	if result == nil {
		t.Fatal("getOrGeneratePlanWith() returned nil, want plan")
		return
	}

	if result.Tool != "gh" {
		t.Errorf("result.Tool = %q, want %q", result.Tool, "gh")
	}
}

func TestGetOrGeneratePlanWith_FreshFlag(t *testing.T) {
	ctx := context.Background()

	// Create a valid cached plan (should be ignored due to --fresh)
	cachedPlan := &install.Plan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: install.PlanPlatform{
			OS:   "linux",
			Arch: "amd64",
		},
		GeneratedAt:  time.Now(),
		RecipeSource: "registry",
	}

	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: executor.Platform{
			OS:   "linux",
			Arch: "amd64",
		},
		GeneratedAt:  time.Now(),
		RecipeSource: "fresh-registry",
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{plan: cachedPlan}

	cfg := planRetrievalConfig{
		Tool:  "gh",
		OS:    "linux",
		Arch:  "amd64",
		Fresh: true, // Fresh flag bypasses cache
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	// Should return the freshly generated plan, not the cached one
	if result.RecipeSource != "fresh-registry" {
		t.Errorf("result.RecipeSource = %q, want %q (fresh plan)", result.RecipeSource, "fresh-registry")
	}
}

func TestGetOrGeneratePlanWith_InvalidCachedPlan_FormatVersion(t *testing.T) {
	ctx := context.Background()

	// Create a cached plan with old format version. StorageVersion is current
	// so the format-version path is what this test exercises, not the
	// storage-version gate.
	cachedPlan := &install.Plan{
		StorageVersion: install.PlanStorageVersion,
		FormatVersion:  1, // Old version
		Tool:           "gh",
		Version:        "2.40.0",
		Platform: install.PlanPlatform{
			OS:   "linux",
			Arch: "amd64",
		},
	}

	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: executor.Platform{
			OS:   "linux",
			Arch: "amd64",
		},
		RecipeSource: "regenerated",
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{plan: cachedPlan}

	cfg := planRetrievalConfig{
		Tool: "gh",
		OS:   "linux",
		Arch: "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	// Should regenerate due to format version mismatch
	if result.RecipeSource != "regenerated" {
		t.Errorf("result.RecipeSource = %q, want %q (regenerated plan)", result.RecipeSource, "regenerated")
	}
}

// TestGetOrGeneratePlanWith_StaleStorageVersion covers the record every
// existing install has: written by the conversion that dropped the plan's
// dependencies, verify block, and recipe type. It passes format-version and
// platform validation, so nothing else rejects it -- and executing it would
// install a tool without the dependencies it needs. The storage-version gate
// is the only thing standing between that record and ExecutePlan.
func TestGetOrGeneratePlanWith_StaleStorageVersion(t *testing.T) {
	ctx := context.Background()

	cachedPlan := &install.Plan{
		// StorageVersion deliberately absent, as on disk today.
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: install.PlanPlatform{
			OS:   "linux",
			Arch: "amd64",
		},
		GeneratedAt:   time.Now(),
		RecipeSource:  "registry",
		Deterministic: true,
		Steps:         []install.PlanStep{},
	}

	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
		Platform: executor.Platform{
			OS:   "linux",
			Arch: "amd64",
		},
		RecipeSource: "regenerated",
		Dependencies: []executor.DependencyPlan{{Tool: "openssl", Version: "3.2.1"}},
		Verify:       &executor.PlanVerify{Command: "gh --version"},
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{plan: cachedPlan}

	cfg := planRetrievalConfig{
		Tool: "gh",
		OS:   "linux",
		Arch: "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	if result.RecipeSource != "regenerated" {
		t.Errorf("result.RecipeSource = %q, want %q; the stale record was used instead of regenerated",
			result.RecipeSource, "regenerated")
	}
	// The point of regenerating: the plan that comes back has the dependency
	// tree and verify block the stored record could not have carried.
	if len(result.Dependencies) != 1 {
		t.Errorf("len(result.Dependencies) = %d, want 1", len(result.Dependencies))
	}
	if result.Verify == nil {
		t.Error("result.Verify is nil; a regenerated plan carries the recipe's verification")
	}
}

// An older tsuku could store a plan with an empty version for "dev". Replaying
// it would install the tool under an empty version.
func TestGetOrGeneratePlanWith_CachedPlanWithoutVersion(t *testing.T) {
	stored := &install.Plan{
		StorageVersion: install.PlanStorageVersion,
		FormatVersion:  executor.PlanFormatVersion,
		Tool:           "gh",
		Platform:       install.PlanPlatform{OS: "linux", Arch: "amd64"},
	}
	generator := &mockPlanGenerator{plan: &executor.InstallationPlan{Tool: "gh", Version: "dev"}}
	cfg := planRetrievalConfig{Tool: "gh", OS: "linux", Arch: "amd64"}
	plan, err := getOrGeneratePlanWith(context.Background(), &mockVersionResolver{version: "dev"}, generator,
		&mockPlanCacheReader{plan: stored}, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Version != "dev" {
		t.Errorf("plan is for version %q, want dev", plan.Version)
	}
}

func TestGetOrGeneratePlanWith_VersionResolutionFallback(t *testing.T) {
	ctx := context.Background()

	// A tool without a version goes on as "dev".
	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "dev",
		Platform: executor.Platform{
			OS:   "linux",
			Arch: "amd64",
		},
	}

	resolver := &mockVersionResolver{err: fmt.Errorf("%w: no version source", executor.ErrUnversioned)}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{}

	cfg := planRetrievalConfig{
		Tool: "gh",
		OS:   "linux",
		Arch: "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil (fallback to 'dev')", err)
	}

	if result.Version != "dev" {
		t.Errorf("result.Version = %q, want %q", result.Version, "dev")
	}
}

// A lookup that failed says nothing about the tool's version, so nothing may be
// installed in its place, whether or not the user named one.
func TestGetOrGeneratePlanWith_FailedLookupStops(t *testing.T) {
	for _, constraint := range []string{"", "1.2", "1.2.3"} {
		generator := &mockPlanGenerator{plan: &executor.InstallationPlan{Tool: "gh", Version: "dev"}}
		cfg := planRetrievalConfig{Tool: "gh", VersionConstraint: constraint, OS: "linux", Arch: "amd64"}
		plan, err := getOrGeneratePlanWith(context.Background(), &mockVersionResolver{err: errors.New("GitHub returned status 503")},
			generator, &mockPlanCacheReader{}, cfg, progress.NoopReporter{})
		if err == nil || !strings.Contains(err.Error(), "status 503") {
			t.Errorf("version %q: plan %+v, error %v; want the reason the lookup failed", constraint, plan, err)
		}
	}
}

func TestGetOrGeneratePlanWith_VersionResolutionError_WithConstraint(t *testing.T) {
	ctx := context.Background()

	// When a version constraint is specified and resolution fails,
	// the function should return an error (not fall back to "dev")
	resolver := &mockVersionResolver{err: errors.New("version 99.99.99 not found")}
	generator := &mockPlanGenerator{} // Should not be called
	cacheReader := &mockPlanCacheReader{}

	cfg := planRetrievalConfig{
		Tool:              "go",
		VersionConstraint: "99.99.99", // User requested a specific version
		OS:                "linux",
		Arch:              "amd64",
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err == nil {
		t.Fatal("getOrGeneratePlanWith() should return error when version constraint fails")
	}

	if result != nil {
		t.Errorf("result should be nil when error is returned, got %+v", result)
	}

	// Error should mention version resolution
	if !errors.Is(err, resolver.err) && err.Error() == "" {
		t.Errorf("error should wrap the resolution error, got: %v", err)
	}
}

func TestGetOrGeneratePlanWith_DefaultOSArch(t *testing.T) {
	ctx := context.Background()

	generatedPlan := &executor.InstallationPlan{
		FormatVersion: executor.PlanFormatVersion,
		Tool:          "gh",
		Version:       "2.40.0",
	}

	resolver := &mockVersionResolver{version: "2.40.0"}
	generator := &mockPlanGenerator{plan: generatedPlan}
	cacheReader := &mockPlanCacheReader{plan: nil}

	cfg := planRetrievalConfig{
		Tool: "gh",
		// OS and Arch not set - should use runtime defaults
	}

	result, err := getOrGeneratePlanWith(ctx, resolver, generator, cacheReader, cfg, progress.NoopReporter{})
	if err != nil {
		t.Fatalf("getOrGeneratePlanWith() error = %v, want nil", err)
	}

	if result == nil {
		t.Fatal("getOrGeneratePlanWith() returned nil, want plan")
	}
}

func TestPlanRetrievalConfig(t *testing.T) {
	t.Run("config struct fields", func(t *testing.T) {
		cfg := planRetrievalConfig{
			Tool:              "gh",
			VersionConstraint: "2.40.0",
			Fresh:             true,
			OS:                "linux",
			Arch:              "amd64",
		}

		if cfg.Tool != "gh" {
			t.Errorf("Tool = %q, want %q", cfg.Tool, "gh")
		}
		if cfg.VersionConstraint != "2.40.0" {
			t.Errorf("VersionConstraint = %q, want %q", cfg.VersionConstraint, "2.40.0")
		}
		if !cfg.Fresh {
			t.Error("Fresh = false, want true")
		}
		if cfg.OS != "linux" {
			t.Errorf("OS = %q, want %q", cfg.OS, "linux")
		}
		if cfg.Arch != "amd64" {
			t.Errorf("Arch = %q, want %q", cfg.Arch, "amd64")
		}
	})
}

func TestConvertCleanupActions(t *testing.T) {
	t.Run("converts actions correctly", func(t *testing.T) {
		input := []actions.CleanupAction{
			{Action: "delete_file", Path: "share/shell.d/tool.bash", ContentHash: "abc123"},
			{Action: "delete_dir", Path: "share/completions/bash"},
		}

		result := convertCleanupActions(input)

		if len(result) != 2 {
			t.Fatalf("expected 2 actions, got %d", len(result))
		}
		if result[0].Action != "delete_file" || result[0].Path != "share/shell.d/tool.bash" || result[0].ContentHash != "abc123" {
			t.Errorf("action[0] = %+v, unexpected", result[0])
		}
		if result[1].Action != "delete_dir" || result[1].Path != "share/completions/bash" {
			t.Errorf("action[1] = %+v, unexpected", result[1])
		}
	})

	t.Run("returns empty slice for empty input", func(t *testing.T) {
		result := convertCleanupActions([]actions.CleanupAction{})
		if len(result) != 0 {
			t.Errorf("expected 0 actions, got %d", len(result))
		}
	})
}

func TestIsSystemDependencyPlan(t *testing.T) {
	tests := []struct {
		name string
		plan *executor.InstallationPlan
		want bool
	}{
		{
			name: "nil plan",
			plan: nil,
			want: false,
		},
		{
			name: "empty steps",
			plan: &executor.InstallationPlan{Steps: []executor.ResolvedStep{}},
			want: false,
		},
		{
			name: "all require_system",
			plan: &executor.InstallationPlan{
				Steps: []executor.ResolvedStep{
					{Action: "require_system"},
					{Action: "require_system"},
				},
			},
			want: true,
		},
		{
			name: "mixed steps",
			plan: &executor.InstallationPlan{
				Steps: []executor.ResolvedStep{
					{Action: "require_system"},
					{Action: "download"},
				},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isSystemDependencyPlan(tt.plan)
			if got != tt.want {
				t.Errorf("isSystemDependencyPlan() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAlreadyInstalledShortCircuit(t *testing.T) {
	// This test verifies that the pre-execution version check correctly
	// identifies an already-installed tool using the resolved plan version.
	// It exercises the same IsVersionInstalled path used in installWithDependencies
	// to short-circuit before ExecutePlan.

	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()

	mgr := install.New(cfg)

	// Simulate a tool already installed at version 2.40.0 by writing state directly
	err := mgr.GetState().UpdateTool("gh", func(ts *install.ToolState) {
		ts.Version = "2.40.0"
		ts.ActiveVersion = "2.40.0"
		ts.Versions = map[string]install.VersionState{
			"2.40.0": {Binaries: []string{"bin/gh"}},
		}
	})
	if err != nil {
		t.Fatalf("failed to set up installed tool state: %v", err)
	}

	// Exact match: plan resolves to same version -- should short-circuit
	if !mgr.IsVersionInstalled("gh", "2.40.0") {
		t.Error("IsVersionInstalled(gh, 2.40.0) = false, want true (exact match should short-circuit)")
	}

	// Different version: should not short-circuit
	if mgr.IsVersionInstalled("gh", "2.41.0") {
		t.Error("IsVersionInstalled(gh, 2.41.0) = true, want false (different version proceeds to install)")
	}

	// Different tool: should not short-circuit
	if mgr.IsVersionInstalled("jq", "2.40.0") {
		t.Error("IsVersionInstalled(jq, 2.40.0) = true, want false (different tool proceeds to install)")
	}

	// "dev" doesn't match a real version
	if mgr.IsVersionInstalled("gh", "dev") {
		t.Error("IsVersionInstalled(gh, dev) = true, want false")
	}
}

// countingReporter counts Stop() calls and records Log messages.
type countingReporter struct {
	StopCount int
	Logs      []string
}

func (r *countingReporter) Log(format string, args ...any) {
	r.Logs = append(r.Logs, fmt.Sprintf(format, args...))
}
func (r *countingReporter) Warn(format string, args ...any)      {}
func (r *countingReporter) Status(msg string)                    {}
func (r *countingReporter) DeferWarn(format string, args ...any) {}
func (r *countingReporter) FlushDeferred()                       {}
func (r *countingReporter) Stop()                                { r.StopCount++ }

// setupGhInstalled creates a tmpDir, sets TSUKU_HOME, creates the tool directory
// structure, and writes state for gh@2.40.0. Returns the tmpDir.
func setupGhInstalled(t *testing.T) string {
	t.Helper()

	tmpDir := t.TempDir()
	t.Setenv("TSUKU_HOME", tmpDir)

	// Create required directories.
	toolsDir := filepath.Join(tmpDir, "tools")
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		t.Fatalf("failed to create tools dir: %v", err)
	}
	toolBinDir := filepath.Join(toolsDir, "gh-2.40.0", "bin")
	if err := os.MkdirAll(toolBinDir, 0755); err != nil {
		t.Fatalf("failed to create tool bin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(toolBinDir, "gh"), []byte("#!/bin/sh"), 0755); err != nil {
		t.Fatalf("failed to create gh binary: %v", err)
	}

	// Write state so the manager considers gh installed.
	cfg, err := config.DefaultConfig()
	if err != nil {
		t.Fatalf("config.DefaultConfig() error = %v", err)
	}
	mgr := install.New(cfg)
	if err := mgr.GetState().UpdateTool("gh", func(ts *install.ToolState) {
		ts.Version = "2.40.0"
		ts.ActiveVersion = "2.40.0"
		ts.Versions = map[string]install.VersionState{
			"2.40.0": {Binaries: []string{"bin/gh"}},
		}
	}); err != nil {
		t.Fatalf("failed to write tool state: %v", err)
	}

	return tmpDir
}

// TestInstallWithDependencies_BorrowedReporter_NoStop verifies that calling
// installWithDependencies does not call reporter.Stop(). Stop is the caller's
// responsibility (runInstall owns the defer); recursive calls
// must not close the reporter prematurely.
func TestInstallWithDependencies_BorrowedReporter_NoStop(t *testing.T) {
	// t.Parallel() is intentionally omitted: setupGhInstalled uses t.Setenv,
	// which is incompatible with t.Parallel() per the Go testing framework.

	setupGhInstalled(t)

	reporter := &countingReporter{}
	visited := make(map[string]bool)

	// isExplicit=false, reqVersion="" triggers the short-circuit for installed tools.
	err := installWithDependencies(installevents.WithSource(context.Background(), installevents.SourceManual), installArgs{
		Tool:     "gh",
		Parent:   "parent-tool",
		Reporter: reporter,
	}, visited)
	if err != nil {
		t.Fatalf("installWithDependencies() unexpected error = %v", err)
	}
	if reporter.StopCount != 0 {
		t.Errorf("reporter.StopCount = %d, want 0 (Stop must not be called on a borrowed reporter)", reporter.StopCount)
	}
}

// TestInstallWithDependencies_NoStdoutEscape verifies that calling
// installWithDependencies for an already-installed tool (short-circuit path)
// does not write any bytes to os.Stdout.
func TestInstallWithDependencies_NoStdoutEscape(t *testing.T) {
	// t.Parallel() is intentionally omitted: setupGhInstalled uses t.Setenv,
	// which is incompatible with t.Parallel() per the Go testing framework.

	setupGhInstalled(t)

	// Redirect os.Stdout to a pipe.
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	os.Stdout = w

	defer func() {
		os.Stdout = origStdout
	}()

	reporter := &countingReporter{}
	visited := make(map[string]bool)

	callErr := installWithDependencies(installevents.WithSource(context.Background(), installevents.SourceManual), installArgs{
		Tool:     "gh",
		Parent:   "parent-tool",
		Reporter: reporter,
	}, visited)

	w.Close()
	buf, _ := io.ReadAll(r)
	r.Close()

	if callErr != nil {
		t.Fatalf("installWithDependencies() unexpected error = %v", callErr)
	}
	if len(buf) > 0 {
		t.Errorf("unexpected bytes written to os.Stdout (%d bytes): %q", len(buf), buf)
	}
}

func TestClearAndRecordInstallSuccess_NoFailureNotice(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUKU_HOME", dir)

	// No notice on disk — function should be a no-op.
	clearAndRecordInstallSuccess("infisical")

	noticesDir := notices.NoticesDir(dir)
	all, err := notices.ReadAllNotices(noticesDir)
	if err != nil {
		t.Fatalf("ReadAllNotices: %v", err)
	}
	if len(all) != 0 {
		t.Errorf("expected no notices after no-op, got %d", len(all))
	}
}

func TestClearAndRecordInstallSuccess_SuccessNoticeExisting(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TSUKU_HOME", dir)

	// Write a success notice (Error="") — should not be touched.
	noticesDir := notices.NoticesDir(dir)
	_ = notices.WriteNotice(noticesDir, &notices.Notice{
		Tool:             "infisical",
		AttemptedVersion: "0.43.79",
		Error:            "",
		Timestamp:        time.Now(),
		Shown:            false,
	})

	clearAndRecordInstallSuccess("infisical")

	all, err := notices.ReadAllNotices(noticesDir)
	if err != nil {
		t.Fatalf("ReadAllNotices: %v", err)
	}
	if len(all) != 1 {
		t.Errorf("expected success notice to remain untouched, got %d notices", len(all))
	}
}

// TestClearAndRecordInstallSuccess_FailureNoticeCleared is removed: the
// clear-failure-notice-on-success behavior moved to internal/notices.Subscriber,
// which atomically overwrites a prior failure record when Manager.Install
// publishes Installed/Updated. The behavior is covered by
// internal/notices/subscriber_test.go::TestSubscriber_SuccessClearsConsecutiveFailures
// and TestSubscriber_Installed/Updated.

// TestShouldInstallRuntimeDep verifies the platform-compatibility gate that
// runs before each runtime_dependencies entry is forwarded to the recursive
// installer. A recipe that excludes the current OS must be skipped silently
// (the SONAME completeness scanner is the right surface for warning when a
// NEEDED SONAME is uncovered). A platform-supported recipe must proceed.
func TestShouldInstallRuntimeDep(t *testing.T) {
	t.Parallel()

	// Pick the OS opposite to the current runtime so the negative case
	// works on both Linux and macOS CI.
	otherOS := "darwin"
	if runtime.GOOS == "darwin" {
		otherOS = "linux"
	}

	tests := []struct {
		name string
		dep  *recipe.Recipe
		want bool
	}{
		{
			name: "nil recipe defers to recursive installer",
			dep:  nil,
			want: true,
		},
		{
			name: "no platform constraints supports current runtime",
			dep:  &recipe.Recipe{Metadata: recipe.MetadataSection{}},
			want: true,
		},
		{
			name: "recipe restricted to current OS supports current runtime",
			dep: &recipe.Recipe{
				Metadata: recipe.MetadataSection{
					SupportedOS: []string{runtime.GOOS},
				},
			},
			want: true,
		},
		{
			name: "recipe restricted to other OS skipped on current runtime",
			dep: &recipe.Recipe{
				Metadata: recipe.MetadataSection{
					SupportedOS: []string{otherOS},
				},
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := shouldInstallRuntimeDep(tt.dep)
			if got != tt.want {
				t.Errorf("shouldInstallRuntimeDep() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCancelDuringDepWalk verifies that installWithDependencies aborts its
// dependency walk between iterations when the context is canceled. The test
// constructs a synthetic recipe whose first dependency is already installed
// (the gh short-circuit path, exercised by setupGhInstalled) and whose
// second dependency name is invalid -- if the loop iterated to the second
// dep, it would fail loudly with a recipe-not-found error, polluting the
// observable error. With the cancellation check in place, the loop must
// stop after the first dep, returning an error that wraps context.Canceled
// without touching the second dep.
//
// Test infrastructure constraint: real recipe installs require network +
// executor and cannot run in a unit-test setting. The already-installed
// short-circuit through gh is the standard path for exercising the dep walk
// without leaving the package.
func TestCancelDuringDepWalk(t *testing.T) {
	// setupGhInstalled uses t.Setenv, which is incompatible with t.Parallel.

	setupGhInstalled(t)

	// Swap the package-level loader for a fresh in-memory loader so we can
	// register a synthetic parent recipe with two install-time dependencies.
	origLoader := loader
	t.Cleanup(func() { loader = origLoader })
	loader = recipe.NewLoader()

	const parentTool = "cancel-walk-parent"
	const secondDep = "cancel-walk-second-should-not-be-reached"
	// Synthetic recipe: a single download_file step plus a non-empty verify
	// command satisfy the validator. The step is never executed because the
	// cancellation check fires before plan generation.
	loader.CacheRecipe(parentTool, &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         parentTool,
			Dependencies: []string{"gh", secondDep},
		},
		Steps: []recipe.Step{
			{
				Action: "download_file",
				Params: map[string]any{
					"url": "https://example.invalid/never-fetched.tar.gz",
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: "true",
		},
	})

	// Pre-cancel the context. The first iteration installs gh, which short-
	// circuits (gh is already installed). The post-iteration ctx.Err() check
	// then fires, returning the cancellation error before the loop advances
	// to secondDep -- which has no recipe registered and would surface a
	// recipe-not-found error if the loop continued.
	ctx, cancel := context.WithCancel(installevents.WithSource(context.Background(), installevents.SourceManual))
	cancel()

	reporter := &countingReporter{}
	visited := make(map[string]bool)

	err := installWithDependencies(ctx, installArgs{
		Tool:     parentTool,
		Reporter: reporter,
	}, visited)
	if err == nil {
		t.Fatalf("installWithDependencies() succeeded; want cancellation error")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("installWithDependencies() error = %v; want wraps context.Canceled", err)
	}

	// secondDep must not appear in the visited set: if the loop had advanced
	// to it, visited[secondDep] would have been set inside the recursive
	// call before the recipe lookup failed.
	if visited[secondDep] {
		t.Errorf("visited[%q] = true; want false (second dep must not be reached after cancellation)", secondDep)
	}
}

func TestChecksumDisclosureNote(t *testing.T) {
	t.Run("dynamic recipe describes the recipe, not the upstream", func(t *testing.T) {
		r := &recipe.Recipe{
			Steps: []recipe.Step{
				{Action: "download", Params: map[string]interface{}{"url": "https://example.com/file"}},
			},
		}
		if got := r.GetChecksumVerification(); got != recipe.ChecksumDynamic {
			t.Fatalf("test recipe classified %d, want ChecksumDynamic", got)
		}
		want := "Note: 'mytool' recipe declares no upstream checksum; integrity is pinned to the artifact fetched now."
		if got := checksumDisclosureNote(r, "mytool"); got != want {
			t.Errorf("checksumDisclosureNote() = %q, want %q", got, want)
		}
	})

	t.Run("static checksum is silent", func(t *testing.T) {
		r := &recipe.Recipe{
			Steps: []recipe.Step{
				{Action: "download", Params: map[string]interface{}{
					"url":          "https://example.com/file",
					"checksum_url": "https://example.com/file.sha256",
				}},
			},
		}
		if got := r.GetChecksumVerification(); got != recipe.ChecksumStatic {
			t.Fatalf("test recipe classified %d, want ChecksumStatic", got)
		}
		if got := checksumDisclosureNote(r, "mytool"); got != "" {
			t.Errorf("checksumDisclosureNote() = %q, want empty", got)
		}
	})
}
