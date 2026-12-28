package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// These tests install and update a made-up tool whose recipe leaves out the
// platform they run on. They work offline: the recipe has no version source,
// so it always offers version "dev", and its one step runs a shell command.

const (
	limitedTool = "madeup"
	limitedText = "as supported; trying anyway"
)

// thisPlatform is the name a message gives the platform of the test run.
func thisPlatform() string {
	if runtime.GOOS == "linux" {
		return runtime.GOOS + "/" + runtime.GOARCH + " (" + platform.DetectLibc() + ")"
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

func limitedWarning() string {
	return "Warning: recipe '" + limitedTool + "' doesn't list " + thisPlatform() + " as supported; trying anyway\n"
}

func otherThan(current, a, b string) []string {
	if current == a {
		return []string{b}
	}
	return []string{a}
}

type limitedHome struct {
	t   *testing.T
	cfg *config.Config
}

func newLimitedHome(t *testing.T) *limitedHome {
	t.Helper()
	t.Setenv("TSUKU_HOME", t.TempDir())
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	cfg, err := config.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnsureDirectories(); err != nil {
		t.Fatal(err)
	}
	origCtx, origLoader, origQuiet := globalCtx, loader, quietFlag
	t.Cleanup(func() { globalCtx, loader, quietFlag = origCtx, origLoader, origQuiet })
	globalCtx = lifecycleCtx()
	loader = recipe.NewLoader()
	quietFlag = false
	return &limitedHome{t: t, cfg: cfg}
}

// offer makes the loader return a recipe with the given limits.
func (h *limitedHome) offer(limit func(*recipe.MetadataSection), deps ...string) *recipe.Recipe {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: limitedTool, Description: "a made-up tool",
			Binaries: []string{"bin/" + limitedTool}, Dependencies: deps,
		},
		Steps: []recipe.Step{{Action: "run_command", Params: map[string]any{
			"command": "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\n' > {install_dir}/bin/" + limitedTool +
				" && chmod 0755 {install_dir}/bin/" + limitedTool,
		}}},
		Verify: &recipe.VerifySection{Command: "true"},
	}
	if limit != nil {
		limit(&r.Metadata)
	}
	loader.CacheRecipe(limitedTool, r)
	return r
}

// installed puts version 1.0.0 of the tool on disk and in state.
func (h *limitedHome) installed() {
	h.t.Helper()
	bin := filepath.Join(h.cfg.ToolDir(limitedTool, "1.0.0"), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, limitedTool), []byte("#!/bin/sh\n"), 0o755); err != nil {
		h.t.Fatal(err)
	}
	err := install.New(h.cfg).GetState().UpdateTool(limitedTool, func(ts *install.ToolState) {
		ts.ActiveVersion, ts.Version, ts.IsExplicit = "1.0.0", "1.0.0", true
		ts.Versions = map[string]install.VersionState{"1.0.0": {Binaries: []string{"bin/" + limitedTool}}}
	})
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *limitedHome) install() commandOutcome {
	h.t.Helper()
	return runCommandOutcome(h.t, func() error {
		installCmd.Run(installCmd, []string{limitedTool})
		return nil
	})
}

func (h *limitedHome) update() commandOutcome {
	h.t.Helper()
	return runCommandOutcome(h.t, func() error {
		updateCmd.Run(updateCmd, []string{limitedTool})
		return nil
	})
}

func (h *limitedHome) wantDone(got commandOutcome) {
	h.t.Helper()
	if got.exited {
		h.t.Errorf("exit code = %d, want 0\n%s", got.exit, got.stderr)
	}
	ts, err := install.New(h.cfg).GetToolState(limitedTool)
	if err != nil || ts == nil || ts.ActiveVersion != "dev" {
		h.t.Errorf("state = %+v, %v; want version dev installed\n%s", ts, err, got.stderr)
	}
}

func (h *limitedHome) wantWarnings(got string, want int) {
	h.t.Helper()
	if n := strings.Count(got, limitedWarning()); n != want {
		h.t.Errorf("the output has the warning %d times, want %d: %q\n%s", n, want, limitedWarning(), got)
	}
	if n := strings.Count(got, limitedText); n != want {
		h.t.Errorf("the output says %q %d times, want %d\n%s", limitedText, n, want, got)
	}
}

func TestPlatformWarning_ExcludedPlatform(t *testing.T) {
	cases := map[string]func(*recipe.MetadataSection){
		"operating system": func(m *recipe.MetadataSection) {
			m.SupportedOS = otherThan(runtime.GOOS, "linux", "darwin")
		},
		"architecture": func(m *recipe.MetadataSection) {
			m.SupportedArch = otherThan(runtime.GOARCH, "amd64", "arm64")
		},
		"exception": func(m *recipe.MetadataSection) {
			m.UnsupportedPlatforms = []string{runtime.GOOS + "/" + runtime.GOARCH}
		},
	}
	if runtime.GOOS == "linux" {
		cases["libc"] = func(m *recipe.MetadataSection) {
			m.SupportedLibc = otherThan(platform.DetectLibc(), "glibc", "musl")
			m.UnsupportedReason = "made up"
		}
	}
	for name, limit := range cases {
		t.Run(name, func(t *testing.T) {
			t.Run("install", func(t *testing.T) {
				h := newLimitedHome(t)
				h.offer(limit)
				got := h.install()
				h.wantWarnings(got.stderr, 1)
				h.wantDone(got)
			})
			t.Run("update", func(t *testing.T) {
				h := newLimitedHome(t)
				h.offer(limit)
				h.installed()
				got := h.update()
				h.wantWarnings(got.stderr, 1)
				h.wantDone(got)
			})
		})
	}
}

func TestPlatformWarning_CoveredPlatform(t *testing.T) {
	for name, limit := range map[string]func(*recipe.MetadataSection){
		"no limits": nil,
		"listed": func(m *recipe.MetadataSection) {
			m.SupportedOS, m.SupportedArch = []string{runtime.GOOS}, []string{runtime.GOARCH}
			if runtime.GOOS == "linux" {
				m.SupportedLibc = []string{platform.DetectLibc()}
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newLimitedHome(t)
			h.offer(limit)
			got := h.install()
			h.wantWarnings(got.stderr, 0)
			h.wantDone(got)

			h = newLimitedHome(t)
			h.offer(limit)
			h.installed()
			got = h.update()
			h.wantWarnings(got.stderr, 0)
			h.wantDone(got)
		})
	}
}

func excludeThisPlatform(m *recipe.MetadataSection) {
	m.UnsupportedPlatforms = []string{runtime.GOOS + "/" + runtime.GOARCH}
}

// The recipe depends on itself, so the install ends at its dependencies,
// before anything is downloaded. The warning is out by then.
func TestPlatformWarning_ComesBeforeTheDependencies(t *testing.T) {
	h := newLimitedHome(t)
	h.offer(excludeThisPlatform, limitedTool)

	got := h.install()
	h.wantWarnings(got.stderr, 1)
	if got.exit != ExitDependencyFailed && got.exit != ExitInstallFailed {
		t.Errorf("exit code = %d, want that of a failed install\n%s", got.exit, got.stderr)
	}
}
