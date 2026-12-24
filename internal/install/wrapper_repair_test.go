package install

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
)

// The texts below are written out in full, not generated, so that they stay
// what earlier versions wrote.
const (
	oldLinux = `#!/bin/sh
LD_LIBRARY_PATH="/h/libs/a-1/lib:$LD_LIBRARY_PATH"
export LD_LIBRARY_PATH
exec "/h/tools/x-1/bin/x" "$@"
`
	oldLinuxPath = `#!/bin/sh
PATH="/h/tools/d-1/bin:/h/tools/e-2/bin:$PATH"
LD_LIBRARY_PATH="/h/libs/a-1/lib:/h/libs/b c-2/lib:$LD_LIBRARY_PATH"
export LD_LIBRARY_PATH
exec "/h/tools/x-1/bin/x" "$@"
`
	oldDarwin = `#!/bin/sh
DYLD_LIBRARY_PATH="/h/libs/a-1/lib:$DYLD_LIBRARY_PATH"
export DYLD_LIBRARY_PATH
exec "/h/tools/x-1/bin/x" "$@"
`
	oldDarwinPath = `#!/bin/sh
PATH="/h/tools/d-1/bin:$PATH"
DYLD_LIBRARY_PATH="/h/libs/a-1/lib:/h/libs/b-2/lib:$DYLD_LIBRARY_PATH"
export DYLD_LIBRARY_PATH
exec "/h/tools/x-1/bin/x" "$@"
`
	oldPathOnly = `#!/bin/sh
PATH="/h/tools/d-1/bin:$PATH"
exec "/h/tools/x-1/bin/x" "$@"
`
	oldPlain = `#!/bin/sh
exec "/h/tools/x-1/bin/x" "$@"
`
)

// repairHome returns a $TSUKU_HOME whose tools/current holds the given files.
func repairHome(t *testing.T, files map[string]string) *config.Config {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Config{HomeDir: home, CurrentDir: filepath.Join(home, "tools", "current")}
	if err := os.MkdirAll(cfg.CurrentDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(cfg.CurrentDir, name), []byte(text), 0755); err != nil {
			t.Fatal(err)
		}
	}
	return cfg
}

// settle makes the folder look unchanged for a while, so a pass may record it.
func settle(t *testing.T, cfg *config.Config) {
	t.Helper()
	past := time.Now().Add(-time.Hour)
	if err := os.Chtimes(cfg.CurrentDir, past, past); err != nil {
		t.Fatal(err)
	}
}

func readCurrent(t *testing.T, cfg *config.Config, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(cfg.CurrentDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRepairWrappers_EveryEarlierForm(t *testing.T) {
	target := "/h/tools/x-1/bin/x"
	tests := map[string]struct{ old, want string }{
		"linux":           {oldLinux, wrapperScriptFor("linux", target, nil, []string{"/h/libs/a-1/lib"})},
		"linux and PATH":  {oldLinuxPath, wrapperScriptFor("linux", target, []string{"/h/tools/d-1/bin", "/h/tools/e-2/bin"}, []string{"/h/libs/a-1/lib", "/h/libs/b c-2/lib"})},
		"darwin":          {oldDarwin, wrapperScriptFor("darwin", target, nil, []string{"/h/libs/a-1/lib"})},
		"darwin and PATH": {oldDarwinPath, wrapperScriptFor("darwin", target, []string{"/h/tools/d-1/bin"}, []string{"/h/libs/a-1/lib", "/h/libs/b-2/lib"})},
		"PATH only":       {oldPathOnly, wrapperScriptFor("linux", target, []string{"/h/tools/d-1/bin"}, nil)},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := repairHome(t, map[string]string{"x": tt.old})
			if n := RepairWrappers(cfg); n != 1 {
				t.Errorf("rewrote %d wrappers, want 1", n)
			}
			if got := readCurrent(t, cfg, "x"); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
			if n := RepairWrappers(cfg); n != 0 {
				t.Errorf("second pass rewrote %d wrappers, want 0", n)
			}
			if names := OutdatedWrappers(cfg); len(names) != 0 {
				t.Errorf("still outdated: %v", names)
			}
		})
	}
}

