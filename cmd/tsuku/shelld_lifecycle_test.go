package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// These tests drive a synthetic tool through install, removal, activation and
// rollback, then read the result out of a real bash subshell that sources
// $TSUKU_HOME/env. The subshell is the point: a fragment can be correct on disk
// and still be missing from the init cache the user's shell actually sources,
// and a test that inspects share/shell.d passes in exactly that case.
//
// cmd/tsuku is where they live because it is the only package where install,
// actions and shellenv meet -- internal/install cannot import internal/actions.

const (
	// envDirVar is the variable the synthetic recipe's set_env step exports.
	// It names {install_dir}, so its value says which version the shell got.
	envDirVar = "TSUKU_E2E_DIR"

	// initVarPrefix names the variable a version's own init script sets. The
	// version is part of the name, so a fragment belonging to the wrong version
	// shows up on its own rather than being masked by whichever export ran last.
	initVarPrefix = "TSUKU_E2E_INIT_"

	// sawVarPrefix names where a version's init script records the value of
	// envDirVar at the moment it was sourced. Exports have to be concatenated
	// ahead of init scripts (the nvm.sh pattern), and only a source-time record
	// can tell the difference between that and a later export overwriting.
	sawVarPrefix = "TSUKU_E2E_SAW_"

	// lifecycleV1 and lifecycleV2 are the two versions every scenario installs.
	lifecycleV1 = "1.0.0"
	lifecycleV2 = "2.0.0"
)

// versionVarSuffix turns a version into a variable-name suffix.
func versionVarSuffix(version string) string {
	return strings.NewReplacer(".", "_", "-", "_", "+", "_").Replace(version)
}

func initVar(version string) string { return initVarPrefix + versionVarSuffix(version) }

func sawVar(version string) string { return sawVarPrefix + versionVarSuffix(version) }

// lifecycleCtx carries the Source the install manager's event bus requires.
func lifecycleCtx() context.Context {
	return installevents.WithSource(context.Background(), installevents.SourceManual)
}

// shellDHarness owns a throwaway $TSUKU_HOME and the manager that operates on
// it. Every mutation goes through the production code path; the assertions read
// the outcome back through bash.
type shellDHarness struct {
	t    *testing.T
	cfg  *config.Config
	mgr  *install.Manager
	home string
	tool string
	bash string
}

func newShellDHarness(t *testing.T) *shellDHarness {
	t.Helper()

	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	home := t.TempDir()
	cfg := &config.Config{
		HomeDir:               home,
		ToolsDir:              filepath.Join(home, "tools"),
		CurrentDir:            filepath.Join(home, "tools", "current"),
		RecipesDir:            filepath.Join(home, "recipes"),
		RegistryDir:           filepath.Join(home, "registry"),
		LibsDir:               filepath.Join(home, "libs"),
		AppsDir:               filepath.Join(home, "apps"),
		CacheDir:              filepath.Join(home, "cache"),
		VersionCacheDir:       filepath.Join(home, "cache", "versions"),
		DownloadCacheDir:      filepath.Join(home, "cache", "downloads"),
		CargoRegistryCacheDir: filepath.Join(home, "cache", "cargo-registry"),
		KeyCacheDir:           filepath.Join(home, "cache", "keys"),
		TapCacheDir:           filepath.Join(home, "cache", "taps"),
		ShareDir:              filepath.Join(home, "share"),
		ConfigFile:            filepath.Join(home, "config.toml"),
	}
	if err := cfg.EnsureDirectories(); err != nil {
		t.Fatalf("EnsureDirectories() error = %v", err)
	}
	if err := cfg.EnsureEnvFile(); err != nil {
		t.Fatalf("EnsureEnvFile() error = %v", err)
	}

	return &shellDHarness{
		t:    t,
		cfg:  cfg,
		mgr:  install.New(cfg),
		home: home,
		tool: "e2etool",
		bash: bashPath,
	}
}

// initScriptFor is the init script a version of the tool ships. It exports one
// variable naming itself and one recording what set_env's export looked like at
// source time, both keyed on the version.
func initScriptFor(version string) string {
	return "export " + initVar(version) + "=\"" + version + "\"\n" +
		"export " + sawVar(version) + "=\"${" + envDirVar + "-<unset>}\"\n"
}

