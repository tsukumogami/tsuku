package actions

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/tsukumogami/tsuku/internal/progress"
)

// CargoBuildAction builds Rust crates with deterministic configuration.
// This is an ecosystem primitive that cannot be decomposed further.
// It achieves determinism through cargo's --locked --offline flags and environment variables.
type CargoBuildAction struct{ BaseAction }

// Dependencies returns rust as an install-time dependency.
func (CargoBuildAction) Dependencies() ActionDeps {
	return ActionDeps{InstallTime: []string{"rust"}}
}

// RequiresNetwork returns true because cargo_build fetches crates from crates.io.
func (CargoBuildAction) RequiresNetwork() bool { return true }

// Name returns the action name
func (a *CargoBuildAction) Name() string {
	return "cargo_build"
}

// Execute builds a Rust crate with deterministic configuration
//
// Parameters:
//   - source_dir (required): Directory containing Cargo.toml
//   - executables (required): List of executable names to verify and install
//   - target (optional): Build target triple (defaults to host)
//   - features (optional): Cargo features to enable
//   - locked (optional): Use Cargo.lock for reproducibility (default: true)
//   - offline (optional): Build without network access after pre-fetch (default: true)
//   - no_default_features (optional): Disable default features (default: false)
//   - all_features (optional): Enable all features (default: false)
//   - rust_version (optional): Required Rust compiler version (e.g., "1.76.0")
//
// Deterministic Configuration:
//   - SOURCE_DATE_EPOCH: Set to Unix epoch (0) for reproducible embedded timestamps
//   - CARGO_INCREMENTAL=0: Disable incremental compilation for deterministic builds
//   - --locked: Require Cargo.lock to exist and be up-to-date
//   - --offline: Prevent network access during build (after pre-fetch)
//
// Security:
//   - Pre-fetches dependencies with cargo fetch --locked
//   - Builds with --offline to prevent network access (MITM protection)
//   - Uses isolated CARGO_HOME per build
//
// Directory Structure Created:
//
//	<install_dir>/
//	  bin/<executable>     - Compiled binary
func (a *CargoBuildAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	// Check for lock_data mode (decomposed cargo_install)
	lockData, hasLockData := GetString(params, "lock_data")
	if hasLockData && lockData != "" {
		return a.executeLockDataMode(ctx, params)
	}

	// Fall back to source_dir mode
	// Get source directory (required)
	sourceDir, ok := GetString(params, "source_dir")
	if !ok || sourceDir == "" {
		return fmt.Errorf("cargo_build requires 'source_dir' parameter")
	}

	// Resolve source directory relative to work directory if not absolute
	if !filepath.IsAbs(sourceDir) {
		sourceDir = filepath.Join(ctx.WorkDir, sourceDir)
	}

	// Verify Cargo.toml exists
	cargoToml := filepath.Join(sourceDir, "Cargo.toml")
	if _, err := os.Stat(cargoToml); err != nil {
		return fmt.Errorf("Cargo.toml not found at %s: %w", cargoToml, err)
	}

	// Get executables list (required)
	executables, ok := GetStringSlice(params, "executables")
	if !ok || len(executables) == 0 {
		return fmt.Errorf("cargo_build action requires 'executables' parameter with at least one executable")
	}

	// SECURITY: Validate executable names to prevent path traversal
	for _, exe := range executables {
		if strings.Contains(exe, "/") || strings.Contains(exe, "\\") ||
			strings.Contains(exe, "..") || exe == "." || exe == "" {
			return fmt.Errorf("invalid executable name '%s': must not contain path separators", exe)
		}
	}

	// Get optional parameters
	target, _ := GetString(params, "target")
	features, _ := GetStringSlice(params, "features")
	rustVersion, _ := GetString(params, "rust_version")

	// Boolean parameters with defaults (using GetBool for consistency)
	locked := true // Default to locked builds for reproducibility
	if val, ok := GetBool(params, "locked"); ok {
		locked = val
	}

	offline := true // Default to offline builds for security (prevents MITM)
	if val, ok := GetBool(params, "offline"); ok {
		offline = val
	}

	noDefaultFeatures := false
	if val, ok := GetBool(params, "no_default_features"); ok {
		noDefaultFeatures = val
	}

	allFeatures := false
	if val, ok := GetBool(params, "all_features"); ok {
		allFeatures = val
	}

	// Get cargo path
	cargoPath, _ := GetString(params, "cargo_path")
	if cargoPath == "" {
		cargoPath = ResolveCargo()
		if cargoPath == "" {
			cargoPath = LookPathInDirs("cargo", nil)
		}
	}

	reporter := ctx.GetReporter()
	reporter.Log("   Source: %s", sourceDir)
	reporter.Log("   Executables: %v", executables)
	if target != "" {
		reporter.Log("   Target: %s", target)
	}
	if len(features) > 0 {
		reporter.Log("   Features: %v", features)
	}
	if noDefaultFeatures {
		reporter.Log("   No default features: true")
	}
	if allFeatures {
		reporter.Log("   All features: true")
	}
	reporter.Log("   Locked: %v", locked)
	reporter.Log("   Offline: %v", offline)
	reporter.Log("   Using cargo: %s", cargoPath)

	// Set up deterministic environment with isolated CARGO_HOME
	env := buildDeterministicCargoEnv(cargoPath, ctx.WorkDir, ctx)

	// Link shared cargo registry cache into CARGO_HOME when running inside
	// a sandbox container with the mount configured.
	if err := linkCargoRegistryCache(env); err != nil {
		return err
	}

	// Validate Rust version if specified
	if rustVersion != "" {
		if err := validateRustVersion(ctx, cargoPath, rustVersion, env, reporter); err != nil {
			return err
		}
	}

	// Verify Cargo.lock exists when locked build is requested
	if locked {
		cargoLock := filepath.Join(sourceDir, "Cargo.lock")
		if _, err := os.Stat(cargoLock); err != nil {
			return fmt.Errorf("locked build requested but Cargo.lock not found in %s", sourceDir)
		}
	}

	// SECURITY: Validate target triple before any command execution
	if target != "" && !isValidTargetTriple(target) {
		return fmt.Errorf("invalid target triple '%s'", target)
	}

	// SECURITY: Validate feature names before any command execution
	for _, feature := range features {
		if !isValidFeatureName(feature) {
			return fmt.Errorf("invalid feature name '%s'", feature)
		}
	}

	// Pre-fetch dependencies if offline build is requested
	// This populates CARGO_HOME/registry with all required crates
	if offline && locked {
		reporter.Log("   Pre-fetching dependencies...")
		fetchArgs := []string{"fetch", "--locked", "--manifest-path", filepath.Join(sourceDir, "Cargo.toml")}
		if target != "" {
			fetchArgs = append(fetchArgs, "--target", target)
		}

		fetchCmd := exec.CommandContext(ctx.Context, cargoPath, fetchArgs...)
		fetchCmd.Dir = sourceDir
		fetchCmd.Env = env
		fetchOutput, err := fetchCmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("cargo fetch failed: %w\nOutput: %s", err, string(fetchOutput))
		}
	}

	// Build arguments
	args := []string{"build", "--release"}

	if locked {
		args = append(args, "--locked")
	}

	if offline {
		args = append(args, "--offline")
	}

	if target != "" {
		args = append(args, "--target", target)
	}

	// Feature flags
	if noDefaultFeatures {
		args = append(args, "--no-default-features")
	}
	if allFeatures {
		args = append(args, "--all-features")
	}
	for _, feature := range features {
		args = append(args, "--features", feature)
	}

	reporter.Log("   Building: cargo %s", strings.Join(args, " "))

	// Create bin directory in install dir
	binDir := filepath.Join(ctx.InstallDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create bin directory: %w", err)
	}

	// Execute cargo build
	cmd := exec.CommandContext(ctx.Context, cargoPath, args...)
	cmd.Dir = sourceDir
	cmd.Env = env

	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("cargo build failed: %w\nOutput: %s", err, string(output))
	}

	// Show output if debugging (TSUKU_DEBUG env var)
	outputStr := strings.TrimSpace(string(output))
	if outputStr != "" && os.Getenv("TSUKU_DEBUG") != "" {
		reporter.Log("   cargo output:\n%s", outputStr)
	}

	// Determine target directory for built binaries
	targetDir := filepath.Join(sourceDir, "target")
	if target != "" {
		targetDir = filepath.Join(targetDir, target)
	}
	releaseDir := filepath.Join(targetDir, "release")

	// Copy executables to install directory
	for _, exe := range executables {
		srcPath := filepath.Join(releaseDir, exe)
		dstPath := filepath.Join(binDir, exe)

		// Check if executable exists
		if _, err := os.Stat(srcPath); err != nil {
			return fmt.Errorf("expected executable %s not found at %s", exe, srcPath)
		}

		// Copy the executable
		if err := copyFile(srcPath, dstPath); err != nil {
			return fmt.Errorf("failed to copy executable %s: %w", exe, err)
		}

		// Make executable
		if err := os.Chmod(dstPath, 0755); err != nil {
			return fmt.Errorf("failed to chmod executable %s: %w", exe, err)
		}
	}

	reporter.Log("   Crate built successfully")
	reporter.Log("   Installed %d executable(s)", len(executables))

	return nil
}

