package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/testutil"
	"github.com/tsukumogami/tsuku/internal/verify"
)

func TestSubstitutedVerifyPatterns(t *testing.T) {
	cases := []struct {
		name    string
		verify  recipe.VerifySection
		version string
		want    []string
	}{
		{
			name:    "single pattern with version placeholder",
			verify:  recipe.VerifySection{Pattern: "openjdk {version}"},
			version: "25.0.3",
			want:    []string{"openjdk 25.0.3"},
		},
		{
			name:    "multi-pattern with version placeholder in one entry",
			verify:  recipe.VerifySection{Patterns: []string{"Microsoft", "openjdk {version}"}},
			version: "25.0.3",
			want:    []string{"Microsoft", "openjdk 25.0.3"},
		},
		{
			name:    "neither pattern nor patterns",
			verify:  recipe.VerifySection{},
			version: "1.0",
			want:    nil,
		},
		{
			name:    "patterns takes precedence over pattern when somehow both set (validator rejects this)",
			verify:  recipe.VerifySection{Pattern: "ignored", Patterns: []string{"a", "b"}},
			version: "9",
			want:    []string{"a", "b"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := substitutedVerifyPatterns(&tc.verify, tc.version, "/tmp/install")
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("substitutedVerifyPatterns: got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMatchVerifyPatterns(t *testing.T) {
	cases := []struct {
		name        string
		patterns    []string
		output      string
		wantMissing []string
	}{
		{
			name:        "no patterns matches anything",
			patterns:    nil,
			output:      "anything",
			wantMissing: nil,
		},
		{
			name:        "single pattern matched",
			patterns:    []string{"Temurin-25"},
			output:      "OpenJDK Runtime Environment Temurin-25.0.3+9 (build ...)",
			wantMissing: nil,
		},
		{
			name:        "single pattern missed",
			patterns:    []string{"Temurin-26"},
			output:      "OpenJDK Runtime Environment Temurin-25.0.3+9 (build ...)",
			wantMissing: []string{"Temurin-26"},
		},
		{
			name:        "all patterns matched",
			patterns:    []string{"Microsoft", "openjdk 25"},
			output:      "openjdk 25.0.3 ...\nOpenJDK Runtime Environment Microsoft-13877136 (build 25.0.3+9-LTS)",
			wantMissing: nil,
		},
		{
			name:        "one pattern missed reports only that one",
			patterns:    []string{"Microsoft", "openjdk 26"},
			output:      "openjdk 25.0.3 ...\nOpenJDK Runtime Environment Microsoft-13877136 (build 25.0.3+9-LTS)",
			wantMissing: []string{"openjdk 26"},
		},
		{
			name:        "all patterns missed",
			patterns:    []string{"Corretto", "openjdk 8"},
			output:      "OpenJDK Runtime Environment Temurin-25.0.3+9",
			wantMissing: []string{"Corretto", "openjdk 8"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := matchVerifyPatterns(tc.patterns, tc.output)
			if !reflect.DeepEqual(got, tc.wantMissing) {
				t.Errorf("matchVerifyPatterns: got %v, want %v", got, tc.wantMissing)
			}
		})
	}
}

// TestRunAdditionalVerifications covers the failing cases first: the
// point of [[verify.additional]] is that a check which cannot pass must
// fail verification rather than being skipped.
func TestRunAdditionalVerifications(t *testing.T) {
	cases := []struct {
		name       string
		additional []recipe.AdditionalVerify
		version    string
		wantErr    bool
		errWant    string
	}{
		{
			name: "command exits non-zero",
			additional: []recipe.AdditionalVerify{
				{Command: "false", Pattern: "THIS_STRING_CANNOT_POSSIBLY_APPEAR"},
			},
			wantErr: true,
			errWant: "additional verification 1 failed",
		},
		{
			name: "pattern absent from output",
			additional: []recipe.AdditionalVerify{
				{Command: "echo hello", Pattern: "THIS_STRING_CANNOT_POSSIBLY_APPEAR"},
			},
			wantErr: true,
			errWant: "does not match expected pattern",
		},
		{
			name: "first entry passes, second fails",
			additional: []recipe.AdditionalVerify{
				{Command: "echo blackd 1.2.3", Pattern: "blackd"},
				{Command: "echo isortd 1.2.3", Pattern: "NOPE"},
			},
			wantErr: true,
			errWant: "isortd",
		},
		{
			name:    "empty list is a pass",
			wantErr: false,
		},
		{
			name: "satisfiable check passes",
			additional: []recipe.AdditionalVerify{
				{Command: "echo blackd 1.2.3", Pattern: "blackd"},
			},
			wantErr: false,
		},
		{
			name: "version placeholder is substituted in command and pattern",
			additional: []recipe.AdditionalVerify{
				{Command: "echo blackd {version}", Pattern: "blackd {version}"},
			},
			version: "1.2.3",
			wantErr: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{CurrentDir: t.TempDir()}
			err := runAdditionalVerifications(tc.additional, tc.version, t.TempDir(), cfg, ToolVerifyOptions{})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("runAdditionalVerifications: expected an error, got nil")
				}
				if !strings.Contains(err.Error(), tc.errWant) {
					t.Errorf("runAdditionalVerifications: error %q does not contain %q", err, tc.errWant)
				}
				return
			}
			if err != nil {
				t.Fatalf("runAdditionalVerifications: unexpected error: %v", err)
			}
		})
	}
}

// TestRunAdditionalVerifications_InstallDirSubstitution pins the
// asymmetry the sandbox forces on us: {install_dir} resolves in the
// command, because additional checks commonly invoke a second binary by
// absolute path, but NOT in the pattern. The sandbox resolves the
// install directory to a shell path that never appears in a tool's
// output, so expanding it in the pattern here would make the same
// recipe pass on the host and fail in the sandbox.
func TestRunAdditionalVerifications_InstallDirSubstitution(t *testing.T) {
	installDir := t.TempDir()
	cfg := &config.Config{CurrentDir: t.TempDir()}

	// Echoing {install_dir} must print the resolved path, matched
	// against that literal path rather than against the placeholder.
	expanded := []recipe.AdditionalVerify{
		{Command: "echo {install_dir}", Pattern: installDir},
	}
	if err := runAdditionalVerifications(expanded, "1.0", installDir, cfg, ToolVerifyOptions{}); err != nil {
		t.Fatalf("runAdditionalVerifications: expected {install_dir} to resolve in the command: %v", err)
	}

	// The pattern keeps the placeholder verbatim, so matching a command
	// that prints the resolved path against a "{install_dir}" pattern
	// must fail.
	unexpandedPattern := []recipe.AdditionalVerify{
		{Command: "echo " + installDir, Pattern: "{install_dir}"},
	}
	if err := runAdditionalVerifications(unexpandedPattern, "1.0", installDir, cfg, ToolVerifyOptions{}); err == nil {
		t.Fatal("runAdditionalVerifications: expected {install_dir} to stay unexpanded in the pattern")
	}
}

func TestIsSharedLibrary(t *testing.T) {
	tests := []struct {
		name     string
		filename string
		want     bool
	}{
		// Linux shared objects
		{"simple .so", "libfoo.so", true},
		{"versioned .so.1", "libfoo.so.1", true},
		{"versioned .so.1.2", "libfoo.so.1.2", true},
		{"versioned .so.1.2.3", "libfoo.so.1.2.3", true},
		{"long version", "libz.so.1.3.1", true},

		// macOS dynamic libraries
		{"simple .dylib", "libfoo.dylib", true},
		{"versioned dylib", "libfoo.1.dylib", true},

		// Non-libraries
		{"static library .a", "libfoo.a", false},
		{"object file .o", "foo.o", false},
		{"header file", "foo.h", false},
		{"text file", "README.txt", false},
		{"no extension", "libfoo", false},
		{".so in middle", "libfoo.source.c", false},
		{".so suffix with letters", "libfoo.something", false},

		// Edge cases
		{"just .so", ".so", true},
		{"just .dylib", ".dylib", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isSharedLibrary(tt.filename)
			if got != tt.want {
				t.Errorf("isSharedLibrary(%q) = %v, want %v", tt.filename, got, tt.want)
			}
		})
	}
}

