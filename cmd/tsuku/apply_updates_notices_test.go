package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

// These tests run the real apply-updates command for a made-up tool and then
// look at what the user gets: the notice block of the next command, and
// `tsuku notices`. They work offline: the recipe's version source takes the
// version of a pending update without asking its server. The recipe has no
// description, so every install gives a warning about that, which is the warning
// the tests look for.

const (
	bgTool    = "madeup"
	bgWarning = "description is recommended"
)

// bgSource is the version source of the made-up tools.
var bgSource = recipe.VersionSection{Source: "http_json", URL: "https://tsuku-fixture.invalid/version.json", VersionPath: "version"}

type bgUpdate struct {
	t   *testing.T
	cfg *config.Config
}

// newBgUpdate sets up a $TSUKU_HOME in which version 1.0.0 of the tool is
// active.
func newBgUpdate(t *testing.T) *bgUpdate {
	t.Helper()
	t.Setenv("TSUKU_HOME", t.TempDir())
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	t.Setenv(userconfig.EnvAutoUpdate, "1")

	cfg, err := config.DefaultConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnsureDirectories(); err != nil {
		t.Fatal(err)
	}

	origCtx, origLoader := globalCtx, loader
	t.Cleanup(func() { globalCtx, loader = origCtx, origLoader })
	globalCtx = lifecycleCtx()
	loader = recipe.NewLoader()

	bin := filepath.Join(cfg.ToolDir(bgTool, "1.0.0"), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, bgTool), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = install.New(cfg).GetState().UpdateTool(bgTool, func(ts *install.ToolState) {
		ts.ActiveVersion = "1.0.0"
		ts.Versions = map[string]install.VersionState{
			"1.0.0": {Binaries: []string{"bin/" + bgTool}},
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return &bgUpdate{t: t, cfg: cfg}
}

// goodStep installs the tool's one binary.
const goodStep = "mkdir -p {install_dir}/bin && printf '#!/bin/sh\\n' > {install_dir}/bin/" + bgTool +
	" && chmod 0755 {install_dir}/bin/" + bgTool

// run stores a pending update to 2.0.0 and runs apply-updates with a recipe
// that has the given step and verify command.
func (b *bgUpdate) run(step, verify string) {
	b.t.Helper()
	b.runRecipe(&recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: bgTool, Binaries: []string{"bin/" + bgTool}},
		Version:  bgSource,
		Steps:    []recipe.Step{{Action: "run_command", Params: map[string]any{"command": step}}},
		Verify:   &recipe.VerifySection{Command: verify},
	})
}

func (b *bgUpdate) runRecipe(r *recipe.Recipe) {
	b.t.Helper()
	loader.CacheRecipe(bgTool, r)
	b.pending("2.0.0", "")
	b.applyUpdates()
}

// pending stores an update to version that the background check found for the
// version the user asked for.
func (b *bgUpdate) pending(version, wish string) {
	b.t.Helper()
	cacheDir := updates.CacheDir(b.cfg.HomeDir)
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		b.t.Fatal(err)
	}
	err := updates.WriteEntry(cacheDir, &updates.UpdateCheckEntry{
		Tool:            bgTool,
		ActiveVersion:   "1.0.0",
		LatestWithinPin: version,
		Requested:       wish,
		CheckedAt:       time.Now(),
		ExpiresAt:       time.Now().Add(time.Hour),
	})
	if err != nil {
		b.t.Fatal(err)
	}
}

// nextCommand returns what the next command prints before its own output.
func (b *bgUpdate) nextCommand() string {
	b.t.Helper()
	return runCommandOutcome(b.t, func() error {
		updates.DisplayNotifications(b.cfg, userconfig.DefaultConfig(), false, nil)
		return nil
	}).stderr
}

// noticesCommand returns what `tsuku notices` prints.
func (b *bgUpdate) noticesCommand() string {
	b.t.Helper()
	return runCommandOutcome(b.t, func() error {
		noticesCmd.Run(noticesCmd, nil)
		return nil
	}).stdout
}

