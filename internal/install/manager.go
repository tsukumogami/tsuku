package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/progress"
)

// Manager handles tool installation to ~/.tsuku
type Manager struct {
	config   *config.Config
	state    *StateManager
	reporter progress.Reporter
	bus      *installevents.Bus // may be nil; nil-safe Publish is a no-op
}

// SetReporter sets the progress reporter used for status and log output during
// installation. If not called, Manager silently discards all output.
func (m *Manager) SetReporter(r progress.Reporter) {
	m.reporter = r
}

// getReporter returns the stored reporter, falling back to NoopReporter when
// none has been set.
func (m *Manager) getReporter() progress.Reporter {
	if m.reporter != nil {
		return m.reporter
	}
	return progress.NoopReporter{}
}

// Option configures a Manager at construction time.
type Option func(*Manager)

// WithEventBus wires the install lifecycle event bus into the Manager.
// When set, Install / Rollback / Remove* publish events on success and
// failure. A Manager constructed without WithEventBus has a nil bus,
// and Publish on nil is a no-op — production code paths always wire
// the bus; tests pass nil for unit cases that don't care about events.
func WithEventBus(bus *installevents.Bus) Option {
	return func(m *Manager) { m.bus = bus }
}

// New creates a new install manager. Pass install.WithEventBus(bus) to
// enable lifecycle event publishing.
func New(cfg *config.Config, opts ...Option) *Manager {
	m := &Manager{
		config: cfg,
		state:  NewStateManager(cfg),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// InstallOptions controls how a tool is installed
type InstallOptions struct {
	CreateSymlinks      bool              // Whether to create symlinks in current/
	IsHidden            bool              // Mark as hidden execution dependency
	Binaries            []string          // List of binary names this tool provides
	RuntimeDependencies map[string]string // Runtime deps: name -> version (for wrapper scripts)
	RequestedVersion    string            // What user originally requested ("17", "@lts", "")
	Plan                *Plan             // Installation plan to store (if generated)
	AppPath             string            // Installed .app bundle, for app_bundle recipes (macOS)
	ApplicationSymlink  string            // ~/Applications symlink to AppPath, if one was created
	DesktopFiles        []string          // Desktop entry and icon a desktop_entry step wrote (Linux)
}

// DefaultInstallOptions returns the default installation options
func DefaultInstallOptions() InstallOptions {
	return InstallOptions{
		CreateSymlinks: true,
		IsHidden:       false,
	}
}

// Install copies a tool from the work directory to the permanent location
// and creates a symlink in current/. The Source that tags the event
// published on success or failure is read from ctx via
// installevents.SourceFromContext; callers must wrap ctx with
// installevents.WithSource before invoking the install pipeline.
func (m *Manager) Install(ctx context.Context, name, version, workDir string) error {
	opts := DefaultInstallOptions()
	return m.InstallWithOptions(ctx, name, version, workDir, opts)
}

// InstallWithOptions copies a tool from the work directory to the permanent location
// with custom options for symlink creation and visibility.
//
// Installation is atomic: files are first copied to a staging directory, then
// atomically renamed to the final location. This ensures the tool directory is
// either fully installed or not present at all - never partially installed.
//
// Publishes a lifecycle event on return:
//   - prior ActiveVersion == "" and err == nil -> Installed
//   - prior ActiveVersion != "" and err == nil -> Updated
//   - prior ActiveVersion == "" and err != nil -> InstallFailed
//   - prior ActiveVersion != "" and err != nil -> UpdateFailed (with ActiveAfter
//     set to the prior version, since state.UpdateTool uses atomic rename
//     and state is unchanged on error)
//
// An error whose event was published is returned as an
// installevents.PublishedError, so callers don't publish it a second time.
//
// Publish-after-state invariant: the publish runs from a deferred closure that
// reads the named return error AFTER the state-mutating block completes, so
// any subscriber observing state inside Handle sees the post-write value.
func (m *Manager) InstallWithOptions(ctx context.Context, name, version, workDir string, opts InstallOptions) (err error) {
	// Honor ctx cancellation before any state-touching work begins.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Snapshot the prior ActiveVersion so the publish closure can pick
	// between Installed/Updated and InstallFailed/UpdateFailed. Failure
	// to read state means we publish as if no prior version existed,
	// which matches today's observable behavior for a fresh-install
	// failure on a broken state file.
	var priorActiveVersion string
	if prior, _ := m.state.GetToolState(name); prior != nil {
		priorActiveVersion = prior.ActiveVersion
	}

	// publish-after-state: this defer runs after the body returns and
	// after state.UpdateTool has either committed (success) or returned
	// an error (state untouched per atomic rename). Source is read from
	// ctx at publish time -- callers must set it via WithSource before
	// invoking; an empty Source causes the bus to drop the event with a
	// diagnostic log line.
	src := installevents.SourceFromContext(ctx)
	defer func() {
		m.publishInstallOutcome(name, version, priorActiveVersion, src, err)
		if err != nil && m.bus != nil {
			err = &installevents.PublishedError{Tool: name, Err: err}
		}
	}()

	// Ensure directories exist
	if err := m.config.EnsureDirectories(); err != nil {
		return err
	}

	// Ensure $TSUKU_HOME/env exists with correct PATH configuration.
	// Non-fatal: the env file is a convenience for shell setup, not
	// critical to tool installation itself.
	if err := m.config.EnsureEnvFile(); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not create env file: %v\n", err)
	}

	toolDir := m.config.ToolDir(name, version)
	stagingDir := m.stagingDir(name, version)

	// Clean up any stale staging directory from a previous failed installation
	if err := os.RemoveAll(stagingDir); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to clean up stale staging directory: %w", err)
	}

	// Create staging directory
	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		return fmt.Errorf("failed to create staging directory: %w", err)
	}

	// Copy from work directory to staging directory
	// Copy the entire .install directory to preserve full structure (bin/, lib/, share/, etc.)
	srcInstallDir := filepath.Join(workDir, ".install")

	if err := copyDir(srcInstallDir, stagingDir); err != nil {
		// Clean up staging directory on copy failure
		os.RemoveAll(stagingDir)
		return fmt.Errorf("failed to copy installation: %w", err)
	}

	// Fix pipx shebangs in staging directory (before atomic rename)
	// This ensures Python script shebangs point to the venv's python in the final path
	// Note: We fix shebangs with the final toolDir path since that's where files will end up
	_ = fixPipxShebangs(stagingDir, m.config.ToolsDir) // Ignore errors - not all tools use pipx

	// If the final directory already exists (e.g., reinstalling same version),
	// remove it before the atomic rename
	if err := os.RemoveAll(toolDir); err != nil && !os.IsNotExist(err) {
		os.RemoveAll(stagingDir)
		return fmt.Errorf("failed to remove existing installation: %w", err)
	}

	// Final cancellation check immediately before the atomic-rename
	// window. After this point the on-disk state has changed and the
	// caller will see the post-rename outcome regardless of cancellation.
	if err := ctx.Err(); err != nil {
		os.RemoveAll(stagingDir)
		return err
	}

	// Atomically rename staging directory to final location
	// This is the critical atomic operation that ensures consistency
	if err := os.Rename(stagingDir, toolDir); err != nil {
		os.RemoveAll(stagingDir)
		return fmt.Errorf("failed to finalize installation: %w", err)
	}

	// Create symlink or wrapper in current/ (unless hidden)
	// If symlink creation fails, we need to rollback by removing the tool directory
	if opts.CreateSymlinks {
		var symlinkErr error
		if len(opts.RuntimeDependencies) > 0 {
			// Tool has runtime deps - create wrapper scripts
			symlinkErr = m.createWrappersForBinaries(ctx, name, version, opts.Binaries, opts.RuntimeDependencies)
		} else {
			// No runtime deps - use symlinks (faster)
			symlinkErr = m.createSymlinksForBinaries(ctx, name, version, opts.Binaries)
		}

		// If symlink/wrapper creation failed, rollback the installation
		if symlinkErr != nil {
			os.RemoveAll(toolDir)
			if len(opts.RuntimeDependencies) > 0 {
				return fmt.Errorf("failed to create wrappers: %w", symlinkErr)
			}
			return fmt.Errorf("failed to create symlinks: %w", symlinkErr)
		}
	}

	// Compute binary checksums for integrity verification (Layer 3)
	var binaryChecksums map[string]string
	if len(opts.Binaries) > 0 {
		var checksumErr error
		binaryChecksums, checksumErr = ComputeBinaryChecksums(toolDir, opts.Binaries)
		if checksumErr != nil {
			// Log warning but don't fail installation - checksums are for verification, not blocking
			m.getReporter().Warn("could not compute binary checksums: %v", checksumErr)
		}
	}

	// Update state with multi-version support
	// Note: IsExplicit and RequiredBy are handled by the caller (main.go)
	err = m.state.UpdateTool(name, func(ts *ToolState) {
		// Initialize Versions map if needed
		if ts.Versions == nil {
			ts.Versions = make(map[string]VersionState)
		}

		// Snapshot PreviousVersion before changing ActiveVersion.
		// Only set when the active version is non-empty and actually changing.
		if ts.ActiveVersion != "" && ts.ActiveVersion != version {
			ts.PreviousVersion = ts.ActiveVersion
		}

		// Add this version to the map (preserves existing versions)
		ts.Versions[version] = VersionState{
			Requested:       opts.RequestedVersion,
			Binaries:        opts.Binaries,
			BinaryChecksums: binaryChecksums,
			InstalledAt:     time.Now(),
			Plan:            opts.Plan,

			AppPath:            opts.AppPath,
			ApplicationSymlink: opts.ApplicationSymlink,
			DesktopFiles:       opts.DesktopFiles,
		}

		// Set as active version
		ts.ActiveVersion = version

		// Keep legacy fields for backward compatibility
		ts.Version = version
		ts.Binaries = opts.Binaries

		if opts.IsHidden {
			ts.IsHidden = true
			ts.IsExecutionDependency = true
		} else {
			// A visible install is the user asking for the tool by name. If it
			// was only here as somebody's hidden dependency, it is not any
			// more -- leaving the flag set would keep it out of `tsuku list`
			// and out of update checks for a tool the user just installed.
			ts.IsHidden = false
		}
	})
	if err != nil {
		return fmt.Errorf("failed to update state: %w", err)
	}

	// The active version just changed, so a fragment recorded by the version
	// that was active a moment ago no longer belongs in the cache. The
	// post-install phase has not run yet -- it is the caller that records this
	// version's own fragments and rebuilds again once it has.
	m.rebuildShellCachesForTool(name, nil)

	return nil
}

