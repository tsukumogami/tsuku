package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// testDownloader implements actions.Downloader for testing plan generation.
// It downloads files using a custom HTTP client and computes checksums.
type testDownloader struct {
	httpClient *http.Client
}

// newTestDownloader creates a test downloader with the given HTTP client.
func newTestDownloader(client *http.Client) *testDownloader {
	return &testDownloader{httpClient: client}
}

// Download implements actions.Downloader.
func (d *testDownloader) Download(ctx context.Context, url string) (*actions.DownloadResult, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	resp, err := d.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to download: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("bad status: %s", resp.Status)
	}

	// Create temp directory for this download
	downloadDir, err := os.MkdirTemp("", "test-download-")
	if err != nil {
		return nil, fmt.Errorf("failed to create temp directory: %w", err)
	}

	// Determine filename from URL
	filename := filepath.Base(url)
	if idx := strings.Index(filename, "?"); idx != -1 {
		filename = filename[:idx]
	}
	if filename == "" || filename == "." {
		filename = "download"
	}
	destPath := filepath.Join(downloadDir, filename)

	// Create destination file
	out, err := os.Create(destPath)
	if err != nil {
		os.RemoveAll(downloadDir)
		return nil, fmt.Errorf("failed to create file: %w", err)
	}
	defer out.Close()

	// Use TeeReader to compute hash while writing
	hash := sha256.New()
	reader := io.TeeReader(resp.Body, hash)

	size, err := io.Copy(out, reader)
	if err != nil {
		out.Close()
		os.RemoveAll(downloadDir)
		return nil, fmt.Errorf("failed to write file: %w", err)
	}

	checksum := hex.EncodeToString(hash.Sum(nil))

	return &actions.DownloadResult{
		AssetPath: destPath,
		Checksum:  checksum,
		Size:      size,
	}, nil
}

