package actions

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/version"
)

// Ensure GitHubArchiveAction implements Decomposable
var _ Decomposable = (*GitHubArchiveAction)(nil)

// downloadSpec carries everything decomposeDownload needs to build a
// download_file step.
//
// It is a struct rather than a positional parameter list because four
// composite actions share this one funnel — download_archive, github_archive,
// github_file and fossil_archive — so anything added here reaches all four.
// Added as a positional parameter instead, the call sites read as a run of
// bare nils and empty strings, and an unreadable shared funnel is what makes
// the next author write their own copy.
//
// Fields:
//   - URL: URL pattern with optional {version}, {os}, {arch} placeholders.
//   - FallbackURLs: ordered alternate sources for the same bytes, tried after
//     URL when it cannot be reached. Every entry gets the same placeholder
//     expansion and the same OS/arch mapping as URL. Empty for the
//     single-source case, which is the overwhelming majority of recipes and
//     which must stay byte-identical in the generated plan.
//   - Dest: destination filename (can contain placeholders).
//   - OSMapping: optional OS name mapping (e.g., darwin -> macos).
//   - ArchMapping: optional architecture mapping (e.g., amd64 -> x64).
//   - ChecksumURL: optional URL to an upstream-published checksum file
//     (per-asset .sha256 or multi-line SHA256SUMS manifest). When non-empty,
//     DownloadAction.Decompose fetches it at plan time and validates the
//     computed checksum against the upstream-declared value; mismatch fails
//     plan generation. Empty string disables upstream-checksum verification
//     (the existing behavior for recipes without checksum_url).
type downloadSpec struct {
	URL          string
	FallbackURLs []string
	Dest         string
	OSMapping    map[string]string
	ArchMapping  map[string]string
	ChecksumURL  string
}

// decomposeDownload delegates to DownloadAction.Decompose() to get a download_file step.
// This centralizes URL resolution, OS/arch mapping, and checksum computation.
//
// Returns the download_file step produced by DownloadAction.Decompose().
func decomposeDownload(ctx *EvalContext, spec downloadSpec) (Step, error) {
	downloadParams := map[string]interface{}{
		"url": spec.URL,
	}
	if len(spec.FallbackURLs) > 0 {
		downloadParams[FallbackURLsParam] = toInterfaceSlice(spec.FallbackURLs)
	}
	if spec.Dest != "" {
		downloadParams["dest"] = spec.Dest
	}
	if len(spec.OSMapping) > 0 {
		// Convert to map[string]interface{} for compatibility
		m := make(map[string]interface{}, len(spec.OSMapping))
		for k, v := range spec.OSMapping {
			m[k] = v
		}
		downloadParams["os_mapping"] = m
	}
	if len(spec.ArchMapping) > 0 {
		// Convert to map[string]interface{} for compatibility
		m := make(map[string]interface{}, len(spec.ArchMapping))
		for k, v := range spec.ArchMapping {
			m[k] = v
		}
		downloadParams["arch_mapping"] = m
	}
	if spec.ChecksumURL != "" {
		downloadParams["checksum_url"] = spec.ChecksumURL
	}

	downloadAction := &DownloadAction{}
	steps, err := downloadAction.Decompose(ctx, downloadParams)
	if err != nil {
		return Step{}, err
	}
	if len(steps) != 1 {
		return Step{}, fmt.Errorf("expected 1 step from download.Decompose, got %d", len(steps))
	}
	return steps[0], nil
}

// DownloadArchiveAction downloads, extracts, and installs binaries from an archive
// This is a generic composite action for any URL
type DownloadArchiveAction struct{ BaseAction }

// IsDeterministic returns true because download_archive decomposes to only deterministic primitives.
func (DownloadArchiveAction) IsDeterministic() bool { return true }

func (a *DownloadArchiveAction) Name() string { return "download_archive" }

