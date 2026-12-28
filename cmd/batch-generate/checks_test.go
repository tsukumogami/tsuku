package main

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/tsukumogami/tsuku/internal/toolchain"
)

func TestCheckPrograms(t *testing.T) {
	original := toolchain.LookPathFunc
	defer func() { toolchain.LookPathFunc = original }()

	var absent map[string]bool
	toolchain.LookPathFunc = func(name string) (string, error) {
		if absent[name] {
			return "", errors.New("not found")
		}
		return "/usr/bin/" + name, nil
	}
	if err := checkPrograms(); err != nil {
		t.Errorf("checkPrograms() = %v with every program on PATH", err)
	}
	for program, eco := range map[string]string{"cargo": "crates.io", "gem": "rubygems", "npm": "npm", "pipx": "pypi"} {
		absent = map[string]bool{program: true}
		want := "not on PATH: " + program + " (for " + eco + ")"
		if err := checkPrograms(); err == nil || err.Error() != want {
			t.Errorf("without %s: %v, want %q", program, err, want)
		}
	}
	absent = map[string]bool{"cargo": true, "npm": true}
	want := "not on PATH: cargo (for crates.io), npm (for npm)"
	if err := checkPrograms(); err == nil || err.Error() != want {
		t.Errorf("without two programs: %v, want %q", err, want)
	}
}

func TestLoadExclusions(t *testing.T) {
	names, err := loadExclusions("../../testdata/golden/execution-exclusions.json")
	if err != nil || len(names) == 0 || names[""] {
		t.Errorf("the repository's list gives %d names, %v", len(names), err)
	}
	if _, err := loadExclusions(filepath.Join(t.TempDir(), "none.json")); err == nil {
		t.Error("a missing list gives no error")
	}
}