// A repaired wrapper has to start its tool with no empty entry in the list.
func TestRepairWrappers_RepairedWrapperRuns(t *testing.T) {
	target, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := repairHome(t, map[string]string{"x": strings.Replace(oldLinuxPath, "/h/tools/x-1/bin/x", target, 1)})
	before := runWrapper(t, readCurrent(t, cfg, "x"), "LD_LIBRARY_PATH", nil)
	if !strings.HasSuffix(before, ":") {
		t.Fatalf("the earlier text gave %q, want an empty entry at the end", before)
	}
	RepairWrappers(cfg)
	if got, want := runWrapper(t, readCurrent(t, cfg, "x"), "LD_LIBRARY_PATH", nil), "/h/libs/a-1/lib:/h/libs/b c-2/lib"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRepairWrappers_LeavesOtherFilesAlone(t *testing.T) {
	files := map[string]string{
		"plain":     oldPlain,
		"edited":    oldLinux + "# mine\n",
		"extra":     strings.Replace(oldLinux, "exec ", "FOO=1 exec ", 1),
		"mixed":     strings.Replace(oldLinux, "export LD", "export DYLD", 1),
		"crlf":      strings.ReplaceAll(oldLinux, "\n", "\r\n"),
		"braces":    "#!/bin/sh\nexport LD_LIBRARY_PATH=/a:${LD_LIBRARY_PATH}\nexec x\n",
		"unrelated": "#!/bin/sh\necho hello\n",
		"empty":     "",
	}
	cfg := repairHome(t, files)
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d files, want 0", n)
	}
	for name, text := range files {
		if got := readCurrent(t, cfg, name); got != text {
			t.Errorf("%s changed to:\n%s", name, got)
		}
	}
	// Doctor lists the ones that add the old value unconditionally.
	if got, want := strings.Join(OutdatedWrappers(cfg), " "), "braces edited extra mixed"; got != want {
		t.Errorf("OutdatedWrappers = %q, want %q", got, want)
	}
}

func TestRepairWrappers_KeepsMode(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	path := filepath.Join(cfg.CurrentDir, "x")
	if err := os.Chmod(path, 0710); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(cfg); n != 1 {
		t.Fatalf("rewrote %d wrappers, want 1", n)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0710 {
		t.Errorf("mode = %v, want 0710", info.Mode())
	}
}

func TestRepairWrappers_DoesNotFollowSymlinks(t *testing.T) {
	cfg := repairHome(t, nil)
	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte(oldLinux), 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(cfg.CurrentDir, "x")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d files, want 0", n)
	}
	if _, err := repairWrapper(link); err == nil {
		t.Error("repairWrapper opened a symbolic link")
	}
	if data, _ := os.ReadFile(outside); string(data) != oldLinux {
		t.Errorf("the link's target changed:\n%s", data)
	}
	if target, err := os.Readlink(link); err != nil || target != outside {
		t.Errorf("the link changed: %q, %v", target, err)
	}

	// The folder itself being a link is refused too.
	linked := repairHome(t, nil)
	if err := os.Remove(linked.CurrentDir); err != nil {
		t.Fatal(err)
	}
	real := repairHome(t, map[string]string{"x": oldLinux})
	if err := os.Symlink(real.CurrentDir, linked.CurrentDir); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(linked); n != 0 {
		t.Errorf("rewrote %d files through a linked folder, want 0", n)
	}
}

func TestRepairWrappers_Marker(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	marker := filepath.Join(cfg.HomeDir, wrapperMarkerFile)

	settle(t, cfg)
	RepairWrappers(cfg)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a pass that rewrote a wrapper recorded the folder as checked")
	}
	RepairWrappers(cfg)
	if _, err := os.Stat(marker); err == nil {
		t.Error("a folder that changed just now was recorded as checked")
	}
	settle(t, cfg)
	RepairWrappers(cfg)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a clean pass recorded nothing: %v", err)
	}

	// An earlier version writing a wrapper changes the folder's time.
	if err := os.WriteFile(filepath.Join(cfg.CurrentDir, "y"), []byte(oldLinux), 0755); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(cfg); n != 1 {
		t.Errorf("rewrote %d wrappers after the folder changed, want 1", n)
	}
}

