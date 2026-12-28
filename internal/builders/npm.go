package builders

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

const (
	// maxNpmResponseSize limits response body to prevent memory exhaustion (10MB)
	maxNpmResponseSize = 10 * 1024 * 1024
)

// npmPackageResponse represents the npm registry API response for a package
type npmPackageResponse struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Homepage    string `json:"homepage"`
	Repository  any    `json:"repository"` // can be string or object
	DistTags    struct {
		Latest string `json:"latest"`
	} `json:"dist-tags"`
	Versions map[string]npmVersionInfo `json:"versions"`
}

// npmVersionInfo represents version-specific metadata
type npmVersionInfo struct {
	Bin any `json:"bin"` // can be string or map[string]string
}

// Pre-compile regex for npm package name validation
// npm package names follow these rules:
// - Can be scoped (@scope/package) or unscoped (package)
// - Must be lowercase
// - Can contain hyphens, dots, underscores
// - Max length: 214 characters
var npmPackageNameRegex = regexp.MustCompile(`^(@[a-z0-9][\w.-]*/)?[a-z0-9][\w.-]*$`)

// npmDownloadsResponse represents the npm downloads API response.
type npmDownloadsResponse struct {
	Downloads int `json:"downloads"`
}

// NpmBuilder generates recipes for Node.js packages from npm registry
type NpmBuilder struct {
	httpClient      *http.Client
	npmRegistryURL  string
	npmDownloadsURL string
	// cachedPackageInfo stores the last fetchPackageInfo response so that
	// AuthoritativeBinaryNames() can return bin data without re-fetching.
	// Populated during Build() and read by the orchestrator via
	// the BinaryNameProvider interface (#1938).
	cachedPackageInfo *npmPackageResponse
}

// NewNpmBuilder creates a new NpmBuilder with the given HTTP client.
// If httpClient is nil, a default client with timeouts will be created.
func NewNpmBuilder(httpClient *http.Client) *NpmBuilder {
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 60 * time.Second,
		}
	}
	return &NpmBuilder{
		httpClient:      httpClient,
		npmRegistryURL:  "https://registry.npmjs.org",
		npmDownloadsURL: "https://api.npmjs.org",
	}
}

// NewNpmBuilderWithBaseURL creates a new NpmBuilder with custom registry URL (for testing)
func NewNpmBuilderWithBaseURL(httpClient *http.Client, baseURL string) *NpmBuilder {
	b := NewNpmBuilder(httpClient)
	b.npmRegistryURL = baseURL
	b.npmDownloadsURL = baseURL
	return b
}

// Name returns the builder identifier
func (b *NpmBuilder) Name() string {
	return "npm"
}

// RequiresLLM returns false as this builder uses ecosystem APIs, not LLM.
func (b *NpmBuilder) RequiresLLM() bool {
	return false
}

// CanBuild checks if the package exists on npm registry
func (b *NpmBuilder) CanBuild(ctx context.Context, req BuildRequest) (bool, error) {
	packageName := req.Package
	if !isValidNpmPackageNameForBuilder(packageName) {
		return false, nil
	}

	// Query npm registry API to check if package exists
	_, err := b.fetchPackageInfo(ctx, packageName)
	if err != nil {
		// Not found is not an error - just means we can't build it
		if strings.Contains(err.Error(), "not found") {
			return false, nil
		}
		return false, err
	}

	return true, nil
}

// NewSession creates a new build session for the given request.
func (b *NpmBuilder) NewSession(ctx context.Context, req BuildRequest, opts *SessionOptions) (BuildSession, error) {
	return NewDeterministicSession(b.Build, req), nil
}