// installVersion runs the whole install pipeline for one version: the copy into
// tools/<tool>-<version>, then both shell.d writers the way the post-install
// phase runs them, then the cleanup recording and cache rebuild that follows.
//
// set_env exports a variable naming {install_dir}; install_shell_init copies a
// file out of the tool directory whose content differs per version. Two writers,
// two failure modes -- a version key that only one of them applies is a bug.
func (h *shellDHarness) installVersion(version string) {
	h.t.Helper()
	h.installVersionExporting(version, "{install_dir}")
}

// installVersionExporting installs a version whose set_env step exports envDirVar at the
// given recipe value, so a scenario can choose between the versioned {install_dir} and
// the stable {data_dir}.
func (h *shellDHarness) installVersionExporting(version, envValue string) {
	h.t.Helper()
	h.installVersionWith(version, envValue, []string{"bash"})
}

// installVersionShells installs a version whose install_shell_init step targets the
// given shells, so a scenario can drop one between versions. set_env is not
// configurable this way -- it always writes both bash and zsh -- which is why the
// dropped shell shows up as an orphaned init fragment and not as an orphaned
// export.
func (h *shellDHarness) installVersionShells(version string, shells []string) {
	h.t.Helper()
	h.installVersionWith(version, "{install_dir}", shells)
}

func (h *shellDHarness) installVersionWith(version, envValue string, shells []string) {
	h.t.Helper()

	workDir := h.t.TempDir()
	installDir := filepath.Join(workDir, ".install")
	if err := os.MkdirAll(filepath.Join(installDir, "bin"), 0755); err != nil {
		h.t.Fatalf("failed to create staging bin dir: %v", err)
	}
	binary := filepath.Join(installDir, "bin", h.tool)
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho "+version+"\n"), 0755); err != nil {
		h.t.Fatalf("failed to write tool binary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(installDir, "init.sh"), []byte(initScriptFor(version)), 0644); err != nil {
		h.t.Fatalf("failed to write tool init script: %v", err)
	}

	opts := install.DefaultInstallOptions()
	opts.Binaries = []string{filepath.Join("bin", h.tool)}
	if err := h.mgr.InstallWithOptions(lifecycleCtx(), h.tool, version, workDir, opts); err != nil {
		h.t.Fatalf("InstallWithOptions(%s) error = %v", version, err)
	}

	// The post-install phase, with ToolInstallDir pointing at the final
	// directory the way cmd/tsuku sets it before ExecutePhase("post-install").
	execCtx := &actions.ExecutionContext{
		Context:        context.Background(),
		WorkDir:        workDir,
		InstallDir:     installDir,
		ToolInstallDir: h.cfg.ToolDir(h.tool, version),
		ToolsDir:       h.cfg.ToolsDir,
		LibsDir:        h.cfg.LibsDir,
		Version:        version,
		Recipe:         &recipe.Recipe{Metadata: recipe.MetadataSection{Name: h.tool}},
	}

	setEnv := &actions.SetEnvAction{}
	if err := setEnv.Execute(execCtx, map[string]interface{}{
		"vars": []interface{}{
			map[string]interface{}{"name": envDirVar, "value": envValue},
		},
	}); err != nil {
		h.t.Fatalf("set_env Execute(%s) error = %v", version, err)
	}

	shellInit := &actions.InstallShellInitAction{}
	shellParam := make([]interface{}, len(shells))
	for i, s := range shells {
		shellParam[i] = s
	}
	if err := shellInit.Execute(execCtx, map[string]interface{}{
		"source_file": "init.sh",
		"target":      h.tool,
		"shells":      shellParam,
	}); err != nil {
		h.t.Fatalf("install_shell_init Execute(%s) error = %v", version, err)
	}

	finishPostInstall(h.cfg, h.mgr, h.tool, version, execCtx.CleanupActions, func(format string, args ...interface{}) {
		h.t.Errorf("post-install warning for %s: "+format, append([]interface{}{version}, args...)...)
	})
}

