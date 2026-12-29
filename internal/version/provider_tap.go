package version

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/bottletag"
	"github.com/tsukumogami/tsuku/internal/secrets"
)

// TapProvider resolves versions from third-party Homebrew taps via GitHub.
// It fetches formula files directly from GitHub raw content and parses them
// to extract version, bottle URLs, and checksums.
type TapProvider struct {
	resolver   *Resolver
	tap        string // e.g., "hashicorp/tap"
	formula    string // e.g., "terraform"
	httpClient *http.Client
}

// TapVersionInfo contains parsed metadata from a tap formula.
// This is an internal type used during parsing; the provider returns
// standard VersionInfo with Metadata map.
type TapVersionInfo struct {
	Version   string            // e.g., "1.7.0"
	Formula   string            // Full formula name
	BottleURL string            // Platform-specific bottle URL
	Checksum  string            // SHA256 checksum for this platform
	Extra     map[string]string // Additional metadata
}

// NewTapProvider creates a provider for third-party Homebrew taps
func NewTapProvider(resolver *Resolver, tap, formula string) *TapProvider {
	return &TapProvider{
		resolver:   resolver,
		tap:        tap,
		formula:    formula,
		httpClient: resolver.httpClient,
	}
}

// formulaLocations returns the possible paths where a formula file might be located
// in a Homebrew tap repository.
var formulaLocations = []string{
	"Formula/%s.rb",
	"HomebrewFormula/%s.rb",
	"%s.rb", // root directory
}

// errFormulaFileMissing means the tap has no file at that path.
var errFormulaFileMissing = errors.New("formula not found")

// ResolveLatest returns the latest version from the tap formula.
// The returned VersionInfo includes Metadata with "bottle_url", "checksum",
// "formula", and "tap" fields.
func (p *TapProvider) ResolveLatest(ctx context.Context) (*VersionInfo, error) {
	// Parse tap into owner and repo
	owner, repo, err := parseTap(p.tap)
	if err != nil {
		return nil, err
	}

	// Try to fetch formula from different possible locations
	var content string
	var fetchErr error
	for _, loc := range formulaLocations {
		path := fmt.Sprintf(loc, p.formula)
		content, fetchErr = p.fetchFormulaFile(ctx, owner, repo, path)
		if fetchErr == nil {
			break
		}
		// If we hit a rate limit error, return it immediately rather than trying other paths
		if _, ok := fetchErr.(*GitHubRateLimitError); ok {
			return nil, fetchErr
		}
		// Only a missing file says the formula may be somewhere else. After
		// any other failure nobody knows whether it's there.
		if !errors.Is(fetchErr, errFormulaFileMissing) {
			return nil, fmt.Errorf("couldn't look up formula '%s' in tap '%s': %w", p.formula, p.tap, fetchErr)
		}
	}
	if content == "" {
		return nil, fmt.Errorf("formula '%s' not found in tap '%s'", p.formula, p.tap)
	}

	// Parse the formula file
	info, err := parseFormulaFile(content)
	if err != nil {
		return nil, fmt.Errorf("failed to parse formula '%s': %w", p.formula, err)
	}

	// Build base metadata (always available)
	metadata := map[string]string{
		"formula": p.formula,
		"tap":     p.tap,
	}

	// Try to extract bottle information if available
	// Many third-party taps (like hashicorp/tap) don't use bottles,
	// so we make this optional and still return the version.
	goos := runtime.GOOS
	goarch := runtime.GOARCH
	platformTags := getPlatformTags(goos, goarch, bottletag.HostMacOSVersion())
	if len(platformTags) > 0 && info.RootURL != "" {
		// Find first matching platform
		for _, tag := range platformTags {
			if cs, ok := info.Checksums[tag]; ok {
				bottleURL := buildBottleURL(info.RootURL, p.formula, info.Version, tag)
				metadata["bottle_url"] = bottleURL
				metadata["checksum"] = "sha256:" + cs
				break
			}
		}
	}

	return &VersionInfo{
		Tag:      info.Version,
		Version:  info.Version,
		Metadata: metadata,
	}, nil
}