// Preflight validates parameters without side effects.
func (a *DownloadArchiveAction) Preflight(params map[string]interface{}) *PreflightResult {
	result := &PreflightResult{}
	url, ok := GetString(params, "url")
	if !ok {
		result.AddError("download_archive action requires 'url' parameter")
	}

	// WARNING: Unused os_mapping
	if _, hasOSMapping := GetMapStringString(params, "os_mapping"); hasOSMapping {
		if !containsPlaceholder(url, "os") {
			result.AddWarning("os_mapping provided but URL does not contain {os} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Unused arch_mapping
	if _, hasArchMapping := GetMapStringString(params, "arch_mapping"); hasArchMapping {
		if !containsPlaceholder(url, "arch") {
			result.AddWarning("arch_mapping provided but URL does not contain {arch} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Redundant archive_format when it can be inferred from URL
	if archiveFormat, hasFormat := GetString(params, "archive_format"); hasFormat {
		detectedFormat := DetectArchiveFormat(url)
		if detectedFormat != "" && detectedFormat == archiveFormat {
			result.AddWarning("archive_format can be inferred from URL; consider removing redundant parameter")
		}
	}

	// ERROR: checksum_asset is github_archive-only. download_archive's URL is
	// fully recipe-supplied with no sibling-asset anchor to resolve against.
	if _, hasChecksumAsset := GetString(params, "checksum_asset"); hasChecksumAsset {
		result.AddError("checksum_asset is github_archive-only; use checksum_url on download_archive")
	}

	// WARNING: checksum_url with no {version} placeholder against a version-
	// templated url is almost always a mistake — every version install would
	// fetch the same checksum file and surface every version bump as a hash
	// mismatch. Rare legitimate cases exist (upstream publishes one signing
	// artifact across versions), so this is a warning not an error.
	if checksumURL, hasChecksumURL := GetString(params, "checksum_url"); hasChecksumURL && checksumURL != "" {
		if containsPlaceholder(url, "version") && !containsPlaceholder(checksumURL, "version") {
			result.AddWarning("checksum_url has no {version} placeholder but url is version-templated; each install will fetch the same checksum file regardless of version — likely a recipe authoring mistake")
		}
	}

	// ERROR/WARNING: every fallback source is validated the same way url is.
	preflightFallbackURLs(result, params, url)

	return result
}

func (a *DownloadArchiveAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	// Extract parameters
	url, ok := GetString(params, "url")
	if !ok {
		return fmt.Errorf("url is required")
	}

	archiveFormat, _ := GetString(params, "archive_format")
	if archiveFormat == "" {
		// Auto-detect from URL
		archiveFormat = DetectArchiveFormat(url)
		if archiveFormat == "" {
			return fmt.Errorf("could not detect archive format from URL; please specify 'archive_format'")
		}
	}

	// Parse install_mode parameter (optional, for verification enforcement)
	installMode, _ := GetString(params, "install_mode")
	if installMode == "" {
		installMode = "binaries" // Default mode
	}
	installMode = strings.ToLower(installMode) // Normalize to lowercase

	// binaries is required for binaries mode; optional for directory modes
	binariesRaw, hasBinaries := params["binaries"]
	if !hasBinaries && installMode == "binaries" {
		return fmt.Errorf("binaries is required when install_mode is 'binaries'")
	}

	stripDirs, _ := GetInt(params, "strip_dirs") // Defaults to 0 if not present

	// Enforce verification for directory-based installs
	// Libraries are exempt since they cannot be run directly to verify
	var verifyCmd string
	if ctx.Recipe.Verify != nil {
		verifyCmd = strings.TrimSpace(ctx.Recipe.Verify.Command)
	}
	isLibrary := ctx.Recipe.Metadata.Type == "library"
	if (installMode == "directory" || installMode == "directory_wrapped") && verifyCmd == "" && !isLibrary {
		return fmt.Errorf("recipes with install_mode='%s' must include a [verify] section with a command to ensure the installation works correctly", installMode)
	}

	// Build variable map for template expansion
	vars := map[string]string{
		"version":     ctx.Version,
		"version_tag": ctx.VersionTag,
		"os":          ctx.OS,
		"arch":        ctx.Arch,
	}

	// Apply OS mapping if present
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[ctx.OS].(string); ok {
			vars["os"] = mappedOS
		}
	}

	// Apply arch mapping if present
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[ctx.Arch].(string); ok {
			vars["arch"] = mappedArch
		}
	}

	// Expand URL template
	downloadURL := ExpandVars(url, vars)

	// Extract filename from URL (last component)
	// For nodejs: node-v{version}-{os}-{arch}.tar.gz
	archiveFilename := ExpandVars(archiveFormat, vars) // Use format as filename hint
	// Better: extract from URL path
	// Simple approach: use last part of URL
	parts := []rune(downloadURL)
	lastSlash := -1
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i] == '/' {
			lastSlash = i
			break
		}
	}
	if lastSlash >= 0 && lastSlash < len(downloadURL)-1 {
		archiveFilename = downloadURL[lastSlash+1:]
	}

	// Step 1: Download archive.
	// Alternates are forwarded unexpanded: DownloadAction.Execute builds its
	// own vars (including the same os_mapping / arch_mapping applied above)
	// and expands them itself.
	downloadParams := map[string]interface{}{
		"url":  downloadURL,
		"dest": archiveFilename,
	}
	if fallbackURLs, ok := GetStringSlice(params, FallbackURLsParam); ok && len(fallbackURLs) > 0 {
		downloadParams[FallbackURLsParam] = toInterfaceSlice(fallbackURLs)
		if osMapping, ok := params["os_mapping"]; ok {
			downloadParams["os_mapping"] = osMapping
		}
		if archMapping, ok := params["arch_mapping"]; ok {
			downloadParams["arch_mapping"] = archMapping
		}
	}

	downloadAction := &DownloadAction{}
	if err := downloadAction.Execute(ctx, downloadParams); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}

	// Step 2: Extract archive
	extractParams := map[string]interface{}{
		"archive":    archiveFilename,
		"format":     archiveFormat,
		"strip_dirs": stripDirs,
	}

	extractAction := &ExtractAction{}
	if err := extractAction.Execute(ctx, extractParams); err != nil {
		return fmt.Errorf("extract failed: %w", err)
	}

	// Step 3: Copy entire extracted directory to install directory
	// For archives like Node.js, we need the whole directory structure (lib/, bin/, etc.)
	// not just individual binaries
	var named []string
	for _, src := range extractSourceFiles(binariesRaw) {
		if name, ok := src.(string); ok {
			named = append(named, name)
		}
	}
	if err := copyWorkDir(ctx, named); err != nil {
		return fmt.Errorf("failed to copy extracted content: %w", err)
	}

	// Step 4: Chmod specific binaries if listed; skip for pure directory installs
	// that don't enumerate executables (e.g., shell-function tools like nvm).
	if hasBinaries {
		installCtx := *ctx
		installCtx.WorkDir = ctx.InstallDir

		chmodFiles := extractSourceFiles(binariesRaw)
		if len(chmodFiles) > 0 {
			chmodAction := &ChmodAction{}
			chmodParams := map[string]interface{}{
				"files": chmodFiles,
			}
			if err := chmodAction.Execute(&installCtx, chmodParams); err != nil {
				return fmt.Errorf("chmod failed: %w", err)
			}
		}

		binDir := filepath.Join(ctx.InstallDir, "bin")
		reporter := ctx.GetReporter()
		reporter.Log("   Installed complete directory structure")
		reporter.Log("   Verified %d executable(s) in %s", len(chmodFiles), binDir)
	} else {
		reporter := ctx.GetReporter()
		reporter.Log("   Installed complete directory structure")
	}

	return nil
}

// Decompose returns the primitive steps for download_archive action.
// Delegates to download action for URL resolution and checksum computation.
func (a *DownloadArchiveAction) Decompose(ctx *EvalContext, params map[string]interface{}) ([]Step, error) {
	// Extract parameters
	url, ok := GetString(params, "url")
	if !ok {
		return nil, fmt.Errorf("url is required")
	}

	archiveFormat, _ := GetString(params, "archive_format")
	if archiveFormat == "" {
		archiveFormat = DetectArchiveFormat(url)
		if archiveFormat == "" {
			return nil, fmt.Errorf("could not detect archive format from URL; please specify 'archive_format'")
		}
	}

	installMode, _ := GetString(params, "install_mode")
	if installMode == "" {
		installMode = "binaries"
	}
	installMode = strings.ToLower(installMode)

	if installMode != "binaries" && installMode != "directory" && installMode != "directory_wrapped" {
		return nil, fmt.Errorf("invalid install_mode '%s': must be 'binaries', 'directory', or 'directory_wrapped'", installMode)
	}

	// binaries is required for binaries install mode; optional for directory modes
	// (directory installs copy the whole extracted tree, no per-file chmod needed)
	binariesRaw, hasBinaries := params["binaries"]
	if !hasBinaries && installMode == "binaries" {
		return nil, fmt.Errorf("binaries is required when install_mode is 'binaries'")
	}

	stripDirs, _ := GetInt(params, "strip_dirs")

	// Get mappings for delegation
	osMapping, _ := GetMapStringString(params, "os_mapping")
	archMapping, _ := GetMapStringString(params, "arch_mapping")

	// Extract optional checksum_url for upstream-pinned verification.
	// download_archive does not support checksum_asset — the action's URL is
	// fully recipe-supplied with no sibling-asset anchor to resolve against.
	checksumURL, _ := GetString(params, "checksum_url")

	// Optional ordered alternates for the same bytes. Absent for a
	// single-source recipe, in which case the emitted step is unchanged.
	fallbackURLs, _ := GetStringSlice(params, FallbackURLsParam)

	// Delegate to download action for URL resolution and checksum computation
	downloadStep, err := decomposeDownload(ctx, downloadSpec{
		URL:          url,
		FallbackURLs: fallbackURLs,
		OSMapping:    osMapping,
		ArchMapping:  archMapping,
		ChecksumURL:  checksumURL,
	})
	if err != nil {
		return nil, err
	}

	// Get the resolved filename from download step
	archiveFilename, _ := GetString(downloadStep.Params, "dest")

	// Build steps using the download step from delegation
	steps := []Step{
		downloadStep,
		{
			Action: "extract",
			Params: map[string]interface{}{
				"archive":    archiveFilename,
				"format":     archiveFormat,
				"strip_dirs": stripDirs,
			},
		},
	}

	// Only add chmod step when there are specific binaries to mark executable.
	// Directory installs copy the whole tree; no per-file chmod is needed.
	if hasBinaries {
		chmodFiles := extractSourceFiles(binariesRaw)
		if len(chmodFiles) > 0 {
			steps = append(steps, Step{
				Action: "chmod",
				Params: map[string]interface{}{
					"files": chmodFiles,
				},
			})
		}
	}

	steps = append(steps, Step{
		Action: "install_binaries",
		Params: map[string]interface{}{
			"binaries":     binariesRaw,
			"install_mode": installMode,
		},
	})

	return steps, nil
}

// GitHubArchiveAction downloads and extracts archives from GitHub releases
type GitHubArchiveAction struct{ BaseAction }

// IsDeterministic returns true because github_archive decomposes to only deterministic primitives.
func (GitHubArchiveAction) IsDeterministic() bool { return true }

func (a *GitHubArchiveAction) Name() string { return "github_archive" }

// Preflight validates parameters without side effects.
func (a *GitHubArchiveAction) Preflight(params map[string]interface{}) *PreflightResult {
	result := &PreflightResult{}
	repo, hasRepo := GetString(params, "repo")
	if !hasRepo {
		result.AddError("github_archive action requires 'repo' parameter")
	} else {
		// Validate repo format (must be owner/repo)
		if !strings.Contains(repo, "/") || strings.Count(repo, "/") != 1 {
			result.AddError("repo should be in 'owner/repository' format (e.g., 'cli/cli')")
		}
	}
	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		result.AddError("github_archive action requires 'asset_pattern' parameter")
	}

	// WARNING: Unused os_mapping
	if _, hasOSMapping := GetMapStringString(params, "os_mapping"); hasOSMapping {
		if !containsPlaceholder(assetPattern, "os") {
			result.AddWarning("os_mapping provided but asset_pattern does not contain {os} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Unused arch_mapping
	if _, hasArchMapping := GetMapStringString(params, "arch_mapping"); hasArchMapping {
		if !containsPlaceholder(assetPattern, "arch") {
			result.AddWarning("arch_mapping provided but asset_pattern does not contain {arch} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Redundant archive_format when it can be inferred from asset_pattern
	if archiveFormat, hasFormat := GetString(params, "archive_format"); hasFormat {
		detectedFormat := DetectArchiveFormat(assetPattern)
		if detectedFormat != "" && detectedFormat == archiveFormat {
			result.AddWarning("archive_format can be inferred from asset_pattern; consider removing redundant parameter")
		}
	}

	// ERROR: checksum_url and checksum_asset are mutually exclusive on a
	// single step. The two fields cover the same verification slot from
	// different angles (ergonomic default vs escape hatch); having both set
	// is ambiguous, and the precedence resolution would surprise the next
	// reader. Force the author to choose one.
	checksumURL, hasChecksumURL := GetString(params, "checksum_url")
	checksumAsset, hasChecksumAsset := GetString(params, "checksum_asset")
	if hasChecksumURL && checksumURL != "" && hasChecksumAsset && checksumAsset != "" {
		result.AddError("checksum_url and checksum_asset are mutually exclusive on a single step; use one")
	}

	// ERROR: checksum_asset with a wildcard asset_pattern cannot construct the
	// sibling URL — the asset name needs to resolve before the sibling URL
	// can be built. Authors hitting this case should use checksum_url with
	// explicit placeholders.
	if hasChecksumAsset && checksumAsset != "" && version.ContainsWildcards(assetPattern) {
		result.AddError("checksum_asset is not supported with wildcard asset_pattern; use checksum_url instead")
	}

	// WARNING: see download_archive Preflight — the static-checksum-with-
	// versioned-asset combination almost always indicates a recipe authoring
	// mistake.
	if hasChecksumURL && checksumURL != "" {
		if containsPlaceholder(assetPattern, "version") && !containsPlaceholder(checksumURL, "version") {
			result.AddWarning("checksum_url has no {version} placeholder but asset_pattern is version-templated; each install will fetch the same checksum file regardless of version — likely a recipe authoring mistake")
		}
	}

	return result
}

func (a *GitHubArchiveAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	// Extract parameters
	repo, ok := GetString(params, "repo")
	if !ok {
		return fmt.Errorf("repo is required")
	}

	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		return fmt.Errorf("asset_pattern is required")
	}

	archiveFormat, _ := GetString(params, "archive_format")
	if archiveFormat == "" {
		// Auto-detect from asset_pattern
		archiveFormat = DetectArchiveFormat(assetPattern)
		if archiveFormat == "" {
			return fmt.Errorf("could not detect archive format from asset_pattern; please specify 'archive_format'")
		}
	}

	stripDirs, _ := GetInt(params, "strip_dirs") // Defaults to 0 if not present

	binariesRaw, ok := params["binaries"]
	if !ok {
		return fmt.Errorf("binaries is required")
	}

	// Parse install_mode parameter (default: "binaries")
	installMode, _ := GetString(params, "install_mode")
	if installMode == "" {
		installMode = "binaries" // Default mode
	}
	installMode = strings.ToLower(installMode) // Normalize to lowercase

	// Validate install_mode
	if installMode != "binaries" && installMode != "directory" && installMode != "directory_wrapped" {
		return fmt.Errorf("invalid install_mode '%s': must be 'binaries', 'directory', or 'directory_wrapped'", installMode)
	}

	// Enforce verification for directory-based installs
	// Libraries are exempt since they cannot be run directly to verify
	var verifyCmd string
	if ctx.Recipe.Verify != nil {
		verifyCmd = strings.TrimSpace(ctx.Recipe.Verify.Command)
	}
	isLibrary := ctx.Recipe.Metadata.Type == "library"
	if (installMode == "directory" || installMode == "directory_wrapped") && verifyCmd == "" && !isLibrary {
		return fmt.Errorf("recipes with install_mode='%s' must include a [verify] section with a command to ensure the installation works correctly", installMode)
	}

	// Build GitHub release URL
	vars := map[string]string{
		"version": ctx.Version,
		"os":      ctx.OS,
		"arch":    ctx.Arch,
	}

	// Apply OS mapping if present
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[ctx.OS].(string); ok {
			vars["os"] = mappedOS
		}
	}

	// Apply arch mapping if present
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[ctx.Arch].(string); ok {
			vars["arch"] = mappedArch
		}
	}

	assetName := ExpandVars(assetPattern, vars)

	// Check if pattern contains wildcards - if so, resolve using GitHub API
	if version.ContainsWildcards(assetName) {
		if ctx.Resolver == nil {
			return fmt.Errorf("resolver not available in context (required for wildcard patterns)")
		}

		// Fetch assets from GitHub API (use ExecutionContext's context for proper cancellation)
		apiCtx, cancel := context.WithTimeout(ctx.Context, 30*time.Second)
		defer cancel()

		assets, err := ctx.Resolver.FetchReleaseAssets(apiCtx, repo, ctx.VersionTag)
		if err != nil {
			return fmt.Errorf("failed to fetch release assets: %w", err)
		}

		// Match pattern against assets
		matchedAsset, err := version.MatchAssetPattern(assetName, assets)
		if err != nil {
			return fmt.Errorf("asset pattern matching failed: %w", err)
		}

		assetName = matchedAsset
		ctx.GetReporter().Log("   Resolved wildcard pattern to: %s", assetName)
	}

	url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, ctx.VersionTag, assetName)

	// Step 1: Download archive
	downloadParams := map[string]interface{}{
		"url":  url,
		"dest": assetName,
	}

	downloadAction := &DownloadAction{}
	if err := downloadAction.Execute(ctx, downloadParams); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}

	// Step 2: Extract archive
	extractParams := map[string]interface{}{
		"archive":    assetName,
		"format":     archiveFormat,
		"strip_dirs": stripDirs,
	}

	extractAction := &ExtractAction{}
	if err := extractAction.Execute(ctx, extractParams); err != nil {
		return fmt.Errorf("extract failed: %w", err)
	}

	// Step 3: Chmod binaries
	// Extract source files for chmod (binaries can be ["file"] or [{src: "file", dest: "..."}])
	chmodFiles := extractSourceFiles(binariesRaw)
	chmodAction := &ChmodAction{}
	chmodParams := map[string]interface{}{
		"files": chmodFiles,
	}

	if err := chmodAction.Execute(ctx, chmodParams); err != nil {
		return fmt.Errorf("chmod failed: %w", err)
	}

	// Step 4: Install binaries
	installAction := &InstallBinariesAction{}
	installParams := map[string]interface{}{
		"binaries":     binariesRaw, // Pass raw []interface{} from TOML
		"install_mode": installMode, // Pass install_mode to install_binaries action
	}

	if err := installAction.Execute(ctx, installParams); err != nil {
		return fmt.Errorf("install failed: %w", err)
	}

	return nil
}

// Decompose resolves the GitHub release asset and returns primitive steps.
// This enables deterministic plan generation by performing API calls and
// checksum computation at evaluation time rather than execution time.
// Delegates to download action for checksum computation.
func (a *GitHubArchiveAction) Decompose(ctx *EvalContext, params map[string]interface{}) ([]Step, error) {
	// Extract required parameters
	repo, ok := GetString(params, "repo")
	if !ok {
		return nil, fmt.Errorf("repo is required")
	}

	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		return nil, fmt.Errorf("asset_pattern is required")
	}

	archiveFormat, _ := GetString(params, "archive_format")
	if archiveFormat == "" {
		archiveFormat = DetectArchiveFormat(assetPattern)
		if archiveFormat == "" {
			return nil, fmt.Errorf("could not detect archive format from asset_pattern; please specify 'archive_format'")
		}
	}

	binariesRaw, ok := params["binaries"]
	if !ok {
		return nil, fmt.Errorf("binaries is required")
	}

	stripDirs, _ := GetInt(params, "strip_dirs")

	installMode, _ := GetString(params, "install_mode")
	if installMode == "" {
		installMode = "binaries"
	}
	installMode = strings.ToLower(installMode)

	if installMode != "binaries" && installMode != "directory" && installMode != "directory_wrapped" {
		return nil, fmt.Errorf("invalid install_mode '%s': must be 'binaries', 'directory', or 'directory_wrapped'", installMode)
	}

	// Resolve asset name with mappings applied
	resolved, err := a.resolveAssetName(ctx, params, assetPattern, repo)
	if err != nil {
		return nil, err
	}

	// If a fallback version was used, warn via the reporter and use the fallback tag in the URL.
	versionTag := ctx.VersionTag
	if resolved.fallbackVersionTag != "" {
		ctx.GetReporter().Warn("version_fallback: installed %s instead of %s (no asset for %s)",
			resolved.fallbackVersion, ctx.Version, ctx.Version)
		versionTag = resolved.fallbackVersionTag
	}

	// Construct the fully-resolved download URL
	url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, versionTag, resolved.assetName)

	// Resolve optional upstream checksum source. Issue 3 will add
	// checksum_asset → sibling URL construction here; for now only the
	// explicit checksum_url field is consumed.
	checksumURL := resolveGitHubArchiveChecksumURL(ctx, params, repo, versionTag)

	// Delegate to download action for checksum computation
	// URL is already fully resolved, so no mappings needed
	downloadStep, err := decomposeDownload(ctx, downloadSpec{
		URL:         url,
		Dest:        resolved.assetName,
		ChecksumURL: checksumURL,
	})
	if err != nil {
		return nil, err
	}

	// Extract source files for chmod
	chmodFiles := extractSourceFiles(binariesRaw)

	// Return primitive steps using the download step from delegation
	return []Step{
		downloadStep,
		{
			Action: "extract",
			Params: map[string]interface{}{
				"archive":    resolved.assetName,
				"format":     archiveFormat,
				"strip_dirs": stripDirs,
			},
		},
		{
			Action: "chmod",
			Params: map[string]interface{}{
				"files": chmodFiles,
			},
		},
		{
			Action: "install_binaries",
			Params: map[string]interface{}{
				"binaries":     binariesRaw,
				"install_mode": installMode,
			},
		},
	}, nil
}