// Build generates a recipe for the package
func (b *NpmBuilder) Build(ctx context.Context, req BuildRequest) (*BuildResult, error) {
	if !isValidNpmPackageNameForBuilder(req.Package) {
		return nil, fmt.Errorf("invalid package name: %s", req.Package)
	}

	// Fetch package metadata from npm registry
	pkgInfo, err := b.fetchPackageInfo(ctx, req.Package)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch package info: %w", err)
	}

	// Cache the response for BinaryNameProvider (#1938)
	b.cachedPackageInfo = pkgInfo

	result := &BuildResult{
		Source:   fmt.Sprintf("npm:%s", req.Package),
		Warnings: []string{},
	}

	// Discover executables from bin field
	executables, execWarnings := b.discoverExecutables(pkgInfo)
	result.Warnings = append(result.Warnings, execWarnings...)

	// Determine homepage
	homepage := pkgInfo.Homepage
	if homepage == "" {
		// Try repository field
		homepage = extractRepositoryURL(pkgInfo.Repository)
	}

	// Build the recipe
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        req.Package,
			Description: pkgInfo.Description,
			Homepage:    homepage,
		},
		Version: recipe.VersionSection{},
		Steps: []recipe.Step{
			{
				Action: "npm_install",
				Params: map[string]interface{}{
					"package":     req.Package,
					"executables": executables,
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: fmt.Sprintf("%s --version", executables[0]),
		},
	}

	result.Recipe = r
	return result, nil
}

// fetchPackageInfo fetches package metadata from npm registry API
func (b *NpmBuilder) fetchPackageInfo(ctx context.Context, packageName string) (*npmPackageResponse, error) {
	baseURL, err := url.Parse(b.npmRegistryURL)
	if err != nil {
		return nil, fmt.Errorf("invalid base URL: %w", err)
	}

	// Handle scoped packages (@scope/package)
	apiURL := baseURL.JoinPath(packageName)

	req, err := http.NewRequestWithContext(ctx, "GET", apiURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	req.Header.Set("User-Agent", "tsuku/1.0 (https://github.com/tsukumogami/tsuku)")
	req.Header.Set("Accept", "application/json")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch package info: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("package %s not found on npm", packageName)
	}

	if resp.StatusCode == 429 {
		return nil, fmt.Errorf("npm rate limit exceeded")
	}

	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("npm returned status %d", resp.StatusCode)
	}

	// Validate content type
	contentType := resp.Header.Get("Content-Type")
	if !strings.HasPrefix(contentType, "application/json") {
		return nil, fmt.Errorf("unexpected content-type: %s", contentType)
	}

	// Limit response size
	limitedReader := io.LimitReader(resp.Body, maxNpmResponseSize)

	var pkgResp npmPackageResponse
	if err := json.NewDecoder(limitedReader).Decode(&pkgResp); err != nil {
		return nil, fmt.Errorf("failed to parse response: %w", err)
	}

	return &pkgResp, nil
}

// discoverExecutables extracts executable names from the bin field
// Returns the executables list and any warnings generated during discovery
func (b *NpmBuilder) discoverExecutables(pkgInfo *npmPackageResponse) ([]string, []string) {
	var warnings []string

	// Get latest version
	latestVersion := pkgInfo.DistTags.Latest
	if latestVersion == "" {
		warnings = append(warnings, "No latest version found; using package name as executable")
		return []string{pkgInfo.Name}, warnings
	}

	// Get version info
	versionInfo, ok := pkgInfo.Versions[latestVersion]
	if !ok {
		warnings = append(warnings, fmt.Sprintf("Version %s not found in versions; using package name as executable", latestVersion))
		return []string{pkgInfo.Name}, warnings
	}

	// Parse bin field
	executables := parseBinField(versionInfo.Bin, pkgInfo.Name)
	if len(executables) == 0 {
		warnings = append(warnings, "No bin field found; using package name as executable")
		return []string{pkgInfo.Name}, warnings
	}

	return executables, warnings
}

