package actions

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// AppBundleAction installs macOS .app bundles from ZIP or DMG archives.
// It supports downloading and extracting .app bundles from:
// - ZIP archives (cross-platform extraction)
// - DMG disk images (macOS only, uses hdiutil)
type AppBundleAction struct{ BaseAction }

// IsDeterministic returns true because app_bundle produces identical results
// given identical inputs (download URL + checksum).
func (AppBundleAction) IsDeterministic() bool { return true }

// Name returns the action name
func (a *AppBundleAction) Name() string {
	return "app_bundle"
}

// Preflight validates parameters without side effects.
func (a *AppBundleAction) Preflight(params map[string]interface{}) *PreflightResult {
	result := &PreflightResult{}

	// Required parameters
	url, hasURL := GetString(params, "url")
	if !hasURL {
		result.AddError("app_bundle action requires 'url' parameter")
	}

	// Exactly one of checksum (a literal SHA-256) or checksum_asset (a
	// checksum file beside the archive, resolved at plan time).
	_, hasChecksum := GetString(params, "checksum")
	checksumAsset, _ := GetString(params, "checksum_asset")
	hasChecksumAsset := checksumAsset != ""
	switch {
	case hasChecksum && hasChecksumAsset:
		result.AddError("checksum and checksum_asset are mutually exclusive on a single step; use one")
	case !hasChecksum && !hasChecksumAsset:
		result.AddError("app_bundle action requires 'checksum' or 'checksum_asset' parameter")
	}
	if hasChecksumAsset {
		if hasURL && !strings.HasPrefix(url, "https://") {
			result.AddError("checksum_asset requires an https:// url; the checksum file is fetched from the same directory as the archive")
		}
		if err := validateChecksumAssetName(checksumAsset); err != nil {
			result.AddError(err.Error())
		}
	}

	if _, ok := GetString(params, "app_name"); !ok {
		result.AddError("app_bundle action requires 'app_name' parameter")
	}

	// macOS-only action
	if runtime.GOOS != "darwin" {
		result.AddWarning("app_bundle action only works on macOS; step will be skipped on other platforms")
	}

	return result
}

// AppBundleResult contains the result of an app_bundle installation.
// This is stored in ExecutionContext.AppResult for state tracking.
type AppBundleResult struct {
	AppPath            string   // Installed .app path
	ApplicationSymlink string   // ~/Applications symlink path (if created)
	Binaries           []string // Symlinked binary names
}