func TestFindLibraryFiles(t *testing.T) {
	// Resolved, like a default $TSUKU_HOME; this test covers the
	// versioned-symlink dedup. TestFindLibraryFiles_SymlinkedRoot covers a
	// home reached through a link.
	tmpDir := testutil.ResolvedTempDir(t)

	// Create lib/ subdirectory (common library layout)
	libDir := filepath.Join(tmpDir, "lib")
	if err := os.MkdirAll(libDir, 0755); err != nil {
		t.Fatalf("failed to create lib dir: %v", err)
	}

	// Test files to create:
	// libfoo.so:       should be found (real file)
	// libfoo.so.1:     symlink to libfoo.so.1.2.3 (should be skipped)
	// libfoo.so.1.2:   symlink to libfoo.so.1.2.3 (should be skipped)
	// libfoo.so.1.2.3: should be found (real file)
	// libbar.a:        static library (should not be found)
	// foo.h:           header file (should not be found)

	// Create the real file first
	realFile := filepath.Join(libDir, "libfoo.so.1.2.3")
	if err := os.WriteFile(realFile, []byte("dummy"), 0644); err != nil {
		t.Fatalf("failed to create real file: %v", err)
	}

	// Create symlinks
	for _, link := range []string{"libfoo.so.1.2", "libfoo.so.1"} {
		linkPath := filepath.Join(libDir, link)
		// Link to the next version (e.g., .1 -> .1.2, .1.2 -> .1.2.3)
		target := "libfoo.so.1.2.3"
		if link == "libfoo.so.1.2" {
			target = "libfoo.so.1.2.3"
		}
		if err := os.Symlink(target, linkPath); err != nil {
			t.Fatalf("failed to create symlink %s: %v", link, err)
		}
	}

	// Create another standalone .so file
	if err := os.WriteFile(filepath.Join(libDir, "libfoo.so"), []byte("dummy"), 0644); err != nil {
		t.Fatalf("failed to create libfoo.so: %v", err)
	}

	// Create non-library files
	if err := os.WriteFile(filepath.Join(libDir, "libbar.a"), []byte("dummy"), 0644); err != nil {
		t.Fatalf("failed to create libbar.a: %v", err)
	}
	if err := os.WriteFile(filepath.Join(libDir, "foo.h"), []byte("dummy"), 0644); err != nil {
		t.Fatalf("failed to create foo.h: %v", err)
	}

	// Run findLibraryFiles
	found, err := findLibraryFiles(tmpDir)
	if err != nil {
		t.Fatalf("findLibraryFiles failed: %v", err)
	}

	// Should find exactly 2 files: libfoo.so and libfoo.so.1.2.3
	// (symlinks are resolved and deduplicated)
	if len(found) != 2 {
		t.Errorf("expected 2 files, got %d: %v", len(found), found)
	}

	// Verify the found files
	foundMap := make(map[string]bool)
	for _, f := range found {
		foundMap[filepath.Base(f)] = true
	}

	if !foundMap["libfoo.so"] {
		t.Error("expected to find libfoo.so")
	}
	if !foundMap["libfoo.so.1.2.3"] {
		t.Error("expected to find libfoo.so.1.2.3")
	}
	if foundMap["libbar.a"] {
		t.Error("should not have found libbar.a")
	}
	if foundMap["foo.h"] {
		t.Error("should not have found foo.h")
	}
}