// executeLockDataMode handles building from lock_data parameter.
// This is the mode used when cargo_install is decomposed.
func (a *CargoBuildAction) executeLockDataMode(ctx *ExecutionContext, params map[string]interface{}) error {
	// Get crate name (required)
	crateName, ok := GetString(params, "crate")
	if !ok || crateName == "" {
		return fmt.Errorf("cargo_build lock_data mode requires 'crate' parameter")
	}

	// SECURITY: Validate crate name
	if !isValidCrateName(crateName) {
		return fmt.Errorf("invalid crate name '%s': must match crates.io naming rules", crateName)
	}

	// Get version (required)
	version, ok := GetString(params, "version")
	if !ok || version == "" {
		version = ctx.Version
	}
	if version == "" {
		return fmt.Errorf("cargo_build lock_data mode requires 'version' parameter")
	}

	// SECURITY: Validate version
	if !isValidCargoVersion(version) {
		return fmt.Errorf("invalid cargo version '%s'", version)
	}

	// Get lock_data (required - already validated in Execute)
	lockData, _ := GetString(params, "lock_data")

	// Get lock checksum (required for verification)
	lockChecksum, ok := GetString(params, "lock_checksum")
	if !ok || lockChecksum == "" {
		return fmt.Errorf("cargo_build lock_data mode requires 'lock_checksum' parameter")
	}

	// Get executables (required for verification)
	executables, ok := GetStringSlice(params, "executables")
	if !ok || len(executables) == 0 {
		return fmt.Errorf("cargo_build lock_data mode requires 'executables' parameter")
	}

	// SECURITY: Validate executable names
	for _, exe := range executables {
		if len(exe) == 0 || len(exe) > 256 {
			return fmt.Errorf("invalid executable name length: %s", exe)
		}
		if strings.Contains(exe, "/") || strings.Contains(exe, "\\") ||
			strings.Contains(exe, "..") || exe == "." {
			return fmt.Errorf("invalid executable name '%s': must not contain path separators", exe)
		}
	}

	// Get optional parameters
	rustVersion, _ := GetString(params, "rust_version")

	reporter := ctx.GetReporter()
	reporter.Log("   Crate: %s@%s", crateName, version)
	reporter.Log("   Executables: %v", executables)

	// Get cargo path
	cargoPath := ResolveCargo()
	if cargoPath == "" {
		cargoPath = LookPathInDirs("cargo", nil)
	}

	// Validate Rust version if specified
	if rustVersion != "" {
		// Build temporary environment for version check
		tempEnv := buildDeterministicCargoEnv(cargoPath, ctx.WorkDir, ctx)
		if err := validateRustVersion(ctx, cargoPath, rustVersion, tempEnv, reporter); err != nil {
			reporter.Warn("   Rust version validation failed: %v", err)
		}
	}

	reporter.Log("   Using cargo: %s", cargoPath)

	// Verify Cargo.lock checksum first
	computedChecksum := fmt.Sprintf("%x", sha256.Sum256([]byte(lockData)))
	if computedChecksum != lockChecksum {
		return fmt.Errorf("Cargo.lock checksum mismatch\n  Expected: %s\n  Got:      %s\n\nThis may indicate plan file tampering",
			lockChecksum, computedChecksum)
	}

	reporter.Log("   Building crate with lockfile enforcement")

	// Create temporary directory for downloading and building crate
	tempDir, err := os.MkdirTemp("", "tsuku-cargo-build-*")
	if err != nil {
		return fmt.Errorf("failed to create temp directory: %w", err)
	}
	defer os.RemoveAll(tempDir)

	// Download the crate source from crates.io (same as Decompose does)
	crateURL := fmt.Sprintf("https://crates.io/api/v1/crates/%s/%s/download", crateName, version)
	crateTarball := filepath.Join(tempDir, fmt.Sprintf("%s-%s.crate", crateName, version))

	reporter.Log("   Downloading crate from crates.io...")
	// Use -f to fail on HTTP errors, -L to follow redirects, -S to show errors
	// Add User-Agent to avoid rate limiting
	downloadCmd := exec.CommandContext(ctx.Context, "curl", "-fsSL", "-A", "tsuku", "-o", crateTarball, crateURL)
	downloadOutput, err := downloadCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to download crate from %s: %w\nOutput: %s", crateURL, err, string(downloadOutput))
	}

	// Verify the downloaded file exists and is not empty
	fileInfo, err := os.Stat(crateTarball)
	if err != nil {
		return fmt.Errorf("downloaded crate file not found: %w", err)
	}
	if fileInfo.Size() == 0 {
		return fmt.Errorf("downloaded crate file is empty")
	}

	// Extract the .crate file (it's a gzipped tar archive)
	extractDir := filepath.Join(tempDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return fmt.Errorf("failed to create extraction directory: %w", err)
	}

	reporter.Log("   Extracting crate...")
	tarCmd := exec.CommandContext(ctx.Context, "tar", "xzf", crateTarball, "-C", extractDir)
	tarOutput, err := tarCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to extract crate tarball: %w\nOutput: %s", err, string(tarOutput))
	}

	// The extracted crate is in a subdirectory named {crate}-{version}
	crateDir := filepath.Join(extractDir, fmt.Sprintf("%s-%s", crateName, version))
	cargoTomlPath := filepath.Join(crateDir, "Cargo.toml")

	// Verify Cargo.toml exists
	if _, err := os.Stat(cargoTomlPath); err != nil {
		return fmt.Errorf("Cargo.toml not found in extracted crate at %s", cargoTomlPath)
	}

	// Write the captured Cargo.lock to the crate directory
	lockPath := filepath.Join(crateDir, "Cargo.lock")
	if err := os.WriteFile(lockPath, []byte(lockData), 0644); err != nil {
		return fmt.Errorf("failed to write Cargo.lock: %w", err)
	}

	// Build deterministic environment
	env := buildDeterministicCargoEnv(cargoPath, tempDir, ctx)

	// Link shared cargo registry cache into CARGO_HOME when running inside
	// a sandbox container with the mount configured.
	if err := linkCargoRegistryCache(env); err != nil {
		return err
	}

	// Pre-fetch dependencies to populate CARGO_HOME
	reporter.Log("   Pre-fetching dependencies...")
	fetchArgs := []string{"fetch", "--locked", "--manifest-path", cargoTomlPath}
	fetchCmd := exec.CommandContext(ctx.Context, cargoPath, fetchArgs...)
	fetchCmd.Dir = crateDir
	fetchCmd.Env = env
	fetchOutput, err := fetchCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("cargo fetch failed: %w\nOutput: %s", err, string(fetchOutput))
	}

	// Build the crate with the lockfile
	reporter.Log("   Running: cargo build --release --locked --offline --manifest-path %s", cargoTomlPath)
	buildArgs := []string{
		"build",
		"--release",
		"--locked",
		"--offline",
		"--manifest-path", cargoTomlPath,
	}
	buildCmd := exec.CommandContext(ctx.Context, cargoPath, buildArgs...)
	buildCmd.Dir = crateDir
	buildCmd.Env = env

	buildOutput, err := buildCmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("cargo build failed: %w\nOutput: %s", err, string(buildOutput))
	}

	// Show output if debugging (TSUKU_DEBUG env var)
	outputStr := strings.TrimSpace(string(buildOutput))
	if outputStr != "" && os.Getenv("TSUKU_DEBUG") != "" {
		reporter.Log("   cargo output:\n%s", outputStr)
	}

	// Copy executables from target/release/ to install bin/
	reporter.Log("   Installing executables...")
	binDir := filepath.Join(ctx.InstallDir, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		return fmt.Errorf("failed to create bin directory: %w", err)
	}

	releaseDir := filepath.Join(crateDir, "target", "release")
	for _, exe := range executables {
		srcPath := filepath.Join(releaseDir, exe)
		dstPath := filepath.Join(binDir, exe)

		// Check if executable exists
		if _, err := os.Stat(srcPath); err != nil {
			return fmt.Errorf("expected executable %s not found at %s", exe, srcPath)
		}

		// Copy the executable
		if err := copyFile(srcPath, dstPath); err != nil {
			return fmt.Errorf("failed to copy executable %s: %w", exe, err)
		}

		// Make executable
		if err := os.Chmod(dstPath, 0755); err != nil {
			return fmt.Errorf("failed to chmod executable %s: %w", exe, err)
		}
	}

	reporter.Log("   Crate built successfully")
	reporter.Log("   Verified %d executable(s)", len(executables))

	return nil
}