func (b *bgUpdate) stored() *notices.Notice {
	b.t.Helper()
	n, err := notices.ReadNotice(notices.NoticesDir(b.cfg.HomeDir), bgTool)
	if err != nil {
		b.t.Fatal(err)
	}
	if n == nil {
		b.t.Fatal("the update left no notice")
	}
	return n
}

func (b *bgUpdate) wantAll(where, got string, want ...string) {
	b.t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			b.t.Errorf("%s doesn't show %q:\n%s", where, w, got)
		}
	}
}

func TestApplyUpdates_SuccessShowsVersionAndWarning(t *testing.T) {
	b := newBgUpdate(t)
	b.run(goodStep, "true")

	b.wantAll("the next command", b.nextCommand(), "Background updates applied", bgTool+" -> 2.0.0", bgWarning)
	b.wantAll("tsuku notices", b.noticesCommand(), bgTool, "2.0.0", bgWarning)

	if n, _ := notices.ReadNotice(notices.NoticesDir(b.cfg.HomeDir), bgTool); n != nil {
		t.Errorf("tsuku notices didn't delete the notice it showed: %+v", n)
	}
}

func TestApplyUpdates_FailureIsShownAsFailure(t *testing.T) {
	cases := []struct {
		name, step, verify, reason string
	}{
		{"an install step fails", "echo no such asset; exit 3", "true", "exit status 3"},
		{"the new version fails its verification", goodStep, "false", "verification failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBgUpdate(t)
			b.run(tc.step, tc.verify)

			next := b.nextCommand()
			if strings.Contains(next, "Background updates applied") {
				t.Errorf("the update failed and is shown as applied:\n%s", next)
			}
			b.wantAll("the next command", next, "Update failed: "+bgTool+" -> 2.0.0", tc.reason, "1.0.0", bgWarning)
			b.wantAll("tsuku notices", b.noticesCommand(), bgTool, "2.0.0", tc.reason, bgWarning)

			n := b.stored()
			if n.Error == "" || n.AttemptedVersion != "2.0.0" || n.ConsecutiveFailures != 1 {
				t.Errorf("stored notice = %+v, want one failure of 2.0.0 with its error", n)
			}
		})
	}
}

func TestApplyUpdates_FailureBeforeTheSteps(t *testing.T) {
	b := newBgUpdate(t)
	// An invalid recipe is refused before a plan is made.
	b.runRecipe(&recipe.Recipe{Metadata: recipe.MetadataSection{Name: bgTool}})

	b.wantAll("the next command", b.nextCommand(), "Update failed: "+bgTool+" -> 2.0.0", "1.0.0")
	if n := b.stored(); n.Error == "" || n.ConsecutiveFailures != 1 {
		t.Errorf("stored notice = %+v, want one failure with its error", n)
	}
}

func TestApplyUpdates_RepeatedFailuresAreCounted(t *testing.T) {
	b := newBgUpdate(t)
	for want := 1; want <= 3; want++ {
		b.run("exit 3", "true")
		if n := b.stored(); n.ConsecutiveFailures != want {
			t.Fatalf("after %d failed updates the notice counts %d: %+v", want, n.ConsecutiveFailures, n)
		}
	}
}

// The manager records its own failures, so this one mustn't be recorded a
// second time.
func TestApplyUpdates_ManagerFailureIsRecordedOnce(t *testing.T) {
	b := newBgUpdate(t)
	// The step leaves no .install directory for the manager to copy.
	b.run("rm -rf {install_dir}", "true")

	n := b.stored()
	if n.Error == "" || n.ConsecutiveFailures != 1 {
		t.Errorf("stored notice = %+v, want one failure, counted once", n)
	}
	b.wantAll("the stored error", n.Error, "failed to copy installation")
	b.wantAll("the next command", b.nextCommand(), "Update failed: "+bgTool, n.Error, bgWarning)
}