// resolveGitHubArchiveChecksumURL extracts and resolves the upstream-checksum
// source for a github_archive step at composite-Decompose time.
//
// Precedence (mutual exclusion is enforced in Preflight, not here):
//   - checksum_asset is the ergonomic default for GitHub releases. When set,
//     the helper constructs a sibling release URL of the form
//     https://github.com/<repo>/releases/download/<versionTag>/<asset>, using
//     the same version tag the asset itself is fetched from. The recipe
//     stays versionless: each install of each version fetches a different
//     checksum file alongside the version's archive.
//   - checksum_url is the escape hatch for off-release checksum hosting.
//     When set, the value is template-expanded against the standard
//     {version}/{os}/{arch} variables.
//
// Returns the empty string when neither field is set — the existing
// no-upstream-checksum behavior.
func resolveGitHubArchiveChecksumURL(ctx *EvalContext, params map[string]interface{}, repo, versionTag string) string {
	if asset, ok := GetString(params, "checksum_asset"); ok && asset != "" {
		vars := map[string]string{
			"version": ctx.Version,
			"os":      ctx.OS,
			"arch":    ctx.Arch,
		}
		expandedAsset := ExpandVars(asset, vars)
		return fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, versionTag, expandedAsset)
	}
	if url, ok := GetString(params, "checksum_url"); ok && url != "" {
		vars := map[string]string{
			"version": ctx.Version,
			"os":      ctx.OS,
			"arch":    ctx.Arch,
		}
		return ExpandVars(url, vars)
	}
	return ""
}