// GetState returns the state manager
func (m *Manager) GetState() *StateManager {
	return m.state
}

// publishInstallOutcome publishes the install lifecycle event for a
// completed InstallWithOptions call. err is the function's return
// value; priorActiveVersion is the ActiveVersion observed before the
// install ran.
//
// Selection rules:
//   - err == nil and priorActiveVersion == ""    -> Installed
//   - err == nil and priorActiveVersion != ""    -> Updated
//   - err != nil and priorActiveVersion == ""    -> InstallFailed
//   - err != nil and priorActiveVersion != ""    -> UpdateFailed
//
// On UpdateFailed, ActiveAfter equals priorActiveVersion because
// state.UpdateTool uses an atomic rename — a failed install leaves
// state pointing at the prior version, no explicit rollback needed.
func (m *Manager) publishInstallOutcome(name, version, priorActiveVersion string, source installevents.Source, err error) {
	if m.bus == nil {
		return
	}
	now := time.Now()
	if err == nil {
		if priorActiveVersion == "" {
			m.bus.Publish(installevents.Installed{
				Tool:      name,
				Version:   version,
				Source:    source,
				Timestamp: now,
			})
		} else {
			m.bus.Publish(installevents.Updated{
				Tool:        name,
				FromVersion: priorActiveVersion,
				ToVersion:   version,
				Source:      source,
				Timestamp:   now,
			})
		}
		return
	}
	if priorActiveVersion == "" {
		m.bus.Publish(installevents.InstallFailed{
			Tool:             name,
			AttemptedVersion: version,
			Err:              err,
			Source:           source,
			Timestamp:        now,
		})
		return
	}
	m.bus.Publish(installevents.UpdateFailed{
		Tool:             name,
		AttemptedVersion: version,
		FromVersion:      priorActiveVersion,
		ActiveAfter:      priorActiveVersion, // atomic rename leaves state untouched on error
		Err:              err,
		Source:           source,
		Timestamp:        now,
	})
}