// parseBinField extracts executable names from the bin field.
// The bin field can be:
// - string: the executable name equals the (unscoped) package name
// - map[string]string: keys are executable names, values are paths
//
// packageName is required so that string-type bin values can derive the
// executable name. For scoped packages (@scope/tool), the scope prefix
// is stripped so the executable name is "tool".
func parseBinField(bin any, packageName string) []string {
	if bin == nil {
		return nil
	}

	switch v := bin.(type) {
	case string:
		name := unscopedPackageName(packageName)
		if isValidExecutableName(name) {
			return []string{name}
		}
		return nil
	case map[string]any:
		var executables []string
		for name := range v {
			if isValidExecutableName(name) {
				executables = append(executables, name)
			}
		}
		sortExecutables(executables, unscopedPackageName(packageName))
		return executables
	}

	return nil
}

// unscopedPackageName strips the @scope/ prefix from scoped npm package names.
// For unscoped names it returns the input unchanged.
func unscopedPackageName(name string) string {
	if idx := strings.LastIndex(name, "/"); idx >= 0 && strings.HasPrefix(name, "@") {
		return name[idx+1:]
	}
	return name
}

// extractRepositoryURL extracts URL from repository field
// Repository can be a string URL or an object with "url" field
func extractRepositoryURL(repo any) string {
	if repo == nil {
		return ""
	}

	switch v := repo.(type) {
	case string:
		return cleanRepositoryURL(v)
	case map[string]any:
		if urlVal, ok := v["url"].(string); ok {
			return cleanRepositoryURL(urlVal)
		}
	}

	return ""
}

// cleanRepositoryURL cleans up repository URLs
// Handles git+https://, git://, and .git suffix
func cleanRepositoryURL(rawURL string) string {
	// Remove git+ prefix
	url := strings.TrimPrefix(rawURL, "git+")
	// Remove .git suffix
	url = strings.TrimSuffix(url, ".git")
	// Convert git:// to https://
	url = strings.Replace(url, "git://", "https://", 1)
	return url
}

// isValidNpmPackageNameForBuilder validates an npm package name
func isValidNpmPackageNameForBuilder(name string) bool {
	if name == "" || len(name) > 214 {
		return false
	}

	// Reject dangerous patterns
	if strings.Contains(name, "..") || strings.Contains(name, "\\") {
		return false
	}

	// Must be lowercase (npm requires lowercase)
	if strings.ToLower(name) != name {
		return false
	}

	return npmPackageNameRegex.MatchString(name)
}

// AuthoritativeBinaryNames returns the executable names from the cached
// npm registry response. This implements BinaryNameProvider so the
// orchestrator can cross-check recipe executables against registry metadata.
//
// Returns nil if Build() hasn't been called yet (no cached data), or if the
// package has no bin field or no latest version tag.
//
// This method intentionally differs from discoverExecutables() in its return
// contract. discoverExecutables() always returns at least one name (falling
// back to the package name when the bin field is missing or the latest version
// can't be found), because the recipe needs an executable list to function.
// AuthoritativeBinaryNames() returns nil when there's no authoritative registry
// data, so the orchestrator knows to skip correction rather than overwrite the
// recipe with a fallback guess. Extracting a shared helper would conflate these
// two behaviors.
func (b *NpmBuilder) AuthoritativeBinaryNames() []string {
	if b.cachedPackageInfo == nil {
		return nil
	}

	// Get bin from latest version. Unlike discoverExecutables(), no
	// fallback to package name -- nil signals "no authoritative data."
	latestVersion := b.cachedPackageInfo.DistTags.Latest
	if latestVersion == "" {
		return nil
	}

	versionInfo, ok := b.cachedPackageInfo.Versions[latestVersion]
	if !ok {
		return nil
	}

	return parseBinField(versionInfo.Bin, b.cachedPackageInfo.Name)
}

// Probe checks if a package exists on npm and returns quality metadata.
func (b *NpmBuilder) Probe(ctx context.Context, name string) (*ProbeResult, error) {
	info, err := b.fetchPackageInfo(ctx, name)
	if err != nil {
		return nil, nil
	}
	result := &ProbeResult{
		Source:        name,
		VersionCount:  len(info.Versions),
		HasRepository: extractRepositoryURL(info.Repository) != "",
	}
	// Fetch weekly downloads from the separate downloads API.
	// Failure is non-fatal: we fall back to version count for filtering.
	result.Downloads = b.fetchWeeklyDownloads(ctx, name)
	return result, nil
}