// shellVar sources $TSUKU_HOME/env in a hermetic bash subshell and prints one
// variable. --norc --noprofile and a three-entry environment keep the reading
// free of anything the developer's own shell would contribute; the "${VAR-}"
// form makes unset and empty indistinguishable on purpose, since both mean the
// user's shell did not get the value.
func (h *shellDHarness) shellVar(name string) string {
	h.t.Helper()

	cmd := exec.Command(h.bash, "--norc", "--noprofile", "-c",
		`. "$TSUKU_HOME/env"; printf %s "${`+name+`-}"`)
	cmd.Env = []string{"TSUKU_HOME=" + h.home, "HOME=" + h.home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		h.t.Fatalf("sourcing $TSUKU_HOME/env to read %s failed: %v", name, err)
	}
	return string(out)
}

// assertShellSees checks that a real shell got exactly one version of the tool:
// the export points at that version's directory, that version's init script ran
// and saw the export before setting anything of its own, and none of the other
// named versions contributed anything at all.
func (h *shellDHarness) assertShellSees(version string, absent ...string) {
	h.t.Helper()

	wantDir := h.cfg.ToolDir(h.tool, version)
	if got := h.shellVar(envDirVar); got != wantDir {
		h.t.Errorf("the user's shell has %s=%q, want %q (version %s)", envDirVar, got, wantDir, version)
	}
	if got := h.shellVar(initVar(version)); got != version {
		h.t.Errorf("version %s's init script did not reach the shell: %s=%q", version, initVar(version), got)
	}
	if got := h.shellVar(sawVar(version)); got != wantDir {
		h.t.Errorf("version %s's init script saw %s=%q at source time, want %q; the exports must be "+
			"concatenated into the cache ahead of the tool's own init script", version, envDirVar, got, wantDir)
	}
	for _, other := range absent {
		if got := h.shellVar(initVar(other)); got != "" {
			h.t.Errorf("version %s's init script also reached the shell (%s=%q); only the active "+
				"version's fragment belongs in the cache", other, initVar(other), got)
		}
	}
}

// fragmentsFor returns the shell.d paths state records for one version,
// $TSUKU_HOME-relative.
func (h *shellDHarness) fragmentsFor(version string) []string {
	h.t.Helper()

	ts, err := h.mgr.GetToolState(h.tool)
	if err != nil {
		h.t.Fatalf("GetToolState() error = %v", err)
	}
	if ts == nil {
		return nil
	}
	var paths []string
	for _, ca := range ts.Versions[version].CleanupActions {
		if strings.HasPrefix(ca.Path, "share/shell.d/") {
			paths = append(paths, ca.Path)
		}
	}
	return paths
}

// assertFragmentsOnDisk checks the named paths still exist. Deletion is the
// failure mode this catches, and it is silent: doctor walks directory entries,
// so a fragment that is simply gone produces no complaint of any kind.
func (h *shellDHarness) assertFragmentsOnDisk(paths []string) {
	h.t.Helper()

	if len(paths) == 0 {
		h.t.Fatal("no shell.d fragments recorded; the scenario did not set up what it meant to")
	}
	for _, rel := range paths {
		if _, err := os.Stat(filepath.Join(h.home, filepath.FromSlash(rel))); err != nil {
			h.t.Errorf("%s was deleted: %v", rel, err)
		}
	}
}

// assertNoFragmentFor checks that nothing in shell.d is still keyed on a version
// that is gone.
func (h *shellDHarness) assertNoFragmentFor(version string) {
	h.t.Helper()

	entries, err := os.ReadDir(filepath.Join(h.home, "share", "shell.d"))
	if err != nil {
		h.t.Fatalf("reading shell.d: %v", err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), "@"+version+".") {
			h.t.Errorf("%s survived the removal of version %s", e.Name(), version)
		}
	}
}

