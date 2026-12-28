package install

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
)

const (
	sharedFile = "share/completions/bash/tool"
	newFile    = "share/completions/zsh/_tool"
)

type stepBackCase struct {
	t   *testing.T
	cfg *config.Config
	m   *Manager
}

// newStepBackCase makes 1.0 of "tool" active. Its command is a wrapper, and it
// wrote sharedFile outside its folder.
func newStepBackCase(t *testing.T) *stepBackCase {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Config{
		HomeDir:    home,
		ToolsDir:   filepath.Join(home, "tools"),
		CurrentDir: filepath.Join(home, "tools", "current"),
		LibsDir:    filepath.Join(home, "libs"),
	}
	c := &stepBackCase{t: t, cfg: cfg, m: New(cfg)}
	c.write(filepath.Join(cfg.ToolDir("tool", "1.0"), "bin", "tool"), "one")
	c.write(cfg.CurrentSymlink("tool"), "wrapper of 1.0")
	c.write(filepath.Join(home, sharedFile), "completions of 1.0")
	c.update("tool", func(ts *ToolState) {
		ts.ActiveVersion = "1.0"
		ts.Versions = map[string]VersionState{"1.0": {
			Binaries:       []string{"bin/tool"},
			CleanupActions: []CleanupAction{{Action: "delete_file", Path: sharedFile}},
		}}
	})
	return c
}

func (c *stepBackCase) write(path, content string) {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		c.t.Fatal(err)
	}
}

func (c *stepBackCase) read(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "missing"
	}
	return string(data)
}

func (c *stepBackCase) update(tool string, change func(*ToolState)) {
	c.t.Helper()
	if err := c.m.state.UpdateTool(tool, change); err != nil {
		c.t.Fatal(err)
	}
}

func (c *stepBackCase) state(tool string) *ToolState {
	c.t.Helper()
	ts, err := c.m.GetToolState(tool)
	if err != nil || ts == nil {
		c.t.Fatalf("state of %s = %v, %v", tool, ts, err)
	}
	return ts
}

func (c *stepBackCase) snapshot() *ToolSnapshot { return c.m.SnapshotTool("tool", c.state("tool")) }

// installNew puts 2.0 in place of 1.0. It has one more command, and it writes
// sharedFile and one more file outside its folder.
func (c *stepBackCase) installNew() {
	c.t.Helper()
	for _, name := range []string{"tool", "extra"} {
		target := filepath.Join(c.cfg.ToolDir("tool", "2.0"), "bin", name)
		c.write(target, "two")
		if err := AtomicSymlink(target, c.cfg.CurrentSymlink(name)); err != nil {
			c.t.Fatal(err)
		}
	}
	c.write(filepath.Join(c.cfg.HomeDir, sharedFile), "completions of 2.0")
	c.write(filepath.Join(c.cfg.HomeDir, newFile), "completions of 2.0")
	c.update("tool", func(ts *ToolState) {
		ts.PreviousVersion, ts.ActiveVersion = ts.ActiveVersion, "2.0"
		ts.Versions["2.0"] = VersionState{
			Binaries: []string{"bin/tool", "bin/extra"},
			CleanupActions: []CleanupAction{
				{Action: "delete_file", Path: sharedFile}, {Action: "delete_file", Path: newFile},
			},
		}
	})
	if err := c.m.AddLibraryUsedBy("lib", "3", "tool-2.0"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *stepBackCase) wantOldInPlace() {
	c.t.Helper()
	if got := c.read(c.cfg.CurrentSymlink("tool")); got != "wrapper of 1.0" {
		c.t.Errorf("the command is %q, want the wrapper of 1.0", got)
	}
	if got := c.read(filepath.Join(c.cfg.HomeDir, sharedFile)); got != "completions of 1.0" {
		c.t.Errorf("the file both versions write holds %q", got)
	}
	if _, err := os.Lstat(c.cfg.CurrentSymlink("extra")); !os.IsNotExist(err) {
		c.t.Errorf("the command only 2.0 has is still there (%v)", err)
	}
	if ts := c.state("tool"); ts.ActiveVersion != "1.0" || ts.PreviousVersion != "" {
		c.t.Errorf("state = %+v, want 1.0 active", ts)
	}
}

func (c *stepBackCase) wantLibraryUsers(want int) {
	c.t.Helper()
	ls, err := c.m.state.GetLibraryState("lib", "3")
	if err != nil || ls == nil || len(ls.UsedBy) != want {
		c.t.Errorf("library state = %+v, %v; want %d users", ls, err, want)
	}
}

func TestStepBack(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()

	got, err := s.StepBack("2.0")
	if err != nil || got != (StepBackResult{Active: "1.0", Removed: true}) {
		t.Fatalf("StepBack() = %+v, %v", got, err)
	}
	c.wantOldInPlace()
	c.wantLibraryUsers(0)
	if _, ok := c.state("tool").Versions["2.0"]; ok {
		t.Error("2.0 is still recorded")
	}
	for _, path := range []string{c.cfg.ToolDir("tool", "2.0"), filepath.Join(c.cfg.HomeDir, newFile)} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", path, err)
		}
	}
}