// Execute downloads, extracts, and installs a macOS .app bundle.
//
// Parameters:
//   - url (required): Download URL for the ZIP or DMG archive
//   - checksum (required at execution): SHA256 checksum, hex with an optional
//     "sha256:" prefix. A recipe may give checksum_asset instead; plan
//     generation resolves it into this parameter, so Execute never sees it.
//   - app_name (required): Name of .app bundle to install (e.g., "iTerm.app")
//   - binaries (optional): Paths to CLI tools within .app to expose via $TSUKU_HOME/tools/current
//   - symlink_applications (optional): Create ~/Applications symlink (default: true)
func (a *AppBundleAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	// Only run on macOS
	reporter := ctx.GetReporter()
	if ctx.OS != "darwin" {
		reporter.Log("   Skipping app_bundle: macOS only")
		return nil
	}

	// Get required parameters
	url, ok := GetString(params, "url")
	if !ok {
		return fmt.Errorf("app_bundle action requires 'url' parameter")
	}

	checksum, ok := GetString(params, "checksum")
	if !ok {
		if _, hasAsset := GetString(params, "checksum_asset"); hasAsset {
			return fmt.Errorf("app_bundle checksum_asset was not resolved; it is resolved when the plan is generated")
		}
		return fmt.Errorf("app_bundle action requires 'checksum' parameter")
	}

	appName, ok := GetString(params, "app_name")
	if !ok {
		return fmt.Errorf("app_bundle action requires 'app_name' parameter")
	}

	// Get optional parameters
	binaries, _ := GetStringSlice(params, "binaries")
	symlinkApplications := GetBoolDefault(params, "symlink_applications", true)

	if ctx.AppsDir == "" {
		return fmt.Errorf("AppsDir not configured in execution context")
	}

	logger := ctx.Log()
	logger.Debug("app_bundle action starting",
		"url", url,
		"checksum", checksum,
		"appName", appName,
		"appsDir", ctx.AppsDir,
		"binaries", binaries,
		"symlinkApplications", symlinkApplications)

	// Detect archive format
	archiveFormat := detectArchiveFormatFromURL(url)
	if archiveFormat != "zip" && archiveFormat != "dmg" {
		return fmt.Errorf("app_bundle supports ZIP and DMG archives; got %s", archiveFormat)
	}

	// Download the archive
	reporter.Log("   Downloading: %s", url)
	archiveName := filepath.Base(url)
	archivePath := filepath.Join(ctx.WorkDir, archiveName)

	if err := downloadWithChecksum(ctx, url, archivePath, checksum); err != nil {
		return fmt.Errorf("download failed: %w", err)
	}

	// Extract based on archive format
	reporter.Log("   Extracting: %s", archiveName)
	extractDir := filepath.Join(ctx.WorkDir, "extracted")

	var extractErr error
	switch archiveFormat {
	case "zip":
		extractErr = extractZIP(archivePath, extractDir)
	case "dmg":
		extractErr = extractDMG(archivePath, extractDir)
	}
	if extractErr != nil {
		return fmt.Errorf("extraction failed: %w", extractErr)
	}

	// Find the .app bundle
	appPath, err := findAppBundle(extractDir, appName)
	if err != nil {
		return err
	}

	// Determine destination path
	// Format: $TSUKU_HOME/apps/<recipe-name>-<version>.app
	recipeName := ""
	if ctx.Recipe != nil {
		recipeName = ctx.Recipe.Metadata.Name
	}
	if recipeName == "" {
		recipeName = strings.TrimSuffix(appName, ".app")
	}
	destName := fmt.Sprintf("%s-%s.app", recipeName, ctx.Version)
	destPath := filepath.Join(ctx.AppsDir, destName)

	// Create AppsDir only once the archive has passed verification and
	// extraction, so a failed install leaves nothing under it.
	if err := os.MkdirAll(ctx.AppsDir, 0755); err != nil {
		return fmt.Errorf("failed to create apps directory: %w", err)
	}

	// Copy .app bundle to apps directory
	reporter.Log("   Installing: %s -> %s", appName, destPath)
	if err := copyDir(appPath, destPath); err != nil {
		return fmt.Errorf("failed to copy .app bundle: %w", err)
	}

	reporter.Log("   Installed: %s", destPath)

	// Initialize result for state tracking
	result := &AppBundleResult{
		AppPath:  destPath,
		Binaries: []string{},
	}

	// Expose CLI tools from the bundle as exec wrappers in the tool's bin/.
	// The install manager links bin/<name> into tools/current like any other
	// binary. A wrapper rather than a symlink keeps the file tsuku checksums
	// inside the tool directory while the bundle itself lives under apps/.
	if len(binaries) > 0 {
		binDir := filepath.Join(ctx.InstallDir, "bin")
		if err := os.MkdirAll(binDir, 0755); err != nil {
			return fmt.Errorf("failed to create bin directory: %w", err)
		}

		for _, binaryPath := range binaries {
			binaryName := filepath.Base(binaryPath)
			targetPath := filepath.Join(destPath, binaryPath)

			if _, err := os.Stat(targetPath); err != nil {
				return fmt.Errorf("binary not found in app bundle: %s", binaryPath)
			}
			// The path is single-quoted in the wrapper, so it must not
			// contain a quote or newline.
			if strings.ContainsAny(targetPath, "'\n") {
				return fmt.Errorf("unsupported character in binary path: %q", targetPath)
			}

			wrapper := fmt.Sprintf("#!/bin/sh\nexec '%s' \"$@\"\n", targetPath)
			if err := os.WriteFile(filepath.Join(binDir, binaryName), []byte(wrapper), 0755); err != nil {
				return fmt.Errorf("failed to write wrapper for %s: %w", binaryName, err)
			}

			reporter.Log("   Linked: %s -> %s", binaryName, targetPath)
			result.Binaries = append(result.Binaries, binaryName)
		}
	}

	// Create ~/Applications symlink for Launchpad/Spotlight integration
	if symlinkApplications {
		homeDir, err := os.UserHomeDir()
		if err == nil {
			applicationsDir := filepath.Join(homeDir, "Applications")
			// Ensure ~/Applications exists
			if err := os.MkdirAll(applicationsDir, 0755); err != nil {
				reporter.Warn("   could not create ~/Applications: %v", err)
			} else {
				// Use app_name for the symlink (e.g., "Visual Studio Code.app")
				applicationSymlink := filepath.Join(applicationsDir, appName)

				// Create symlink atomically
				if err := atomicSymlink(destPath, applicationSymlink); err != nil {
					reporter.Warn("   could not create ~/Applications symlink: %v", err)
				} else {
					reporter.Log("   Symlinked: %s -> %s", applicationSymlink, destPath)
					result.ApplicationSymlink = applicationSymlink
				}
			}
		}
	}

	// Store result for state tracking
	ctx.AppResult = result

	return nil
}