// resolveAssetNameResult holds the result of resolveAssetName.
type resolveAssetNameResult struct {
	assetName          string
	fallbackVersion    string // non-empty when a preceding version was used
	fallbackVersionTag string // non-empty when a preceding version was used
}

// resolveAssetName expands the asset pattern with variables and resolves wildcards.
// When the resolved version has no matching asset for a wildcard pattern, it retries
// with preceding versions obtained from ListGitHubVersions.
func (a *GitHubArchiveAction) resolveAssetName(ctx *EvalContext, params map[string]interface{}, assetPattern, repo string) (resolveAssetNameResult, error) {
	// Build variable map for template expansion
	vars := map[string]string{
		"version": ctx.Version,
		"os":      ctx.OS,
		"arch":    ctx.Arch,
	}

	// Apply OS mapping if present
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[ctx.OS].(string); ok {
			vars["os"] = mappedOS
		}
	}

	// Apply arch mapping if present
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[ctx.Arch].(string); ok {
			vars["arch"] = mappedArch
		}
	}

	assetName := ExpandVars(assetPattern, vars)

	// Static pattern: no wildcards, return immediately.
	if !version.ContainsWildcards(assetName) {
		return resolveAssetNameResult{assetName: assetName}, nil
	}

	if ctx.Resolver == nil {
		return resolveAssetNameResult{}, fmt.Errorf("resolver not available in context (required for wildcard patterns)")
	}

	apiCtx, cancel := context.WithTimeout(ctx.Context, 30*time.Second)
	defer cancel()

	assets, err := ctx.Resolver.FetchReleaseAssets(apiCtx, repo, ctx.VersionTag)
	if err != nil {
		return resolveAssetNameResult{}, fmt.Errorf("failed to fetch release assets: %w", err)
	}

	matchedAsset, matchErr := version.MatchAssetPattern(assetName, assets)
	if matchErr == nil {
		return resolveAssetNameResult{assetName: matchedAsset}, nil
	}

	// No match for the resolved version — try preceding versions.
	allTags, listErr := ctx.Resolver.ListGitHubVersions(apiCtx, repo)
	if listErr != nil {
		return resolveAssetNameResult{}, fmt.Errorf("asset pattern matching failed: %w", matchErr)
	}

	// Skip tags until we pass the currently requested version, then try each one.
	passedCurrent := false
	for _, tag := range allTags {
		normalizedTag := strings.TrimPrefix(tag, "v")
		if normalizedTag == ctx.Version || tag == ctx.Version {
			passedCurrent = true
			continue
		}
		if !passedCurrent {
			continue
		}

		fallbackVars := map[string]string{
			"version": normalizedTag,
			"os":      vars["os"],
			"arch":    vars["arch"],
		}
		candidatePattern := ExpandVars(assetPattern, fallbackVars)

		fallbackAssets, ferr := ctx.Resolver.FetchReleaseAssets(apiCtx, repo, tag)
		if ferr != nil {
			continue
		}
		matched, merr := version.MatchAssetPattern(candidatePattern, fallbackAssets)
		if merr == nil {
			return resolveAssetNameResult{
				assetName:          matched,
				fallbackVersion:    normalizedTag,
				fallbackVersionTag: tag,
			}, nil
		}
	}

	return resolveAssetNameResult{}, fmt.Errorf("asset pattern matching failed: %w", matchErr)
}

