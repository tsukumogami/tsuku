package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/testutil"
)

// TestUpdate_UnreadableStateKeepsFilesAndWarns holds that an update whose
// cleanup can't read the state still succeeds, deletes nothing, and tells the
// user why, on the terminal and in the notice of a background update.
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

			for _, want := range []string{"kept the files of the replaced version", "failed to parse state file"} {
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