// npmSearchResponse represents the npm registry search API response.
type npmSearchResponse struct {
	Objects []struct {
		Package struct {
			Name string `json:"name"`
		} `json:"package"`
	} `json:"objects"`
	Total int `json:"total"`
}

// Discover lists popular CLI packages from npm by searching for packages
// with the "cli" keyword, sorted by popularity. It paginates through results
// up to the requested limit (max 1000) and fetches weekly download counts
// for each candidate. Rate limited to 2 requests/second.
func (b *NpmBuilder) Discover(ctx context.Context, limit int) ([]DiscoveryCandidate, error) {
	if limit <= 0 {
		return nil, nil
	}
	const maxLimit = 1000
	if limit > maxLimit {
		limit = maxLimit
	}

	const pageSize = 250
	var candidates []DiscoveryCandidate
	offset := 0

	for len(candidates) < limit {
		select {
		case <-ctx.Done():
			return candidates, ctx.Err()
		default:
		}

		baseURL, err := url.Parse(b.npmRegistryURL)
		if err != nil {
			return nil, fmt.Errorf("invalid base URL: %w", err)
		}
		apiURL := baseURL.JoinPath("-", "v1", "search")

		q := apiURL.Query()
		q.Set("text", "keywords:cli")
		q.Set("popularity", "1.0")
		q.Set("size", fmt.Sprintf("%d", pageSize))
		q.Set("from", fmt.Sprintf("%d", offset))
		apiURL.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, "GET", apiURL.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("create search request: %w", err)
		}
		req.Header.Set("User-Agent", "tsuku/1.0 (https://github.com/tsukumogami/tsuku)")
		req.Header.Set("Accept", "application/json")

		resp, err := b.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("fetch npm search page at offset %d: %w", offset, err)
		}

		if resp.StatusCode == 429 {
			resp.Body.Close()
			return nil, fmt.Errorf("npm rate limit exceeded at offset %d", offset)
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			return nil, fmt.Errorf("npm returned status %d at offset %d", resp.StatusCode, offset)
		}

		limitedReader := io.LimitReader(resp.Body, maxNpmResponseSize)
		var searchResp npmSearchResponse
		if err := json.NewDecoder(limitedReader).Decode(&searchResp); err != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("parse npm search response at offset %d: %w", offset, err)
		}
		resp.Body.Close()

		if len(searchResp.Objects) == 0 {
			break
		}

		for _, obj := range searchResp.Objects {
			if len(candidates) >= limit {
				break
			}

			name := obj.Package.Name
			if name == "" {
				continue
			}

			// Rate limit: 2 req/s for download count fetches.
			select {
			case <-ctx.Done():
				return candidates, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}

			downloads := b.fetchWeeklyDownloads(ctx, name)
			candidates = append(candidates, DiscoveryCandidate{
				Name:      name,
				Downloads: downloads,
			})
		}

		// If we got fewer than a full page, there are no more results.
		if len(searchResp.Objects) < pageSize {
			break
		}

		offset += pageSize

		// Rate limit: 2 req/s between search pages.
		select {
		case <-ctx.Done():
			return candidates, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}

	return candidates, nil
}

// fetchWeeklyDownloads fetches the last-week download count from the npm downloads API.
// Returns 0 on any error.
func (b *NpmBuilder) fetchWeeklyDownloads(ctx context.Context, name string) int {
	baseURL, err := url.Parse(b.npmDownloadsURL)
	if err != nil {
		return 0
	}
	apiURL := baseURL.JoinPath("downloads", "point", "last-week", name)

	req, err := http.NewRequestWithContext(ctx, "GET", apiURL.String(), nil)
	if err != nil {
		return 0
	}
	req.Header.Set("User-Agent", "tsuku/1.0 (https://github.com/tsukumogami/tsuku)")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		return 0
	}

	var dlResp npmDownloadsResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&dlResp); err != nil {
		return 0
	}
	return dlResp.Downloads
}
