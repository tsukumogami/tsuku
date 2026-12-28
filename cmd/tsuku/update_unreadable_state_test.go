package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/testutil"
)

// TestUpdate_UnreadableStateKeepsFilesAndWarns holds that an update whose
// cleanup can't read the state still succeeds and tells the user why it cleaned
// up nothing, on the terminal and in the notice of a background update.
func TestUpdate_UnreadableStateKeepsFilesAndWarns(t *testing.T) {
	const tool = "mytool"

	for _, tt := range []struct {
		name string
		// update runs doInstall inside the cleanup pass and returns what the
		// user gets to read.
		update func(t *testing.T, mgr *install.Manager, noticesDir string, doInstall func() error) string
	}{
		{
			name: "by hand",
			update: func(t *testing.T, mgr *install.Manager, _ string, doInstall func() error) string {
				var warnings []string
				warn := func(format string, args ...any) {
					warnings = append(warnings, fmt.Sprintf(format, args...))
				}
				if _, err := updateInstalledTool(mgr, tool, warn, doInstall); err != nil {
					t.Fatalf("the update failed: %v", err)
				}
				return strings.Join(warnings, "\n")
			},
		},
		{
			name: "in the background",
			update: func(t *testing.T, mgr *install.Manager, noticesDir string, doInstall func() error) string {
				installFn, flush := autoApplyInstaller(mgr, noticesDir, func(installArgs) error { return doInstall() })
				if err := installFn(tool, "2.0.0", ""); err != nil {
					t.Fatalf("the update failed: %v", err)
				}
				flush()
				n, err := notices.ReadNotice(noticesDir, tool)
				if err != nil || n == nil {
					t.Fatalf("notice = %v, %v; want one with the warning", n, err)
				}
				return strings.Join(n.Messages, "\n")
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, cleanup := testutil.NewTestConfig(t)
			defer cleanup()
			mgr := install.New(cfg)

			old := updateFragment(tool, "1.0.0", "bash", "init")
			recordUpdateVersion(t, cfg, mgr, tool, "1.0.0", []install.CleanupAction{old})
			oldFile := filepath.Join(cfg.HomeDir, filepath.FromSlash(old.Path))
			if err := os.MkdirAll(filepath.Dir(oldFile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(oldFile, []byte("init"), 0600); err != nil {
				t.Fatal(err)
			}

			told := tt.update(t, mgr, notices.NoticesDir(cfg.HomeDir), func() error {
				recordUpdateVersion(t, cfg, mgr, tool, "2.0.0", []install.CleanupAction{
					updateFragment(tool, "2.0.0", "bash", "init"),
				})
				return os.WriteFile(filepath.Join(cfg.HomeDir, "state.json"), []byte("{"), 0600)
			})

			for _, want := range []string{"left old files in place", "failed to parse state file"} {
				if !strings.Contains(told, want) {
					t.Errorf("the user reads %q, want it to contain %q", told, want)
				}
			}
			if _, err := os.Stat(oldFile); err != nil {
				t.Errorf("the old version's file is gone: %v", err)
			}
		})
	}
}

// warningReporter keeps the warnings an install gives.
type warningReporter struct {
	progress.NoopReporter
	warnings []string
}

func (r *warningReporter) Warn(format string, args ...any) {
	r.warnings = append(r.warnings, fmt.Sprintf(format, args...))
}

// TestReinstall_UnreadableStateKeepsFilesAndWarns is the same for a reinstall,
// whose cleanup deletes what the recipe no longer writes.
func TestReinstall_UnreadableStateKeepsFilesAndWarns(t *testing.T) {
	h := newReinstallHarness(t)

	// The last step breaks the state after the reinstall has recorded itself,
	// right before the cleanup reads it.
	plan := &executor.InstallationPlan{
		FormatVersion:  executor.PlanFormatVersion,
		StorageVersion: install.PlanStorageVersion,
		Tool:           reinstallTool,
		Version:        reinstallVersion,
		Platform:       executor.Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: append(reinstallPlanSteps(reinstallTool), executor.ResolvedStep{
			Action:    "run_command",
			Evaluable: true,
			Phase:     "post-install",
			Params:    map[string]any{"command": "printf '{' > '" + filepath.Join(h.home, "state.json") + "'"},
		}),
	}
	const old = "share/shell.d/" + reinstallTool + "@" + reinstallVersion + ".bash"
	if err := h.mgr.GetState().UpdateTool(reinstallTool, func(ts *install.ToolState) {
		vs := ts.Versions[reinstallVersion]
		vs.Plan = executor.ToStoragePlan(plan)
		vs.CleanupActions = []install.CleanupAction{{Action: "delete_file", Path: old}}
		ts.Versions[reinstallVersion] = vs
	}); err != nil {
		t.Fatal(err)
	}
	oldFile := filepath.Join(h.home, filepath.FromSlash(old))
	if err := os.MkdirAll(filepath.Dir(oldFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldFile, []byte("init"), 0600); err != nil {
		t.Fatal(err)
	}

	reporter := &warningReporter{}
	err := installWithDependencies(lifecycleCtx(), installArgs{
		Tool: reinstallTool, IsExplicit: true, Reinstall: true, MaySwitchSource: true, Reporter: reporter,
	}, make(map[string]bool))
	// The state stays unreadable, so the verification after the cleanup stops
	// the reinstall. An earlier stop would never reach the cleanup.
	if err == nil || !strings.Contains(err.Error(), "for verification") {
		t.Fatalf("the reinstall ended with %v, want it to stop at the verification", err)
	}

	told := strings.Join(reporter.warnings, "\n")
	for _, want := range []string{"left old files in place", "failed to parse state file"} {
		if !strings.Contains(told, want) {
			t.Errorf("the user reads %q, want it to contain %q", told, want)
		}
	}
	if _, err := os.Stat(oldFile); err != nil {
		t.Errorf("the old file is gone: %v", err)
	}
}