// Rollback reverts a tool to a prior installed version and publishes
// either RolledBack (success) or RollbackFailed (failure). Unlike
// Activate, Rollback is a user-visible lifecycle operation; explicit
// `tsuku rollback` calls this method. Going back after a failed
// verification does NOT call Rollback: ToolSnapshot.StepBack also undoes
// what the update recorded, and it is reported via
// UpdateFailed.ActiveAfter.
//
// Publish-after-state invariant: the publish is the last line before
// return; the Activate call has either committed state or returned an
// error before the publish fires. Source is read from ctx; callers must
// wrap ctx with installevents.WithSource before invoking.
func (m *Manager) Rollback(ctx context.Context, name, toVersion string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	fromVersion := ""
	if prior, _ := m.state.GetToolState(name); prior != nil {
		fromVersion = prior.ActiveVersion
	}

	src := installevents.SourceFromContext(ctx)
	if err := m.Activate(ctx, name, toVersion); err != nil {
		if m.bus != nil {
			m.bus.Publish(installevents.RollbackFailed{
				Tool:             name,
				AttemptedVersion: toVersion,
				FromVersion:      fromVersion,
				Err:              err,
				Source:           src,
				Timestamp:        time.Now(),
			})
		}
		return err
	}
	if m.bus != nil {
		m.bus.Publish(installevents.RolledBack{
			Tool:        name,
			FromVersion: fromVersion,
			ToVersion:   toVersion,
			Source:      src,
			Timestamp:   time.Now(),
		})
	}
	return nil
}