// assertDoctorClean runs the real doctor checks and then the state-versus-disk
// comparison behind doctor's hash diagnostic. The PATH checks fail in a
// throwaway home, so the assertion is on the shell-integration line rather than
// on doctor's overall verdict.
func (h *shellDHarness) assertDoctorClean() {
	h.t.Helper()

	stdout, stderr := captureDoctorOutput(func() {
		runDoctorChecks(h.cfg, h.home)
	})
	if !strings.Contains(stdout, "Shell integration ... ok") {
		h.t.Errorf("doctor did not pass shell integration:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	for _, complaint := range []string{"content hash mismatch", "cache is stale", "syntax error"} {
		if strings.Contains(stderr, complaint) {
			h.t.Errorf("doctor reported %q:\n%s", complaint, stderr)
		}
	}

	state, err := h.mgr.LoadState()
	if err != nil {
		h.t.Fatalf("LoadState() error = %v", err)
	}
	for name, ts := range state.Installed {
		for version, vs := range ts.Versions {
			for _, ca := range vs.CleanupActions {
				if !strings.HasPrefix(ca.Path, "share/shell.d/") {
					continue
				}
				data, err := os.ReadFile(filepath.Join(h.home, filepath.FromSlash(ca.Path)))
				if err != nil {
					h.t.Errorf("state records %s for %s@%s, but it is not on disk: %v", ca.Path, name, version, err)
					continue
				}
				if got := sha256Hex(data); got != ca.ContentHash {
					h.t.Errorf("%s@%s records ContentHash %s for %s, disk has %s",
						name, version, ca.ContentHash, ca.Path, got)
				}
			}
		}
	}
}

// TestShellDLifecycle_RemoveVersion installs two versions of a tool and removes
// one, then asks a real shell which version it got. Both directions matter:
// removing the inactive version must leave the active one alone, and removing
// the active one must promote the survivor into the cache.
func TestShellDLifecycle_RemoveVersion(t *testing.T) {
	tests := []struct {
		name     string
		remove   string
		survivor string
	}{
		{"removing the inactive version keeps the active one sourced", lifecycleV1, lifecycleV2},
		{"removing the active version promotes the remaining one", lifecycleV2, lifecycleV1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newShellDHarness(t)
			h.installVersion(lifecycleV1)
			h.installVersion(lifecycleV2)

			// Both versions are installed and both have fragments on disk; only
			// the active one may reach the shell.
			h.assertShellSees(lifecycleV2, lifecycleV1)

			if err := h.mgr.RemoveVersion(lifecycleCtx(), h.tool, tt.remove); err != nil {
				t.Fatalf("RemoveVersion(%s) error = %v", tt.remove, err)
			}

			h.assertShellSees(tt.survivor, tt.remove)
			h.assertNoFragmentFor(tt.remove)
			h.assertFragmentsOnDisk(h.fragmentsFor(tt.survivor))
			h.assertDoctorClean()
		})
	}
}

// TestShellDLifecycle_ActivateAndRollback switches between two installed
// versions and back. Nothing on disk changes -- both versions' fragments are
// present throughout -- so the only thing that can put the right one in the
// user's shell is a cache rebuilt against the new active version.
func TestShellDLifecycle_ActivateAndRollback(t *testing.T) {
	tests := []struct {
		name     string
		switchTo func(h *shellDHarness, version string) error
	}{
		{"activate", func(h *shellDHarness, version string) error {
			return h.mgr.Activate(lifecycleCtx(), h.tool, version)
		}},
		{"rollback", func(h *shellDHarness, version string) error {
			return h.mgr.Rollback(lifecycleCtx(), h.tool, version)
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newShellDHarness(t)
			h.installVersion(lifecycleV1)
			h.installVersion(lifecycleV2)
			h.assertShellSees(lifecycleV2, lifecycleV1)

			if err := tt.switchTo(h, lifecycleV1); err != nil {
				t.Fatalf("switching to %s error = %v", lifecycleV1, err)
			}
			h.assertShellSees(lifecycleV1, lifecycleV2)

			if err := tt.switchTo(h, lifecycleV2); err != nil {
				t.Fatalf("switching back to %s error = %v", lifecycleV2, err)
			}
			h.assertShellSees(lifecycleV2, lifecycleV1)
			h.assertDoctorClean()
		})
	}
}