func TestStepBack_VersionInUseStays(t *testing.T) {
	for name, use := range map[string]func(*stepBackCase){
		"by a wrapper": func(c *stepBackCase) {
			c.write(c.cfg.CurrentSymlink("other"), "PATH="+c.cfg.ToolDir("tool", "2.0")+"/bin:$PATH")
		},
		"by a plan": func(c *stepBackCase) {
			c.update("other", func(ts *ToolState) {
				ts.Versions = map[string]VersionState{"5": {Plan: &Plan{Dependencies: []PlanDependency{
					{Tool: "between", Version: "1", Dependencies: []PlanDependency{{Tool: "tool", Version: "2.0"}}},
				}}}}
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newStepBackCase(t)
			s := c.snapshot()
			c.installNew()
			use(c)

			got, err := s.StepBack("2.0")
			if err != nil || got != (StepBackResult{Active: "1.0", InUse: true}) {
				t.Fatalf("StepBack() = %+v, %v", got, err)
			}
			c.wantOldInPlace()
			c.wantLibraryUsers(1)
			if got := c.read(filepath.Join(c.cfg.ToolDir("tool", "2.0"), "bin", "tool")); got != "two" {
				t.Errorf("2.0's program is %s", got)
			}
			if _, ok := c.state("tool").Versions["2.0"]; !ok {
				t.Error("2.0 is no longer recorded")
			}
		})
	}
}

// If going back fails, the new version stays whole and active.
func TestStepBack_FailureRemovesNothing(t *testing.T) {
	const canRollBack = "a file can't be put back"
	for name, breakIt := range map[string]func(*stepBackCase){
		"the old folder is gone": func(c *stepBackCase) {
			if err := os.RemoveAll(c.cfg.ToolDir("tool", "1.0")); err != nil {
				c.t.Fatal(err)
			}
		},
		canRollBack: func(c *stepBackCase) {
			path := filepath.Join(c.cfg.HomeDir, sharedFile)
			if err := os.Remove(path); err != nil {
				c.t.Fatal(err)
			}
			c.write(filepath.Join(path, "in-the-way"), "")
		},
		"the old version is no longer recorded": func(c *stepBackCase) {
			c.update("tool", func(ts *ToolState) { delete(ts.Versions, "1.0") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newStepBackCase(t)
			s := c.snapshot()
			c.installNew()
			breakIt(c)

			got, err := s.StepBack("2.0")
			if err == nil || got != (StepBackResult{Active: "2.0", CanRollBack: name == canRollBack}) {
				t.Fatalf("StepBack() = %+v, %v; want an error with 2.0 active", got, err)
			}
			for _, name := range []string{"tool", "extra"} {
				if got := c.read(c.cfg.CurrentSymlink(name)); got != "two" {
					t.Errorf("command %s is %q, want that of 2.0", name, got)
				}
			}
			ts := c.state("tool")
			if _, ok := ts.Versions["2.0"]; !ok || ts.ActiveVersion != "2.0" {
				t.Errorf("state = %+v, want 2.0 recorded and active", ts)
			}
		})
	}
}

// The snapshot belongs to the version its caller saw. If another command has
// switched since, the files on disk are no longer that version's.
func TestStepBack_SnapshotOfAnotherVersion(t *testing.T) {
	c := newStepBackCase(t)
	before := c.state("tool")
	c.update("tool", func(ts *ToolState) {
		ts.Versions["1.5"] = VersionState{Binaries: []string{"bin/tool"}}
		ts.ActiveVersion = "1.5"
	})
	c.write(c.cfg.CurrentSymlink("tool"), "wrapper of 1.5")
	s := c.m.SnapshotTool("tool", before)
	c.installNew()

	got, err := s.StepBack("2.0")
	if err == nil || got != (StepBackResult{Active: "2.0"}) {
		t.Fatalf("StepBack() = %+v, %v; want an error with 2.0 active", got, err)
	}
	if ts := c.state("tool"); ts.ActiveVersion != "2.0" || len(ts.Versions) != 3 {
		t.Errorf("state = %+v, want all three versions and 2.0 active", ts)
	}
}

// If the state can't be read before the installation, there is nothing to go
// back to for certain, so nothing is changed or removed.
func TestStepBack_StateUnreadableBeforeTheInstall(t *testing.T) {
	c := newStepBackCase(t)
	before := c.state("tool")
	stateFile := filepath.Join(c.cfg.HomeDir, "state.json")
	good, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatal(err)
	}
	c.write(stateFile, "{")
	s := c.m.SnapshotTool("tool", before)
	c.write(stateFile, string(good))
	c.installNew()

	got, err := s.StepBack("2.0")
	if err == nil || got.Active != "2.0" || got.Removed {
		t.Fatalf("StepBack() = %+v, %v; want an error with 2.0 active", got, err)
	}
	if ts := c.state("tool"); ts.ActiveVersion != "2.0" || len(ts.Versions) != 2 {
		t.Errorf("state = %+v, want both versions and 2.0 active", ts)
	}
}

// If the state can't be read once the failed version's record is gone, any of the
// files it wrote may belong to another version, so they all stay.
func TestStepBack_StateUnreadableWhenDeletingFiles(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()
	// Reading the state takes a lock. With the lock file inside 2.0's folder,
	// that works until the step back has deleted the folder.
	lock := c.m.state.lockPath()
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(c.cfg.ToolDir("tool", "2.0"), "lock"), lock); err != nil {
		t.Fatal(err)
	}

	got, err := s.StepBack("2.0")
	if err != nil || got != (StepBackResult{Active: "1.0", Removed: true}) {
		t.Fatalf("StepBack() = %+v, %v; want 1.0 active and 2.0 removed", got, err)
	}
	if _, err := c.m.state.Load(); err == nil {
		t.Fatal("the state can still be read, so this test shows nothing")
	}
	if got := c.read(filepath.Join(c.cfg.HomeDir, newFile)); got != "completions of 2.0" {
		t.Errorf("the file only 2.0 wrote is %q, want it kept", got)
	}
	if got := c.read(filepath.Join(c.cfg.HomeDir, sharedFile)); got != "completions of 1.0" {
		t.Errorf("the file both versions write holds %q", got)
	}
}