// TestFindLibraryFiles_SymlinkedRoot is #2769. With a link anywhere above the
// scanned directory ($TSUKU_HOME itself a link, or macOS's /var), each real
// file's resolved path differs from its walked path, and a check comparing the
// two dropped every file, so verification passed having examined nothing.
func TestFindLibraryFiles_SymlinkedRoot(t *testing.T) {
	home, _ := testutil.SymlinkedTempDir(t)
	// A library's own directory, as cfg.LibDir builds it: a real directory
	// below the linked home.
	libDir := filepath.Join(home, "libs", "foo-1.0")
	sub := filepath.Join(libDir, "lib")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatalf("failed to create lib dir: %v", err)
	}
	for _, name := range []string{"libfoo.so.1.2.3", "libfoo.so", "foo.h"} {
		if err := os.WriteFile(filepath.Join(sub, name), []byte("dummy"), 0644); err != nil {
			t.Fatalf("failed to create %s: %v", name, err)
		}
	}
	for _, link := range []string{"libfoo.so.1.2", "libfoo.so.1"} {
		if err := os.Symlink("libfoo.so.1.2.3", filepath.Join(sub, link)); err != nil {
			t.Fatalf("failed to create symlink %s: %v", link, err)
		}
	}

	found, err := findLibraryFiles(libDir)
	if err != nil {
		t.Fatalf("findLibraryFiles failed: %v", err)
	}

	// The walked paths come back, not resolved ones, so they stay under the
	// libDir the caller reports against.
	want := []string{filepath.Join(sub, "libfoo.so"), filepath.Join(sub, "libfoo.so.1.2.3")}
	if !reflect.DeepEqual(found, want) {
		t.Errorf("findLibraryFiles(%q) = %v, want %v", libDir, found, want)
	}
}