func TestShouldExecuteForPlatform(t *testing.T) {
	tests := []struct {
		name       string
		when       *recipe.WhenClause
		targetOS   string
		targetArch string
		want       bool
	}{
		{
			name:       "empty when - always execute",
			when:       &recipe.WhenClause{},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
		{
			name:       "nil when - always execute",
			when:       nil,
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
		{
			name:       "matching OS",
			when:       &recipe.WhenClause{OS: []string{"linux"}},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
		{
			name:       "non-matching OS",
			when:       &recipe.WhenClause{OS: []string{"darwin"}},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       false,
		},
		{
			name:       "matching platform tuple",
			when:       &recipe.WhenClause{Platform: []string{"linux/amd64"}},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
		{
			name:       "non-matching platform tuple",
			when:       &recipe.WhenClause{Platform: []string{"linux/arm64"}},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       false,
		},
		{
			name:       "matching OS with any arch",
			when:       &recipe.WhenClause{OS: []string{"linux"}},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
		{
			name:       "matching OS with different arch",
			when:       &recipe.WhenClause{OS: []string{"linux"}},
			targetOS:   "linux",
			targetArch: "arm64",
			want:       true,
		},
		{
			name:       "package_manager ignored for plan",
			when:       &recipe.WhenClause{PackageManager: "apt"},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true, // package_manager is a runtime check, not plan-time
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := recipe.NewMatchTarget(tt.targetOS, tt.targetArch, "", "", "")
			got := shouldExecuteForPlatform(tt.when, target)
			if got != tt.want {
				t.Errorf("shouldExecuteForPlatform() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsDownloadAction(t *testing.T) {
	tests := []struct {
		action string
		want   bool
	}{
		{"download", true},
		{"download_archive", true},
		{"github_archive", true},
		{"github_file", true},
		{"homebrew", true},
		{"extract", false},
		{"install_binaries", false},
		{"run_command", false},
		{"npm_install", false},
		{"unknown_action", false},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			got := isDownloadAction(tt.action)
			if got != tt.want {
				t.Errorf("isDownloadAction(%q) = %v, want %v", tt.action, got, tt.want)
			}
		})
	}
}

func TestExtractDownloadURL(t *testing.T) {
	vars := map[string]string{
		"version": "1.2.3",
		"os":      "linux",
		"arch":    "amd64",
	}

	tests := []struct {
		name        string
		action      string
		params      map[string]interface{}
		wantURL     string
		expectError bool
	}{
		{
			name:   "download action",
			action: "download",
			params: map[string]interface{}{
				"url": "https://example.com/file.tar.gz",
			},
			wantURL: "https://example.com/file.tar.gz",
		},
		{
			name:   "download_archive action",
			action: "download_archive",
			params: map[string]interface{}{
				"url": "https://example.com/archive.zip",
			},
			wantURL: "https://example.com/archive.zip",
		},
		{
			name:        "download missing url",
			action:      "download",
			params:      map[string]interface{}{},
			expectError: true,
		},
		{
			name:   "github_archive with asset_pattern",
			action: "github_archive",
			params: map[string]interface{}{
				"repo":          "owner/repo",
				"asset_pattern": "tool-linux-amd64.tar.gz",
			},
			wantURL: "https://github.com/owner/repo/releases/download/v1.2.3/tool-linux-amd64.tar.gz",
		},
		{
			name:   "github_file with file",
			action: "github_file",
			params: map[string]interface{}{
				"repo": "owner/repo",
				"file": "binary",
			},
			wantURL: "https://github.com/owner/repo/releases/download/v1.2.3/binary",
		},
		{
			name:        "github_archive missing repo",
			action:      "github_archive",
			params:      map[string]interface{}{"asset_pattern": "file.tar.gz"},
			expectError: true,
		},
		{
			name:        "github_archive missing asset",
			action:      "github_archive",
			params:      map[string]interface{}{"repo": "owner/repo"},
			expectError: true,
		},
		{
			name:    "homebrew returns empty",
			action:  "homebrew",
			params:  map[string]interface{}{"formula": "test"},
			wantURL: "", // homebrew bottles skip checksum
		},
		{
			name:    "unknown action returns empty",
			action:  "unknown",
			params:  map[string]interface{}{},
			wantURL: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			url, err := extractDownloadURL(tt.action, tt.params, vars)

			if tt.expectError {
				if err == nil {
					t.Error("expected error but got none")
				}
				return
			}

			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}

			if url != tt.wantURL {
				t.Errorf("extractDownloadURL() = %q, want %q", url, tt.wantURL)
			}
		})
	}
}

func TestExpandParams(t *testing.T) {
	vars := map[string]string{
		"version": "1.0.0",
		"os":      "linux",
		"arch":    "amd64",
	}

	tests := []struct {
		name   string
		params map[string]interface{}
		want   map[string]interface{}
	}{
		{
			name:   "simple string expansion",
			params: map[string]interface{}{"url": "https://example.com/{version}/file.tar.gz"},
			want:   map[string]interface{}{"url": "https://example.com/1.0.0/file.tar.gz"},
		},
		{
			name:   "multiple variables in one string",
			params: map[string]interface{}{"url": "https://example.com/{version}/{os}-{arch}.tar.gz"},
			want:   map[string]interface{}{"url": "https://example.com/1.0.0/linux-amd64.tar.gz"},
		},
		{
			name:   "no variables",
			params: map[string]interface{}{"url": "https://example.com/file.tar.gz"},
			want:   map[string]interface{}{"url": "https://example.com/file.tar.gz"},
		},
		{
			name:   "non-string values unchanged",
			params: map[string]interface{}{"count": 42, "enabled": true},
			want:   map[string]interface{}{"count": 42, "enabled": true},
		},
		{
			name: "nested array expansion",
			params: map[string]interface{}{
				"items": []interface{}{"item-{version}", "item-{os}"},
			},
			want: map[string]interface{}{
				"items": []interface{}{"item-1.0.0", "item-linux"},
			},
		},
		{
			name: "nested map expansion",
			params: map[string]interface{}{
				"config": map[string]interface{}{
					"path": "/opt/{version}",
				},
			},
			want: map[string]interface{}{
				"config": map[string]interface{}{
					"path": "/opt/1.0.0",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandParams(tt.params, vars)

			// Deep comparison would be complex, so we check key cases
			for k, wantV := range tt.want {
				gotV, ok := got[k]
				if !ok {
					t.Errorf("missing key %q in result", k)
					continue
				}

				// For simple values, direct comparison
				switch wantVal := wantV.(type) {
				case string:
					if gotVal, ok := gotV.(string); !ok || gotVal != wantVal {
						t.Errorf("got[%q] = %v, want %v", k, gotV, wantV)
					}
				case int:
					if gotVal, ok := gotV.(int); !ok || gotVal != wantVal {
						t.Errorf("got[%q] = %v, want %v", k, gotV, wantV)
					}
				case bool:
					if gotVal, ok := gotV.(bool); !ok || gotVal != wantVal {
						t.Errorf("got[%q] = %v, want %v", k, gotV, wantV)
					}
				case []interface{}:
					gotArr, ok := gotV.([]interface{})
					if !ok {
						t.Errorf("got[%q] is not an array", k)
						continue
					}
					if len(gotArr) != len(wantVal) {
						t.Errorf("got[%q] length = %d, want %d", k, len(gotArr), len(wantVal))
						continue
					}
					for i, item := range wantVal {
						if gotArr[i] != item {
							t.Errorf("got[%q][%d] = %v, want %v", k, i, gotArr[i], item)
						}
					}
				case map[string]interface{}:
					gotMap, ok := gotV.(map[string]interface{})
					if !ok {
						t.Errorf("got[%q] is not a map", k)
						continue
					}
					for mk, mv := range wantVal {
						if gotMap[mk] != mv {
							t.Errorf("got[%q][%q] = %v, want %v", k, mk, gotMap[mk], mv)
						}
					}
				}
			}
		})
	}
}

func TestExpandVarsInString(t *testing.T) {
	vars := map[string]string{
		"version": "2.0.0",
		"os":      "darwin",
		"arch":    "arm64",
	}

	tests := []struct {
		input string
		want  string
	}{
		{"{version}", "2.0.0"},
		{"{os}-{arch}", "darwin-arm64"},
		{"no-vars", "no-vars"},
		{"{unknown}", "{unknown}"}, // Unknown vars remain unchanged
		{"", ""},
		{"prefix-{version}-suffix", "prefix-2.0.0-suffix"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := expandVarsInString(tt.input, vars)
			if got != tt.want {
				t.Errorf("expandVarsInString(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestGetStandardPlanVars(t *testing.T) {
	vars := GetStandardPlanVars("1.0.0", "v1.0.0", "linux", "amd64")

	expected := map[string]string{
		"version":     "1.0.0",
		"version_tag": "v1.0.0",
		"os":          "linux",
		"arch":        "amd64",
	}

	for k, v := range expected {
		if vars[k] != v {
			t.Errorf("vars[%q] = %q, want %q", k, vars[k], v)
		}
	}
}

func TestApplyOSMapping(t *testing.T) {
	vars := map[string]string{"os": "darwin"}
	params := map[string]interface{}{
		"os_mapping": map[string]interface{}{
			"darwin": "macos",
			"linux":  "linux",
		},
	}

	ApplyOSMapping(vars, params)

	if vars["os"] != "macos" {
		t.Errorf("after mapping, os = %q, want %q", vars["os"], "macos")
	}
}

func TestApplyArchMapping(t *testing.T) {
	vars := map[string]string{"arch": "amd64"}
	params := map[string]interface{}{
		"arch_mapping": map[string]interface{}{
			"amd64": "x86_64",
			"arm64": "aarch64",
		},
	}

	ApplyArchMapping(vars, params)

	if vars["arch"] != "x86_64" {
		t.Errorf("after mapping, arch = %q, want %q", vars["arch"], "x86_64")
	}
}

func TestPlanAdditionalVerify(t *testing.T) {
	if got := planAdditionalVerify(nil); got != nil {
		t.Errorf("planAdditionalVerify(nil) = %v, want nil", got)
	}
	if got := planAdditionalVerify([]recipe.AdditionalVerify{}); got != nil {
		t.Errorf("planAdditionalVerify(empty) = %v, want nil", got)
	}

	got := planAdditionalVerify([]recipe.AdditionalVerify{
		{Command: "blackd --version", Pattern: "blackd"},
		{Command: "isortd --version", Pattern: "{version}"},
	})
	want := []PlanAdditionalVerify{
		{Command: "blackd --version", Pattern: "blackd"},
		{Command: "isortd --version", Pattern: "{version}"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("planAdditionalVerify = %+v, want %+v", got, want)
	}
}

// TestRecipeAdditionalVerify_RoundTrip keeps the plan<->recipe
// conversion lossless, so a dependency's checks survive the round trip
// rather than disappearing on the way back.
func TestRecipeAdditionalVerify_RoundTrip(t *testing.T) {
	if got := recipeAdditionalVerify(nil); got != nil {
		t.Errorf("recipeAdditionalVerify(nil) = %v, want nil", got)
	}

	original := []recipe.AdditionalVerify{
		{Command: "blackd --version", Pattern: "blackd"},
		{Command: "isortd --version", Pattern: "{version}"},
	}
	if got := recipeAdditionalVerify(planAdditionalVerify(original)); !reflect.DeepEqual(got, original) {
		t.Errorf("round trip = %+v, want %+v", got, original)
	}
}

// TestPlanContentHash_AdditionalVerify guards cache identity: two plans
// that differ only in their additional checks must not share a hash, or
// a cached plan would serve the wrong verification.
func TestPlanContentHash_AdditionalVerify(t *testing.T) {
	base := func(additional []PlanAdditionalVerify) *InstallationPlan {
		return &InstallationPlan{
			FormatVersion: PlanFormatVersion,
			Tool:          "test-tool",
			Version:       "1.0.0",
			Platform:      Platform{OS: "linux", Arch: "amd64"},
			Steps:         []ResolvedStep{{Action: "install_binaries"}},
			Verify: &PlanVerify{
				Command:    "tool --version",
				Pattern:    "1.0.0",
				Additional: additional,
			},
		}
	}

	none := ComputePlanContentHash(base(nil))
	one := ComputePlanContentHash(base([]PlanAdditionalVerify{
		{Command: "toold --version", Pattern: "toold"},
	}))
	other := ComputePlanContentHash(base([]PlanAdditionalVerify{
		{Command: "toold --version", Pattern: "different"},
	}))

	if none == one {
		t.Error("plans with and without additional checks hash identically")
	}
	if one == other {
		t.Error("plans whose additional checks differ hash identically")
	}
}

// TestGeneratePlan_CarriesAdditionalVerify guards the regression this
// test file exists to prevent: entries declared in [[verify.additional]]
// must survive into the plan, or the checks they declare never run.
func TestGeneratePlan_CarriesAdditionalVerify(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool for additional verify propagation",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"files": []interface{}{"bin/tool"},
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: "tool --version",
			Pattern: "{version}",
			Additional: []recipe.AdditionalVerify{
				{Command: "toold --version", Pattern: "toold"},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})
	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if plan.Verify == nil {
		t.Fatal("plan.Verify is nil, want the recipe's verify section")
	}
	want := []PlanAdditionalVerify{{Command: "toold --version", Pattern: "toold"}}
	if !reflect.DeepEqual(plan.Verify.Additional, want) {
		t.Errorf("plan.Verify.Additional = %+v, want %+v", plan.Verify.Additional, want)
	}
}

func TestGeneratePlan_BasicRecipe(t *testing.T) {
	// Create a simple recipe with only evaluable actions that don't require downloads
	// Use nodejs_dist which is a registered source for version resolution
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool for plan generation",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"files": []interface{}{"bin/tool"},
				},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{
					"path": "$TSUKU_HOME/bin/tool",
					"mode": "0755",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Verify plan metadata
	if plan.FormatVersion != PlanFormatVersion {
		t.Errorf("FormatVersion = %d, want %d", plan.FormatVersion, PlanFormatVersion)
	}
	if plan.Tool != "test-tool" {
		t.Errorf("Tool = %q, want %q", plan.Tool, "test-tool")
	}
	if plan.Version == "" {
		t.Error("Version should not be empty")
	}
	if plan.Platform.OS != "linux" {
		t.Errorf("Platform.OS = %q, want %q", plan.Platform.OS, "linux")
	}
	if plan.Platform.Arch != "amd64" {
		t.Errorf("Platform.Arch = %q, want %q", plan.Platform.Arch, "amd64")
	}
	if plan.RecipeSource != "test" {
		t.Errorf("RecipeSource = %q, want %q", plan.RecipeSource, "test")
	}
	if len(plan.Steps) != 2 {
		t.Errorf("len(Steps) = %d, want %d", len(plan.Steps), 2)
	}

	// Verify steps are evaluable
	for _, step := range plan.Steps {
		if !step.Evaluable {
			t.Errorf("step %q should be evaluable", step.Action)
		}
	}
}

func TestGeneratePlan_NonEvaluableWarnings(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "run_command",
				Params: map[string]interface{}{
					"command": "echo hello",
				},
			},
			{
				Action: "npm_install",
				Params: map[string]interface{}{
					"package": "some-package",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	var warnings []string
	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
		OnWarning: func(action, msg string) {
			warnings = append(warnings, action+": "+msg)
		},
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Should have 2 warnings for non-evaluable actions
	if len(warnings) != 2 {
		t.Errorf("got %d warnings, want 2: %v", len(warnings), warnings)
	}

	// Verify steps are marked as non-evaluable
	for _, step := range plan.Steps {
		if step.Evaluable {
			t.Errorf("step %q should not be evaluable", step.Action)
		}
	}
}

func TestGeneratePlan_WhenFiltering(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tool", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tool", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"darwin"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tool"}},
				// No when clause - always included
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	// Generate for Linux
	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Should have 2 steps: linux chmod + install_binaries
	if len(plan.Steps) != 2 {
		t.Errorf("len(Steps) = %d, want 2", len(plan.Steps))
	}

	// Generate for Darwin
	exec2, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec2.Cleanup()

	plan2, err := exec2.GeneratePlan(ctx, PlanConfig{
		OS:           "darwin",
		Arch:         "arm64",
		RecipeSource: "test",
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() for darwin error (expected in offline tests): %v", err)
	}

	// Should also have 2 steps: darwin chmod + install_binaries
	if len(plan2.Steps) != 2 {
		t.Errorf("len(Steps) for darwin = %d, want 2", len(plan2.Steps))
	}
}

func TestResolveStep_WithDownload(t *testing.T) {
	// This test exercises the download path in resolveStep, including the defer cleanup
	// We use a recipe with a download action that references a real URL
	// The test will be skipped if network access fails, but when it runs it exercises
	// the download code path including the Cleanup defer

	t.Run("download_action_with_checksum", func(t *testing.T) {
		// Create a simple recipe with download action
		// We use nodejs_dist for version resolution and a download action
		r := &recipe.Recipe{
			Metadata: recipe.MetadataSection{
				Name: "test-download-tool",
			},
			Version: recipe.VersionSection{
				Source: "nodejs_dist",
			},
			Steps: []recipe.Step{
				{
					Action: "download",
					Params: map[string]interface{}{
						// Use a small, stable file for testing
						"url": "https://nodejs.org/dist/v20.10.0/SHASUMS256.txt",
					},
				},
			},
		}

		exec, err := New(r)
		if err != nil {
			t.Fatalf("New() error: %v", err)
		}
		defer exec.Cleanup()

		ctx := context.Background()

		// Create a test downloader with a real HTTP client for this network test
		downloader := newTestDownloader(http.DefaultClient)

		plan, err := exec.GeneratePlan(ctx, PlanConfig{
			OS:           "linux",
			Arch:         "amd64",
			RecipeSource: "test",
			Downloader:   downloader,
		})

		if err != nil {
			// Network failures are acceptable in tests - the main goal is to exercise
			// the code path in controlled environments where network is available
			t.Skipf("GeneratePlan() error (expected in offline/restricted network tests): %v", err)
		}

		// Verify the download action was processed
		if len(plan.Steps) != 1 {
			t.Errorf("len(Steps) = %d, want 1", len(plan.Steps))
		}

		step := plan.Steps[0]
		if step.Action != "download_file" {
			t.Errorf("step.Action = %q, want %q", step.Action, "download_file")
		}

		// If we got here with a successful plan, the checksum should be computed
		// (and more importantly, the defer cleanup should have been called)
		if step.Checksum == "" {
			t.Error("Checksum should be computed for download action")
		}
		if step.Size == 0 {
			t.Error("Size should be computed for download action")
		}
		t.Logf("Download completed: checksum=%s, size=%d", step.Checksum, step.Size)
	})
}

func TestGeneratePlan_TemplateExpansion(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "extract",
				Params: map[string]interface{}{
					"archive": "tool-{version}-{os}-{arch}.tar.gz",
					"dest":    "/opt/tool-{version}",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if len(plan.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(plan.Steps))
	}

	step := plan.Steps[0]
	archive, ok := step.Params["archive"].(string)
	if !ok {
		t.Fatal("archive param is not a string")
	}
	// Verify the version, os, and arch are expanded (we don't know the exact version)
	if !strings.Contains(archive, "-linux-amd64.tar.gz") {
		t.Errorf("archive = %q, should contain %q", archive, "-linux-amd64.tar.gz")
	}
	if strings.Contains(archive, "{version}") {
		t.Errorf("archive = %q, should not contain {version}", archive)
	}

	dest, ok := step.Params["dest"].(string)
	if !ok {
		t.Fatal("dest param is not a string")
	}
	if strings.Contains(dest, "{version}") {
		t.Errorf("dest = %q, should not contain {version}", dest)
	}
}

func TestApplyOSMapping_NoMapping(t *testing.T) {
	vars := map[string]string{"os": "darwin"}
	params := map[string]interface{}{} // No os_mapping

	ApplyOSMapping(vars, params)

	// Should remain unchanged
	if vars["os"] != "darwin" {
		t.Errorf("os should remain unchanged, got %q", vars["os"])
	}
}

func TestApplyOSMapping_NoMatchingOS(t *testing.T) {
	vars := map[string]string{"os": "windows"}
	params := map[string]interface{}{
		"os_mapping": map[string]interface{}{
			"darwin": "macos",
			"linux":  "linux",
			// No windows mapping
		},
	}

	ApplyOSMapping(vars, params)

	// Should remain unchanged
	if vars["os"] != "windows" {
		t.Errorf("os should remain unchanged when no mapping exists, got %q", vars["os"])
	}
}

func TestApplyArchMapping_NoMapping(t *testing.T) {
	vars := map[string]string{"arch": "amd64"}
	params := map[string]interface{}{} // No arch_mapping

	ApplyArchMapping(vars, params)

	// Should remain unchanged
	if vars["arch"] != "amd64" {
		t.Errorf("arch should remain unchanged, got %q", vars["arch"])
	}
}

func TestApplyArchMapping_NoMatchingArch(t *testing.T) {
	vars := map[string]string{"arch": "riscv64"}
	params := map[string]interface{}{
		"arch_mapping": map[string]interface{}{
			"amd64": "x86_64",
			"arm64": "aarch64",
			// No riscv64 mapping
		},
	}

	ApplyArchMapping(vars, params)

	// Should remain unchanged
	if vars["arch"] != "riscv64" {
		t.Errorf("arch should remain unchanged when no mapping exists, got %q", vars["arch"])
	}
}

func TestExpandValue_AllTypes(t *testing.T) {
	vars := map[string]string{"version": "1.0.0"}

	tests := []struct {
		name  string
		input interface{}
		want  interface{}
	}{
		{
			name:  "string with variable",
			input: "v{version}",
			want:  "v1.0.0",
		},
		{
			name:  "integer unchanged",
			input: 42,
			want:  42,
		},
		{
			name:  "bool unchanged",
			input: true,
			want:  true,
		},
		{
			name:  "float unchanged",
			input: 3.14,
			want:  3.14,
		},
		{
			name:  "nil unchanged",
			input: nil,
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := expandValue(tt.input, vars)
			if got != tt.want {
				t.Errorf("expandValue(%v) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestShouldExecuteForPlatform_CombinedConditions(t *testing.T) {
	tests := []struct {
		name       string
		when       *recipe.WhenClause
		targetOS   string
		targetArch string
		want       bool
	}{
		{
			name:       "package_manager with matching OS",
			when:       &recipe.WhenClause{OS: []string{"linux"}, PackageManager: "apt"},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true, // package_manager is ignored for plan
		},
		{
			name:       "package_manager with non-matching OS",
			when:       &recipe.WhenClause{OS: []string{"darwin"}, PackageManager: "brew"},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       false,
		},
		{
			name:       "platform tuple with package_manager",
			when:       &recipe.WhenClause{Platform: []string{"linux/amd64"}, PackageManager: "apt"},
			targetOS:   "linux",
			targetArch: "amd64",
			want:       true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := recipe.NewMatchTarget(tt.targetOS, tt.targetArch, "", "", "")
			got := shouldExecuteForPlatform(tt.when, target)
			if got != tt.want {
				t.Errorf("shouldExecuteForPlatform() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGeneratePlan_DefaultsApplied(t *testing.T) {
	// Test that defaults are applied when config fields are empty
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tool", "mode": "0755"},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	// Empty config - should use defaults
	plan, err := exec.GeneratePlan(ctx, PlanConfig{})

	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Verify defaults were applied
	if plan.Platform.OS == "" {
		t.Error("Platform.OS should not be empty (default should be applied)")
	}
	if plan.Platform.Arch == "" {
		t.Error("Platform.Arch should not be empty (default should be applied)")
	}
	if plan.RecipeSource != "unknown" {
		t.Errorf("RecipeSource should be 'unknown' when not specified, got %q", plan.RecipeSource)
	}
}

func TestGeneratePlan_GeneratedAtIsRecent(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	timeBefore := time.Now().Add(-time.Second)
	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:   "linux",
		Arch: "amd64",
	})
	timeAfter := time.Now().Add(time.Second)

	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if plan.GeneratedAt.Before(timeBefore) || plan.GeneratedAt.After(timeAfter) {
		t.Errorf("GeneratedAt should be recent, got %v (expected between %v and %v)",
			plan.GeneratedAt, timeBefore, timeAfter)
	}
}

func TestGeneratePlan_WithDownloadAction(t *testing.T) {
	// Create a TLS test server that serves a file (PreDownloader requires HTTPS)
	testContent := []byte("test file content for checksum")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(testContent)
	}))
	defer server.Close()

	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				// Use download_archive which decomposes to download_file
				// This tests that checksums are computed during decomposition
				Action: "download_archive",
				Params: map[string]interface{}{
					"url":            server.URL + "/file.tar.gz",
					"archive_format": "tar.gz",
					"binaries":       []interface{}{"tool"},
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	// Create a downloader with our test server's HTTP client
	downloader := newTestDownloader(server.Client())

	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
		Downloader:   downloader,
	})

	if err != nil {
		// Version resolution may fail in tests - that's acceptable
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// download_archive decomposes to: download_file, extract, chmod, install_binaries
	if len(plan.Steps) != 4 {
		t.Fatalf("len(Steps) = %d, want 4", len(plan.Steps))
	}

	step := plan.Steps[0]
	if step.Action != "download_file" {
		t.Errorf("step.Action = %q, want %q", step.Action, "download_file")
	}
	if step.URL == "" {
		t.Error("step.URL should not be empty for download_file action")
	}
	if step.Checksum == "" {
		t.Error("step.Checksum should not be empty after download")
	}
	if step.Size == 0 {
		t.Error("step.Size should not be 0 after download")
	}
	if !step.Evaluable {
		t.Error("download_file action should be evaluable")
	}
}

func TestGeneratePlan_DownloadError(t *testing.T) {
	// Create a TLS test server that returns an error
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": server.URL + "/file.tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	downloader := newTestDownloader(server.Client())

	_, err = exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
		Downloader:   downloader,
	})

	// Either version resolution fails or download fails - both are acceptable
	// The key is that the error is handled gracefully
	if err != nil {
		// This is expected - either network error or download error
		t.Logf("GeneratePlan() returned expected error: %v", err)
	}
}

func TestGeneratePlan_HomebrewSkipsChecksum(t *testing.T) {
	// homebrew should not attempt download (URL is empty)
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "homebrew",
				Params: map[string]interface{}{
					"formula": "test-formula",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "darwin",
		Arch:         "arm64",
		RecipeSource: "test",
	})

	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if len(plan.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1", len(plan.Steps))
	}

	step := plan.Steps[0]
	// homebrew returns empty URL, so no checksum is computed
	if step.URL != "" {
		t.Errorf("homebrew step.URL should be empty, got %q", step.URL)
	}
	if step.Checksum != "" {
		t.Errorf("homebrew step.Checksum should be empty, got %q", step.Checksum)
	}
}

func TestGeneratePlan_MixedEvaluableSteps(t *testing.T) {
	// Test a recipe with both evaluable and non-evaluable steps
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "extract",
				Params: map[string]interface{}{"archive": "test.tar.gz"},
			},
			{
				Action: "run_command",
				Params: map[string]interface{}{"command": "make install"},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"bin/tool"}},
			},
			{
				Action: "npm_install",
				Params: map[string]interface{}{"package": "some-package"},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	var warnings []string
	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
		OnWarning: func(action, msg string) {
			warnings = append(warnings, action)
		},
	})

	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if len(plan.Steps) != 4 {
		t.Fatalf("len(Steps) = %d, want 4", len(plan.Steps))
	}

	// Check evaluability of each step
	expectedEvaluable := map[string]bool{
		"extract":          true,
		"run_command":      false,
		"install_binaries": true,
		"npm_install":      false,
	}

	for _, step := range plan.Steps {
		expected, ok := expectedEvaluable[step.Action]
		if !ok {
			t.Errorf("unexpected action %q", step.Action)
			continue
		}
		if step.Evaluable != expected {
			t.Errorf("step %q Evaluable = %v, want %v", step.Action, step.Evaluable, expected)
		}
	}

	// Should have 2 warnings for non-evaluable actions
	if len(warnings) != 2 {
		t.Errorf("got %d warnings, want 2: %v", len(warnings), warnings)
	}
}

func TestGeneratePlan_AllDownloadActionTypes(t *testing.T) {
	// Test URL extraction for all download action types (using TLS server)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("test content"))
	}))
	defer server.Close()

	tests := []struct {
		name      string
		action    string
		params    map[string]interface{}
		expectURL bool
	}{
		{
			name:      "download with url",
			action:    "download",
			params:    map[string]interface{}{"url": server.URL + "/file.tar.gz"},
			expectURL: true,
		},
		{
			name:      "download_archive with url",
			action:    "download_archive",
			params:    map[string]interface{}{"url": server.URL + "/archive.zip"},
			expectURL: true,
		},
		{
			name:      "homebrew (no URL)",
			action:    "homebrew",
			params:    map[string]interface{}{"formula": "test"},
			expectURL: false, // homebrew returns empty URL
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := &recipe.Recipe{
				Metadata: recipe.MetadataSection{Name: "test"},
				Version:  recipe.VersionSection{Source: "nodejs_dist"},
				Steps:    []recipe.Step{{Action: tt.action, Params: tt.params}},
			}

			exec, err := New(r)
			if err != nil {
				t.Fatalf("New() error: %v", err)
			}
			defer exec.Cleanup()

			downloader := newTestDownloader(server.Client())
			plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
				OS:         "linux",
				Arch:       "amd64",
				Downloader: downloader,
			})

			if err != nil {
				t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
			}

			if len(plan.Steps) != 1 {
				t.Fatalf("len(Steps) = %d, want 1", len(plan.Steps))
			}

			step := plan.Steps[0]
			hasURL := step.URL != ""
			if hasURL != tt.expectURL {
				t.Errorf("step.URL present = %v, want %v (URL: %q)", hasURL, tt.expectURL, step.URL)
			}

			if tt.expectURL && step.Checksum == "" {
				t.Error("expected checksum to be computed when URL is present")
			}
		})
	}
}

func TestGeneratePlan_DecomposesCompositeActions(t *testing.T) {
	// Test that composite actions are decomposed into primitives
	// Use download_archive which is a decomposable action
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool for decomposition",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist", // Use a valid source for version resolution
		},
		Steps: []recipe.Step{
			{
				Action: "download_archive",
				Params: map[string]interface{}{
					"url":    "https://example.com/tool-{{.Version}}-{{.OS}}-{{.Arch}}.tar.gz",
					"format": "tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	plan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})

	if err != nil {
		// Network failures are acceptable in unit tests
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Verify the plan contains decomposed primitives, not the composite action
	if len(plan.Steps) < 2 {
		t.Errorf("expected multiple decomposed steps, got %d", len(plan.Steps))
	}

	// All steps should be primitives
	for _, step := range plan.Steps {
		if actions.IsDecomposable(step.Action) {
			t.Errorf("step %q is a composite action, expected primitive", step.Action)
		}
	}

	// First step should be download (from download_archive decomposition)
	if len(plan.Steps) > 0 && plan.Steps[0].Action != "download" {
		t.Errorf("first step should be 'download', got %q", plan.Steps[0].Action)
	}

	// Should include extract step
	hasExtract := false
	for _, step := range plan.Steps {
		if step.Action == "extract" {
			hasExtract = true
			break
		}
	}
	if !hasExtract {
		t.Error("expected 'extract' step in decomposed plan")
	}
}

func TestGeneratePlan_PreDownloaderAdapter(t *testing.T) {
	// Test that the preDownloaderAdapter correctly implements actions.Downloader
	// by verifying decomposition works with checksum computation

	// Create a test server for download
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("test content"))
	}))
	defer server.Close()

	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "download_archive",
				Params: map[string]interface{}{
					"url":            server.URL + "/test.tar.gz",
					"archive_format": "tar.gz",
					"binaries":       []interface{}{"test"},
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	downloader := newTestDownloader(server.Client())

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
		Downloader:   downloader,
	})

	if err != nil {
		t.Skipf("GeneratePlan() error: %v", err)
	}

	// Should have decomposed download_archive into primitives
	if len(plan.Steps) < 2 {
		t.Errorf("expected multiple decomposed steps, got %d", len(plan.Steps))
	}

	// First step should be download_file with checksum computed
	if len(plan.Steps) > 0 {
		step := plan.Steps[0]
		if step.Action != "download_file" {
			t.Errorf("first step should be 'download_file', got %q", step.Action)
		}
		if step.URL == "" {
			t.Error("download_file step should have URL")
		}
		if step.Checksum == "" {
			t.Error("download_file step should have checksum computed")
		}
	}
}

