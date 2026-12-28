package main_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGolangCILint(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping golangci-lint")
	}
	useLintCacheOfCheckout(t)
	// Pinned rather than @latest: CI runs with GOTOOLCHAIN=local, so a linter
	// release that raises its minimum Go version above go.mod's breaks this gate
	// with no change on our side, as v2.13.0 did when it moved to go 1.26.0 while
	// go.mod was on 1.25. Bump this deliberately, and check that the new release's
	// go directive is no higher than ours.
	rungo(t, "run", "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.12.2", "run", "--timeout=5m")
}

// useLintCacheOfCheckout points the linter at a cache that belongs to this
// checkout. The linter's default is one directory for every checkout of the
// user. A result cached there keeps the absolute path of the file it was found
// in, and the linter reads that file's nolint comments when it replays the
// result. So another checkout, changed or deleted since its own run, could fail
// this test or hide a finding from it.
//
// The cache is under tmp/, which git ignores, so it goes away with the checkout.
// It's kept between runs, which makes the next one fast. The path is part of its
// name because a checkout that was moved or copied along with tmp/ would
// otherwise replay results that point at the old place.
//
// A GOLANGCI_LINT_CACHE that's already set wins. The verification map in
// .claude/shirabe-extensions relies on that to lint with an empty cache.
// Setting it to a directory that several checkouts share brings the problem
// above back; that's the caller's choice.
func useLintCacheOfCheckout(t *testing.T) {
	t.Helper()
	if os.Getenv("GOLANGCI_LINT_CACHE") != "" {
		return
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatalf("finding the checkout for the lint cache: %v", err)
	}
	name := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))[:16]
	t.Setenv("GOLANGCI_LINT_CACHE", filepath.Join(root, "tmp", "golangci-lint-cache", name))
}

func TestGoFmt(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping gofmt")
	}
	cmd := exec.Command("gofmt", "-l", ".")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Run(); err != nil {
		t.Fatalf("gofmt failed to run: %v\nOutput:\n%s", err, out.String())
	}
	if out.Len() > 0 {
		t.Errorf("gofmt found unformatted files:\n%s", out.String())
	}
}

func TestGoModTidy(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping go mod tidy")
	}
	rungo(t, "mod", "tidy", "-diff")
}

func TestGoVet(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping go vet")
	}
	rungo(t, "vet", "./...")
}

// TestGovulncheck fails when the code calls something with a known vulnerability
// that has to be fixed, and when no scan could be completed. So it can turn red
// without a change here: when a vulnerability is published, or when the
// vulnerability data can't be fetched. govulncheck_test.go has the details.
func TestGovulncheck(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping govulncheck")
	}
	goMod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	msg, err := checkVulns(func(ctx context.Context) scanOutput {
		return runGovulncheck(ctx, bin)
	}, govulncheckLimits, goMod)
	if err != nil {
		t.Fatal(err)
	}
	t.Log(msg)
}

func rungo(t *testing.T, args ...string) {
	t.Helper()

	cmd := exec.Command("go", args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) && len(ee.Stderr) > 0 {
			t.Fatalf("%v: %v\n%s", cmd, err, ee.Stderr)
		}
		t.Fatalf("%v: %v\n%s", cmd, err, output)
	}
}

// TestNoStdlibLog ensures code uses the internal/log package instead of stdlib "log".
// The stdlib log package lacks structured logging support.
// Allowed: "log/slog" (stdlib structured logging), "github.com/tsukumogami/tsuku/internal/log"
func TestNoStdlibLog(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode: skipping stdlib log check")
	}

	var violations []string

	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip non-Go files, test files, and vendor
		if info.IsDir() {
			if info.Name() == "vendor" || info.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		// Skip test files - tests may legitimately use stdlib log
		if strings.HasSuffix(path, "_test.go") {
			return nil
		}

		fset := token.NewFileSet()
		node, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}

		for _, imp := range node.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)

			// Forbid stdlib "log" package (not "log/slog")
			if importPath == "log" {
				violations = append(violations, path+`: imports "log" - use "github.com/tsukumogami/tsuku/internal/log" instead`)
			}
		}

		return nil
	})

	if err != nil {
		t.Fatalf("failed to walk directory: %v", err)
	}

	if len(violations) > 0 {
		t.Errorf("found forbidden stdlib log imports:\n  %s", strings.Join(violations, "\n  "))
	}
}
