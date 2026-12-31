package actions

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// DownloadCache provides caching for downloaded files.
// Cache entries are stored in $TSUKU_HOME/cache/downloads/ with URL hash as filename.
type DownloadCache struct {
	cacheDir           string
	skipSecurityChecks bool
}

// downloadCacheEntry represents metadata for a cached download
type downloadCacheEntry struct {
	URL        string    `json:"url"`
	Checksum   string    `json:"checksum,omitempty"`    // Expected checksum if known
	ActualHash string    `json:"actual_hash,omitempty"` // Computed SHA256 of cached file
	Size       int64     `json:"size"`
	CachedAt   time.Time `json:"cached_at"`
}

// NewDownloadCache creates a new download cache.
// The cacheDir should be $TSUKU_HOME/cache/downloads.
func NewDownloadCache(cacheDir string) *DownloadCache {
	return &DownloadCache{cacheDir: cacheDir}
}

// SetSkipSecurityChecks disables symlink and permission checks on the cache directory.
// This is intended for CI environments where the cache directory is a symlink to a
// shared volume. Using this in production is unsafe and should only be enabled via
// --dangerously-suppress-security.
func (c *DownloadCache) SetSkipSecurityChecks(skip bool) {
	c.skipSecurityChecks = skip
}

// cacheKey generates a filesystem-safe cache key from a URL
func (c *DownloadCache) cacheKey(url string) string {
	hash := sha256.Sum256([]byte(url))
	return hex.EncodeToString(hash[:])
}

// cachePaths returns the paths to the cached file and its metadata
func (c *DownloadCache) cachePaths(url string) (filePath, metaPath string) {
	key := c.cacheKey(url)
	filePath = filepath.Join(c.cacheDir, key+".data")
	metaPath = filepath.Join(c.cacheDir, key+".meta")
	return
}

// Check looks up a cached download by URL.
// If found and valid, it copies the cached file to destPath and returns true.
// If checksum is provided, it verifies the cached file matches before returning.
// Returns (found, error) where found indicates cache hit.
func (c *DownloadCache) Check(url, destPath, expectedChecksum, checksumAlgo string) (bool, error) {
	if !c.skipSecurityChecks {
		// Security: Check for symlinks in cache path
		if hasSymlink, err := containsSymlink(c.cacheDir); err != nil {
			return false, fmt.Errorf("failed to check cache path for symlinks: %w", err)
		} else if hasSymlink {
			return false, fmt.Errorf("refusing to read from cache: path contains symlink: %s", c.cacheDir)
		}

		// Security: Validate directory permissions
		if err := validateCacheDirPermissions(c.cacheDir); err != nil {
			return false, fmt.Errorf("cache directory security check failed: %w", err)
		}
	}

	filePath, metaPath := c.cachePaths(url)

	// Check if cache entry exists
	meta, err := c.readMeta(metaPath)
	if err != nil {
		// Cache miss - no metadata found
		return false, nil
	}

	// Verify cached file exists
	info, err := os.Stat(filePath)
	if err != nil {
		// Cached file missing, clean up orphaned metadata
		os.Remove(metaPath)
		return false, nil
	}

	// Verify size matches
	if info.Size() != meta.Size {
		// Size mismatch - cache corrupted, clean up
		c.invalidate(url)
		return false, nil
	}

	// If checksum provided, verify it matches
	if expectedChecksum != "" {
		if checksumAlgo == "" {
			checksumAlgo = "sha256"
		}
		if err := VerifyChecksum(filePath, expectedChecksum, checksumAlgo); err != nil {
			// Checksum mismatch - cache corrupted or different version
			c.invalidate(url)
			return false, nil
		}
	}

	// Cache hit - copy to destination
	if err := copyFile(filePath, destPath); err != nil {
		return false, fmt.Errorf("failed to copy cached file: %w", err)
	}

	return true, nil
}