// GitHubFileAction downloads pre-compiled binary files from GitHub releases
type GitHubFileAction struct{ BaseAction }

// IsDeterministic returns true because github_file decomposes to only deterministic primitives.
func (GitHubFileAction) IsDeterministic() bool { return true }

func (a *GitHubFileAction) Name() string { return "github_file" }

// Preflight validates parameters without side effects.
func (a *GitHubFileAction) Preflight(params map[string]interface{}) *PreflightResult {
	result := &PreflightResult{}
	repo, hasRepo := GetString(params, "repo")
	if !hasRepo {
		result.AddError("github_file action requires 'repo' parameter")
	} else {
		// Validate repo format (must be owner/repo)
		if !strings.Contains(repo, "/") || strings.Count(repo, "/") != 1 {
			result.AddError("repo should be in 'owner/repository' format (e.g., 'cli/cli')")
		}
	}
	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		result.AddError("github_file action requires 'asset_pattern' parameter")
	}

	// WARNING: Unused os_mapping
	if _, hasOSMapping := GetMapStringString(params, "os_mapping"); hasOSMapping {
		if !containsPlaceholder(assetPattern, "os") {
			result.AddWarning("os_mapping provided but asset_pattern does not contain {os} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Unused arch_mapping
	if _, hasArchMapping := GetMapStringString(params, "arch_mapping"); hasArchMapping {
		if !containsPlaceholder(assetPattern, "arch") {
			result.AddWarning("arch_mapping provided but asset_pattern does not contain {arch} placeholder; mapping will have no effect")
		}
	}

	// WARNING: Archive extension in asset_pattern
	if assetPattern, hasPattern := GetString(params, "asset_pattern"); hasPattern {
		archiveExts := []string{".tar.gz", ".tgz", ".tar.xz", ".tar.bz2", ".zip", ".tar"}
		lowerPattern := strings.ToLower(assetPattern)
		for _, ext := range archiveExts {
			if strings.HasSuffix(lowerPattern, ext) {
				result.AddWarning("asset_pattern ends with archive extension; consider using 'github_archive' action instead")
				break
			}
		}
	}

	return result
}

func (a *GitHubFileAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	// Extract parameters
	repo, ok := GetString(params, "repo")
	if !ok {
		return fmt.Errorf("repo is required")
	}

	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		return fmt.Errorf("asset_pattern is required")
	}

	// Support both 'binary' (backward compat) and 'binaries' (new format)
	var binaries interface{}
	var downloadName string

	if binariesParam, ok := params["binaries"]; ok {
		// New format: binaries array with src/dest
		binaries = binariesParam
		// Extract download name from first binary's src
		if arr, ok := binariesParam.([]interface{}); ok && len(arr) > 0 {
			if m, ok := arr[0].(map[string]interface{}); ok {
				if src, ok := m["src"].(string); ok {
					downloadName = src
				}
			}
		}
		if downloadName == "" {
			return fmt.Errorf("binaries[0].src is required for download")
		}
	} else if binary, ok := GetString(params, "binary"); ok {
		// Old format: single binary string
		downloadName = binary
		binaries = []interface{}{binary}
	} else {
		return fmt.Errorf("either 'binary' or 'binaries' is required")
	}

	// Build GitHub release URL
	vars := map[string]string{
		"version": ctx.Version,
		"os":      ctx.OS,
		"arch":    ctx.Arch,
	}

	// Apply OS mapping if present
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[ctx.OS].(string); ok {
			vars["os"] = mappedOS
		}
	}

	// Apply arch mapping if present
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[ctx.Arch].(string); ok {
			vars["arch"] = mappedArch
		}
	}

	assetName := ExpandVars(assetPattern, vars)

	// Check if pattern contains wildcards - if so, resolve using GitHub API
	if version.ContainsWildcards(assetName) {
		if ctx.Resolver == nil {
			return fmt.Errorf("resolver not available in context (required for wildcard patterns)")
		}

		// Fetch assets from GitHub API (use ExecutionContext's context for proper cancellation)
		apiCtx, cancel := context.WithTimeout(ctx.Context, 30*time.Second)
		defer cancel()

		assets, err := ctx.Resolver.FetchReleaseAssets(apiCtx, repo, ctx.VersionTag)
		if err != nil {
			return fmt.Errorf("failed to fetch release assets: %w", err)
		}

		// Match pattern against assets
		matchedAsset, err := version.MatchAssetPattern(assetName, assets)
		if err != nil {
			return fmt.Errorf("asset pattern matching failed: %w", err)
		}

		assetName = matchedAsset
		ctx.GetReporter().Log("   Resolved wildcard pattern to: %s", assetName)
	}

	url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, ctx.VersionTag, assetName)

	// Step 1: Download binary
	downloadParams := map[string]interface{}{
		"url":  url,
		"dest": ExpandVars(downloadName, vars),
	}

	downloadAction := &DownloadAction{}
	if err := downloadAction.Execute(ctx, downloadParams); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}

	// Step 2: Chmod binary
	chmodAction := &ChmodAction{}
	chmodParams := map[string]interface{}{
		"files": []string{ExpandVars(downloadName, vars)},
	}

	if err := chmodAction.Execute(ctx, chmodParams); err != nil {
		return fmt.Errorf("chmod failed: %w", err)
	}

	// Step 3: Install binary
	installAction := &InstallBinariesAction{}
	installParams := map[string]interface{}{
		"binaries": binaries,
	}

	if err := installAction.Execute(ctx, installParams); err != nil {
		return fmt.Errorf("install failed: %w", err)
	}

	return nil
}

