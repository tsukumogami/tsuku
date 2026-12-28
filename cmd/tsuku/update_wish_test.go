package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// These tests are about the version a user asked for, which is stored with the
// installed one: what an update does with it, and what happens when it can't be
// looked up.

func bgRecipe(source recipe.VersionSection) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		Version:  source,
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": goodStep}}},
		Verify:   &recipe.VerifySection{Command: "true"},
	}
}

// noNetwork makes every request to another host fail at once.
func noNetwork(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(name, "http://127.0.0.1:1")
	}
	for _, name := range []string{"NO_PROXY", "no_proxy"} {
		t.Setenv(name, "")
	}
}

// installedAs records version as the active one, installed for the given wish.
func (b *bgUpdate) installedAs(version, wish string) {
	b.t.Helper()
	err := install.New(b.cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		v := ts.Versions["1.0.0"]
		v.Requested = wish
		delete(ts.Versions, "1.0.0")
		ts.Versions[version] = v
		ts.ActiveVersion = version
	})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.cfg.ToolDir(bgTool, version), "bin"), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

// alsoInstalled records version as installed but not active, without a wish.
func (b *bgUpdate) alsoInstalled(version string) {
	b.t.Helper()
	err := install.New(b.cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		ts.Versions[version] = install.VersionState{Binaries: []string{"bin/" + bgTool}}
	})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(b.cfg.ToolDir(bgTool, version), "bin"), 0o755); err != nil {
		b.t.Fatal(err)
	}
}

type outdatedTool struct{ Name, Current, Latest string }

// outdated returns the updates that `tsuku outdated` lists.
func (b *bgUpdate) outdated() []outdatedTool {
	b.t.Helper()
	if err := outdatedCmd.Flags().Set("json", "true"); err != nil {
		b.t.Fatal(err)
	}
	b.t.Cleanup(func() { _ = outdatedCmd.Flags().Set("json", "false") })
	got := runCommandOutcome(b.t, func() error { outdatedCmd.Run(outdatedCmd, nil); return nil })
	var out struct{ Updates []outdatedTool }
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		b.t.Fatalf("%v in:\n%s", err, got.stdout)
	}
	return out.Updates
}

func (b *bgUpdate) wish() string {
	b.t.Helper()
	ts, err := install.New(b.cfg).GetState().GetToolState(bgTool)
	if err != nil || ts == nil {
		b.t.Fatalf("state: %+v, %v", ts, err)
	}
	return ts.Versions[ts.ActiveVersion].Requested
}

func (b *bgUpdate) update(all bool, args ...string) commandOutcome {
	b.t.Helper()
	origAll := updateAll
	b.t.Cleanup(func() { updateAll = origAll })
	updateAll = all
	return runCommandOutcome(b.t, func() error { updateCmd.Run(updateCmd, args); return nil })
}

// The version source of these recipes takes a named version as it is, so the
// update of a tool installed for "0.60" ends up as version 0.60.
func TestUpdate_KeepsTheVersionAskedFor(t *testing.T) {
	ways := map[string]func(*bgUpdate){
		"by hand":  func(b *bgUpdate) { b.update(false, bgTool) },
		"with all": func(b *bgUpdate) { b.update(true) },
		"in the background": func(b *bgUpdate) {
			b.pending("0.60", "0.60")
			b.applyUpdates()
		},
	}
	for name, update := range ways {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.installedAs("0.59", "0.60")
			loader.CacheRecipe(bgTool, bgRecipe(bgSource))
			update(b)
			if got := b.active(bgTool); got != "0.60" {
				t.Errorf("active version = %s, want 0.60", got)
			}
			if got := b.wish(); got != "0.60" {
				t.Errorf("the version asked for is now %q, want 0.60", got)
			}
		})
	}
}

// "dev" may have become active while the version it stands for was still
// installed. The update has to go back to that version.
func TestUpdate_ReplacesDevBesideTheRealVersion(t *testing.T) {
	ways := map[string]func(*bgUpdate){
		"by hand":  func(b *bgUpdate) { b.update(false, bgTool) },
		"with all": func(b *bgUpdate) { b.update(true) },
		"in the background": func(b *bgUpdate) {
			b.pending("0.60", "0.60")
			b.applyUpdates()
		},
	}
	for name, update := range ways {
		t.Run(name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.installedAs("dev", "0.60")
			b.alsoInstalled("0.60")
			loader.CacheRecipe(bgTool, bgRecipe(bgSource))
			update(b)
			if got := b.active(bgTool); got != "0.60" {
				t.Errorf("active version = %s, want 0.60", got)
			}
			if got := b.wish(); got != "0.60" {
				t.Errorf("the version asked for is now %q, want 0.60", got)
			}
			if got := b.outdated(); len(got) != 0 {
				t.Errorf("tsuku outdated still lists %+v", got)
			}
		})
	}
}

// The dry run has to name the version the update would install.
func TestUpdateDryRun_KeepsTheVersionAskedFor(t *testing.T) {
	origDryRun := updateDryRun
	t.Cleanup(func() { updateDryRun = origDryRun })
	updateDryRun = true
	for _, all := range []bool{false, true} {
		b := newBgUpdate(t)
		noNetwork(t)
		b.installedAs("0.59", "0.60")
		loader.CacheRecipe(bgTool, bgRecipe(bgSource))
		var args []string
		if !all {
			args = []string{bgTool}
		}
		if got := b.update(all, args...); !strings.Contains(got.stdout, "Would install: "+bgTool+"@0.60\n") {
			t.Errorf("all %v: want version 0.60 in:\n%s%s", all, got.stdout, got.stderr)
		}
	}
}