func TestInsertPatchSteps(t *testing.T) {
	tests := []struct {
		name        string
		steps       []ResolvedStep
		patches     []recipe.Patch
		wantActions []string // Expected action sequence
	}{
		{
			name: "insert single patch after extract",
			steps: []ResolvedStep{
				{Action: "download"},
				{Action: "extract"},
				{Action: "chmod"},
				{Action: "install_binaries"},
			},
			patches: []recipe.Patch{
				{URL: "https://example.com/fix.patch", Strip: 1},
			},
			wantActions: []string{"download", "extract", "apply_patch", "chmod", "install_binaries"},
		},
		{
			name: "insert multiple patches after extract",
			steps: []ResolvedStep{
				{Action: "download"},
				{Action: "extract"},
				{Action: "configure_make"},
			},
			patches: []recipe.Patch{
				{URL: "https://example.com/first.patch"},
				{Data: "--- a/file.c\n+++ b/file.c\n", Strip: 1},
			},
			wantActions: []string{"download", "extract", "apply_patch", "apply_patch", "configure_make"},
		},
		{
			name: "insert after last extract when multiple extracts",
			steps: []ResolvedStep{
				{Action: "download"},
				{Action: "extract"},
				{Action: "download"},
				{Action: "extract"},
				{Action: "chmod"},
			},
			patches: []recipe.Patch{
				{URL: "https://example.com/fix.patch"},
			},
			wantActions: []string{"download", "extract", "download", "extract", "apply_patch", "chmod"},
		},
		{
			name: "no extract step - insert at beginning",
			steps: []ResolvedStep{
				{Action: "download"},
				{Action: "chmod"},
			},
			patches: []recipe.Patch{
				{URL: "https://example.com/fix.patch"},
			},
			wantActions: []string{"apply_patch", "download", "chmod"},
		},
		{
			name:  "empty steps",
			steps: []ResolvedStep{},
			patches: []recipe.Patch{
				{URL: "https://example.com/fix.patch"},
			},
			wantActions: []string{"apply_patch"},
		},
		{
			name: "no patches",
			steps: []ResolvedStep{
				{Action: "download"},
				{Action: "extract"},
			},
			patches:     []recipe.Patch{},
			wantActions: []string{"download", "extract"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := insertPatchSteps(tt.steps, tt.patches)

			if len(result) != len(tt.wantActions) {
				t.Errorf("insertPatchSteps() returned %d steps, want %d", len(result), len(tt.wantActions))
				return
			}

			for i, want := range tt.wantActions {
				if result[i].Action != want {
					t.Errorf("step[%d].Action = %q, want %q", i, result[i].Action, want)
				}
			}
		})
	}
}