func TestRepairWrappers_DoesNotWait(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	unlock := New(cfg).lockCurrentDir()

	done := make(chan int, 1)
	go func() { done <- RepairWrappers(cfg) }()
	select {
	case n := <-done:
		if n != 0 {
			t.Errorf("rewrote %d wrappers while another process held the lock", n)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("RepairWrappers waited for the lock")
	}

	unlock()
	if n := RepairWrappers(cfg); n != 1 {
		t.Errorf("rewrote %d wrappers after the lock was released, want 1", n)
	}
}

func TestRepairWrappers_NoHome(t *testing.T) {
	home := filepath.Join(t.TempDir(), "absent")
	cfg := &config.Config{HomeDir: home, CurrentDir: filepath.Join(home, "tools", "current")}
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d wrappers, want 0", n)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Error("RepairWrappers created $TSUKU_HOME")
	}
}

// ownExcept makes every file but the named one belong to the current user.
func ownExcept(t *testing.T, name string) {
	t.Helper()
	real := ownedByUser
	ownedByUser = func(info os.FileInfo) bool { return info.Name() != name && real(info) }
	t.Cleanup(func() { ownedByUser = real })
}

func TestOwnedByUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("needs a user other than root")
	}
	for path, want := range map[string]bool{t.TempDir(): true, "/": false} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := ownedByUser(info); got != want {
			t.Errorf("ownedByUser(%s) = %v, want %v", path, got, want)
		}
	}
}

func TestRepairWrappers_FolderOfAnotherUser(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	settle(t, cfg)
	ownExcept(t, "current")
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d wrappers, want 0", n)
	}
	if got := readCurrent(t, cfg, "x"); got != oldLinux {
		t.Errorf("the wrapper changed:\n%s", got)
	}
	for _, name := range []string{wrapperMarkerFile, wrapperLockFile} {
		if _, err := os.Lstat(filepath.Join(cfg.HomeDir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was written in another user's home", name)
		}
	}
}

func TestRepairWrappers_FileOfAnotherUser(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux, "y": "#!/bin/sh\n"})
	settle(t, cfg)
	ownExcept(t, "x")
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d wrappers, want 0", n)
	}
	if got := readCurrent(t, cfg, "x"); got != oldLinux {
		t.Errorf("the wrapper changed:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(cfg.HomeDir, wrapperMarkerFile)); err == nil {
		t.Error("a folder with another user's file was recorded as checked")
	}
}

// A file that can't be read is tried again at the next start.
func TestRepairWrappers_ErrorLeavesNoMarker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read every file")
	}
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	path := filepath.Join(cfg.CurrentDir, "x")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	settle(t, cfg)
	if n := RepairWrappers(cfg); n != 0 {
		t.Errorf("rewrote %d wrappers, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(cfg.HomeDir, wrapperMarkerFile)); err == nil {
		t.Error("a pass that failed on a file recorded the folder as checked")
	}
	if err := os.Chmod(path, 0755); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(cfg); n != 1 {
		t.Errorf("rewrote %d wrappers once the file was readable, want 1", n)
	}
}

func TestRepairWrappers_MarkerFormat(t *testing.T) {
	cfg := repairHome(t, map[string]string{"x": oldLinux})
	settle(t, cfg)
	info, err := os.Lstat(cfg.CurrentDir)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(cfg.HomeDir, wrapperMarkerFile)
	stamp := strconv.FormatInt(info.ModTime().UnixNano(), 10)

	// The folder's time matches, but the marker is from other rules.
	if err := os.WriteFile(marker, []byte("0 "+stamp), 0644); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(cfg); n != 1 {
		t.Errorf("rewrote %d wrappers, want 1", n)
	}

	// With the current format the folder is skipped.
	settled := repairHome(t, map[string]string{"x": oldLinux})
	settle(t, settled)
	info, err = os.Lstat(settled.CurrentDir)
	if err != nil {
		t.Fatal(err)
	}
	stamp = strconv.FormatInt(info.ModTime().UnixNano(), 10)
	if err := os.WriteFile(filepath.Join(settled.HomeDir, wrapperMarkerFile), []byte(wrapperMarkerFormat+" "+stamp), 0644); err != nil {
		t.Fatal(err)
	}
	if n := RepairWrappers(settled); n != 0 {
		t.Errorf("rewrote %d wrappers in a folder recorded as checked, want 0", n)
	}
}