// detectArchiveFormatFromURL detects archive format from URL extension.
func detectArchiveFormatFromURL(url string) string {
	lower := strings.ToLower(url)
	if strings.HasSuffix(lower, ".zip") {
		return "zip"
	}
	if strings.HasSuffix(lower, ".dmg") {
		return "dmg"
	}
	if strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") {
		return "tar.gz"
	}
	return "unknown"
}

// downloadWithChecksum downloads a file and verifies its checksum.
func downloadWithChecksum(ctx *ExecutionContext, url, destPath, checksum string) error {
	// Use the download_file action for the actual download
	downloadAction := &DownloadFileAction{}
	params := map[string]interface{}{
		"url":      url,
		"dest":     filepath.Base(destPath),
		"checksum": checksum,
	}
	return downloadAction.Execute(ctx, params)
}

// extractZIP extracts a ZIP archive to the destination directory.
func extractZIP(archivePath, destDir string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return fmt.Errorf("failed to open ZIP: %w", err)
	}
	defer reader.Close()

	// App bundles are symlink-heavy (every .framework carries a Versions/Current
	// link), so this loop both creates symlinks from archive entries and writes
	// through them. Route everything via the contained root.
	root, err := openDestRoot(filepath.Dir(destDir), filepath.Base(destDir))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	for _, file := range reader.File {
		relPath := filepath.Clean(file.Name)
		if relPath == "" {
			relPath = "."
		}
		targetPath := filepath.Join(destDir, relPath)

		// Lexical pre-filter; the root is the containment guarantee.
		if !isPathWithinDirectory(targetPath, destDir) {
			return fmt.Errorf("ZIP contains path traversal: %s", file.Name)
		}

		if file.FileInfo().IsDir() {
			if err := root.MkdirAll(relPath, file.Mode().Perm()); err != nil {
				return fmt.Errorf("ZIP entry %q: %w", file.Name, err)
			}
			continue
		}

		// Ensure parent directory exists
		if err := root.MkdirAll(filepath.Dir(relPath), 0755); err != nil {
			return fmt.Errorf("ZIP entry %q: %w", file.Name, err)
		}

		// Handle symlinks
		if file.Mode()&os.ModeSymlink != 0 {
			rc, err := file.Open()
			if err != nil {
				return err
			}
			linkTarget, err := io.ReadAll(rc)
			rc.Close()
			if err != nil {
				return err
			}

			// Policy check on where the link may point.
			if err := validateSymlinkTarget(string(linkTarget), targetPath, destDir); err != nil {
				return err
			}

			if err := atomicSymlinkAt(root, string(linkTarget), relPath); err != nil {
				return fmt.Errorf("ZIP entry %q: %w", file.Name, err)
			}
			continue
		}

		// Extract regular file
		rc, err := file.Open()
		if err != nil {
			return err
		}

		outFile, err := root.OpenFile(relPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, file.Mode().Perm())
		if err != nil {
			rc.Close()
			return fmt.Errorf("ZIP entry %q: %w", file.Name, err)
		}

		_, err = io.Copy(outFile, rc)
		rc.Close()
		outFile.Close()
		if err != nil {
			return err
		}
	}

	return nil
}

