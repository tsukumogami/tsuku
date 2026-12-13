package actions

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"path"
	"strings"
)

// validateChecksumAssetName rejects a checksum_asset value that could name a
// file outside the archive's release directory.
func validateChecksumAssetName(asset string) error {
	if strings.ContainsAny(asset, `/\`) {
		return fmt.Errorf("checksum_asset %q must be a file name, not a path: it may not contain '/'", asset)
	}
	if asset == "." || asset == ".." {
		return fmt.Errorf("checksum_asset %q must be a file name", asset)
	}
	return nil
}

// AppBundleChecksumAssetURL returns the URL of the checksum file named by
// asset, which sits in the same directory as archiveURL, and the archive's
// file name, which is the name the checksum file must list. Both values are
// expected to be template-expanded already.
//
// For archiveURL https://github.com/o/r/releases/download/v1.2.3/app.zip and
// asset checksums.txt it returns
// https://github.com/o/r/releases/download/v1.2.3/checksums.txt and app.zip.
func AppBundleChecksumAssetURL(archiveURL, asset string) (checksumURL, fileName string, err error) {
	if err := validateChecksumAssetName(asset); err != nil {
		return "", "", err
	}
	u, err := url.Parse(archiveURL)
	if err != nil {
		return "", "", fmt.Errorf("checksum_asset %q: invalid url %q: %w", asset, archiveURL, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return "", "", fmt.Errorf("checksum_asset %q requires an https:// url, got %q", asset, archiveURL)
	}
	fileName = path.Base(u.Path)
	if fileName == "" || fileName == "." || fileName == "/" || strings.HasSuffix(u.Path, "/") {
		return "", "", fmt.Errorf("checksum_asset %q: url %q does not name a file", asset, archiveURL)
	}
	u.Path = path.Join(path.Dir(u.Path), asset)
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), fileName, nil
}

// ParseChecksumAssetLine returns the SHA-256 that a checksum file lists for
// fileName. Lines are in sha256sum form, "<hex>  <name>" or "<hex> *<name>",
// and the name must equal fileName exactly. The value must be 64 hex
// characters; it is returned in lower case.
func ParseChecksumAssetLine(data []byte, fileName string) (string, error) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimSpace(line[len(fields[0]):])
		name = strings.TrimPrefix(name, "*")
		if name != fileName {
			continue
		}
		sum := strings.ToLower(fields[0])
		if !isSHA256Hex(sum) {
			return "", fmt.Errorf("the line for %q is not a 64-character hex SHA-256: %q", fileName, fields[0])
		}
		return sum, nil
	}
	if err := scanner.Err(); err != nil {
		return "", fmt.Errorf("reading checksum file: %w", err)
	}
	return "", fmt.Errorf("no line for %q", fileName)
}

func isSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ResolveAppBundleChecksumAsset fetches the checksum file an app_bundle step
// names in checksum_asset and returns the SHA-256 it lists for the step's
// archive. params must already be template-expanded. Plan generation calls it
// so the plan carries a literal checksum and Execute does no checksum_asset
// work. Every error names the asset and the archive's file name.
func ResolveAppBundleChecksumAsset(ctx context.Context, downloader Downloader, params map[string]interface{}) (string, error) {
	asset, _ := GetString(params, "checksum_asset")
	archiveURL, _ := GetString(params, "url")
	checksumURL, fileName, err := AppBundleChecksumAssetURL(archiveURL, asset)
	if err != nil {
		return "", err
	}
	if downloader == nil {
		return "", fmt.Errorf("checksum_asset %q for %q: no downloader available to fetch %s", asset, fileName, checksumURL)
	}

	result, err := downloader.Download(ctx, checksumURL)
	if err != nil {
		return "", fmt.Errorf("checksum_asset %q for %q: fetching %s failed: %w", asset, fileName, checksumURL, err)
	}
	defer func() { _ = result.Cleanup() }()

	data, err := os.ReadFile(result.AssetPath)
	if err != nil {
		return "", fmt.Errorf("checksum_asset %q for %q: reading %s failed: %w", asset, fileName, checksumURL, err)
	}
	sum, err := ParseChecksumAssetLine(data, fileName)
	if err != nil {
		return "", fmt.Errorf("checksum_asset %q for %q: %w", asset, fileName, err)
	}
	return sum, nil
}