func TestStepBack_AnotherCommandSwitchedAfterTheInstall(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()
	c.update("tool", func(ts *ToolState) { ts.ActiveVersion = "1.0" })

	got, err := s.StepBack("2.0")
	if err == nil || got != (StepBackResult{Active: "1.0"}) {
		t.Fatalf("StepBack() = %+v, %v; want an error with 1.0 active", got, err)
	}
	if _, ok := c.state("tool").Versions["2.0"]; !ok {
		t.Error("2.0 was removed")
	}
}

// Another command can also switch after StepBack has looked at the state.
func TestStepBack_AnotherCommandSwitchesDuringTheStepBack(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()
	now := *c.state("tool")
	c.update("tool", func(ts *ToolState) { ts.ActiveVersion = "1.5" })

	if err := s.goBack("1.0", "2.0", now); !errors.Is(err, errOtherVersionActive) {
		t.Fatalf("goBack() = %v, want %v", err, errOtherVersionActive)
	}
	if got := c.state("tool").ActiveVersion; got != "1.5" {
		t.Errorf("active version = %s, want the other command's 1.5", got)
	}
	if got := c.read(c.cfg.CurrentSymlink("tool")); got != "two" {
		t.Errorf("the command is %q, want it as it was found", got)
	}
}

// A folder left over from an earlier removal isn't a version from before.
func TestStepBack_LeftoverFolder(t *testing.T) {
	c := newStepBackCase(t)
	c.write(filepath.Join(c.cfg.ToolDir("tool", "2.0"), "leftover"), "")
	s := c.snapshot()
	c.installNew()

	if got, err := s.StepBack("2.0"); err != nil || !got.Removed {
		t.Fatalf("StepBack() = %+v, %v; want 2.0 removed", got, err)
	}
	c.wantOldInPlace()
	if _, err := os.Stat(c.cfg.ToolDir("tool", "2.0")); !os.IsNotExist(err) {
		t.Errorf("2.0's folder is still there (%v)", err)
	}
}