// CheckAny looks up a cached download under each of several candidate URLs,
// returning on the first key that hits.
//
// Cache entries are keyed by URL, and plan generation saves under whichever
// source actually served. Without a candidate-key probe, an install whose
// plan records several sources would miss a cache that already holds exactly
// the right bytes — and for an archive the size of a zig toolchain, that miss
// costs a 50 MB re-download.
//
// Trying another source's key is safe because every source in a list serves
// byte-identical content for the one pinned checksum, and Check's existing
// checksum verification is what proves it before the bytes are used.
//
// A single-element list behaves exactly as a direct Check call.
func (c *DownloadCache) CheckAny(urls []string, destPath, expectedChecksum, checksumAlgo string) (bool, error) {
	for _, url := range urls {
		found, err := c.Check(url, destPath, expectedChecksum, checksumAlgo)
		if err != nil {
			// Check only errors on cache-directory security and permission
			// problems, which are properties of the directory rather than of
			// the URL. They would repeat for every candidate, so surface the
			// first one instead of probing on.
			return false, err
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// Save stores a downloaded file in the cache.
// The file at sourcePath is copied to the cache.
// checksum is optional and stored for reference.
func (c *DownloadCache) Save(url, sourcePath, checksum string) error {
	if !c.skipSecurityChecks {
		// Security: Check for symlinks in cache path
		if hasSymlink, err := containsSymlink(c.cacheDir); err != nil {
			return fmt.Errorf("failed to check cache path for symlinks: %w", err)
		} else if hasSymlink {
			return fmt.Errorf("refusing to write to cache: path contains symlink: %s", c.cacheDir)
		}

		// Security: Validate existing directory permissions
		if err := validateCacheDirPermissions(c.cacheDir); err != nil {
			return fmt.Errorf("cache directory security check failed: %w", err)
		}
	}

	// Ensure cache directory exists with secure permissions (0700)
	if err := os.MkdirAll(c.cacheDir, 0700); err != nil {
		return fmt.Errorf("failed to create cache directory: %w", err)
	}

	filePath, metaPath := c.cachePaths(url)

	// Get source file info
	info, err := os.Stat(sourcePath)
	if err != nil {
		return fmt.Errorf("failed to stat source file: %w", err)
	}

	// Compute SHA256 of source file for integrity verification
	actualHash, err := computeSHA256(sourcePath)
	if err != nil {
		return fmt.Errorf("failed to compute hash: %w", err)
	}

	// Copy file to cache (atomic: write to temp, then rename)
	tempPath := filePath + ".tmp"
	if err := copyFile(sourcePath, tempPath); err != nil {
		return fmt.Errorf("failed to copy to cache: %w", err)
	}

	if err := os.Rename(tempPath, filePath); err != nil {
		os.Remove(tempPath)
		return fmt.Errorf("failed to finalize cache file: %w", err)
	}

	// Write metadata
	meta := downloadCacheEntry{
		URL:        url,
		Checksum:   checksum,
		ActualHash: actualHash,
		Size:       info.Size(),
		CachedAt:   time.Now(),
	}

	if err := c.writeMeta(metaPath, &meta); err != nil {
		// Best effort - don't fail if metadata write fails
		return nil
	}

	return nil
}

// Clear removes all cached downloads.
func (c *DownloadCache) Clear() error {
	entries, err := os.ReadDir(c.cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // Nothing to clear
		}
		return fmt.Errorf("failed to read cache directory: %w", err)
	}

	var removedCount int
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		path := filepath.Join(c.cacheDir, entry.Name())
		if err := os.Remove(path); err != nil {
			// Continue on error, try to remove as many as possible
			continue
		}
		removedCount++
	}

	return nil
}

// CacheInfo returns information about the cache contents
type CacheInfo struct {
	EntryCount int
	TotalSize  int64
}

// Info returns information about the current cache state
func (c *DownloadCache) Info() (*CacheInfo, error) {
	entries, err := os.ReadDir(c.cacheDir)
	if err != nil {
		if os.IsNotExist(err) {
			return &CacheInfo{}, nil
		}
		return nil, fmt.Errorf("failed to read cache directory: %w", err)
	}

	info := &CacheInfo{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		// Only count .data files as entries
		if filepath.Ext(entry.Name()) == ".data" {
			info.EntryCount++
			if fi, err := entry.Info(); err == nil {
				info.TotalSize += fi.Size()
			}
		}
	}

	return info, nil
}

// Lookup reports what the cache holds for url without copying it anywhere: the SHA-256
// and size of the cached bytes, as a DownloadResult whose AssetPath is empty (so its
// Cleanup is a no-op). It is for plan generation, which needs only the checksum and size
// of an artifact and would otherwise download it again on every evaluation.
//
// The bytes are hashed again on every lookup and must match the hash recorded when they
// were saved; an entry that does not match (including one with no recorded hash) is a miss.
// Errors from the cache directory's security checks are returned, as Check does, so the
// caller decides whether to fall back to the network.
func (c *DownloadCache) Lookup(url string) (*DownloadResult, bool, error) {
	if !c.skipSecurityChecks {
		if hasSymlink, err := containsSymlink(c.cacheDir); err != nil {
			return nil, false, fmt.Errorf("failed to check cache path for symlinks: %w", err)
		} else if hasSymlink {
			return nil, false, fmt.Errorf("refusing to read from cache: path contains symlink: %s", c.cacheDir)
		}
		if err := validateCacheDirPermissions(c.cacheDir); err != nil {
			return nil, false, fmt.Errorf("cache directory security check failed: %w", err)
		}
	}

	filePath, metaPath := c.cachePaths(url)
	meta, err := c.readMeta(metaPath)
	if err != nil {
		return nil, false, nil
	}
	info, err := os.Stat(filePath)
	if err != nil || info.Size() != meta.Size {
		return nil, false, nil
	}
	hash, err := computeSHA256(filePath)
	if err != nil || hash != meta.ActualHash {
		c.invalidate(url)
		return nil, false, nil
	}
	return &DownloadResult{Checksum: hash, Size: info.Size()}, true, nil
}

// cachedFile returns where the bytes for url are kept, whether they exist or not.
func (c *DownloadCache) cachedFile(url string) string {
	filePath, _ := c.cachePaths(url)
	return filePath
}

// invalidate removes a cache entry
func (c *DownloadCache) invalidate(url string) {
	filePath, metaPath := c.cachePaths(url)
	os.Remove(filePath)
	os.Remove(metaPath)
}

// readMeta reads cache entry metadata
func (c *DownloadCache) readMeta(metaPath string) (*downloadCacheEntry, error) {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, err
	}

	var meta downloadCacheEntry
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}

	return &meta, nil
}

