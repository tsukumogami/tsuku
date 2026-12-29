package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/updates"
)

// A recipe can turn from a tool into a library. Libraries are kept apart from
// tools, so the tool somebody installed before has nothing to be updated to.

func becameLibrary(source recipe.VersionSection) {
	r := bgRecipe(source)
	r.Metadata = recipe.MetadataSection{Name: bgTool, Type: "library"}
	loader.CacheRecipe(bgTool, r)
}

func (b *bgUpdate) libraries() []string {
	b.t.Helper()
	found, err := filepath.Glob(filepath.Join(b.cfg.LibsDir, "*"))
	if err != nil {
		b.t.Fatal(err)
	}
	return found
}

const noMoreUpdates = bgTool + " gets no more updates"

func TestUpdate_ToolBecameALibrary(t *testing.T) {
	for name, tc := range map[string]struct {
		all    bool
		dryRun bool
		args   []string
		exit   int
	}{
		"by name":          {args: []string{bgTool}, exit: ExitInstallFailed},
		"by name, dry run": {args: []string{bgTool}, dryRun: true, exit: ExitInstallFailed},
		"all":              {all: true},
		"all, dry run":     {all: true, dryRun: true},
	} {
		t.Run(name, func(t *testing.T) {
			origDryRun := updateDryRun
			t.Cleanup(func() { updateDryRun = origDryRun })
			updateDryRun = tc.dryRun
			b := newBgUpdate(t)
			noNetwork(t)
			becameLibrary(recipe.VersionSection{})
			got := b.update(tc.all, tc.args...)
			if got.exit != tc.exit || strings.Count(got.stderr, noMoreUpdates) != 1 {
				t.Errorf("exit code %d, want %d and the reason once:\n%s%s", got.exit, tc.exit, got.stdout, got.stderr)
			}
			if libs := b.libraries(); len(libs) != 0 {
				t.Errorf("the update installed %v", libs)
			}
			b.unchanged()
		})
	}
}

// The check may have found the update before the recipe changed.
func TestApplyUpdates_ToolBecameALibrary(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	becameLibrary(bgSource)
	b.pending("2.0.0", "")
	b.applyUpdates()
	if libs := b.libraries(); len(libs) != 0 {
		t.Errorf("the update installed %v", libs)
	}
	b.unchanged()
	b.nothingTried(bgTool)
}

// nothingTried checks that a background update that couldn't start left
// neither a failure nor an entry for the next run.
func (b *bgUpdate) nothingTried(tool string) {
	b.t.Helper()
	if n := b.notice(tool); n != nil {
		b.t.Errorf("the background update left a notice: %+v", n)
	}
	if b.waiting(tool) {
		b.t.Error("the update is still waiting")
	}
}

func TestOutdated_ToolBecameALibrary(t *testing.T) {
	b := newBgUpdate(t)
	noNetwork(t)
	b.installedAs("dev", "1.2.3")
	becameLibrary(bgSource)
	if got := b.outdated(); len(got) != 0 {
		t.Errorf("tsuku outdated lists %+v", got)
	}
}

// Whoever asks for the library gets it, and learns that the tool is still
// there. A tool that needs the library gets it without a word.
func TestInstall_LibraryBesideTheOldTool(t *testing.T) {
	const message = "The tool of that name stays installed too"
	t.Run("asked for", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		becameLibrary(recipe.VersionSection{})
		rep := &countingReporter{}
		err := runInstallWithReporter(globalCtx, installArgs{Tool: bgTool, IsExplicit: true, MaySwitchSource: true, Reporter: rep})
		if err != nil || len(b.libraries()) != 1 {
			t.Errorf("error %v, libraries %v; want the library", err, b.libraries())
		}
		if !strings.Contains(strings.Join(rep.Logs, "\n"), message) {
			t.Errorf("nothing says that the tool is still installed: %q", rep.Logs)
		}
		b.unchanged()
	})
	t.Run("needed by another tool", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		becameLibrary(recipe.VersionSection{})
		r := bgRecipe(recipe.VersionSection{})
		r.Metadata.Name = "parenttool"
		r.Metadata.RuntimeDependencies = []string{bgTool}
		loader.CacheRecipe("parenttool", r)
		rep := &countingReporter{}
		err := runInstallWithReporter(globalCtx, installArgs{Tool: "parenttool", IsExplicit: true, Reporter: rep})
		if err != nil || len(b.libraries()) != 1 {
			t.Errorf("error %v, libraries %v; want the library", err, b.libraries())
		}
		if strings.Contains(strings.Join(rep.Logs, "\n"), message) {
			t.Errorf("the dependency speaks up: %q", rep.Logs)
		}
	})
	t.Run("not asked for", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		becameLibrary(recipe.VersionSection{})
		err := runInstallWithReporter(globalCtx, installArgs{Tool: bgTool, IsExplicit: true, Reporter: &countingReporter{}})
		var none *updates.NoUpdatesError
		if !errors.As(err, &none) || len(b.libraries()) != 0 {
			t.Errorf("error %v, libraries %v; want neither tool nor library replaced", err, b.libraries())
		}
	})
}