func TestUpdate_WithoutAWishRecordsNone(t *testing.T) {
	b := newBgUpdate(t)
	loader.CacheRecipe(bgTool, bgRecipe(bgSource))
	b.pending("2.0.0", "")
	b.applyUpdates()
	if got := b.active(bgTool); got != "2.0.0" {
		t.Fatalf("active version = %s, want 2.0.0", got)
	}
	if got := b.wish(); got != "" {
		t.Errorf("the update recorded the wish %q, and there was none", got)
	}
}

// An exact version is left alone, unless "dev" was installed in its place.
func TestUpdateAll_ExactVersion(t *testing.T) {
	for _, tc := range []struct {
		name, installed, want string
		source                recipe.VersionSection
	}{
		{"stays", "1.2.3", "1.2.3", bgSource},
		{"repairs dev", "dev", "1.2.3", bgSource},
		{"leaves dev without a version source", "dev", "dev", recipe.VersionSection{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.installedAs(tc.installed, "1.2.3")
			loader.CacheRecipe(bgTool, bgRecipe(tc.source))
			got := b.update(true)
			if got.exited {
				t.Errorf("update --all ended with exit code %d:\n%s", got.exit, got.stderr)
			}
			if active := b.active(bgTool); active != tc.want {
				t.Errorf("active version = %s, want %s", active, tc.want)
			}
			if wish := b.wish(); wish != "1.2.3" {
				t.Errorf("the version asked for is now %q, want 1.2.3", wish)
			}
		})
	}
}

func TestOutdated_DevInPlaceOfAnExactVersion(t *testing.T) {
	for _, tc := range []struct {
		name, installed string
		source          recipe.VersionSection
		listed          bool
	}{
		{"exact version", "1.2.3", bgSource, false},
		{"dev in its place", "dev", bgSource, true},
		{"dev without a version source", "dev", recipe.VersionSection{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBgUpdate(t)
			noNetwork(t)
			b.installedAs(tc.installed, "1.2.3")
			loader.CacheRecipe(bgTool, bgRecipe(tc.source))
			updates := b.outdated()
			if listed := len(updates) == 1; listed != tc.listed {
				t.Fatalf("updates = %+v, want the tool listed: %v", updates, tc.listed)
			}
			if tc.listed && (updates[0].Current != "dev" || updates[0].Latest != "1.2.3") {
				t.Errorf("updates = %+v, want dev -> 1.2.3", updates)
			}
		})
	}
}

// When the version can't be looked up, nothing is installed in its place and
// the installed version stays.
func TestUpdate_FailedLookupChangesNothing(t *testing.T) {
	t.Run("by hand", func(t *testing.T) {
		b := newBgUpdate(t)
		noNetwork(t)
		loader.CacheRecipe(bgTool, bgRecipe(bgSource))
		got := b.update(false, bgTool)
		if !got.exited || got.exit == ExitSuccess || !strings.Contains(got.stderr, "version resolution failed") {
			t.Errorf("exit code %d, want a failure that says why:\n%s", got.exit, got.stderr)
		}
		b.unchanged()
	})
	// Nobody watches this one, so the notice has to say it.
	t.Run("in the background", func(t *testing.T) {
		b := newBgUpdate(t)
		loader.CacheRecipe(bgTool, bgRecipe(recipe.VersionSection{}))
		b.pending("2.0.0", "")
		b.applyUpdates()
		b.wantAll("the next command", b.nextCommand(), "Update failed: "+bgTool+" -> 2.0.0", "no version source", "1.0.0")
		b.unchanged()
	})
}

func (b *bgUpdate) unchanged() {
	b.t.Helper()
	ts, err := install.New(b.cfg).GetState().GetToolState(bgTool)
	if err != nil || ts == nil || ts.ActiveVersion != "1.0.0" || len(ts.Versions) != 1 {
		b.t.Errorf("state = %+v, %v; want only 1.0.0", ts, err)
	}
}

// Libraries take an install path of their own, with its own plan.
func TestInstallLibrary_FailedLookupInstallsNothing(t *testing.T) {
	for _, tc := range []struct {
		name, version string
		source        recipe.VersionSection
	}{
		{"failed lookup", "", bgSource},
		{"named version without a source", "1.2.3", recipe.VersionSection{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const lib = "madeuplib"
			b := newBgUpdate(t)
			noNetwork(t)
			r := bgRecipe(tc.source)
			r.Metadata = recipe.MetadataSection{Name: lib, Type: "library"}
			loader.CacheRecipe(lib, r)
			err := runInstallWithReporter(globalCtx, installArgs{Tool: lib, ReqVersion: tc.version, IsExplicit: true, Reporter: &countingReporter{}})
			if err == nil || !strings.Contains(err.Error(), "version resolution failed") {
				t.Errorf("error = %v, want the failed lookup", err)
			}
			if got := install.New(b.cfg).GetInstalledLibraryVersion(lib); got != "" {
				t.Errorf("version %q was installed", got)
			}
		})
	}
}
