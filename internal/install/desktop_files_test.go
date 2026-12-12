package install

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/testutil"
)

// desktopFilesFixture writes a desktop entry and icon under a temp data home
// and returns their paths. Nothing outside the test's temp directory is used.
func desktopFilesFixture(t *testing.T) []string {
	t.Helper()
	dataHome := t.TempDir()
	entry := filepath.Join(dataHome, "applications", "tsuku-mytool.desktop")
	icon := filepath.Join(dataHome, "icons", "hicolor", "256x256", "apps", "tsuku-mytool.png")
	for _, p := range []string{entry, icon} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return []string{entry, icon}
}

func assertExist(t *testing.T, paths []string, want bool) {
	t.Helper()
	for _, p := range paths {
		_, err := os.Stat(p)
		if exists := err == nil; exists != want {
			t.Errorf("%s exists = %v, want %v", p, exists, want)
		}
	}
}

func setupDesktopTool(t *testing.T, mgr *Manager, versions map[string][]string, active string) {
	t.Helper()
	now := time.Now()
	err := mgr.state.UpdateTool("mytool", func(ts *ToolState) {
		ts.ActiveVersion = active
		ts.Versions = make(map[string]VersionState)
		i := 0
		for v, files := range versions {
			ts.Versions[v] = VersionState{
				Binaries:     []string{"bin/mytool"},
				InstalledAt:  now.Add(time.Duration(i) * time.Minute),
				DesktopFiles: files,
			}
			i++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRemoveVersion_DeletesDesktopFiles(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)
	files := desktopFilesFixture(t)
	setupDesktopTool(t, mgr, map[string][]string{"1.0.0": files}, "1.0.0")

	if err := mgr.RemoveVersion(removeTestCtx(), "mytool", "1.0.0"); err != nil {
		t.Fatalf("RemoveVersion() error = %v", err)
	}
	assertExist(t, files, false)
}

func TestRemoveAllVersions_DeletesDesktopFiles(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)
	files := desktopFilesFixture(t)
	setupDesktopTool(t, mgr, map[string][]string{"1.0.0": files, "2.0.0": files}, "2.0.0")

	if err := mgr.RemoveAllVersions(removeTestCtx(), "mytool"); err != nil {
		t.Fatalf("RemoveAllVersions() error = %v", err)
	}
	assertExist(t, files, false)
}

// The entry runs the tool through tools/current, so it serves whichever
// version is active. Removing one version while another still records the
// files must leave them in place.
func TestRemoveVersion_KeepsDesktopFilesOtherVersionRecords(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)
	files := desktopFilesFixture(t)

	for _, remove := range []string{"1.0.0", "2.0.0"} {
		t.Run("remove "+remove, func(t *testing.T) {
			setupDesktopTool(t, mgr, map[string][]string{"1.0.0": files, "2.0.0": files}, "2.0.0")
			if err := mgr.RemoveVersion(removeTestCtx(), "mytool", remove); err != nil {
				t.Fatalf("RemoveVersion() error = %v", err)
			}
			assertExist(t, files, true)
		})
	}
}

func TestReapVersion_KeepsDesktopFilesOfActiveVersion(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	mgr := New(cfg)
	files := desktopFilesFixture(t)
	setupDesktopTool(t, mgr, map[string][]string{"1.0.0": files, "2.0.0": files}, "2.0.0")

	if err := mgr.ReapVersion("mytool", "1.0.0"); err != nil {
		t.Fatalf("ReapVersion() error = %v", err)
	}
	assertExist(t, files, true)
}

func TestRemoveDesktopFiles_IgnoresUnexpectedPaths(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "important.txt")
	if err := os.WriteFile(other, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	notOurs := filepath.Join(dir, "someapp.desktop")
	if err := os.WriteFile(notOurs, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	removeDesktopFiles([]string{other, notOurs, "relative/tsuku-x.desktop", dir + "/../" + filepath.Base(dir) + "/tsuku-x.png"}, nil)
	assertExist(t, []string{other, notOurs}, true)
}

func TestIsDesktopFilePath(t *testing.T) {
	tests := map[string]bool{
		"/home/u/.local/share/applications/tsuku-app.desktop":            true,
		"/home/u/.local/share/icons/hicolor/256x256/apps/tsuku-app.png":  true,
		"/home/u/.local/share/icons/hicolor/scalable/apps/tsuku-app.svg": true,
		"/home/u/.local/share/applications/app.desktop":                  false,
		"/home/u/.bashrc":                false,
		"applications/tsuku-app.desktop": false,
		"/home/u/.local/share/applications/../../../.ssh/tsuku-app.desktop": false,
		"/home/u/.local/share/applications/tsuku-app.desktop.bak":           false,
		"": false,
	}
	for path, want := range tests {
		if got := isDesktopFilePath(path); got != want {
			t.Errorf("isDesktopFilePath(%q) = %v, want %v", path, got, want)
		}
	}
}