// stagingDir returns the path to the staging directory for atomic installation.
// The staging directory is in the same parent as the final tool directory to ensure
// os.Rename() works atomically (same filesystem requirement).
func (m *Manager) stagingDir(name, version string) string {
	return filepath.Join(m.config.ToolsDir, fmt.Sprintf(".%s-%s.staging", name, version))
}

// IsVersionInstalled checks if a specific version of a tool is installed.
func (m *Manager) IsVersionInstalled(name, version string) bool {
	toolState, err := m.state.GetToolState(name)
	if err != nil || toolState == nil {
		return false
	}
	_, exists := toolState.Versions[version]
	return exists
}

// ErrVersionNotInstalled indicates the requested version is not installed.
var ErrVersionNotInstalled = errors.New("version not installed")

// Activate switches the active version of a tool.
// It updates symlinks and the active_version in state.json.
func (m *Manager) Activate(ctx context.Context, name, version string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// Validate version string to prevent path traversal attacks
	if err := ValidateVersionString(version); err != nil {
		return fmt.Errorf("invalid version: %w", err)
	}

	// Load tool state
	toolState, err := m.state.GetToolState(name)
	if err != nil {
		return fmt.Errorf("failed to load state: %w", err)
	}
	if toolState == nil {
		return fmt.Errorf("tool %q is not installed", name)
	}

	// Check if version is installed
	versionState, exists := toolState.Versions[version]
	if !exists {
		return m.versionNotInstalledError(name, version, toolState)
	}

	// Check if already active
	if toolState.ActiveVersion == version {
		return nil // Already active, nothing to do
	}

	// Verify tool directory exists
	toolDir := m.config.ToolDir(name, version)
	if _, err := os.Stat(toolDir); os.IsNotExist(err) {
		return fmt.Errorf("version %s installed in state but directory missing: %s", version, toolDir)
	}

	// Create symlinks for all binaries
	binaries := versionState.Binaries
	if len(binaries) == 0 {
		// Fallback: use bin/<name> as binary path (legacy behavior)
		binaries = []string{filepath.Join("bin", name)}
	}

	if err := m.createSymlinksForBinaries(ctx, name, version, binaries); err != nil {
		return fmt.Errorf("failed to update symlinks: %w", err)
	}

	// Update state.json with new active version and snapshot PreviousVersion
	err = m.state.UpdateTool(name, func(ts *ToolState) {
		if ts.ActiveVersion != "" && ts.ActiveVersion != version {
			ts.PreviousVersion = ts.ActiveVersion
		}
		ts.ActiveVersion = version
	})
	if err != nil {
		return fmt.Errorf("failed to update state: %w", err)
	}

	// Switching the active version switches which shell.d fragment belongs in
	// the cache. The hook lives here rather than in cmd/tsuku so that it covers
	// `tsuku rollback` too, which delegates to Activate.
	m.rebuildShellCachesForTool(name, nil)

	return nil
}