// buildDeterministicCargoEnv creates an environment with deterministic build settings.
// workDir is used to create an isolated CARGO_HOME for reproducible builds.
// ctx provides ExecPaths (dependency bin dirs) and Dependencies/LibsDir/ToolsDir
// for setting PKG_CONFIG_PATH, C_INCLUDE_PATH, and LIBRARY_PATH from library deps.
// ctx may be nil, in which case dependency discovery is skipped.
func buildDeterministicCargoEnv(cargoPath, workDir string, ctx *ExecutionContext) []string {
	cargoDir := filepath.Dir(cargoPath)
	env := os.Environ()

	// Collect ExecPaths from context if available
	var execPaths []string
	if ctx != nil {
		execPaths = ctx.ExecPaths
	}

	// Filter existing variables that might affect determinism
	var existingPath string
	filteredEnv := make([]string, 0, len(env))
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			existingPath = strings.TrimPrefix(e, "PATH=")
		} else if !strings.HasPrefix(e, "CARGO_INCREMENTAL=") &&
			!strings.HasPrefix(e, "SOURCE_DATE_EPOCH=") &&
			!strings.HasPrefix(e, "CARGO_HOME=") &&
			!strings.HasPrefix(e, "PKG_CONFIG_PATH=") &&
			!strings.HasPrefix(e, "C_INCLUDE_PATH=") &&
			!strings.HasPrefix(e, "LIBRARY_PATH=") {
			filteredEnv = append(filteredEnv, e)
		}
	}

	// Discover paths from library dependencies (same pattern as buildAutotoolsEnv)
	var depBinPaths []string
	var pkgConfigPaths []string
	var includePaths []string
	var libraryPaths []string

	if ctx != nil && len(ctx.Dependencies.InstallTime) > 0 {
		for depName, depVersion := range ctx.Dependencies.InstallTime {
			// Check both libs and tools directories, prefer libs if it exists
			var depDir string
			if ctx.LibsDir != "" {
				libsDepDir := filepath.Join(ctx.LibsDir, depName+"-"+depVersion)
				if _, err := os.Stat(libsDepDir); err == nil {
					depDir = libsDepDir
				}
			}
			if depDir == "" && ctx.ToolsDir != "" {
				toolsDepDir := filepath.Join(ctx.ToolsDir, depName+"-"+depVersion)
				if _, err := os.Stat(toolsDepDir); err == nil {
					depDir = toolsDepDir
				}
			}
			if depDir == "" {
				continue
			}

			// bin/ -- for tools like pkg-config
			binDir := filepath.Join(depDir, "bin")
			if _, err := os.Stat(binDir); err == nil {
				depBinPaths = append(depBinPaths, binDir)
			}

			// lib/pkgconfig -- for pkg-config discovery
			pkgConfigDir := filepath.Join(depDir, "lib", "pkgconfig")
			if _, err := os.Stat(pkgConfigDir); err == nil {
				pkgConfigPaths = append(pkgConfigPaths, pkgConfigDir)
			}

			// include/ -- for C header discovery (cc crate)
			includeDir := filepath.Join(depDir, "include")
			if _, err := os.Stat(includeDir); err == nil {
				includePaths = append(includePaths, includeDir)
			}

			// lib/ -- for library linking
			libDir := filepath.Join(depDir, "lib")
			if _, err := os.Stat(libDir); err == nil {
				libraryPaths = append(libraryPaths, libDir)
			}
		}
	}

	// Build PATH: cargo bin + dependency bins + ExecPaths + existing PATH
	pathParts := []string{cargoDir}
	pathParts = append(pathParts, depBinPaths...)
	pathParts = append(pathParts, execPaths...)
	if existingPath != "" {
		pathParts = append(pathParts, existingPath)
	}
	filteredEnv = append(filteredEnv, "PATH="+strings.Join(pathParts, ":"))

	// Set library dependency env vars
	if len(pkgConfigPaths) > 0 {
		filteredEnv = append(filteredEnv, "PKG_CONFIG_PATH="+strings.Join(pkgConfigPaths, ":"))
	}
	if len(includePaths) > 0 {
		filteredEnv = append(filteredEnv, "C_INCLUDE_PATH="+strings.Join(includePaths, ":"))
	}
	if len(libraryPaths) > 0 {
		filteredEnv = append(filteredEnv, "LIBRARY_PATH="+strings.Join(libraryPaths, ":"))
	}

	// Set isolated CARGO_HOME to prevent cross-contamination between builds
	cargoHome := filepath.Join(workDir, ".cargo-home")
	filteredEnv = append(filteredEnv, "CARGO_HOME="+cargoHome)

	// Set deterministic build environment variables
	filteredEnv = append(filteredEnv,
		// Disable incremental compilation for deterministic builds
		"CARGO_INCREMENTAL=0",
		// Set SOURCE_DATE_EPOCH to Unix epoch (0) for reproducible timestamps
		"SOURCE_DATE_EPOCH=0",
	)

	// Preserve existing RUSTFLAGS from environment
	// Note: We previously added "-C embed-bitcode=no" here, but this conflicts
	// with crates that enable LTO in their Cargo.toml [profile.release] section.
	// Since LTO requires bitcode embedding, we skip this flag to maintain
	// compatibility with all crates. The flag was intended for smaller binaries,
	// but build compatibility is more important.

	// Set up C compiler for crates with native dependencies
	if !hasSystemCompiler() {
		if newEnv, found := SetupCCompilerEnv(filteredEnv); found {
			filteredEnv = newEnv
		}
	}

	return filteredEnv
}