// extractDMG extracts a DMG disk image to the destination directory.
// It uses hdiutil to mount the DMG, copies the contents, and unmounts.
// This function only works on macOS.
func extractDMG(dmgPath, destDir string) error {
	// Ensure destination directory exists
	if err := os.MkdirAll(destDir, 0755); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}

	// Create a temporary mount point
	mountPoint, err := os.MkdirTemp("", "tsuku-dmg-*")
	if err != nil {
		return fmt.Errorf("failed to create mount point: %w", err)
	}
	// Ensure cleanup of mount point directory
	defer os.RemoveAll(mountPoint)

	// Mount the DMG read-only without Finder interference
	// -nobrowse: Don't show in Finder
	// -readonly: Mount read-only
	// -mountpoint: Specify where to mount
	mountCmd := exec.Command("hdiutil", "attach", dmgPath,
		"-nobrowse", "-readonly", "-mountpoint", mountPoint)
	if output, err := mountCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to mount DMG: %w\nOutput: %s", err, string(output))
	}

	// Ensure we unmount even if copy fails
	defer func() {
		detachCmd := exec.Command("hdiutil", "detach", mountPoint, "-quiet", "-force")
		_ = detachCmd.Run() // Best effort; ignore errors on cleanup
	}()

	// Copy all contents from mount point to destination
	// We search for .app bundles and copy them
	entries, err := os.ReadDir(mountPoint)
	if err != nil {
		return fmt.Errorf("failed to read mount point: %w", err)
	}

	// Copy all entries (directories and files) from mount to dest
	for _, entry := range entries {
		srcPath := filepath.Join(mountPoint, entry.Name())
		dstPath := filepath.Join(destDir, entry.Name())

		// Skip hidden system files
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}

		// Get file info to handle symlinks properly
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("failed to get file info for %s: %w", entry.Name(), err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			// Handle symlinks (some DMGs use aliases/symlinks)
			linkTarget, err := os.Readlink(srcPath)
			if err != nil {
				return fmt.Errorf("failed to read symlink %s: %w", srcPath, err)
			}
			if err := os.Symlink(linkTarget, dstPath); err != nil {
				return fmt.Errorf("failed to create symlink %s: %w", dstPath, err)
			}
		} else if entry.IsDir() {
			// Copy directories (including .app bundles)
			if err := copyDir(srcPath, dstPath); err != nil {
				return fmt.Errorf("failed to copy %s: %w", entry.Name(), err)
			}
		} else {
			// Copy regular files
			if err := copyFile(srcPath, dstPath); err != nil {
				return fmt.Errorf("failed to copy file %s: %w", entry.Name(), err)
			}
		}
	}

	return nil
}

// findAppBundle searches for a .app bundle in the extracted directory.
func findAppBundle(extractDir, appName string) (string, error) {
	// First, try exact match at root level
	directPath := filepath.Join(extractDir, appName)
	if info, err := os.Stat(directPath); err == nil && info.IsDir() {
		return directPath, nil
	}

	// Search recursively (up to 2 levels deep)
	var found string
	err := filepath.Walk(extractDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() && info.Name() == appName {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil && err != filepath.SkipAll {
		return "", fmt.Errorf("error searching for .app bundle: %w", err)
	}

	if found == "" {
		return "", fmt.Errorf(".app bundle not found: %s in %s", appName, extractDir)
	}

	return found, nil
}

// copyDir recursively copies a directory.
func copyDir(src, dst string) error {
	// Remove existing destination if present
	if _, err := os.Stat(dst); err == nil {
		if err := os.RemoveAll(dst); err != nil {
			return fmt.Errorf("failed to remove existing destination: %w", err)
		}
	}

	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Calculate destination path
		relPath, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		dstPath := filepath.Join(dst, relPath)

		// Handle directories
		if info.IsDir() {
			return os.MkdirAll(dstPath, info.Mode())
		}

		// Handle symlinks
		if info.Mode()&os.ModeSymlink != 0 {
			linkTarget, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(linkTarget, dstPath)
		}

		// Copy regular files
		srcFile, err := os.Open(path)
		if err != nil {
			return err
		}
		defer srcFile.Close()

		dstFile, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode())
		if err != nil {
			return err
		}
		defer dstFile.Close()

		_, err = io.Copy(dstFile, srcFile)
		return err
	})
}
