package toolsource

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// Every stored plan in the repository was made from a recipe that still
// installs the same program. Comparing the two must not stop an update.
func TestStoredPlansMatchTheirRecipes(t *testing.T) {
	plans, err := filepath.Glob("../../testdata/golden/plans/*/*/*.json")
	if err != nil || len(plans) == 0 {
		t.Fatalf("no stored plans found (error: %v)", err)
	}
	for _, path := range plans {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var plan install.Plan
		if err := json.Unmarshal(data, &plan); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		tool := filepath.Base(filepath.Dir(path))
		r, err := recipe.ParseFile(filepath.Join("../recipe/recipes", tool+".toml"))
		if err != nil {
			t.Fatal(err)
		}
		libc := ""
		if plan.Platform.OS == "linux" {
			libc = platform.LibcForFamily(plan.Platform.LinuxFamily)
		}
		target := platform.NewTarget(plan.Platform.OS+"/"+plan.Platform.Arch, plan.Platform.LinuxFamily, libc, "")
		ts := &install.ToolState{
			ActiveVersion: plan.Version,
			Versions:      map[string]install.VersionState{plan.Version: {Plan: &plan}},
		}
		if c := compareRecipe(tool, ts, r, target); c.Verdict != Same {
			t.Errorf("%s: verdict = %d, want Same (was %q, now %q)", path, c.Verdict, c.Was, c.Now)
		}
	}
}

// Each recipe has to name a source on every platform it installs on. One that
// doesn't would stop at its next update with "can't tell".
func TestRecipesNameTheirSource(t *testing.T) {
	var paths []string
	for _, pattern := range []string{"../recipe/recipes/*.toml", "../../recipes/*/*.toml"} {
		found, err := filepath.Glob(pattern)
		if err != nil || len(found) == 0 {
			t.Fatalf("no recipes match %s (error: %v)", pattern, err)
		}
		paths = append(paths, found...)
	}

	targets := []platform.Target{
		platform.NewTarget("darwin/arm64", "", "", ""),
		platform.NewTarget("darwin/amd64", "", "", ""),
	}
	for _, family := range recipe.AllLinuxFamilies {
		for _, arch := range []string{"amd64", "arm64"} {
			targets = append(targets, platform.NewTarget("linux/"+arch, family, platform.LibcForFamily(family), ""))
		}
	}

	for _, path := range paths {
		r, err := recipe.ParseFile(path)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		for _, target := range targets {
			goos, arch, _ := strings.Cut(target.Platform, "/")
			if !r.SupportsPlatformWithLibc(goos, arch, target.Libc()) {
				continue
			}
			if len(executor.FilterStepsByTarget(r.Steps, target)) == 0 {
				continue // nothing to install here, whatever the metadata says
			}
			if set, late := ofRecipe(r, target); len(set) == 0 && !late {
				t.Errorf("%s on %s %s: no source found", path, target.Platform, target.LinuxFamily())
			}
		}
	}
}