// versionNotInstalledError returns a formatted error with available versions.
func (m *Manager) versionNotInstalledError(name, requested string, state *ToolState) error {
	var installed []string
	for v := range state.Versions {
		installed = append(installed, v)
	}
	sort.Strings(installed)

	if len(installed) == 0 {
		return fmt.Errorf("%w: tool %q has no installed versions", ErrVersionNotInstalled, name)
	}

	return fmt.Errorf("%w: version %q not installed for %s\nInstalled versions: %s",
		ErrVersionNotInstalled, requested, name, strings.Join(installed, ", "))
}

// createSymlink creates or updates the symlink in current/ to point to the latest version
// This assumes the binary name matches the tool name and lives in bin/ (legacy behavior).
// ctx is accepted for future cancellation hooks; current callers honor cancellation at higher layers.
func (m *Manager) createSymlink(ctx context.Context, name, version string) error {
	return m.createBinarySymlink(ctx, name, version, filepath.Join("bin", name))
}

// createBinarySymlink creates a symlink for a specific binary atomically.
// The atomic update prevents race conditions during version switching.
// ctx is accepted for future cancellation hooks.
func (m *Manager) createBinarySymlink(ctx context.Context, toolName, version, binaryPath string) error {
	_ = ctx
	// For directory-mode installs, binaryPath is relative to tool root (e.g., "cargo/bin/cargo", "zig")
	// Extract basename for the symlink name in current/ (e.g., "cargo", "zig")
	binaryName := filepath.Base(binaryPath)
	symlinkPath := m.config.CurrentSymlink(binaryName)

	// Target is relative to tool directory (not bin/), since binaryPath is already relative
	targetPath := filepath.Join(m.config.ToolDir(toolName, version), binaryPath)

	// Validate target is within tools directory to prevent path traversal attacks
	if err := ValidateSymlinkTarget(targetPath, m.config.ToolsDir); err != nil {
		return fmt.Errorf("invalid symlink target: %w", err)
	}

	defer m.lockCurrentDir()()

	// Create or replace symlink atomically
	if err := AtomicSymlink(targetPath, symlinkPath); err != nil {
		return fmt.Errorf("failed to create symlink: %w", err)
	}

	return nil
}

// createSymlinksForBinaries creates symlinks for all binaries provided by a tool.
// ctx is accepted for future cancellation hooks.
func (m *Manager) createSymlinksForBinaries(ctx context.Context, toolName, version string, binaries []string) error {
	if len(binaries) == 0 {
		// Fallback to old behavior if no binaries specified
		return m.createSymlink(ctx, toolName, version)
	}

	for _, binary := range binaries {
		if err := m.createBinarySymlink(ctx, toolName, version, binary); err != nil {
			return fmt.Errorf("failed to create symlink for %s: %w", binary, err)
		}
	}

	return nil
}

// createWrappersForBinaries creates wrapper scripts for all binaries provided by a tool.
// Wrapper scripts prepend runtime dependency bin directories to PATH before exec'ing the real binary.
// ctx is accepted for future cancellation hooks.
//
// A binary that isn't in the tool's directory gets the plain link it would have
// without runtime dependencies. The system's package manager installs such a
// program, and a shell passes over a link that leads nowhere and finds it. A
// wrapper would be found first and fail.
func (m *Manager) createWrappersForBinaries(ctx context.Context, toolName, version string, binaries []string, runtimeDeps map[string]string) error {
	if len(binaries) == 0 {
		// Fallback: create wrapper for tool with same name as binary
		binaries = []string{filepath.Join("bin", toolName)}
	}

	for _, binary := range binaries {
		if _, err := os.Stat(filepath.Join(m.config.ToolDir(toolName, version), binary)); os.IsNotExist(err) {
			if err := m.createBinarySymlink(ctx, toolName, version, binary); err != nil {
				return fmt.Errorf("failed to create symlink for %s: %w", binary, err)
			}
			continue
		}
		if err := m.createBinaryWrapper(ctx, toolName, version, binary, runtimeDeps); err != nil {
			return fmt.Errorf("failed to create wrapper for %s: %w", binary, err)
		}
	}

	return nil
}