func TestInsertPatchSteps_Parameters(t *testing.T) {
	// Test that patch parameters are correctly converted to step params
	steps := []ResolvedStep{
		{Action: "extract"},
	}

	patches := []recipe.Patch{
		{
			URL:    "https://example.com/fix.patch",
			Strip:  2,
			Subdir: "src",
		},
		{
			Data:  "--- a/main.c\n+++ b/main.c\n@@ -1 +1 @@\n-old\n+new",
			Strip: 1,
		},
	}

	result := insertPatchSteps(steps, patches)

	if len(result) != 3 {
		t.Fatalf("expected 3 steps, got %d", len(result))
	}

	// Check first patch (URL-based)
	p1 := result[1]
	if p1.Action != "apply_patch" {
		t.Errorf("step[1].Action = %q, want %q", p1.Action, "apply_patch")
	}
	if url, _ := p1.Params["url"].(string); url != "https://example.com/fix.patch" {
		t.Errorf("step[1].Params[url] = %q, want %q", url, "https://example.com/fix.patch")
	}
	if strip, _ := p1.Params["strip"].(int); strip != 2 {
		t.Errorf("step[1].Params[strip] = %d, want %d", strip, 2)
	}
	if subdir, _ := p1.Params["subdir"].(string); subdir != "src" {
		t.Errorf("step[1].Params[subdir] = %q, want %q", subdir, "src")
	}
	if _, hasData := p1.Params["data"]; hasData {
		t.Error("step[1] should not have data param")
	}

	// Check second patch (inline data)
	p2 := result[2]
	if p2.Action != "apply_patch" {
		t.Errorf("step[2].Action = %q, want %q", p2.Action, "apply_patch")
	}
	if _, hasURL := p2.Params["url"]; hasURL {
		t.Error("step[2] should not have url param")
	}
	if data, _ := p2.Params["data"].(string); data == "" {
		t.Error("step[2].Params[data] should not be empty")
	}
	if strip, _ := p2.Params["strip"].(int); strip != 1 {
		t.Errorf("step[2].Params[strip] = %d, want %d", strip, 1)
	}
}