// TestShellDLifecycle_UpdateThenRollback covers the sequence version-keyed
// filenames made dangerous. After an update, every fragment the old version
// recorded looks stale -- the new version records different paths entirely --
// so a stale cleanup without the retained-path guard deletes the rollback
// target's shell integration. The deletion is silent, and the user only finds
// out when the shell they roll back into has lost the tool.
func TestShellDLifecycle_UpdateThenRollback(t *testing.T) {
	h := newShellDHarness(t)

	h.installVersion(lifecycleV1)
	oldCleanup := h.cleanupActionsFor(lifecycleV1)

	h.installVersion(lifecycleV2)
	newCleanup := h.cleanupActionsFor(lifecycleV2)

	// What `tsuku update` does once the new version is in place.
	stale := install.StaleCleanupActions(oldCleanup, newCleanup)
	if len(stale) == 0 {
		t.Fatal("expected the old version's version-keyed fragments to read as stale")
	}
	if err := h.mgr.ExecuteStaleCleanup(stale); err != nil {
		t.Errorf("ExecuteStaleCleanup: %v", err)
	}

	h.assertFragmentsOnDisk(h.fragmentsFor(lifecycleV1))
	h.assertShellSees(lifecycleV2, lifecycleV1)

	if err := h.mgr.Rollback(lifecycleCtx(), h.tool, lifecycleV1); err != nil {
		t.Fatalf("Rollback(%s) error = %v", lifecycleV1, err)
	}
	h.assertShellSees(lifecycleV1, lifecycleV2)
	h.assertDoctorClean()
}

// cleanupActionsFor returns every cleanup action state records for a version,
// which is what the update path snapshots before installing over it.
func (h *shellDHarness) cleanupActionsFor(version string) []install.CleanupAction {
	h.t.Helper()

	ts, err := h.mgr.GetToolState(h.tool)
	if err != nil {
		h.t.Fatalf("GetToolState() error = %v", err)
	}
	if ts == nil {
		h.t.Fatalf("tool %q is not installed", h.tool)
	}
	return ts.Versions[version].CleanupActions
}

// TestShellDLifecycle_DataRootSurvivesUpgradeAndReclaim is the guard for the failure
// that motivated the data directory: a tool whose exported root doubles as the place the
// user's own content lives.
//
// It asserts the user-visible property rather than any intermediate one. The path is
// read out of a real shell, content is written where that shell was told to look, and
// after an upgrade plus reclamation of the superseded version the same shell must still
// name a root that still holds the content. Whether tsuku deleted a directory, and which
// one, is beside the point -- what matters is whether the user's files are still where
// their shell says they are.
//
// Exporting {install_dir} instead of {data_dir} fails this test at the last step: the
// upgrade repoints the variable at a fresh empty directory and removing the superseded
// version deletes what was in the old one.
func TestShellDLifecycle_DataRootSurvivesUpgradeAndReclaim(t *testing.T) {
	h := newShellDHarness(t)

	h.installVersionExporting(lifecycleV1, "{data_dir}")

	root := h.shellVar(envDirVar)
	if root == "" {
		t.Fatal("the user's shell did not get the exported data root")
	}

	// Content the tool would create on the user's behalf, at a path only the shell's
	// value tells us about.
	userFile := filepath.Join(root, "versions", "node", "v22.0.0", "bin", "node")
	if err := os.MkdirAll(filepath.Dir(userFile), 0755); err != nil {
		t.Fatalf("seeding user data: %v", err)
	}
	if err := os.WriteFile(userFile, []byte("#!/bin/sh\necho v22.0.0\n"), 0755); err != nil {
		t.Fatalf("seeding user data: %v", err)
	}

	h.installVersionExporting(lifecycleV2, "{data_dir}")

	afterUpgrade := h.shellVar(envDirVar)
	if afterUpgrade != root {
		t.Errorf("the exported data root moved on upgrade: %q -> %q", root, afterUpgrade)
	}
	if _, err := os.Stat(filepath.Join(afterUpgrade, "versions", "node", "v22.0.0", "bin", "node")); err != nil {
		t.Errorf("the user's data under the exported root did not survive the upgrade: %v", err)
	}

	// Reclaiming the superseded version is what actually deletes the old directory, so
	// the assertion is only meaningful after it has run.
	if err := h.mgr.RemoveVersion(lifecycleCtx(), h.tool, lifecycleV1); err != nil {
		t.Fatalf("RemoveVersion(%s) error = %v", lifecycleV1, err)
	}

	afterReclaim := h.shellVar(envDirVar)
	if afterReclaim == "" {
		t.Fatal("the user's shell lost the exported data root after reclamation")
	}
	if _, err := os.Stat(filepath.Join(afterReclaim, "versions", "node", "v22.0.0", "bin", "node")); err != nil {
		t.Errorf("reclaiming the superseded version deleted the user's data: %v", err)
	}
}