// createBinaryWrapper creates a wrapper script for a specific binary.
// The wrapper prepends runtime dependency paths to PATH and exec's the real binary.
// ctx is accepted for future cancellation hooks.
func (m *Manager) createBinaryWrapper(ctx context.Context, toolName, version, binaryPath string, runtimeDeps map[string]string) error {
	_ = ctx
	// Validate binaryPath
	if binaryPath == "" || binaryPath == "." || binaryPath == ".." {
		return fmt.Errorf("invalid binary path: %q", binaryPath)
	}

	binaryName := filepath.Base(binaryPath)
	wrapperPath := m.config.CurrentSymlink(binaryName)

	// Build the target path (absolute)
	targetPath := filepath.Join(m.config.ToolDir(toolName, version), binaryPath)

	// Validate target path doesn't contain shell metacharacters
	if err := validateShellSafePath(targetPath); err != nil {
		return fmt.Errorf("invalid target path: %w", err)
	}

	// Build PATH and library path additions from runtime deps in deterministic order
	// Sort by dependency name to ensure reproducible wrapper content
	depNames := make([]string, 0, len(runtimeDeps))
	for depName := range runtimeDeps {
		depNames = append(depNames, depName)
	}
	sort.Strings(depNames)

	var pathAdditions []string
	for _, depName := range depNames {
		depVersion := runtimeDeps[depName]

		// Skip library deps for PATH (they don't have user-facing binaries)
		libDir := m.config.LibDir(depName, depVersion)
		if info, err := os.Stat(libDir); err == nil && info.IsDir() {
			continue
		}

		// It's a tool dependency — add its bin dir to PATH
		depBinDir := m.config.ToolBinDir(depName, depVersion)
		if err := validateShellSafePath(depBinDir); err != nil {
			return fmt.Errorf("invalid dependency path for %s: %w", depName, err)
		}
		pathAdditions = append(pathAdditions, depBinDir)
	}

	// Collect library paths for DYLD_LIBRARY_PATH/LD_LIBRARY_PATH.
	// Include all installed library lib/ directories to cover transitive
	// dependencies (e.g., fontconfig -> freetype -> libpng). The dynamic
	// linker needs all shared libraries in the chain to be discoverable.
	libPathAdditions := m.collectLibraryPaths(ctx)

	// Generate wrapper script content
	content := generateWrapperScript(targetPath, pathAdditions, libPathAdditions)

	// Use atomic write: write to temp file then rename
	// This prevents TOCTOU race conditions and ensures atomicity
	tmpPath := wrapperPath + ".tmp"

	defer m.lockCurrentDir()()

	// Write to temporary file
	if err := os.WriteFile(tmpPath, []byte(content), 0755); err != nil {
		return fmt.Errorf("failed to write wrapper script: %w", err)
	}

	// Atomic rename (replaces existing file atomically on Unix)
	if err := os.Rename(tmpPath, wrapperPath); err != nil {
		os.Remove(tmpPath) // Clean up temp file
		return fmt.Errorf("failed to install wrapper script: %w", err)
	}

	return nil
}

// collectLibraryPaths scans $TSUKU_HOME/libs/ for installed libraries and returns
// their lib/ subdirectory paths. This covers both direct and transitive library
// dependencies, since the dynamic linker needs all shared libraries in the chain.
// ctx is accepted for future cancellation hooks.
func (m *Manager) collectLibraryPaths(ctx context.Context) []string {
	_ = ctx

	// The shell-safety filter stays here rather than moving into LibraryPaths.
	// These paths are interpolated into a generated /bin/sh wrapper, so a path
	// carrying a quote or a `$` would break or subvert that script. That is a
	// property of this consumer, not of where libraries live: the verification
	// helper passes the same paths to execve as an environment value, where no
	// shell ever sees them, and silently dropping a directory there would
	// weaken a verdict rather than protect a script.
	all := LibraryPaths(m.config.LibsDir)
	safe := make([]string, 0, len(all))
	for _, p := range all {
		if validateShellSafePath(p) == nil {
			safe = append(safe, p)
		}
	}
	return safe
}

// LibraryPaths returns the lib/ subdirectory of every library installed under
// libsDir, sorted, for use as a dynamic linker search path.
//
// It is exported because more than one caller needs the same answer and they
// must not diverge: the wrapper scripts this package generates, and the dlopen
// verification helper in internal/verify, which runs a library against the same
// linker. When that helper computed its own path it used libsDir itself, where
// no .so file lives -- libraries are a level deeper -- so the system copy won
// and verification failed (tsukumogami/tsuku#1090).
func LibraryPaths(libsDir string) []string {
	entries, err := os.ReadDir(libsDir)
	if err != nil {
		return nil
	}

	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		// Skip tsuku's own bookkeeping directories. The dot-prefixed entries
		// under libs are a library install's work directories: a staging tree
		// still being written, or a superseded tree kept until the swap
		// finishes. Neither belongs on a tool's library search path, and a
		// superseded one least of all -- it is a complete copy of an older
		// library, so admitting it would put two versions on the same path.
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		libLibDir := filepath.Join(libsDir, entry.Name(), "lib")
		if info, err := os.Stat(libLibDir); err == nil && info.IsDir() {
			paths = append(paths, libLibDir)
		}
	}
	sort.Strings(paths) // Deterministic order
	return paths
}