func TestInsertPatchSteps_Evaluable(t *testing.T) {
	// Test that patch steps are marked as evaluable and deterministic
	steps := []ResolvedStep{
		{Action: "extract"},
	}

	patches := []recipe.Patch{
		{URL: "https://example.com/fix.patch"},
	}

	result := insertPatchSteps(steps, patches)

	patchStep := result[1]
	if !patchStep.Evaluable {
		t.Error("patch step should be evaluable")
	}
	if !patchStep.Deterministic {
		t.Error("patch step should be deterministic")
	}
}

func TestGeneratePlan_WithPatches(t *testing.T) {
	// Test that GeneratePlan correctly processes patches from recipe
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Patches: []recipe.Patch{
			{
				URL:   "https://example.com/fix.patch",
				Strip: 1,
			},
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{
					"files": []interface{}{"test"},
				},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"binaries": []interface{}{"test"},
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		RecipeSource: "test",
	})

	if err != nil {
		t.Fatalf("GeneratePlan() error: %v", err)
	}

	// Find apply_patch step
	foundPatch := false
	for _, step := range plan.Steps {
		if step.Action == "apply_patch" {
			foundPatch = true
			if url, _ := step.Params["url"].(string); url != "https://example.com/fix.patch" {
				t.Errorf("apply_patch url = %q, want %q", url, "https://example.com/fix.patch")
			}
			break
		}
	}

	if !foundPatch {
		t.Error("expected apply_patch step in plan")
	}
}

func TestGeneratePlan_LinuxFamilyFiltering(t *testing.T) {
	// Test that actions with implicit linux_family constraints are filtered correctly
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "apt_install",
				Params: map[string]interface{}{"packages": []interface{}{"curl"}},
			},
			{
				Action: "dnf_install",
				Params: map[string]interface{}{"packages": []interface{}{"curl"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"bin/tool"}},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()

	// Test debian family - should only include apt_install
	debianPlan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:          "linux",
		Arch:        "amd64",
		LinuxFamily: "debian",
	})
	if err != nil {
		t.Fatalf("GeneratePlan() for debian error: %v", err)
	}

	// Check that only apt_install is present, not dnf_install
	hasApt := false
	hasDnf := false
	for _, step := range debianPlan.Steps {
		if step.Action == "apt_install" {
			hasApt = true
		}
		if step.Action == "dnf_install" {
			hasDnf = true
		}
	}

	if !hasApt {
		t.Error("Debian plan should include apt_install step")
	}
	if hasDnf {
		t.Error("Debian plan should NOT include dnf_install step")
	}

	// Test rhel family - should only include dnf_install
	rhelPlan, err := exec.GeneratePlan(ctx, PlanConfig{
		OS:          "linux",
		Arch:        "amd64",
		LinuxFamily: "rhel",
	})
	if err != nil {
		t.Fatalf("GeneratePlan() for rhel error: %v", err)
	}

	// Check that only dnf_install is present, not apt_install
	hasApt = false
	hasDnf = false
	for _, step := range rhelPlan.Steps {
		if step.Action == "apt_install" {
			hasApt = true
		}
		if step.Action == "dnf_install" {
			hasDnf = true
		}
	}

	if hasApt {
		t.Error("RHEL plan should NOT include apt_install step")
	}
	if !hasDnf {
		t.Error("RHEL plan should include dnf_install step")
	}

	// Both should have install_binaries (no family constraint)
	hasInstallBinaries := false
	for _, step := range debianPlan.Steps {
		if step.Action == "install_binaries" {
			hasInstallBinaries = true
		}
	}
	if !hasInstallBinaries {
		t.Error("Debian plan should include install_binaries step")
	}

	hasInstallBinaries = false
	for _, step := range rhelPlan.Steps {
		if step.Action == "install_binaries" {
			hasInstallBinaries = true
		}
	}
	if !hasInstallBinaries {
		t.Error("RHEL plan should include install_binaries step")
	}
}