// linkCargoRegistryCache checks the environment for TSUKU_CARGO_REGISTRY_CACHE
// and, if present, symlinks $CARGO_HOME/registry to the shared cache path.
// This allows cargo fetch results to be shared across sandbox family containers
// while keeping the rest of CARGO_HOME (config, compiled artifacts) isolated.
//
// The env slice must already contain CARGO_HOME (set by buildDeterministicCargoEnv).
// If TSUKU_CARGO_REGISTRY_CACHE is not set or CARGO_HOME is missing, this is a no-op.
func linkCargoRegistryCache(env []string) error {
	var cargoHome, registryCache string
	for _, e := range env {
		if strings.HasPrefix(e, "CARGO_HOME=") {
			cargoHome = strings.TrimPrefix(e, "CARGO_HOME=")
		}
		if strings.HasPrefix(e, "TSUKU_CARGO_REGISTRY_CACHE=") {
			registryCache = strings.TrimPrefix(e, "TSUKU_CARGO_REGISTRY_CACHE=")
		}
	}
	if cargoHome == "" || registryCache == "" {
		return nil
	}

	// Verify the cache directory exists (it's a container mount)
	if _, err := os.Stat(registryCache); err != nil {
		return nil // Mount not present; skip silently
	}

	// Create CARGO_HOME so the symlink target directory exists
	if err := os.MkdirAll(cargoHome, 0755); err != nil {
		return fmt.Errorf("failed to create CARGO_HOME %s: %w", cargoHome, err)
	}

	registryPath := filepath.Join(cargoHome, "registry")
	// Remove any existing registry directory or symlink before creating ours
	_ = os.Remove(registryPath)
	if err := os.Symlink(registryCache, registryPath); err != nil {
		return fmt.Errorf("failed to symlink cargo registry cache: %w", err)
	}

	return nil
}