// validateShellSafePath checks that a path doesn't contain characters that could
// cause shell injection or break the wrapper script.
func validateShellSafePath(path string) error {
	// Reject paths containing characters that could break shell quoting or enable injection
	dangerous := "\n\r\"'`$\\;"
	for _, char := range dangerous {
		if strings.ContainsRune(path, char) {
			return fmt.Errorf("path contains dangerous character %q: %s", char, path)
		}
	}
	return nil
}

// libraryPathVar returns the name of the dynamic linker's search path variable.
func libraryPathVar(goos string) string {
	if goos == "darwin" {
		return "DYLD_LIBRARY_PATH"
	}
	return "LD_LIBRARY_PATH"
}

// dropEmptyEntries returns shell code that removes empty entries from the
// variable's list. The old value can hold them, for example when it was set by
// a wrapper that an earlier version wrote. A "." entry is kept.
//
// The code expects the list to start with a real entry. glibc separates
// entries with ";" as well as ":" (see ld.so(8)).
func dropEmptyEntries(goos, name string) string {
	sep := `[:]`
	if goos != "darwin" {
		sep = `[:\;]`
	}
	return strings.NewReplacer("VAR", name, "SEP", sep).Replace(`while :; do
  case "$VAR" in
    *SEPSEP*) VAR="${VAR%%SEPSEP*}:${VAR#*SEPSEP}" ;;
    *SEP) VAR="${VAR%?}" ;;
    *) break ;;
  esac
done
`)
}

// generateWrapperScript creates the content of a wrapper script.
// The script prepends dependency paths to PATH, sets library paths for dynamic
// linking, and exec's the target binary.
func generateWrapperScript(targetPath string, pathAdditions []string, libPathAdditions []string) string {
	return wrapperScriptFor(runtime.GOOS, targetPath, pathAdditions, libPathAdditions)
}

// wrapperScriptFor is generateWrapperScript for a named operating system.
func wrapperScriptFor(goos, targetPath string, pathAdditions, libPathAdditions []string) string {
	var sb strings.Builder
	sb.WriteString("#!/bin/sh\n")

	// Only add PATH line if there are additions
	if len(pathAdditions) > 0 {
		sb.WriteString("PATH=\"")
		for i, p := range pathAdditions {
			if i > 0 {
				sb.WriteString(":")
			}
			sb.WriteString(p)
		}
		sb.WriteString("${PATH:+:$PATH}\"\n")
	}

	// Add library path for dynamic linker. The old value is added only when it
	// is set and not empty: glibc reads an empty entry as the current directory.
	if len(libPathAdditions) > 0 {
		name := libraryPathVar(goos)
		fmt.Fprintf(&sb, "%s=\"%s${%s:+:$%s}\"\n", name, strings.Join(libPathAdditions, ":"), name, name)
		sb.WriteString(dropEmptyEntries(goos, name))
		fmt.Fprintf(&sb, "export %s\n", name)
	}

	sb.WriteString("exec \"")
	sb.WriteString(targetPath)
	sb.WriteString("\" \"$@\"\n")

	return sb.String()
}

// copyDir recursively copies a directory
func copyDir(src, dst string) error {
	// Get source directory info
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	// Create destination directory
	if err := os.MkdirAll(dst, srcInfo.Mode()); err != nil {
		return err
	}

	// Read directory contents
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		// Check if it's a symlink
		info, err := entry.Info()
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			// Preserve symlink
			if err := copySymlink(srcPath, dstPath); err != nil {
				return err
			}
		} else if entry.IsDir() {
			// Recursively copy subdirectory
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			// Copy file
			if err := copyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// copySymlink copies a symlink from src to dst, preserving the link target
func copySymlink(src, dst string) error {
	// Read the symlink target
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}

	// Remove destination if it already exists
	os.Remove(dst)

	// Create the symlink
	return os.Symlink(target, dst)
}