// writeMeta writes cache entry metadata atomically
func (c *DownloadCache) writeMeta(metaPath string, meta *downloadCacheEntry) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}

	tempPath := metaPath + ".tmp"
	if err := os.WriteFile(tempPath, data, 0644); err != nil {
		return err
	}

	if err := os.Rename(tempPath, metaPath); err != nil {
		os.Remove(tempPath)
		return err
	}

	return nil
}

// copyFile copies a file from src to dst
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	dstFile, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}

	return dstFile.Sync()
}

// computeSHA256 computes the SHA256 hash of a file
func computeSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

// containsSymlink checks if a path or any of its parent components is a symlink.
// This prevents symlink attacks where an attacker could redirect cache writes.
func containsSymlink(path string) (bool, error) {
	// Clean and make absolute
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false, err
	}

	// Check each component of the path
	current := absPath
	for current != "/" && current != "." {
		info, err := os.Lstat(current)
		if err != nil {
			if os.IsNotExist(err) {
				// Path doesn't exist yet, check parent
				current = filepath.Dir(current)
				continue
			}
			return false, err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return true, nil
		}

		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}

	return false, nil
}

// validateCacheDirPermissions ensures the cache directory has secure permissions (0700).
// Returns an error if the directory exists with insecure permissions.
// Exception: read-only directories (e.g., container bind mounts) bypass permission checks
// since they cannot be used to write malicious content.
func validateCacheDirPermissions(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil // Directory doesn't exist yet, will be created with correct permissions
		}
		return err
	}

	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("cache directory is a symlink: %s", path)
	}

	if !info.IsDir() {
		return fmt.Errorf("cache path is not a directory: %s", path)
	}

	// Check if directory is writable - if not (read-only mount), skip permission check.
	// Read-only mounts are secure because they cannot be used to write malicious content.
	// This is common in container environments where the cache is mounted read-only.
	testFile := filepath.Join(path, ".tsuku-perm-check")
	f, err := os.OpenFile(testFile, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		// Directory is read-only, skip permission check
		return nil
	}
	f.Close()
	os.Remove(testFile)

	// Check permissions (owner-only: 0700)
	// We only check the permission bits, ignoring file type bits
	perm := info.Mode().Perm()
	if perm&0077 != 0 {
		return fmt.Errorf("cache directory has insecure permissions %o (should be 0700): %s", perm, path)
	}

	return nil
}