// isValidTargetTriple validates Rust target triples
// Format: <arch><sub>-<vendor>-<sys>-<abi>
// Examples: x86_64-unknown-linux-gnu, aarch64-apple-darwin
func isValidTargetTriple(target string) bool {
	if target == "" || len(target) > 100 {
		return false
	}

	// Must contain at least two hyphens (arch-vendor-sys or arch-vendor-sys-abi)
	parts := strings.Split(target, "-")
	if len(parts) < 3 {
		return false
	}

	// Check allowed characters: alphanumeric and hyphens
	for _, c := range target {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_') {
			return false
		}
	}

	return true
}

// isValidFeatureName validates Cargo feature names
// Features can be alphanumeric with hyphens, underscores, and slashes (for namespaced features)
func isValidFeatureName(feature string) bool {
	if feature == "" || len(feature) > 100 {
		return false
	}

	// Security: reject path traversal and absolute paths
	if strings.Contains(feature, "..") || strings.HasPrefix(feature, "/") {
		return false
	}

	// Limit slash depth to prevent abuse (namespaced features typically have one slash)
	slashCount := strings.Count(feature, "/")
	if slashCount > 2 {
		return false
	}

	for _, c := range feature {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' || c == '/') {
			return false
		}
	}

	return true
}

// validateRustVersion verifies the installed Rust compiler matches the required version.
// Version format: major.minor.patch (e.g., "1.76.0")
func validateRustVersion(ctx *ExecutionContext, cargoPath, requiredVersion string, env []string, reporter progress.Reporter) error {
	// Get rustc path from same directory as cargo
	rustcPath := filepath.Join(filepath.Dir(cargoPath), "rustc")
	if _, err := os.Stat(rustcPath); err != nil {
		// Fall back to PATH lookup
		rustcPath = "rustc"
	}

	cmd := exec.CommandContext(ctx.Context, rustcPath, "--version")
	cmd.Env = env
	output, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("failed to get rustc version: %w", err)
	}

	// Parse version from output like "rustc 1.76.0 (07dca489a 2024-02-04)"
	versionOutput := strings.TrimSpace(string(output))
	parts := strings.Fields(versionOutput)
	if len(parts) < 2 {
		return fmt.Errorf("unexpected rustc version output: %s", versionOutput)
	}

	installedVersion := parts[1]

	// Check if installed version matches required version
	if !strings.HasPrefix(installedVersion, requiredVersion) {
		return fmt.Errorf("Rust compiler version mismatch\n  Required: rustc %s\n  Found:    rustc %s\n\n  Install the required version:\n    rustup install %s\n    rustup default %s",
			requiredVersion, installedVersion, requiredVersion, requiredVersion)
	}

	reporter.Log("   Rust version: %s (matches required %s)", installedVersion, requiredVersion)
	return nil
}