func TestGeneratePlan_GPUFiltering(t *testing.T) {
	// Test that GPU-specific steps are filtered correctly at plan time.
	// This recipe has three mutually exclusive GPU steps plus a shared step.
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "gpu-tool",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "cuda-binary", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, GPU: []string{"nvidia"}},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "vulkan-binary", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, GPU: []string{"amd", "intel"}},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "cpu-binary", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, GPU: []string{"none"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tool"}},
				// No when clause - always included
			},
		},
	}

	tests := []struct {
		name      string
		gpu       string
		wantPaths []string // expected "path" values from included chmod steps
		wantCount int      // total steps in plan
	}{
		{
			name:      "nvidia GPU selects CUDA step",
			gpu:       "nvidia",
			wantPaths: []string{"cuda-binary"},
			wantCount: 2, // cuda chmod + install_binaries
		},
		{
			name:      "amd GPU selects Vulkan step",
			gpu:       "amd",
			wantPaths: []string{"vulkan-binary"},
			wantCount: 2, // vulkan chmod + install_binaries
		},
		{
			name:      "intel GPU selects Vulkan step",
			gpu:       "intel",
			wantPaths: []string{"vulkan-binary"},
			wantCount: 2, // vulkan chmod + install_binaries
		},
		{
			name:      "no GPU selects CPU step",
			gpu:       "none",
			wantPaths: []string{"cpu-binary"},
			wantCount: 2, // cpu chmod + install_binaries
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec, err := New(r)
			if err != nil {
				t.Fatalf("New() error: %v", err)
			}
			defer exec.Cleanup()

			plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
				OS:           "linux",
				Arch:         "amd64",
				GPU:          tt.gpu,
				RecipeSource: "test",
			})
			if err != nil {
				t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
			}

			if len(plan.Steps) != tt.wantCount {
				actions := make([]string, len(plan.Steps))
				for i, s := range plan.Steps {
					actions[i] = s.Action
					if p, ok := s.Params["path"].(string); ok {
						actions[i] += "(" + p + ")"
					}
				}
				t.Fatalf("len(Steps) = %d, want %d; steps: %v", len(plan.Steps), tt.wantCount, actions)
			}

			// Verify the correct chmod step was selected
			for _, wantPath := range tt.wantPaths {
				found := false
				for _, step := range plan.Steps {
					if step.Action == "chmod" {
						if p, ok := step.Params["path"].(string); ok && p == wantPath {
							found = true
							break
						}
					}
				}
				if !found {
					t.Errorf("expected chmod step with path=%q, not found in plan", wantPath)
				}
			}
		})
	}
}

func TestGeneratePlan_GPUAutoDetection(t *testing.T) {
	// When PlanConfig.GPU is empty, GeneratePlan should auto-detect via platform.DetectGPU().
	// We can't control the hardware in a test, but we can verify the plan still generates
	// and that the target has a non-empty GPU value (DetectGPU always returns something).
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "auto-detect-test",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tool", "mode": "0755"},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	// Empty GPU should trigger auto-detection -- plan should still succeed
	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		GPU:          "", // empty => auto-detect
		RecipeSource: "test",
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Plan should have generated successfully with auto-detected GPU
	if plan.Tool != "auto-detect-test" {
		t.Errorf("unexpected plan tool: %s", plan.Tool)
	}
	if len(plan.Steps) != 1 {
		t.Errorf("expected 1 step, got %d", len(plan.Steps))
	}
}

// mockRecipeLoader is a test helper that serves recipes from an in-memory map.
type mockRecipeLoader struct {
	recipes map[string]*recipe.Recipe
}

func (m *mockRecipeLoader) GetWithContext(_ context.Context, name string, _ recipe.LoaderOptions) (*recipe.Recipe, error) {
	if r, ok := m.recipes[name]; ok {
		return r, nil
	}
	return nil, fmt.Errorf("recipe %q not found", name)
}

// TestGeneratePlan_LibraryActionDepsRequireRecipeLoader verifies that a library
// recipe with step-level dependencies (like patchelf for homebrew_relocate)
// generates nested dependency plans only when RecipeLoader is provided.
// This is a regression test for #2231 where installLibrary did not pass
// RecipeLoader, causing action-level dependencies to be missing from plans.
func TestGeneratePlan_LibraryActionDepsRequireRecipeLoader(t *testing.T) {
	// Library recipe with a step that declares a dependency (simulates
	// homebrew_relocate declaring patchelf as LinuxInstallTime dep).
	// Uses non-composite actions to avoid network during decomposition.
	libRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-lib",
			Type: "library",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "lib/libtest.so", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}},
				Dependencies: []string{"patchelf"},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"install_mode": "directory",
					"outputs":      []interface{}{"lib/libtest.so"},
				},
			},
		},
	}

	patchelfRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "patchelf",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "patchelf", "mode": "0755"},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"patchelf"}},
			},
		},
	}

	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{
			"patchelf": patchelfRecipe,
		},
	}

	// With RecipeLoader: patchelf should appear as a nested dependency
	exec, err := New(libRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		RecipeSource: "test",
		RecipeLoader: loader,
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	var hasPatchelf bool
	for _, dep := range plan.Dependencies {
		if dep.Tool == "patchelf" {
			hasPatchelf = true
			break
		}
	}
	if !hasPatchelf {
		depNames := make([]string, len(plan.Dependencies))
		for i, d := range plan.Dependencies {
			depNames[i] = d.Tool
		}
		t.Errorf("with RecipeLoader, expected patchelf dependency, found: %v", depNames)
	}

	// Without RecipeLoader (nil): no dependency plans generated.
	// This was the bug in installLibrary before the fix for #2231.
	exec2, err := New(libRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec2.Cleanup()

	planNoDeps, err := exec2.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		RecipeSource: "test",
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if len(planNoDeps.Dependencies) != 0 {
		t.Errorf("without RecipeLoader, expected 0 dependencies, got %d", len(planNoDeps.Dependencies))
	}
}

func TestGeneratePlan_GPUPropagationThroughDependencies(t *testing.T) {
	// Verify that GPU is propagated from the parent config to dependency plan generation.
	// The parent recipe has a GPU-filtered step that declares a dependency.
	// The dependency recipe also has GPU-filtered steps.
	// Both should filter correctly based on the GPU value.
	depRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "gpu-runtime",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "nvidia-lib", "mode": "0755"},
				When:   &recipe.WhenClause{GPU: []string{"nvidia"}},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "amd-lib", "mode": "0755"},
				When:   &recipe.WhenClause{GPU: []string{"amd"}},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "fallback-lib", "mode": "0755"},
				When:   &recipe.WhenClause{GPU: []string{"none"}},
			},
		},
	}

	parentRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "gpu-tool",
			Dependencies: []string{"gpu-runtime"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tool"}},
			},
		},
	}

	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{
			"gpu-runtime": depRecipe,
		},
	}

	tests := []struct {
		name             string
		gpu              string
		wantDepStepPaths []string // expected "path" values in dep steps
		wantDepStepCount int
	}{
		{
			name:             "nvidia propagates to dependency",
			gpu:              "nvidia",
			wantDepStepPaths: []string{"nvidia-lib"},
			wantDepStepCount: 1,
		},
		{
			name:             "amd propagates to dependency",
			gpu:              "amd",
			wantDepStepPaths: []string{"amd-lib"},
			wantDepStepCount: 1,
		},
		{
			name:             "none propagates to dependency",
			gpu:              "none",
			wantDepStepPaths: []string{"fallback-lib"},
			wantDepStepCount: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec, err := New(parentRecipe)
			if err != nil {
				t.Fatalf("New() error: %v", err)
			}
			defer exec.Cleanup()

			plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
				OS:           "linux",
				Arch:         "amd64",
				GPU:          tt.gpu,
				RecipeSource: "test",
				RecipeLoader: loader,
			})
			if err != nil {
				t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
			}

			// Check dependency plan
			if len(plan.Dependencies) != 1 {
				t.Fatalf("expected 1 dependency, got %d", len(plan.Dependencies))
			}

			dep := plan.Dependencies[0]
			if dep.Tool != "gpu-runtime" {
				t.Errorf("expected dependency 'gpu-runtime', got %q", dep.Tool)
			}

			if len(dep.Steps) != tt.wantDepStepCount {
				stepDescs := make([]string, len(dep.Steps))
				for i, s := range dep.Steps {
					p, _ := s.Params["path"].(string)
					stepDescs[i] = fmt.Sprintf("%s(%s)", s.Action, p)
				}
				t.Fatalf("dependency has %d steps, want %d; steps: %v",
					len(dep.Steps), tt.wantDepStepCount, stepDescs)
			}

			for _, wantPath := range tt.wantDepStepPaths {
				found := false
				for _, step := range dep.Steps {
					if p, ok := step.Params["path"].(string); ok && p == wantPath {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("expected dependency step with path=%q, not found", wantPath)
				}
			}
		})
	}
}