// The failed version isn't removed if another command activated it again.
func TestStepBack_ActiveVersionIsNotRemoved(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()

	if err := s.remove("2.0", c.state("tool").Versions["2.0"]); !errors.Is(err, errOtherVersionActive) {
		t.Fatalf("remove() = %v, want %v", err, errOtherVersionActive)
	}
	if _, ok := c.state("tool").Versions["2.0"]; !ok {
		t.Error("the active version is no longer recorded")
	}
	if got := c.read(filepath.Join(c.cfg.ToolDir("tool", "2.0"), "bin", "tool")); got != "two" {
		t.Errorf("the active version's program is %q", got)
	}
}

// The tool this installation was made for isn't installed either. Other
// dependents stay, whenever they were recorded.
func TestStepBack_ForgetsTheParentOfThisInstallation(t *testing.T) {
	for name, tc := range map[string]struct{ before, want string }{
		"new parent":   {before: "first", want: "first,second"},
		"known parent": {before: "first,parent", want: "first,parent,second"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newStepBackCase(t)
			c.update("tool", func(ts *ToolState) { ts.RequiredBy = strings.Split(tc.before, ",") })
			s := c.snapshot()
			s.Parent = "parent"
			c.installNew()
			for _, dependent := range []string{"parent", "second"} {
				if err := c.m.state.AddRequiredBy("tool", dependent); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.StepBack("2.0"); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(c.state("tool").RequiredBy, ","); got != tc.want {
				t.Errorf("required by %s, want %s", got, tc.want)
			}
		})
	}
}

// Menu entries and the app bundle are outside the tool's folder too.
func TestStepBack_DesktopFilesAndApp(t *testing.T) {
	c := newStepBackCase(t)
	apps := t.TempDir()
	shared, added := filepath.Join(apps, "tsuku-tool.desktop"), filepath.Join(apps, "tsuku-extra.desktop")
	link, bundle := filepath.Join(apps, "Tool.app"), filepath.Join(c.cfg.HomeDir, "apps", "tool-2.0.app")
	change := func(version string, set func(*VersionState)) {
		c.update("tool", func(ts *ToolState) {
			vs := ts.Versions[version]
			set(&vs)
			ts.Versions[version] = vs
		})
	}
	c.write(shared, "entry of 1.0")
	if err := os.Symlink("bundle of 1.0", link); err != nil {
		t.Fatal(err)
	}
	change("1.0", func(vs *VersionState) { vs.DesktopFiles, vs.ApplicationSymlink = []string{shared}, link })
	s := c.snapshot()
	c.installNew()
	c.write(shared, "entry of 2.0")
	c.write(added, "entry of 2.0")
	c.write(filepath.Join(bundle, "program"), "two")
	if err := AtomicSymlink(bundle, link); err != nil {
		t.Fatal(err)
	}
	change("2.0", func(vs *VersionState) {
		vs.DesktopFiles, vs.ApplicationSymlink, vs.AppPath = []string{shared, added}, link, bundle
	})

	if got, err := s.StepBack("2.0"); err != nil || !got.Removed {
		t.Fatalf("StepBack() = %+v, %v", got, err)
	}
	if got := c.read(shared); got != "entry of 1.0" {
		t.Errorf("the menu entry both versions write holds %q", got)
	}
	if got, _ := os.Readlink(link); got != "bundle of 1.0" {
		t.Errorf("the application link leads to %q", got)
	}
	for _, path := range []string{added, bundle} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there (%v)", path, err)
		}
	}
}