func TestFindLibraryFiles_Empty(t *testing.T) {
	tmpDir := t.TempDir()

	found, err := findLibraryFiles(tmpDir)
	if err != nil {
		t.Fatalf("findLibraryFiles failed: %v", err)
	}

	if len(found) != 0 {
		t.Errorf("expected 0 files in empty dir, got %d", len(found))
	}
}

func TestFindLibraryFiles_BrokenSymlink(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a broken symlink
	if err := os.Symlink("nonexistent.so", filepath.Join(tmpDir, "broken.so")); err != nil {
		t.Fatalf("failed to create broken symlink: %v", err)
	}

	// Should not error, just skip the broken symlink
	found, err := findLibraryFiles(tmpDir)
	if err != nil {
		t.Fatalf("findLibraryFiles failed: %v", err)
	}

	if len(found) != 0 {
		t.Errorf("expected 0 files (broken symlink skipped), got %d", len(found))
	}
}

func TestCheckDependencyResults_Empty(t *testing.T) {
	// Empty results should pass (no library to check)
	result := checkDependencyResults(nil, false)
	if !result {
		t.Error("expected empty results to pass")
	}
}

func TestCheckDependencyResults_AllPass(t *testing.T) {
	results := []verify.DepResult{
		{
			Soname:   "libfoo.so.1",
			Category: verify.DepPureSystem,
			Status:   verify.ValidationPass,
		},
		{
			Soname:   "libbar.so.2",
			Category: verify.DepTsukuManaged,
			Status:   verify.ValidationPass,
			Recipe:   "bar",
			Version:  "1.0.0",
		},
	}

	result := checkDependencyResults(results, false)
	if !result {
		t.Error("expected all passing results to return true")
	}
}

func TestCheckDependencyResults_OneFail(t *testing.T) {
	results := []verify.DepResult{
		{
			Soname:   "libfoo.so.1",
			Category: verify.DepPureSystem,
			Status:   verify.ValidationPass,
		},
		{
			Soname:   "libmissing.so.1",
			Category: verify.DepPureSystem,
			Status:   verify.ValidationFail,
			Error:    "not found",
		},
	}

	result := checkDependencyResults(results, false)
	if result {
		t.Error("expected failing dependency to return false")
	}
}

func TestCheckDependencyResults_TransitiveFail(t *testing.T) {
	results := []verify.DepResult{
		{
			Soname:   "libfoo.so.1",
			Category: verify.DepTsukuManaged,
			Status:   verify.ValidationPass,
			Recipe:   "foo",
			Version:  "1.0.0",
			Transitive: []verify.DepResult{
				{
					Soname:   "libbaz.so.1",
					Category: verify.DepPureSystem,
					Status:   verify.ValidationFail,
					Error:    "not found",
				},
			},
		},
	}

	result := checkDependencyResults(results, false)
	if result {
		t.Error("expected failing transitive dependency to return false")
	}
}