func TestGeneratePlan_DepCfgLinuxFamilyPropagation(t *testing.T) {
	// Verify the pre-existing bug fix: LinuxFamily is now propagated through depCfg.
	// The dependency recipe has family-specific steps that should be filtered correctly.
	depRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "system-lib",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "apt_install",
				Params: map[string]interface{}{"packages": []interface{}{"libfoo"}},
			},
			{
				Action: "dnf_install",
				Params: map[string]interface{}{"packages": []interface{}{"libfoo"}},
			},
		},
	}

	parentRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "my-tool",
			Dependencies: []string{"system-lib"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tool"}},
			},
		},
	}

	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{
			"system-lib": depRecipe,
		},
	}

	exec, err := New(parentRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		GPU:          "none",
		RecipeSource: "test",
		RecipeLoader: loader,
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	if len(plan.Dependencies) != 1 {
		t.Fatalf("expected 1 dependency, got %d", len(plan.Dependencies))
	}

	dep := plan.Dependencies[0]

	// With debian family propagated, only apt_install should be present (not dnf_install)
	hasApt := false
	hasDnf := false
	for _, step := range dep.Steps {
		if step.Action == "apt_install" {
			hasApt = true
		}
		if step.Action == "dnf_install" {
			hasDnf = true
		}
	}

	if !hasApt {
		t.Error("debian dependency should include apt_install step")
	}
	if hasDnf {
		t.Error("debian dependency should NOT include dnf_install step")
	}
}

func TestGeneratePlan_GPUFilteringDownloadSteps(t *testing.T) {
	// Verify that a multi-step recipe with GPU-filtered download actions
	// produces exactly one download step per GPU target after filtering.
	// This mirrors the tsuku-llm recipe pattern where mutually exclusive
	// github_file steps select the correct binary variant for each GPU vendor.
	//
	// We test via FilterStepsByTarget because github_file is a composite
	// action that decomposes during plan generation (needing network access).
	// The filtering logic is the same either way -- steps with non-matching
	// When clauses are excluded before decomposition.

	steps := []recipe.Step{
		{
			Action: "github_file",
			Params: map[string]interface{}{
				"repo":          "owner/repo",
				"asset_pattern": "tool-linux-amd64-cuda",
				"binary":        "tool",
			},
			When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"nvidia"}},
			Dependencies: []string{"cuda-runtime"},
		},
		{
			Action: "github_file",
			Params: map[string]interface{}{
				"repo":          "owner/repo",
				"asset_pattern": "tool-linux-amd64-vulkan",
				"binary":        "tool",
			},
			When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"amd", "intel"}},
			Dependencies: []string{"vulkan-loader"},
		},
		{
			Action: "github_file",
			Params: map[string]interface{}{
				"repo":          "owner/repo",
				"asset_pattern": "tool-linux-amd64-cpu",
				"binary":        "tool",
			},
			When: &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"none"}},
		},
		{
			Action: "install_binaries",
			Params: map[string]interface{}{"files": []interface{}{"tool"}},
			// No when clause -- always included
		},
	}

	tests := []struct {
		name             string
		gpu              string
		wantAssetPattern string
		wantDownloads    int // number of github_file steps surviving filter
		wantTotal        int // total steps after filtering
	}{
		{
			name:             "nvidia target gets exactly one download step (CUDA)",
			gpu:              "nvidia",
			wantAssetPattern: "tool-linux-amd64-cuda",
			wantDownloads:    1,
			wantTotal:        2, // github_file + install_binaries
		},
		{
			name:             "amd target gets exactly one download step (Vulkan)",
			gpu:              "amd",
			wantAssetPattern: "tool-linux-amd64-vulkan",
			wantDownloads:    1,
			wantTotal:        2,
		},
		{
			name:             "intel target gets exactly one download step (Vulkan)",
			gpu:              "intel",
			wantAssetPattern: "tool-linux-amd64-vulkan",
			wantDownloads:    1,
			wantTotal:        2,
		},
		{
			name:             "none target gets exactly one download step (CPU)",
			gpu:              "none",
			wantAssetPattern: "tool-linux-amd64-cpu",
			wantDownloads:    1,
			wantTotal:        2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := platform.NewTarget("linux/amd64", "debian", "glibc", tt.gpu)
			filtered := FilterStepsByTarget(steps, target)

			if len(filtered) != tt.wantTotal {
				acts := make([]string, len(filtered))
				for i, s := range filtered {
					acts[i] = s.Action
				}
				t.Fatalf("expected %d steps, got %d; steps: %v", tt.wantTotal, len(filtered), acts)
			}

			// Count download steps and verify the correct asset pattern
			downloadCount := 0
			for _, step := range filtered {
				if isDownloadAction(step.Action) {
					downloadCount++
					if ap, ok := step.Params["asset_pattern"].(string); ok {
						if ap != tt.wantAssetPattern {
							t.Errorf("download step asset_pattern = %q, want %q", ap, tt.wantAssetPattern)
						}
					}
				}
			}
			if downloadCount != tt.wantDownloads {
				t.Errorf("download step count = %d, want %d", downloadCount, tt.wantDownloads)
			}
		})
	}
}

func TestGeneratePlan_GPUDependencyChain_NvidiaCUDA(t *testing.T) {
	// Verify the NVIDIA dependency chain resolves without cycles:
	//   tsuku-llm (gpu=nvidia step) -> cuda-runtime -> nvidia-driver
	//
	// Uses mock recipes modeled after the real recipe structure. Step-level
	// dependencies on the NVIDIA-filtered step pull in cuda-runtime, whose
	// metadata dependencies pull in nvidia-driver. nvidia-driver is a leaf
	// with no further dependencies.
	//
	// Uses non-composite actions (chmod, install_binaries) to avoid network
	// access during composite action decomposition. The dependency resolution
	// logic is the same regardless of action type.

	nvidiaDriverRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "nvidia-driver",
			SupportedOS: []string{"linux"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "apt_install",
				Params: map[string]interface{}{"packages": []interface{}{"nvidia-driver"}},
			},
		},
	}

	cudaRuntimeRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "cuda-runtime",
			Type:         "library",
			SupportedOS:  []string{"linux"},
			Dependencies: []string{"nvidia-driver"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "lib/libcudart.so", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64"},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"install_mode": "directory",
					"outputs":      []interface{}{"lib/libcudart.so"},
				},
			},
		},
	}

	tsukuLLMRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "tsuku-llm",
			SupportedOS: []string{"linux", "darwin"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-cuda", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"nvidia"}},
				Dependencies: []string{"cuda-runtime"},
			},
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-vulkan", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"amd", "intel"}},
				Dependencies: []string{"vulkan-loader"},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tsuku-llm-cpu", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"none"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tsuku-llm"}},
			},
		},
	}

	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{
			"cuda-runtime":  cudaRuntimeRecipe,
			"nvidia-driver": nvidiaDriverRecipe,
		},
	}

	exec, err := New(tsukuLLMRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		GPU:          "nvidia",
		RecipeSource: "test",
		RecipeLoader: loader,
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Verify the plan has the cuda-runtime dependency
	if len(plan.Dependencies) == 0 {
		t.Fatal("expected at least one dependency, got none")
	}

	// Find cuda-runtime in the dependency tree
	var cudaDep *DependencyPlan
	for i := range plan.Dependencies {
		if plan.Dependencies[i].Tool == "cuda-runtime" {
			cudaDep = &plan.Dependencies[i]
			break
		}
	}
	if cudaDep == nil {
		depNames := make([]string, len(plan.Dependencies))
		for i, d := range plan.Dependencies {
			depNames[i] = d.Tool
		}
		t.Fatalf("expected cuda-runtime dependency, found: %v", depNames)
		return
	}

	// Verify cuda-runtime has nvidia-driver as a nested dependency
	var hasNvidiaDriver bool
	for _, nested := range cudaDep.Dependencies {
		if nested.Tool == "nvidia-driver" {
			hasNvidiaDriver = true
			// nvidia-driver should have no further dependencies
			if len(nested.Dependencies) != 0 {
				t.Errorf("nvidia-driver should have no nested dependencies, got %d", len(nested.Dependencies))
			}
			break
		}
	}
	if !hasNvidiaDriver {
		nestedNames := make([]string, len(cudaDep.Dependencies))
		for i, d := range cudaDep.Dependencies {
			nestedNames[i] = d.Tool
		}
		t.Errorf("expected nvidia-driver nested dependency in cuda-runtime, found: %v", nestedNames)
	}

	// Verify the CUDA-variant step was selected (not vulkan or cpu)
	hasCUDAStep := false
	for _, step := range plan.Steps {
		if step.Action == "chmod" {
			if p, ok := step.Params["path"].(string); ok && p == "tsuku-llm-cuda" {
				hasCUDAStep = true
			}
			if p, ok := step.Params["path"].(string); ok && (p == "tsuku-llm-vulkan" || p == "tsuku-llm-cpu") {
				t.Errorf("unexpected non-CUDA step in plan: path=%q", p)
			}
		}
	}
	if !hasCUDAStep {
		t.Error("expected CUDA variant step in plan, not found")
	}
}

