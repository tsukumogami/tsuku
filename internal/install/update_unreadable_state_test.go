package install

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tsukumogami/tsuku/internal/testutil"
)

// TestExecuteStaleCleanup_UnreadableStateDeletesNothing holds that a state
// tsuku can't read never counts as "no installed version needs this file".
func TestExecuteStaleCleanup_UnreadableStateDeletesNothing(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)

	const fragment = "share/shell.d/mytool@1.0.0.bash"
	path := filepath.Join(cfg.HomeDir, filepath.FromSlash(fragment))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("# init\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.HomeDir, "state.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}

	mgr.ExecuteStaleCleanup([]CleanupAction{{Action: "delete_file", Path: fragment}}) //nolint:errcheck // this test is about the file; the error has a test of its own

	if _, err := os.Stat(path); err != nil {
		t.Errorf("the state can't be read, and the cleanup deleted %s all the same: %v", fragment, err)
	}
}