// copyFile copies a single file
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return err
	}

	dstFile, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, srcInfo.Mode())
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	return nil
}

// fixPipxShebangs fixes Python script shebangs in pipx venvs after installation.
// pipx creates scripts with shebangs pointing to absolute paths in temp directories.
// We need to rewrite them to point to the venv's python in the final installation path.
func fixPipxShebangs(toolDir, toolsDir string) error {
	// Check if there's a venvs/ directory (indicates pipx installation)
	venvsDir := filepath.Join(toolDir, "venvs")
	if _, err := os.Stat(venvsDir); os.IsNotExist(err) {
		// Not a pipx installation, nothing to do
		return nil
	}

	// Read all venv directories
	entries, err := os.ReadDir(venvsDir)
	if err != nil {
		return fmt.Errorf("failed to read venvs directory: %w", err)
	}

	// For each venv, fix shebangs in bin/
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		packageName := entry.Name()
		venvBinDir := filepath.Join(venvsDir, packageName, "bin")

		// Fix python3 symlink in venv to point to python-standalone with correct relative path
		// The symlink may be broken because it was created from the temp directory
		python3Link := filepath.Join(venvBinDir, "python3")
		if info, err := os.Lstat(python3Link); err == nil && info.Mode()&os.ModeSymlink != 0 {
			// Remove the potentially broken symlink
			os.Remove(python3Link)

			// Find python-standalone
			pythonPath := findPythonStandalone(toolsDir)
			if pythonPath != "" {
				// Create correct relative symlink from venv's bin/ to python-standalone
				relPath, err := filepath.Rel(venvBinDir, pythonPath)
				if err == nil {
					_ = os.Symlink(relPath, python3Link) // Ignore error if symlink fails
				}
			}
		}

		// Read all files in venv's bin/
		binEntries, err := os.ReadDir(venvBinDir)
		if err != nil {
			continue // Skip if bin/ doesn't exist
		}

		// Fix each executable script
		for _, binEntry := range binEntries {
			if binEntry.IsDir() {
				continue
			}

			scriptPath := filepath.Join(venvBinDir, binEntry.Name())
			if err := fixPythonShebang(scriptPath, toolDir, packageName); err != nil {
				// Silently skip non-Python scripts or files without shebangs
				continue
			}
		}
	}

	return nil
}

// findPythonStandalone finds the path to tsuku's python-standalone installation
func findPythonStandalone(toolsDir string) string {
	entries, err := os.ReadDir(toolsDir)
	if err != nil {
		return ""
	}

	// Find the latest python-standalone-* directory
	var pythonDirs []string
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "python-standalone-") {
			pythonDirs = append(pythonDirs, entry.Name())
		}
	}

	if len(pythonDirs) == 0 {
		return ""
	}

	// Sort to get the latest version (lexicographically)
	// Note: We should import "sort" package
	// For now, just use the first one found or implement simple max
	latestDir := pythonDirs[0]
	for _, dir := range pythonDirs {
		if dir > latestDir {
			latestDir = dir
		}
	}

	// Return path to python3
	pythonPath := filepath.Join(toolsDir, latestDir, "bin", "python3")
	if _, err := os.Stat(pythonPath); err == nil {
		return pythonPath
	}

	return ""
}

// fixPythonShebang rewrites a Python script's shebang to point to the venv's python in the final path
func fixPythonShebang(filePath, toolDir, packageName string) error {
	// Read the file
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}

	// Check if it has a shebang
	if !strings.HasPrefix(string(data), "#!") {
		return fmt.Errorf("no shebang")
	}

	// Get the first line (shebang)
	lines := strings.SplitN(string(data), "\n", 2)
	if len(lines) < 2 {
		return fmt.Errorf("invalid file format")
	}

	shebang := lines[0]
	rest := lines[1]

	// Only fix if the shebang points to a python interpreter
	// (contains "python" and points to either /tmp or an absolute path with python)
	if !strings.Contains(shebang, "python") {
		return fmt.Errorf("not a python script")
	}

	// Construct the new shebang pointing to the venv's python in the final location
	venvPythonPath := filepath.Join(toolDir, "venvs", packageName, "bin", "python3")
	newShebang := "#!" + venvPythonPath
	newContent := newShebang + "\n" + rest

	// Write back
	if err := os.WriteFile(filePath, []byte(newContent), 0755); err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}

	return nil
}