func TestGeneratePlan_GPUDependencyChain_AMDVulkan(t *testing.T) {
	// Verify the AMD/Vulkan dependency chain resolves without cycles:
	//   tsuku-llm (gpu=amd step) -> vulkan-loader -> mesa-vulkan-drivers
	//
	// Uses mock recipes modeled after the real recipe structure.

	mesaVulkanRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "mesa-vulkan-drivers",
			Type:        "library",
			SupportedOS: []string{"linux"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "apt_install",
				Params: map[string]interface{}{"packages": []interface{}{"mesa-vulkan-drivers"}},
			},
		},
	}

	vulkanLoaderRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "vulkan-loader",
			Type:         "library",
			SupportedOS:  []string{"linux"},
			Dependencies: []string{"mesa-vulkan-drivers"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "apt_install",
				Params: map[string]interface{}{"packages": []interface{}{"libvulkan1"}},
			},
		},
	}

	tsukuLLMRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "tsuku-llm",
			SupportedOS: []string{"linux", "darwin"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-cuda", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"nvidia"}},
				Dependencies: []string{"cuda-runtime"},
			},
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-vulkan", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"amd", "intel"}},
				Dependencies: []string{"vulkan-loader"},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tsuku-llm-cpu", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"none"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tsuku-llm"}},
			},
		},
	}

	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{
			"vulkan-loader":       vulkanLoaderRecipe,
			"mesa-vulkan-drivers": mesaVulkanRecipe,
		},
	}

	exec, err := New(tsukuLLMRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		GPU:          "amd",
		RecipeSource: "test",
		RecipeLoader: loader,
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// Verify the plan has the vulkan-loader dependency
	if len(plan.Dependencies) == 0 {
		t.Fatal("expected at least one dependency, got none")
	}

	var vulkanDep *DependencyPlan
	for i := range plan.Dependencies {
		if plan.Dependencies[i].Tool == "vulkan-loader" {
			vulkanDep = &plan.Dependencies[i]
			break
		}
	}
	if vulkanDep == nil {
		depNames := make([]string, len(plan.Dependencies))
		for i, d := range plan.Dependencies {
			depNames[i] = d.Tool
		}
		t.Fatalf("expected vulkan-loader dependency, found: %v", depNames)
		return
	}

	// Verify vulkan-loader has mesa-vulkan-drivers as a nested dependency
	var hasMesaDrivers bool
	for _, nested := range vulkanDep.Dependencies {
		if nested.Tool == "mesa-vulkan-drivers" {
			hasMesaDrivers = true
			// mesa-vulkan-drivers should have no further dependencies
			if len(nested.Dependencies) != 0 {
				t.Errorf("mesa-vulkan-drivers should have no nested dependencies, got %d", len(nested.Dependencies))
			}
			break
		}
	}
	if !hasMesaDrivers {
		nestedNames := make([]string, len(vulkanDep.Dependencies))
		for i, d := range vulkanDep.Dependencies {
			nestedNames[i] = d.Tool
		}
		t.Errorf("expected mesa-vulkan-drivers nested dependency in vulkan-loader, found: %v", nestedNames)
	}

	// Verify the Vulkan-variant step was selected (not cuda or cpu)
	hasVulkanStep := false
	for _, step := range plan.Steps {
		if step.Action == "chmod" {
			if p, ok := step.Params["path"].(string); ok && p == "tsuku-llm-vulkan" {
				hasVulkanStep = true
			}
			if p, ok := step.Params["path"].(string); ok && (p == "tsuku-llm-cuda" || p == "tsuku-llm-cpu") {
				t.Errorf("unexpected non-Vulkan step in plan: path=%q", p)
			}
		}
	}
	if !hasVulkanStep {
		t.Error("expected Vulkan variant step in plan, not found")
	}

	// Verify the CUDA dependency was NOT pulled in (nvidia step was filtered out)
	for _, dep := range plan.Dependencies {
		if dep.Tool == "cuda-runtime" {
			t.Error("cuda-runtime should NOT be a dependency when targeting AMD GPU")
		}
	}
}

func TestGeneratePlan_GPUDependencyChain_NoneNoDeps(t *testing.T) {
	// Verify the CPU/no-GPU path has no GPU runtime dependencies:
	//   tsuku-llm (gpu=none step) -> no GPU dependencies
	//
	// When the target GPU is "none", only the CPU step matches.
	// That step has no step-level dependencies, so no cuda-runtime or
	// vulkan-loader should appear in the dependency tree.

	tsukuLLMRecipe := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "tsuku-llm",
			SupportedOS: []string{"linux", "darwin"},
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-cuda", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"nvidia"}},
				Dependencies: []string{"cuda-runtime"},
			},
			{
				Action:       "chmod",
				Params:       map[string]interface{}{"path": "tsuku-llm-vulkan", "mode": "0755"},
				When:         &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"amd", "intel"}},
				Dependencies: []string{"vulkan-loader"},
			},
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "tsuku-llm-cpu", "mode": "0755"},
				When:   &recipe.WhenClause{OS: []string{"linux"}, Arch: "amd64", GPU: []string{"none"}},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{"files": []interface{}{"tsuku-llm"}},
			},
		},
	}

	// Provide an empty loader -- if any dependency is requested, it will be
	// not-found (returning nil plan) which is fine. The point is that no GPU
	// dependencies should be requested at all.
	loader := &mockRecipeLoader{
		recipes: map[string]*recipe.Recipe{},
	}

	exec, err := New(tsukuLLMRecipe)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:           "linux",
		Arch:         "amd64",
		LinuxFamily:  "debian",
		GPU:          "none",
		RecipeSource: "test",
		RecipeLoader: loader,
	})
	if err != nil {
		t.Skipf("GeneratePlan() error (expected in offline tests): %v", err)
	}

	// No GPU dependencies should be present
	for _, dep := range plan.Dependencies {
		if dep.Tool == "cuda-runtime" || dep.Tool == "vulkan-loader" ||
			dep.Tool == "nvidia-driver" || dep.Tool == "mesa-vulkan-drivers" {
			t.Errorf("unexpected GPU dependency %q for gpu=none target", dep.Tool)
		}
	}

	// Verify only the CPU-variant step was selected
	hasCPUStep := false
	for _, step := range plan.Steps {
		if step.Action == "chmod" {
			if p, ok := step.Params["path"].(string); ok && p == "tsuku-llm-cpu" {
				hasCPUStep = true
			}
			if p, ok := step.Params["path"].(string); ok && (p == "tsuku-llm-cuda" || p == "tsuku-llm-vulkan") {
				t.Errorf("unexpected GPU-variant step in plan: path=%q", p)
			}
		}
	}
	if !hasCPUStep {
		t.Error("expected CPU variant step in plan, not found")
	}
}

// TestGeneratePlan_MarksThePlanComplete pins the stamp that makes an absent
// marker mean something. `tsuku eval` prints this plan straight out, and its
// output is a first-class input to `tsuku install --plan`, so an unstamped
// generated plan would make the load-time warning fire on healthy plans --
// which is how a warning stops being read.
//
// PinnedVersion keeps this offline: no version provider, no download.
func TestGeneratePlan_MarksThePlanComplete(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "marker-tool"},
		Steps: []recipe.Step{
			{
				Action: "chmod",
				Params: map[string]interface{}{"path": "bin/marker-tool", "mode": "0755"},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	defer exec.Cleanup()

	plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
		OS:            "linux",
		Arch:          "amd64",
		RecipeSource:  "test",
		PinnedVersion: "1.0.0",
	})
	if err != nil {
		t.Fatalf("GeneratePlan() error: %v", err)
	}

	if plan.StorageVersion != install.PlanStorageVersion {
		t.Errorf("StorageVersion = %d, want %d; eval output would warn on load",
			plan.StorageVersion, install.PlanStorageVersion)
	}

	// And it has to survive serialization, because that is the only form the
	// load site ever sees it in.
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded InstallationPlan
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.StorageVersion != install.PlanStorageVersion {
		t.Errorf("StorageVersion after JSON round trip = %d, want %d",
			decoded.StorageVersion, install.PlanStorageVersion)
	}
}

// A plan installs its dependencies too, so a retired one ends it.
func TestGeneratePlan_RetiredDependency(t *testing.T) {
	const reason = "Its project ended in March."
	step := recipe.Step{Action: "run_command", Params: map[string]interface{}{"command": "true"}}
	retired := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "oldlib", SupportedOS: []string{}, UnsupportedReason: reason},
		Steps:    []recipe.Step{step},
	}
	exec, err := New(&recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "parenttool", Dependencies: []string{"oldlib"}},
		Steps:    []recipe.Step{step},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Cleanup()

	_, err = exec.GeneratePlan(context.Background(), PlanConfig{
		OS: "linux", Arch: "amd64", LinuxFamily: "debian",
		RecipeLoader: &mockRecipeLoader{recipes: map[string]*recipe.Recipe{"oldlib": retired}},
	})
	if err == nil || !strings.Contains(err.Error(), "oldlib") || !strings.Contains(err.Error(), reason) {
		t.Errorf("GeneratePlan() = %v, want the reason of the retired dependency", err)
	}
}