// Decompose returns the primitive steps for github_file action.
// Delegates to download action for checksum computation.
func (a *GitHubFileAction) Decompose(ctx *EvalContext, params map[string]interface{}) ([]Step, error) {
	// Extract parameters
	repo, ok := GetString(params, "repo")
	if !ok {
		return nil, fmt.Errorf("repo is required")
	}

	assetPattern, ok := GetString(params, "asset_pattern")
	if !ok {
		return nil, fmt.Errorf("asset_pattern is required")
	}

	// Support both 'binary' (backward compat) and 'binaries' (new format)
	var binaries interface{}
	var downloadName string

	if binariesParam, ok := params["binaries"]; ok {
		binaries = binariesParam
		if arr, ok := binariesParam.([]interface{}); ok && len(arr) > 0 {
			if m, ok := arr[0].(map[string]interface{}); ok {
				if src, ok := m["src"].(string); ok {
					downloadName = src
				}
			}
		}
		if downloadName == "" {
			return nil, fmt.Errorf("binaries[0].src is required for download")
		}
	} else if binary, ok := GetString(params, "binary"); ok {
		downloadName = binary
		binaries = []interface{}{binary}
	} else {
		return nil, fmt.Errorf("either 'binary' or 'binaries' is required")
	}

	// Resolve asset name with mappings applied (reuses GitHubArchiveAction helper)
	ghArchive := &GitHubArchiveAction{}
	resolved, err := ghArchive.resolveAssetName(ctx, params, assetPattern, repo)
	if err != nil {
		return nil, err
	}

	// Expand download name with vars (need to apply mappings for expansion)
	vars := map[string]string{
		"version": ctx.Version,
		"os":      ctx.OS,
		"arch":    ctx.Arch,
	}
	if osMapping, ok := params["os_mapping"].(map[string]interface{}); ok {
		if mappedOS, ok := osMapping[ctx.OS].(string); ok {
			vars["os"] = mappedOS
		}
	}
	if archMapping, ok := params["arch_mapping"].(map[string]interface{}); ok {
		if mappedArch, ok := archMapping[ctx.Arch].(string); ok {
			vars["arch"] = mappedArch
		}
	}
	expandedDownloadName := ExpandVars(downloadName, vars)

	// Construct the fully-resolved download URL
	url := fmt.Sprintf("https://github.com/%s/releases/download/%s/%s", repo, ctx.VersionTag, resolved.assetName)

	// Delegate to download action for checksum computation. github_file does
	// not yet support upstream checksum forwarding — PRD R1/R2 scoped the
	// new fields to github_archive and download_archive.
	downloadStep, err := decomposeDownload(ctx, downloadSpec{
		URL:  url,
		Dest: expandedDownloadName,
	})
	if err != nil {
		return nil, err
	}

	steps := []Step{
		downloadStep,
		{
			Action: "chmod",
			Params: map[string]interface{}{
				"files": []string{expandedDownloadName},
			},
		},
		{
			Action: "install_binaries",
			Params: map[string]interface{}{
				"binaries": binaries,
			},
		},
	}

	return steps, nil
}

// extractSourceFiles extracts source files from binaries parameter
// Handles both ["file"] and [{src: "file", dest: "..."}] formats
func extractSourceFiles(binariesRaw interface{}) []interface{} {
	arr, ok := binariesRaw.([]interface{})
	if !ok {
		return []interface{}{}
	}

	var result []interface{}
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			// Simple string format
			result = append(result, v)
		case map[string]interface{}:
			// Map format with src/dest
			if src, ok := v["src"].(string); ok {
				result = append(result, src)
			}
		}
	}
	return result
}
