package recipe

import (
	"debug/elf"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
)

// maxPatchelfGlibc is the newest glibc the patchelf tsuku installs on glibc
// Linux may require. patchelf relocates every Homebrew bottle, so one that
// cannot run on a supported host breaks every bottle install there. 2.34 is
// RHEL 9; Ubuntu 22.04 (2.35) and Debian 12 (2.36) are newer. See #2451.
const maxPatchelfGlibc = "2.34"

// glibcVersionAtMost reports whether the dotted glibc version v is at most max.
func glibcVersionAtMost(v, max string) bool {
	vp, mp := strings.Split(v, "."), strings.Split(max, ".")
	for i := 0; i < len(vp) || i < len(mp); i++ {
		var a, b int
		if i < len(vp) {
			a, _ = strconv.Atoi(vp[i])
		}
		if i < len(mp) {
			b, _ = strconv.Atoi(mp[i])
		}
		if a != b {
			return a < b
		}
	}
	return true
}

// glibcRequirements returns the GLIBC_x.y versions an ELF binary imports,
// read from its dynamic symbol table. A static binary returns none.
func glibcRequirements(path string) ([]string, error) {
	f, err := elf.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	syms, err := f.ImportedSymbols()
	if err != nil {
		// A binary with no dynamic section has nothing to import.
		return nil, nil
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range syms {
		if strings.HasPrefix(s.Version, "GLIBC_") && !seen[s.Version] {
			seen[s.Version] = true
			out = append(out, strings.TrimPrefix(s.Version, "GLIBC_"))
		}
	}
	return out, nil
}

func checkGlibcFloor(path string) error {
	versions, err := glibcRequirements(path)
	if err != nil {
		return err
	}
	for _, v := range versions {
		if !glibcVersionAtMost(v, maxPatchelfGlibc) {
			return fmt.Errorf("%s requires GLIBC_%s, newer than the supported floor %s", path, v, maxPatchelfGlibc)
		}
	}
	return nil
}

// TestPatchelfGlibcLinuxNotHomebrew fails if the glibc Linux steps of the
// patchelf recipe go back to a Homebrew bottle. Homebrew builds its Linux
// bottles against a recent glibc (the 0.19.1 bottle needed GLIBC_2.38), so
// the bottle stops running on older hosts without any change to the recipe.
func TestPatchelfGlibcLinuxNotHomebrew(t *testing.T) {
	r, err := ParseFile("recipes/patchelf.toml")
	if err != nil {
		t.Fatalf("parse patchelf recipe: %v", err)
	}
	target := NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	var sawUpstream bool
	for i, step := range r.Steps {
		if step.When != nil && !step.When.Matches(target) {
			continue
		}
		if step.Action == "homebrew" {
			t.Errorf("step %d: glibc Linux patchelf must not come from a Homebrew bottle (#2451)", i)
		}
		if url, _ := step.Params["url"].(string); strings.Contains(url, "github.com/NixOS/patchelf/releases/") {
			sawUpstream = true
		}
	}
	if !sawUpstream {
		t.Error("no glibc Linux step downloads patchelf from the NixOS/patchelf releases")
	}
}

// TestPatchelfGlibcFloor reads the glibc versions the installed patchelf
// binary imports and fails if any is newer than 2.34. CI points
// TSUKU_PATCHELF_BIN at the binary tsuku installed inside an ubuntu:22.04
// container; without it the test skips.
func TestPatchelfGlibcFloor(t *testing.T) {
	bin := os.Getenv("TSUKU_PATCHELF_BIN")
	if bin == "" {
		t.Skip("TSUKU_PATCHELF_BIN not set")
	}
	if err := checkGlibcFloor(bin); err != nil {
		t.Fatal(err)
	}
}

func TestGlibcVersionAtMost(t *testing.T) {
	cases := []struct {
		v    string
		want bool
	}{
		{"2.2.5", true}, {"2.17", true}, {"2.34", true},
		{"2.35", false}, {"2.38", false}, {"3.0", false},
	}
	for _, c := range cases {
		if got := glibcVersionAtMost(c.v, maxPatchelfGlibc); got != c.want {
			t.Errorf("glibcVersionAtMost(%q) = %v, want %v", c.v, got, c.want)
		}
	}
}

// TestCheckGlibcFloorRejectsNewerRequirement proves the check can fail: a
// dynamically linked host binary must report some glibc requirement, and a
// floor below it must be rejected.
func TestCheckGlibcFloorRejectsNewerRequirement(t *testing.T) {
	const host = "/bin/sh"
	versions, err := glibcRequirements(host)
	if err != nil || len(versions) == 0 {
		t.Skipf("%s has no glibc requirements to test against (err=%v)", host, err)
	}
	if glibcVersionAtMost(versions[0], "1.0") {
		t.Fatalf("version %s compared as at most 1.0", versions[0])
	}
}