// A new shell loads the cache, not the files it is made of.
func TestStepBack_RebuildsTheShellCache(t *testing.T) {
	for name, inUse := range map[string]bool{"the new version is removed": false, "the new version stays": true} {
		t.Run(name, func(t *testing.T) {
			c := newStepBackCase(t)
			record := func(version string) {
				fragment := "share/shell.d/tool@" + version + ".bash"
				c.write(filepath.Join(c.cfg.HomeDir, fragment), "export TOOL="+version+"\n")
				c.update("tool", func(ts *ToolState) {
					vs := ts.Versions[version]
					vs.CleanupActions = append(vs.CleanupActions, CleanupAction{Action: "delete_file", Path: fragment})
					ts.Versions[version] = vs
				})
				c.m.rebuildShellCachesForTool("tool", nil)
			}
			cache := filepath.Join(c.cfg.HomeDir, "share/shell.d/.init-cache.bash")

			record("1.0")
			s := c.snapshot()
			c.installNew()
			record("2.0")
			if got := c.read(cache); !strings.Contains(got, "TOOL=2.0") {
				t.Fatalf("the cache before the step back is %q", got)
			}
			if inUse {
				c.write(c.cfg.CurrentSymlink("other"), "PATH="+c.cfg.ToolDir("tool", "2.0")+"/bin:$PATH")
			}
			if _, err := s.StepBack("2.0"); err != nil {
				t.Fatal(err)
			}
			if got := c.read(cache); !strings.Contains(got, "TOOL=1.0") || strings.Contains(got, "TOOL=2.0") {
				t.Errorf("the cache after the step back is %q, want only 1.0's part", got)
			}
		})
	}
}

// What another command recorded in the meantime isn't undone.
func TestStepBack_KeepsWhatOthersRecorded(t *testing.T) {
	c := newStepBackCase(t)
	s := c.snapshot()
	c.installNew()
	c.update("tool", func(ts *ToolState) {
		ts.Versions["1.5"] = VersionState{}
		ts.RequiredBy = []string{"other"}
	})
	if _, err := s.StepBack("2.0"); err != nil {
		t.Fatal(err)
	}
	ts := c.state("tool")
	if _, ok := ts.Versions["1.5"]; !ok || len(ts.RequiredBy) != 1 {
		t.Errorf("state = %+v, want 1.5 and the dependent kept", ts)
	}
}

func TestRemoveFailedLibrary(t *testing.T) {
	for name, tc := range map[string]struct {
		other  bool
		usedBy string
		want   bool
	}{
		"another version is there": {other: true, want: true},
		"only version":             {},
		"in use":                   {other: true, usedBy: "tool-1.0"},
	} {
		t.Run(name, func(t *testing.T) {
			c := newStepBackCase(t)
			versions := []string{"2"}
			if tc.other {
				versions = append(versions, "1")
			}
			for _, v := range versions {
				c.write(filepath.Join(c.cfg.LibDir("lib", v), "lib.so"), v)
				if err := c.m.state.UpdateLibrary("lib", v, func(*LibraryVersionState) {}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.usedBy != "" {
				if err := c.m.AddLibraryUsedBy("lib", "2", tc.usedBy); err != nil {
					t.Fatal(err)
				}
			}
			removed, err := c.m.RemoveFailedLibrary("lib", "2")
			if err != nil || removed != tc.want {
				t.Fatalf("RemoveFailedLibrary() = %v, %v; want %v", removed, err, tc.want)
			}
			if there := c.m.IsLibraryInstalled("lib", "2"); there == tc.want {
				t.Errorf("folder there = %v after removed = %v", there, removed)
			}
			if ls, _ := c.m.state.GetLibraryState("lib", "2"); (ls != nil) == tc.want {
				t.Errorf("record = %+v after removed = %v", ls, removed)
			}
		})
	}
}
