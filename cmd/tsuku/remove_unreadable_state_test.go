package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// failFirstStateRead makes the next read of state.json get half a file, and
// every read after it the whole one. The half comes through a named pipe, and
// the whole file takes the pipe's place before the first read ends.
func failFirstStateRead(t *testing.T, statePath string) {
	t.Helper()
	whole := statePath + ".whole"
	if err := os.Rename(statePath, whole); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(statePath, 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		pipe, err := os.OpenFile(statePath, os.O_WRONLY, 0) // waits for the reader
		if err != nil {
			done <- err
			return
		}
		_, err = pipe.WriteString("{")
		if renameErr := os.Rename(whole, statePath); err == nil {
			err = renameErr
		}
		if closeErr := pipe.Close(); err == nil {
			err = closeErr
		}
		done <- err
	}()
	t.Cleanup(func() {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stand-in for the failed read: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("nothing read state.json")
		}
	})
}

// Whether another tool needs the one to remove is unknown when the state can't
// be read, so nothing is removed, with --force neither.
func TestRemove_UnreadableStateRemovesNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		arg   string
		force bool
	}{
		"all versions":             {arg: "needed"},
		"all versions, forced":     {arg: "needed", force: true},
		"one version":              {arg: "needed@1.0.0"},
		"tool that isn't in there": {arg: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TSUKU_HOME", t.TempDir())
			t.Setenv("TSUKU_NO_TELEMETRY", "1")
			origCtx, origLoader := globalCtx, loader
			t.Cleanup(func() { globalCtx, loader = origCtx, origLoader })
			globalCtx = t.Context()
			loader = recipe.NewLoader()

			cfg, err := config.DefaultConfig()
			if err != nil {
				t.Fatal(err)
			}
			toolDir := cfg.ToolDir("needed", "1.0.0")
			if err := os.MkdirAll(toolDir, 0755); err != nil {
				t.Fatal(err)
			}
			mgr := install.New(cfg)
			if err := mgr.GetState().UpdateTool("needed", func(ts *install.ToolState) {
				ts.ActiveVersion = "1.0.0"
				ts.Versions = map[string]install.VersionState{"1.0.0": {}}
				ts.RequiredBy = []string{"app"}
			}); err != nil {
				t.Fatal(err)
			}
			if tc.force {
				if err := removeCmd.Flags().Set("force", "true"); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = removeCmd.Flags().Set("force", "false") })
			}

			failFirstStateRead(t, filepath.Join(cfg.HomeDir, "state.json"))
			got := runCommandOutcome(t, func() error {
				removeCmd.Run(removeCmd, []string{tc.arg})
				return nil
			})

			if !got.exited || got.exit != ExitGeneral {
				t.Errorf("exited = %v with code %d, want code %d when the state can't be read", got.exited, got.exit, ExitGeneral)
			}
			if !strings.Contains(got.stderr, "failed to parse state file") {
				t.Errorf("stderr = %q, want the reason why the state can't be read", got.stderr)
			}
			if _, err := os.Stat(toolDir); err != nil {
				t.Errorf("the tool was removed although the state can't be read: %v", err)
			}
			if ts, err := mgr.GetState().GetToolState("needed"); err != nil || ts == nil {
				t.Errorf("state of the tool = %+v, %v, want it to stay", ts, err)
			}
		})
	}
}