// A runtime dependency whose recipe became a library from another source.
// While only the old tool is there, nothing is replaced, so the library has to
// be installed. A library that is there already is what the source check
// protects.
func TestInstall_DependencyBecameALibraryFromAnotherSource(t *testing.T) {
	const keeping = "Keeping " + bgTool
	setup := func(t *testing.T) (*bgUpdate, func() string) {
		b := newSourcedUpdate(t)
		noNetwork(t)
		lib := fromCommand("ls", goodStep)
		lib.Version = recipe.VersionSection{}
		lib.Metadata = recipe.MetadataSection{Name: bgTool, Type: "library"}
		loader.CacheRecipe(bgTool, lib)
		r := bgRecipe(recipe.VersionSection{})
		r.Metadata.Name = "parenttool"
		r.Metadata.RuntimeDependencies = []string{bgTool}
		loader.CacheRecipe("parenttool", r)
		return b, func() string {
			rep := &countingReporter{}
			if err := runInstallWithReporter(globalCtx, installArgs{Tool: "parenttool", IsExplicit: true, Reporter: rep}); err != nil {
				t.Fatal(err)
			}
			return strings.Join(rep.Logs, "\n")
		}
	}
	t.Run("only the tool is installed", func(t *testing.T) {
		b, installParent := setup(t)
		logs := installParent()
		if len(b.libraries()) != 1 || strings.Contains(logs, keeping) {
			t.Errorf("libraries %v, want the library and no word of keeping the tool:\n%s", b.libraries(), logs)
		}
		b.unchanged()
	})
	t.Run("the library is installed too", func(t *testing.T) {
		b, installParent := setup(t)
		old := filepath.Join(b.cfg.LibsDir, bgTool+"-0.9")
		if err := os.MkdirAll(old, 0o755); err != nil {
			t.Fatal(err)
		}
		logs := installParent()
		if libs := b.libraries(); len(libs) != 1 || libs[0] != old || !strings.Contains(logs, keeping) {
			t.Errorf("libraries %v, want only %s and the word that it is kept:\n%s", libs, old, logs)
		}
		b.unchanged()
	})
}

// A hidden tool was only installed for another one. Showing it is enough for
// somebody who asks for it, but not once its recipe stands for a library.
func TestInstall_HiddenToolBecameALibrary(t *testing.T) {
	for name, args := range map[string]installArgs{
		"asked for":            {IsExplicit: true, MaySwitchSource: true},
		"a runtime dependency": {IsExplicit: true, AsDependency: true},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.hide()
			becameLibrary(recipe.VersionSection{})
			args.Tool, args.Reporter = bgTool, &countingReporter{}
			if err := runInstallWithReporter(globalCtx, args); err != nil || len(b.libraries()) != 1 {
				t.Errorf("error %v, libraries %v; want the library", err, b.libraries())
			}
			if _, err := os.Lstat(filepath.Join(b.cfg.CurrentDir, bgTool)); err == nil {
				t.Error("the old tool's command was linked")
			}
		})
	}
}

// hide records the installed tool as one that only another tool brought in.
func (b *bgUpdate) hide() {
	b.t.Helper()
	err := install.New(b.cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		ts.IsHidden = true
		ts.Binaries = []string{"bin/" + bgTool}
	})
	if err != nil {
		b.t.Fatal(err)
	}
}