// initCacheFor reads the init cache a shell of the given name would source. An
// absent cache reads as empty, which is what a shell with no fragments gets.
func (h *shellDHarness) initCacheFor(shell string) string {
	h.t.Helper()

	data, err := os.ReadFile(filepath.Join(h.home, "share", "shell.d", ".init-cache."+shell))
	if err != nil {
		if os.IsNotExist(err) {
			return ""
		}
		h.t.Fatalf("reading the %s init cache: %v", shell, err)
	}
	return string(data)
}

// TestShellDLifecycle_UpdateAllDropsAShell is issue #2470's scenario, run
// through the sequence `tsuku update --all` performs per tool. Only recipe
// resolution and download are substituted; everything the update does to
// $TSUKU_HOME is the production path.
//
// Before this change `runUpdateAll` ran no part of the pass, so none of the
// warnings below were emitted on that path.
//
// The two disk assertions are the reachability finding the issue predates. Its
// acceptance criterion asks for the dropped shell's fragment to be gone right
// after the update. It cannot be: the replaced version is still installed as the
// rollback target and still records that path, so ExecuteStaleCleanup's
// retained-path guard exempts it. What the user actually gets is that the
// fragment stops being sourced immediately and goes when the version is
// reclaimed -- which is what a rollback needs and what this asserts.
func TestShellDLifecycle_UpdateAllDropsAShell(t *testing.T) {
	h := newShellDHarness(t)

	h.installVersionShells(lifecycleV1, []string{"bash", "zsh"})

	droppedFragment := filepath.Join(h.home, "share", "shell.d", h.tool+"@"+lifecycleV1+".zsh")
	if _, err := os.Stat(droppedFragment); err != nil {
		t.Fatalf("the scenario needs %s's zsh fragment on disk to start with: %v", lifecycleV1, err)
	}
	if !strings.Contains(h.initCacheFor("zsh"), initVar(lifecycleV1)) {
		t.Fatalf("the scenario needs %s's init script in the zsh cache to start with", lifecycleV1)
	}

	var warns []string
	newVersion, err := updateInstalledTool(h.mgr, h.tool, collectWarns(&warns), func() error {
		h.installVersionShells(lifecycleV2, []string{"bash"})
		return nil
	})
	if err != nil {
		t.Fatalf("updateInstalledTool() error = %v", err)
	}
	if newVersion != lifecycleV2 {
		t.Fatalf("updateInstalledTool() reported version %q active, want %q", newVersion, lifecycleV2)
	}

	// The tool rewrote its bash init between versions, which is the whole point
	// of the warning: it is the only notice a user gets that the script their
	// shell runs at every start is not the one it ran yesterday.
	if len(warns) == 0 {
		t.Error("updating through the --all path announced no shell init change")
	}
	for _, w := range warns {
		if !strings.Contains(w, "shell init changed for "+h.tool) {
			t.Errorf("unexpected warning %q", w)
		}
	}

	// A real bash shell gets the new version and nothing of the old one.
	h.assertShellSees(lifecycleV2, lifecycleV1)

	// zsh has no fragment from the new version, and must not still be sourcing
	// the old one. This is the "orphan keeps being sourced" half of the issue.
	if cache := h.initCacheFor("zsh"); strings.Contains(cache, initVar(lifecycleV1)) {
		t.Errorf("the dropped shell's cache still sources %s's init script:\n%s", lifecycleV1, cache)
	}

	// The file itself stays while the version that wrote it is the rollback
	// target. Deleting it here is what PR #2465's guard exists to prevent.
	if _, err := os.Stat(droppedFragment); err != nil {
		t.Errorf("the rollback target's zsh fragment was deleted: %v", err)
	}

	// Reclaiming the superseded version is what finally takes it.
	if err := h.mgr.RemoveVersion(lifecycleCtx(), h.tool, lifecycleV1); err != nil {
		t.Fatalf("RemoveVersion(%s) error = %v", lifecycleV1, err)
	}
	h.assertNoFragmentFor(lifecycleV1)
	h.assertShellSees(lifecycleV2)
	h.assertDoctorClean()
}
