package executor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/testutil"
	"github.com/tsukumogami/tsuku/internal/verify"
)

// archiveSteps makes tool.tar.gz in the work directory and installs the whole
// directory. Without extract, the archive is content like any other file.
func archiveSteps(extract bool) []ResolvedStep {
	steps := []ResolvedStep{{
		Action: "run_command",
		Params: map[string]interface{}{
			"command": "mkdir -p pack/bin && echo tool > pack/bin/tool && tar -czf tool.tar.gz -C pack bin && mv pack/bin bin && rmdir pack",
		},
	}}
	if extract {
		steps = append(steps, ResolvedStep{
			Action: "extract",
			Params: map[string]interface{}{"archive": "tool.tar.gz", "format": "tar.gz"},
		})
	}
	return append(steps, ResolvedStep{
		Action: "install_binaries",
		Params: map[string]interface{}{
			"outputs":      []interface{}{"bin/tool"},
			"install_mode": "directory",
		},
	})
}

// TestExecutePlan_ExtractedArchiveIsNotInstalled covers a tool and its
// dependencies. The archives have the same name in each work directory, and one
// dependency never extracts its own.
func TestExecutePlan_ExtractedArchiveIsNotInstalled(t *testing.T) {
	home := t.TempDir()
	exec, err := New(nil)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()
	exec.SetToolsDir(filepath.Join(home, "tools"))

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "main",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Verify:        &PlanVerify{Command: "tool"},
		Dependencies: []DependencyPlan{
			{Tool: "extracts", Version: "1.0.0", RecipeType: "library", Steps: archiveSteps(true)},
			{Tool: "keeps", Version: "1.0.0", RecipeType: "library", Steps: archiveSteps(false)},
		},
		Steps: archiveSteps(true),
	}
	if err := exec.ExecutePlan(context.Background(), plan); err != nil {
		t.Fatalf("ExecutePlan() error = %v", err)
	}

	for _, tt := range []struct {
		name, dir   string
		wantArchive bool
	}{
		{"tool", filepath.Join(exec.WorkDir(), ".install"), false},
		{"dependency that extracts", filepath.Join(home, "libs", "extracts-1.0.0"), false},
		{"dependency that doesn't", filepath.Join(home, "libs", "keeps-1.0.0"), true},
	} {
		if _, err := os.Stat(filepath.Join(tt.dir, "bin", "tool")); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		}
		_, err := os.Stat(filepath.Join(tt.dir, "tool.tar.gz"))
		if got := err == nil; got != tt.wantArchive {
			t.Errorf("%s: archive installed = %v, want %v", tt.name, got, tt.wantArchive)
		}
	}
}

// A library's checksums cover every file in its folder, so they must describe
// the folder without the archive.
func TestExecutePlan_LibraryChecksumsWithoutExtractedArchive(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	exec, err := New(nil)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := installevents.WithSource(context.Background(), installevents.SourceManual)
	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "lib",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		RecipeType:    "library",
		Steps:         archiveSteps(true),
	}
	if err := exec.ExecutePlan(ctx, plan); err != nil {
		t.Fatalf("ExecutePlan() error = %v", err)
	}
	mgr := install.New(cfg)
	if err := mgr.InstallLibrary(ctx, "lib", "1.0.0", exec.WorkDir(), install.LibraryInstallOptions{}); err != nil {
		t.Fatalf("InstallLibrary() error = %v", err)
	}
	state, err := mgr.GetState().GetLibraryState("lib", "1.0.0")
	if err != nil {
		t.Fatal(err)
	}
	if state == nil || len(state.Checksums) != 1 || state.Checksums[filepath.Join("bin", "tool")] == "" {
		t.Fatalf("library state = %+v, want a checksum for bin/tool only", state)
	}
	result, err := verify.VerifyIntegrity(cfg.LibDir("lib", "1.0.0"), state.Checksums)
	if err != nil {
		t.Fatal(err)
	}
	if result.Verified != 1 || len(result.Mismatches) != 0 || len(result.Missing) != 0 {
		t.Errorf("integrity = %+v, want one verified file", result)
	}
}