func TestVerifyBinaryIntegrityInternal_NoChecksums(t *testing.T) {
	// When no checksums are stored (pre-feature installation), should pass
	versionState := &install.VersionState{
		BinaryChecksums: nil,
	}

	err := verifyBinaryIntegrityInternal("/nonexistent", versionState, false)
	if err != nil {
		t.Errorf("expected nil error for no checksums, got %v", err)
	}
}

func TestVerifyBinaryIntegrityInternal_AllMatch(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a test binary
	binPath := filepath.Join(tmpDir, "bin", "test")
	if err := os.MkdirAll(filepath.Dir(binPath), 0755); err != nil {
		t.Fatal(err)
	}
	content := []byte("test binary content")
	if err := os.WriteFile(binPath, content, 0755); err != nil {
		t.Fatal(err)
	}

	// Compute checksum
	checksums, err := install.ComputeBinaryChecksums(tmpDir, []string{"bin/test"})
	if err != nil {
		t.Fatal(err)
	}

	versionState := &install.VersionState{
		BinaryChecksums: checksums,
	}

	err = verifyBinaryIntegrityInternal(tmpDir, versionState, false)
	if err != nil {
		t.Errorf("expected nil error for matching checksums, got %v", err)
	}
}

func TestVerifyBinaryIntegrityInternal_Mismatch(t *testing.T) {
	tmpDir := t.TempDir()

	// Create a test binary
	binPath := filepath.Join(tmpDir, "bin", "test")
	if err := os.MkdirAll(filepath.Dir(binPath), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binPath, []byte("original"), 0755); err != nil {
		t.Fatal(err)
	}

	// Compute checksum of original
	checksums, err := install.ComputeBinaryChecksums(tmpDir, []string{"bin/test"})
	if err != nil {
		t.Fatal(err)
	}

	// Modify the binary
	if err := os.WriteFile(binPath, []byte("modified"), 0755); err != nil {
		t.Fatal(err)
	}

	versionState := &install.VersionState{
		BinaryChecksums: checksums,
	}

	err = verifyBinaryIntegrityInternal(tmpDir, versionState, false)
	if err == nil {
		t.Error("expected error for mismatched checksums")
	}
}

// tsuku verify used to call every file without libraries statically linked, a
// script among them.
func TestValidateBinaryDependencies_SaysWhyNothingWasChecked(t *testing.T) {
	cfg, cleanup := testutil.NewTestConfig(t)
	defer cleanup()
	script := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho tool\n"), 0755); err != nil {
		t.Fatal(err)
	}

	for _, verbose := range []bool{true, false} {
		var results []verify.DepResult
		var err error
		out, _ := captureStreams(t, func() {
			results, err = validateBinaryDependencies([]string{script}, &install.State{}, cfg, verbose)
		})
		if err != nil || len(results) != 0 {
			t.Fatalf("validateBinaryDependencies() = %v, %v, want nothing", results, err)
		}
		want := ""
		if verbose {
			want = "    tool: not checked (a script or another file that isn't a program)\n"
		}
		if out != want {
			t.Errorf("verbose=%v: output = %q, want %q", verbose, out, want)
		}
	}
}

func TestCheckDependencyResults_OwnLibrary(t *testing.T) {
	own := verify.DepResult{Soname: "libown.so.1", Category: verify.DepOwnLibrary, Status: verify.ValidationPass}
	missing := verify.DepResult{Soname: "libgone.so.1", Category: verify.DepUnknown, Status: verify.ValidationFail, Error: "dependency not found"}

	out, _ := captureStreams(t, func() {
		if !checkDependencyResults([]verify.DepResult{own}, true) {
			t.Error("a tool's own library fails verification")
		}
	})
	if want := "    libown.so.1: OK (shipped with the tool)\n"; !strings.HasPrefix(out, want) {
		t.Errorf("output = %q, want it to start with %q", out, want)
	}

	if checkDependencyResults([]verify.DepResult{own, missing}, false) {
		t.Error("a missing library passes beside one of the tool's own")
	}
}
