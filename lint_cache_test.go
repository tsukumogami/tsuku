package main_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGolangCILintCache checks which cache TestGolangCILint hands to the linter.
// A stub stands in for the go command and records the setting, so nothing is
// linted here. The name keeps it inside the pattern CI's lint job runs.
func TestGolangCILintCache(t *testing.T) {
	if testing.Short() {
		// TestGolangCILint skips itself here too, so there'd be nothing to check.
		t.Skip("short mode: skipping golangci-lint")
	}

	// lintCache runs TestGolangCILint with GOLANGCI_LINT_CACHE set to preset
	// and returns the value the linter would have seen.
	lintCache := func(t *testing.T, preset string) string {
		t.Helper()
		bin := t.TempDir()
		record := filepath.Join(bin, "cache")
		stub := "#!/bin/sh\nprintf '%s' \"$GOLANGCI_LINT_CACHE\" > \"$LINT_CACHE_RECORD\"\n"
		if err := os.WriteFile(filepath.Join(bin, "go"), []byte(stub), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		t.Setenv("LINT_CACHE_RECORD", record)
		t.Setenv("GOLANGCI_LINT_CACHE", preset)

		if !t.Run("lint", TestGolangCILint) {
			t.Fatal("TestGolangCILint failed with a stub linter")
		}
		got, err := os.ReadFile(record)
		if err != nil {
			t.Fatalf("the linter was not started: %v", err)
		}
		return string(got)
	}

	t.Run("belongs to the checkout by default", func(t *testing.T) {
		root, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		got := lintCache(t, "")
		if got == "" {
			t.Fatal("no cache was set, so the linter uses its default: one directory shared by every checkout on the machine")
		}
		if !strings.HasPrefix(got, filepath.Join(root, "tmp")+string(filepath.Separator)) {
			t.Errorf("lint cache = %q, want a directory under %s", got, filepath.Join(root, "tmp"))
		}
		if again := lintCache(t, ""); again != got {
			t.Errorf("a second run uses %q, want the first run's %q", again, got)
		}
	})

	t.Run("is not shared with a checkout moved or copied here", func(t *testing.T) {
		names := map[string]bool{}
		for range 2 {
			t.Chdir(t.TempDir())
			root, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			name, err := filepath.Rel(root, lintCache(t, ""))
			if err != nil {
				t.Fatal(err)
			}
			names[name] = true
		}
		if len(names) != 2 {
			t.Errorf("two checkouts name their cache alike (%v), so a moved one replays findings from its old path", names)
		}
	})

	t.Run("is the caller's when the caller set one", func(t *testing.T) {
		want := t.TempDir()
		if got := lintCache(t, want); got != want {
			t.Errorf("lint cache = %q, want the caller's %q", got, want)
		}
	})
}