// ResolveVersion resolves a specific version for the tap formula.
// For tap formulas, we can only resolve the version that's currently in the formula file.
func (p *TapProvider) ResolveVersion(ctx context.Context, version string) (*VersionInfo, error) {
	// Get the latest version first
	info, err := p.ResolveLatest(ctx)
	if err != nil {
		return nil, err
	}

	// Validate that the requested version matches what's in the formula
	if info.Version != version {
		return nil, fmt.Errorf("version %s not found for formula %s in tap %s (current version is %s)",
			version, p.formula, p.tap, info.Version)
	}

	return info, nil
}

// SourceDescription returns a human-readable source description
func (p *TapProvider) SourceDescription() string {
	return fmt.Sprintf("Tap:%s/%s", p.tap, p.formula)
}

// parseTap splits a tap string (e.g., "hashicorp/tap") into owner and repo parts.
// The repo is prefixed with "homebrew-" for the GitHub repository name.
func parseTap(tap string) (owner, repo string, err error) {
	parts := strings.Split(tap, "/")
	if len(parts) != 2 {
		return "", "", fmt.Errorf("invalid tap format: %s (expected owner/repo)", tap)
	}
	owner = parts[0]
	repo = "homebrew-" + parts[1]
	return owner, repo, nil
}

// fetchFormulaFile fetches a formula file from GitHub raw content.
// URL format: https://raw.githubusercontent.com/{owner}/{repo}/HEAD/{path}
// If GITHUB_TOKEN is set, it will be used for authentication to increase rate limits.
func (p *TapProvider) fetchFormulaFile(ctx context.Context, owner, repo, path string) (string, error) {
	url := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/HEAD/%s", owner, repo, path)

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	// Add GitHub token for authentication if available
	token, _ := secrets.Get("github_token")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := p.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to fetch formula: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%w at %s", errFormulaFileMissing, path)
	}

	// Handle rate limiting (403 with rate limit headers)
	if resp.StatusCode == http.StatusForbidden {
		return "", p.parseRateLimitError(resp, token != "")
	}

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub returned status %d", resp.StatusCode)
	}

	// Limit response size (10MB should be more than enough for any formula)
	limitedReader := io.LimitReader(resp.Body, 10*1024*1024)
	body, err := io.ReadAll(limitedReader)
	if err != nil {
		return "", fmt.Errorf("failed to read formula: %w", err)
	}

	return string(body), nil
}

// parseRateLimitError extracts rate limit information from GitHub response headers
// and returns a GitHubRateLimitError with actionable information.
func (p *TapProvider) parseRateLimitError(resp *http.Response, authenticated bool) error {
	limit := parseIntHeader(resp, "X-RateLimit-Limit", 60)
	remaining := parseIntHeader(resp, "X-RateLimit-Remaining", 0)
	resetUnix := parseIntHeader(resp, "X-RateLimit-Reset", 0)

	var resetTime time.Time
	if resetUnix > 0 {
		resetTime = time.Unix(int64(resetUnix), 0)
	} else {
		// Default to 1 hour from now if header not present
		resetTime = time.Now().Add(time.Hour)
	}

	return &GitHubRateLimitError{
		Limit:         limit,
		Remaining:     remaining,
		ResetTime:     resetTime,
		Authenticated: authenticated,
		Context:       GitHubContextVersionResolution,
	}
}

// parseIntHeader extracts an integer value from a response header.
// Returns defaultVal if the header is missing or cannot be parsed.
func parseIntHeader(resp *http.Response, name string, defaultVal int) int {
	val := resp.Header.Get(name)
	if val == "" {
		return defaultVal
	}
	i, err := strconv.Atoi(val)
	if err != nil {
		return defaultVal
	}
	return i
}
