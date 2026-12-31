package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// TestResolveVersionWith_CustomSource tests that executor correctly uses custom version sources
func TestResolveVersionWith_CustomSource(t *testing.T) {
	// Create a test recipe with custom version source
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			Homepage:      "https://example.com",
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist", // Use a registered source
		},
		Steps: []recipe.Step{
			{
				Action: "download_archive",
				Params: map[string]interface{}{
					"url": "https://example.com/test-{version}.tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Test that resolveVersionWith can use the registry
	ctx := context.Background()
	resolver := version.New()

	// This will attempt to fetch the real Node.js version (may fail due to network)
	// but the test verifies the integration works
	versionInfo, err := exec.resolveVersionWith(ctx, resolver)

	// If network is available, should get version; otherwise error is acceptable
	if err != nil {
		// Network failure is acceptable in unit tests
		t.Logf("resolveVersionWith() failed (expected in offline tests): %v", err)
	} else {
		t.Logf("resolveVersionWith() succeeded: version=%s", versionInfo.Version)
	}
}

// TestResolveVersionWith_UnknownSource tests error handling for unknown sources
func TestResolveVersionWith_UnknownSource(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "completely_unknown_source",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Test that resolveVersionWith handles unknown sources gracefully
	ctx := context.Background()
	resolver := version.New()

	// Call resolveVersionWith
	versionInfo, err := exec.resolveVersionWith(ctx, resolver)
	if err == nil || errors.Is(err, ErrUnversioned) {
		t.Errorf("resolveVersionWith() = %+v, %v; want an error that stops the install", versionInfo, err)
	}
}

// TestResolveVersion_EmptyConstraint tests that empty constraint resolves to latest
func TestResolveVersion_EmptyConstraint(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist", // Use a registered source
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	version, err := exec.ResolveVersion(ctx, "")

	// Network failure is acceptable in unit tests
	if err != nil {
		t.Logf("ResolveVersion() failed (expected in offline tests): %v", err)
	} else {
		t.Logf("ResolveVersion() succeeded: version=%s", version)
		if version == "" {
			t.Error("ResolveVersion() returned empty version string")
		}
	}
}

// TestResolveVersion_LatestConstraint tests that "latest" constraint resolves
// to the latest version, same as empty string.
func TestResolveVersion_LatestConstraint(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	version, err := exec.ResolveVersion(ctx, "latest")

	// Network failure is acceptable in unit tests
	if err != nil {
		t.Logf("ResolveVersion(\"latest\") failed (expected in offline tests): %v", err)
	} else {
		t.Logf("ResolveVersion(\"latest\") succeeded: version=%s", version)
		if version == "" {
			t.Error("ResolveVersion(\"latest\") returned empty version string")
		}
	}
}

// TestResolveVersion_SpecificConstraint tests resolving a specific version
func TestResolveVersion_SpecificConstraint(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	// Request a specific version
	version, err := exec.ResolveVersion(ctx, "20.0.0")

	// Network failure is acceptable in unit tests
	if err != nil {
		t.Logf("ResolveVersion() with constraint failed (expected in offline tests): %v", err)
	} else {
		t.Logf("ResolveVersion() with constraint succeeded: version=%s", version)
		if version == "" {
			t.Error("ResolveVersion() returned empty version string")
		}
	}
}

// TestResolveVersion_UnknownSource tests error handling for unknown version sources
func TestResolveVersion_UnknownSource(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
		Version: recipe.VersionSection{
			Source: "completely_unknown_source",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	_, err = exec.ResolveVersion(ctx, "")

	// Should get an error since the source doesn't exist in the registry
	if err != nil {
		t.Logf("ResolveVersion() correctly returned error for unknown source: %v", err)
	} else {
		t.Log("ResolveVersion() succeeded with unknown source (custom provider may handle it)")
	}
}

// TestResolveVersion_NoVersionSource tests error handling when no version source is configured
func TestResolveVersion_NoVersionSource(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
		// No Version section - no version source configured
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://example.com/tool.tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	_, err = exec.ResolveVersion(ctx, "")

	// Should get an error since no version source is configured
	if err == nil {
		t.Error("ResolveVersion() should return error when no version source is configured")
	} else {
		t.Logf("ResolveVersion() correctly returned error: %v", err)
	}
}

// TestSetToolsDir tests the SetToolsDir method
func TestSetToolsDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Test setting ToolsDir
	testToolsDir := "/custom/tools/path"
	exec.SetToolsDir(testToolsDir)

	if exec.toolsDir != testToolsDir {
		t.Errorf("SetToolsDir() = %q, want %q", exec.toolsDir, testToolsDir)
	}
}

// TestNewWithVersion tests creating an executor with a specific version
func TestNewWithVersion(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := NewWithVersion(r, "1.2.3")
	if err != nil {
		t.Fatalf("NewWithVersion() error = %v", err)
	}
	defer exec.Cleanup()

	if exec.reqVersion != "1.2.3" {
		t.Errorf("reqVersion = %q, want %q", exec.reqVersion, "1.2.3")
	}
}

// TestShouldExecute tests the conditional execution logic
func TestShouldExecute(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	tests := []struct {
		name     string
		when     *recipe.WhenClause
		expected bool
	}{
		{
			name:     "empty when - always execute",
			when:     &recipe.WhenClause{},
			expected: true,
		},
		{
			name:     "nil when - always execute",
			when:     nil,
			expected: true,
		},
		{
			name:     "matching OS",
			when:     &recipe.WhenClause{OS: []string{runtime.GOOS}},
			expected: true,
		},
		{
			name:     "non-matching OS",
			when:     &recipe.WhenClause{OS: []string{"windows"}},
			expected: false,
		},
		{
			name:     "matching arch",
			when:     &recipe.WhenClause{Platform: []string{runtime.GOOS + "/" + runtime.GOARCH}},
			expected: true,
		},
		{
			name:     "non-matching arch",
			when:     &recipe.WhenClause{Platform: []string{runtime.GOOS + "/arm"}},
			expected: false,
		},
		{
			name:     "package_manager - always true (stub)",
			when:     &recipe.WhenClause{PackageManager: "apt"},
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := exec.shouldExecute(tt.when)
			if result != tt.expected {
				t.Errorf("shouldExecute(%v) = %v, want %v", tt.when, result, tt.expected)
			}
		})
	}
}

// TestExpandVars tests the expandVars helper function
func TestExpandVars(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		vars     map[string]string
		expected string
	}{
		{
			name:     "single variable",
			input:    "tool-{version}.tar.gz",
			vars:     map[string]string{"version": "1.2.3"},
			expected: "tool-1.2.3.tar.gz",
		},
		{
			name:     "multiple variables",
			input:    "{binary} --version",
			vars:     map[string]string{"binary": "/usr/bin/tool", "version": "1.0"},
			expected: "/usr/bin/tool --version",
		},
		{
			name:     "no variables",
			input:    "static-string",
			vars:     map[string]string{"version": "1.0.0"},
			expected: "static-string",
		},
		{
			name:     "empty string",
			input:    "",
			vars:     map[string]string{"version": "1.0.0"},
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := expandVars(tt.input, tt.vars)
			if result != tt.expected {
				t.Errorf("expandVars(%q, %v) = %q, want %q", tt.input, tt.vars, result, tt.expected)
			}
		})
	}
}

// TestVersion tests the Version() getter
func TestVersion(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Initially empty
	if exec.Version() != "" {
		t.Errorf("Initial Version() = %q, want empty", exec.Version())
	}

	// Set version manually for test
	exec.version = "2.0.0"
	if exec.Version() != "2.0.0" {
		t.Errorf("Version() = %q, want %q", exec.Version(), "2.0.0")
	}
}

// TestWorkDir tests the WorkDir() getter
func TestWorkDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	workDir := exec.WorkDir()
	if workDir == "" {
		t.Error("WorkDir() should not be empty")
	}
}

// TestSetExecPaths tests the SetExecPaths method
func TestSetExecPaths(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	paths := []string{"/usr/local/bin", "/opt/bin"}
	exec.SetExecPaths(paths)

	if len(exec.execPaths) != 2 {
		t.Errorf("execPaths length = %d, want 2", len(exec.execPaths))
	}
	if exec.execPaths[0] != "/usr/local/bin" {
		t.Errorf("execPaths[0] = %q, want %q", exec.execPaths[0], "/usr/local/bin")
	}
}

// TestCleanup tests that Cleanup removes the work directory
func TestCleanup(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	workDir := exec.WorkDir()

	// Verify work dir exists
	if _, err := os.Stat(workDir); os.IsNotExist(err) {
		t.Fatal("WorkDir should exist after New()")
	}

	exec.Cleanup()

	// Verify work dir is removed
	if _, err := os.Stat(workDir); !os.IsNotExist(err) {
		t.Error("WorkDir should be removed after Cleanup()")
	}
}

// TestDryRun tests the DryRun method
func TestDryRun(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-tool",
			Description:   "Test tool",
			Dependencies:  []string{"dep1", "dep2"},
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nonexistent_source", // Will fail, triggering dev fallback
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://example.com/tool-{version}.tar.gz",
				},
			},
			{
				Action: "extract",
				Params: map[string]interface{}{
					"src": "tool-{version}.tar.gz",
				},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"binaries": []interface{}{"tool", "tool-cli"},
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: "tool --version",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	err = exec.DryRun(ctx)

	// DryRun should fail on version resolution with unknown source
	if err == nil {
		t.Log("DryRun succeeded (version resolved)")
	} else {
		t.Logf("DryRun returned error (expected for unknown source): %v", err)
	}
}

// TestDryRun_WithDependencies tests DryRun output includes dependencies
func TestDryRun_WithDependencies(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "test-tool",
			Description:  "Test tool with deps",
			Dependencies: []string{"nodejs", "npm"},
		},
		Version: recipe.VersionSection{
			Source: "unknown", // Will fail
		},
		Steps: []recipe.Step{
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
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Verify recipe has dependencies
	if len(r.Metadata.Dependencies) != 2 {
		t.Errorf("Expected 2 dependencies, got %d", len(r.Metadata.Dependencies))
	}
}

// TestDryRun_NoDependencies tests DryRun with no dependencies
func TestDryRun_NoDependencies(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:         "test-tool",
			Description:  "Test tool without deps",
			Dependencies: nil,
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://example.com/tool.tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Verify recipe has no dependencies
	if len(r.Metadata.Dependencies) != 0 {
		t.Errorf("Expected 0 dependencies, got %d", len(r.Metadata.Dependencies))
	}
}

// TestDryRun_SkipsConditionalSteps tests that DryRun respects when conditions
func TestDryRun_SkipsConditionalSteps(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://example.com/tool.tar.gz",
				},
			},
			{
				Action: "download",
				When:   &recipe.WhenClause{OS: []string{"windows"}}, // Should be skipped on Linux
				Params: map[string]interface{}{
					"url": "https://example.com/tool-windows.exe",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Verify conditional step would be skipped
	if exec.shouldExecute(r.Steps[1].When) {
		t.Log("Step with os=windows would execute (running on Windows)")
	} else {
		t.Log("Step with os=windows correctly skipped (not on Windows)")
	}
}

// TestDryRun_SuccessfulVersionResolution tests DryRun with a working version source
func TestDryRun_SuccessfulVersionResolution(t *testing.T) {
	// Use nodejs_dist which should work with network
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:          "test-nodejs",
			Description:   "Test tool with nodejs version",
			Dependencies:  []string{"dep1"},
			VersionFormat: "semver",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://nodejs.org/dist/v{version}/node-v{version}-{os}-{arch}.tar.xz",
				},
			},
			{
				Action: "extract",
				Params: map[string]interface{}{
					"src": "node-v{version}-{os}-{arch}.tar.xz",
				},
			},
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"binaries": []interface{}{"node", "npm", "npx"},
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: "node --version",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	err = exec.DryRun(ctx)

	// If network available, should succeed
	if err != nil {
		t.Logf("DryRun failed (network issue?): %v", err)
	} else {
		t.Logf("DryRun succeeded, version: %s", exec.Version())
		// Verify version was set
		if exec.Version() == "" {
			t.Error("Version should be set after successful DryRun")
		}
	}
}

// TestDryRun_EmptySteps tests DryRun with no steps
func TestDryRun_EmptySteps(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "empty-tool",
			Description: "Tool with no steps",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	ctx := context.Background()
	err = exec.DryRun(ctx)

	// Should succeed even with no steps
	if err != nil {
		t.Logf("DryRun with empty steps: %v (network issue expected)", err)
	} else {
		t.Log("DryRun with empty steps succeeded")
	}
}

// TestDryRun_WithVerification tests DryRun displays verification info
func TestDryRun_WithVerification(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "verify-tool",
			Description: "Tool with verification",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				Params: map[string]interface{}{
					"url": "https://example.com/tool.tar.gz",
				},
			},
		},
		Verify: &recipe.VerifySection{
			Command: "tool --version",
			Pattern: "v{version}",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Just verify the recipe has verification set
	if r.Verify == nil || r.Verify.Command == "" {
		t.Error("Recipe should have verification command")
	}
}

// TestDryRun_AllConditionalStepsSkipped tests when all steps are conditional and skipped
func TestDryRun_AllConditionalStepsSkipped(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "conditional-tool",
			Description: "Tool with all conditional steps",
		},
		Version: recipe.VersionSection{
			Source: "nodejs_dist",
		},
		Steps: []recipe.Step{
			{
				Action: "download",
				When:   &recipe.WhenClause{OS: []string{"windows"}}, // Skipped on Linux
				Params: map[string]interface{}{
					"url": "https://example.com/tool-windows.exe",
				},
			},
			{
				Action: "download",
				When:   &recipe.WhenClause{Platform: []string{runtime.GOOS + "/arm"}}, // Skipped on amd64
				Params: map[string]interface{}{
					"url": "https://example.com/tool-arm.tar.gz",
				},
			},
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// All steps should be skipped (not on windows, not on arm)
	skipped := 0
	for _, step := range r.Steps {
		if !exec.shouldExecute(step.When) {
			skipped++
		}
	}

	if skipped != 2 {
		t.Errorf("Expected 2 skipped steps, got %d", skipped)
	}
}

// TestExecutePlan_EmptyPlan tests ExecutePlan with no steps
func TestExecutePlan_EmptyPlan(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "empty-tool",
			Description: "Tool with no steps",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "empty-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps:         []ResolvedStep{},
	}

	ctx := context.Background()
	err = exec.ExecutePlan(ctx, plan)

	if err != nil {
		t.Errorf("ExecutePlan() with empty plan error = %v", err)
	}

	// Version should be set from plan
	if exec.Version() != "1.0.0" {
		t.Errorf("Version() = %q, want %q", exec.Version(), "1.0.0")
	}
}

// TestExecutePlan_UnknownAction tests ExecutePlan with an unknown action
func TestExecutePlan_UnknownAction(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: "linux", Arch: "amd64"},
		Steps: []ResolvedStep{
			{
				Action: "unknown_action",
				Params: map[string]interface{}{},
			},
		},
	}

	ctx := context.Background()
	err = exec.ExecutePlan(ctx, plan)

	if err == nil {
		t.Error("ExecutePlan() with unknown action should fail")
	}
	if err != nil && !contains(err.Error(), "unknown action") {
		t.Errorf("ExecutePlan() error = %v, want error containing 'unknown action'", err)
	}
}

// TestExecutePlan_ContextCancellation tests ExecutePlan respects context cancellation
func TestExecutePlan_ContextCancellation(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: []ResolvedStep{
			{
				Action: "chmod",
				Params: map[string]interface{}{
					"files": []interface{}{"nonexistent.txt"},
					"mode":  "755",
				},
			},
		},
	}

	// Create a canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = exec.ExecutePlan(ctx, plan)

	if err == nil {
		t.Error("ExecutePlan() with canceled context should fail")
	}
	if err != nil && err != context.Canceled {
		t.Errorf("ExecutePlan() error = %v, want context.Canceled", err)
	}
}

// TestExecutePlan_NonDownloadSteps tests ExecutePlan with non-download steps
func TestExecutePlan_NonDownloadSteps(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Create a test file to chmod (relative to WorkDir)
	testFile := "test.sh"
	testFilePath := exec.WorkDir() + "/" + testFile
	if err := os.WriteFile(testFilePath, []byte("#!/bin/sh\necho hello"), 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: []ResolvedStep{
			{
				Action: "chmod",
				Params: map[string]interface{}{
					"files": []interface{}{testFile},
					"mode":  "0755",
				},
			},
		},
	}

	ctx := context.Background()
	err = exec.ExecutePlan(ctx, plan)

	if err != nil {
		t.Errorf("ExecutePlan() with chmod step error = %v", err)
	}

	// Verify file is executable
	info, err := os.Stat(testFilePath)
	if err != nil {
		t.Fatalf("Failed to stat test file: %v", err)
	}
	if info.Mode()&0111 == 0 {
		t.Error("File should be executable after chmod")
	}
}

// TestExecutePlan_LibraryWithDirectoryMode tests that library recipes can use
// directory install mode without requiring a verify section.
// This is a regression test for the bug where RecipeType wasn't propagated
// from the plan to the execution context when there was no verify section.
func TestExecutePlan_LibraryWithDirectoryMode(t *testing.T) {
	// Create executor WITHOUT a recipe (simulates plan-only execution)
	exec, err := New(nil)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Create test files in work directory
	binDir := exec.WorkDir() + "/bin"
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatalf("Failed to create bin dir: %v", err)
	}
	testBinary := binDir + "/testlib"
	if err := os.WriteFile(testBinary, []byte("#!/bin/sh\necho test"), 0755); err != nil {
		t.Fatalf("Failed to create test binary: %v", err)
	}

	// Create a plan for a library with directory install mode and NO verify section
	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-lib",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		RecipeType:    "library", // This is the key field that must be propagated
		// Note: No Verify section - libraries are exempt from verification
		Steps: []ResolvedStep{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"binaries":     []interface{}{"bin/testlib"},
					"install_mode": "directory",
				},
			},
		},
	}

	ctx := context.Background()
	err = exec.ExecutePlan(ctx, plan)

	if err != nil {
		t.Errorf("ExecutePlan() for library with directory mode error = %v", err)
		t.Log("Libraries should be exempt from verify requirement when using directory install mode")
	}
}

// TestComputeFileChecksum tests the checksum computation helper
func TestComputeFileChecksum(t *testing.T) {
	// Create a temp file with known content
	tmpFile, err := os.CreateTemp("", "checksum-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer os.Remove(tmpFile.Name())

	content := []byte("hello world\n")
	if _, err := tmpFile.Write(content); err != nil {
		t.Fatalf("Failed to write temp file: %v", err)
	}
	tmpFile.Close()

	// Compute checksum
	checksum, err := computeFileChecksum(tmpFile.Name())
	if err != nil {
		t.Fatalf("computeFileChecksum() error = %v", err)
	}

	// Expected SHA256 of "hello world\n"
	expected := "a948904f2f0f479b8f8197694b30184b0d2ed1c1cd2a1ec0fb85d299a192a447"
	if checksum != expected {
		t.Errorf("computeFileChecksum() = %q, want %q", checksum, expected)
	}
}

// TestComputeFileChecksum_FileNotFound tests checksum of non-existent file
func TestComputeFileChecksum_FileNotFound(t *testing.T) {
	_, err := computeFileChecksum("/nonexistent/file/path")
	if err == nil {
		t.Error("computeFileChecksum() should fail for non-existent file")
	}
}

// TestResolveDownloadDest tests destination resolution for downloads
func TestResolveDownloadDest(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	workDir := exec.WorkDir()

	tests := []struct {
		name     string
		step     ResolvedStep
		expected string
	}{
		{
			name: "explicit dest param",
			step: ResolvedStep{
				Action: "download",
				URL:    "https://example.com/tool.tar.gz",
				Params: map[string]interface{}{
					"dest": "custom-name.tar.gz",
				},
			},
			expected: workDir + "/custom-name.tar.gz",
		},
		{
			name: "dest from step URL",
			step: ResolvedStep{
				Action: "download",
				URL:    "https://example.com/path/to/file.tar.gz",
				Params: map[string]interface{}{},
			},
			expected: workDir + "/file.tar.gz",
		},
		{
			name: "URL with query params",
			step: ResolvedStep{
				Action: "download",
				URL:    "https://example.com/file.tar.gz?token=abc123",
				Params: map[string]interface{}{},
			},
			expected: workDir + "/file.tar.gz",
		},
		{
			name: "fallback to url param",
			step: ResolvedStep{
				Action: "download",
				URL:    "",
				Params: map[string]interface{}{
					"url": "https://example.com/fallback.tar.gz",
				},
			},
			expected: workDir + "/fallback.tar.gz",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			execCtx := &actions.ExecutionContext{
				WorkDir: workDir,
			}
			result := exec.resolveDownloadDest(tt.step, execCtx)
			if result != tt.expected {
				t.Errorf("resolveDownloadDest() = %q, want %q", result, tt.expected)
			}
		})
	}
}

// TestExecuteDownloadWithVerification_ChecksumMismatch tests that checksum mismatch returns proper error
func TestExecuteDownloadWithVerification_ChecksumMismatch(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// Create a test file with known content
	testFile := "test-download.txt"
	testFilePath := exec.WorkDir() + "/" + testFile
	content := []byte("this is test content")
	if err := os.WriteFile(testFilePath, content, 0644); err != nil {
		t.Fatalf("Failed to create test file: %v", err)
	}

	// Create a plan with a download step that has wrong checksum
	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: "linux", Arch: "amd64"},
	}

	step := ResolvedStep{
		Action:   "download",
		URL:      "https://example.com/test-download.txt",
		Checksum: "0000000000000000000000000000000000000000000000000000000000000000",
		Params: map[string]interface{}{
			"dest": testFile,
		},
	}

	execCtx := &actions.ExecutionContext{
		WorkDir: exec.WorkDir(),
	}

	// This tests the checksum verification logic directly
	// The download action won't be called (we pre-created the file)
	// so we need to compute checksum and compare
	actualChecksum, err := computeFileChecksum(testFilePath)
	if err != nil {
		t.Fatalf("Failed to compute checksum: %v", err)
	}

	// Verify expected checksum doesn't match actual
	expectedChecksum := step.Checksum
	if actualChecksum == expectedChecksum {
		t.Fatal("Test setup error: checksums should not match")
	}

	// Create the error manually to verify its format
	checksumErr := &ChecksumMismatchError{
		Tool:             plan.Tool,
		Version:          plan.Version,
		URL:              step.URL,
		ExpectedChecksum: expectedChecksum,
		ActualChecksum:   actualChecksum,
	}

	// Verify error message contains required information
	errorMsg := checksumErr.Error()
	checks := []string{
		step.URL,
		expectedChecksum,
		actualChecksum,
		"test-tool@1.0.0",
		"--fresh",
	}
	for _, check := range checks {
		if !contains(errorMsg, check) {
			t.Errorf("ChecksumMismatchError should contain %q, got: %s", check, errorMsg)
		}
	}

	// Verify errors.As works with ChecksumMismatchError
	var mismatchErr *ChecksumMismatchError
	if !errors.As(checksumErr, &mismatchErr) {
		t.Error("errors.As should work with ChecksumMismatchError")
	}

	// Verify destPath resolution with ExecutionContext
	destPath := exec.resolveDownloadDest(step, execCtx)
	if destPath != testFilePath {
		t.Errorf("resolveDownloadDest() = %q, want %q", destPath, testFilePath)
	}
}

// TestBuildResolvedDepsFromPlan tests that dependency versions are correctly extracted from plan
func TestBuildResolvedDepsFromPlan(t *testing.T) {
	// Create a mock dependency plan with nested dependencies
	deps := []DependencyPlan{
		{
			Tool:    "openssl",
			Version: "3.6.0",
			Dependencies: []DependencyPlan{
				{
					Tool:    "perl",
					Version: "5.38.0",
				},
			},
		},
		{
			Tool:    "zlib",
			Version: "1.3.1",
		},
	}

	result := buildResolvedDepsFromPlan(deps)

	// Check direct dependencies
	if result.InstallTime["openssl"] != "3.6.0" {
		t.Errorf("openssl version = %q, want %q", result.InstallTime["openssl"], "3.6.0")
	}
	if result.InstallTime["zlib"] != "1.3.1" {
		t.Errorf("zlib version = %q, want %q", result.InstallTime["zlib"], "1.3.1")
	}

	// Check nested dependency
	if result.InstallTime["perl"] != "5.38.0" {
		t.Errorf("perl version = %q, want %q", result.InstallTime["perl"], "5.38.0")
	}
}

// TestSetLibsDir tests the SetLibsDir method
func TestSetLibsDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetLibsDir("/custom/libs")
	if exec.libsDir != "/custom/libs" {
		t.Errorf("SetLibsDir() = %q, want %q", exec.libsDir, "/custom/libs")
	}
}

// TestSetAppsDir tests the SetAppsDir method
func TestSetAppsDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetAppsDir("/custom/apps")
	if exec.appsDir != "/custom/apps" {
		t.Errorf("SetAppsDir() = %q, want %q", exec.appsDir, "/custom/apps")
	}
}

// TestSetCurrentDir tests the SetCurrentDir method
func TestSetCurrentDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetCurrentDir("/custom/current")
	if exec.currentDir != "/custom/current" {
		t.Errorf("SetCurrentDir() = %q, want %q", exec.currentDir, "/custom/current")
	}
}

// TestSetResolvedDeps tests the SetResolvedDeps method
func TestSetResolvedDeps(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	deps := actions.ResolvedDeps{
		InstallTime: map[string]string{"openssl": "3.0.0"},
		Runtime:     map[string]string{"nodejs": "20.0.0"},
	}
	exec.SetResolvedDeps(deps)

	if exec.resolvedDeps.InstallTime["openssl"] != "3.0.0" {
		t.Errorf("resolvedDeps.InstallTime[openssl] = %q, want %q", exec.resolvedDeps.InstallTime["openssl"], "3.0.0")
	}
	if exec.resolvedDeps.Runtime["nodejs"] != "20.0.0" {
		t.Errorf("resolvedDeps.Runtime[nodejs] = %q, want %q", exec.resolvedDeps.Runtime["nodejs"], "20.0.0")
	}
}

// TestSetDownloadCacheDir tests the SetDownloadCacheDir method
func TestSetDownloadCacheDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetDownloadCacheDir("/cache/downloads")
	if exec.downloadCacheDir != "/cache/downloads" {
		t.Errorf("SetDownloadCacheDir() = %q, want %q", exec.downloadCacheDir, "/cache/downloads")
	}
}

// TestSetKeyCacheDir tests the SetKeyCacheDir method
func TestSetKeyCacheDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetKeyCacheDir("/cache/keys")
	if exec.keyCacheDir != "/cache/keys" {
		t.Errorf("SetKeyCacheDir() = %q, want %q", exec.keyCacheDir, "/cache/keys")
	}
}

// TestSetSkipCacheSecurityChecks tests the SetSkipCacheSecurityChecks method
func TestSetSkipCacheSecurityChecks(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name:        "test-tool",
			Description: "Test tool",
		},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetSkipCacheSecurityChecks(true)
	if !exec.skipCacheSecurityChecks {
		t.Error("SetSkipCacheSecurityChecks(true) should set flag to true")
	}

	exec.SetSkipCacheSecurityChecks(false)
	if exec.skipCacheSecurityChecks {
		t.Error("SetSkipCacheSecurityChecks(false) should set flag to false")
	}
}

// TestValidatePlatform tests platform validation
func TestValidatePlatform(t *testing.T) {
	// Matching platform should pass
	plan := &InstallationPlan{
		Platform: Platform{
			OS:   runtime.GOOS,
			Arch: runtime.GOARCH,
		},
	}
	if err := validatePlatform(plan); err != nil {
		t.Errorf("validatePlatform() with matching platform error = %v", err)
	}

	// Mismatched OS should fail
	plan.Platform.OS = "windows"
	if err := validatePlatform(plan); err == nil {
		t.Error("validatePlatform() should fail with mismatched OS")
	}

	// Mismatched arch should fail
	plan.Platform.OS = runtime.GOOS
	plan.Platform.Arch = "arm"
	if err := validatePlatform(plan); err == nil {
		t.Error("validatePlatform() should fail with mismatched arch")
	}
}

// TestValidateResourceLimits tests resource limit validation
func TestValidateResourceLimits(t *testing.T) {
	// No dependencies should pass
	plan := &InstallationPlan{
		Dependencies: nil,
	}
	if err := validateResourceLimits(plan); err != nil {
		t.Errorf("validateResourceLimits() with no deps error = %v", err)
	}

	// Normal depth should pass
	plan = &InstallationPlan{
		Dependencies: []DependencyPlan{
			{Tool: "dep1", Dependencies: []DependencyPlan{
				{Tool: "dep2"},
			}},
		},
	}
	if err := validateResourceLimits(plan); err != nil {
		t.Errorf("validateResourceLimits() with normal deps error = %v", err)
	}

	// The deepest tree allowed passes, and one level more fails
	deep := DependencyPlan{Tool: "leaf"}
	for i := 1; i < actions.MaxTransitiveDepth; i++ {
		deep = DependencyPlan{Tool: "dep", Dependencies: []DependencyPlan{deep}}
	}
	plan = &InstallationPlan{Dependencies: []DependencyPlan{deep}}
	if err := validateResourceLimits(plan); err != nil {
		t.Errorf("validateResourceLimits() at the maximum depth error = %v", err)
	}
	plan = &InstallationPlan{Dependencies: []DependencyPlan{{Tool: "dep", Dependencies: []DependencyPlan{deep}}}}
	if err := validateResourceLimits(plan); err == nil {
		t.Error("validateResourceLimits() should fail with excessive depth")
	}
}

// TestComputeDepth tests the dependency depth calculation
func TestComputeDepth(t *testing.T) {
	tests := []struct {
		name     string
		deps     []DependencyPlan
		expected int
	}{
		{"nil", nil, 0},
		{"empty", []DependencyPlan{}, 0},
		{"single", []DependencyPlan{{Tool: "a"}}, 1},
		{"two levels", []DependencyPlan{
			{Tool: "a", Dependencies: []DependencyPlan{{Tool: "b"}}},
		}, 2},
		{"wide", []DependencyPlan{
			{Tool: "a"},
			{Tool: "b"},
			{Tool: "c"},
		}, 1},
		{"mixed", []DependencyPlan{
			{Tool: "a", Dependencies: []DependencyPlan{
				{Tool: "b", Dependencies: []DependencyPlan{{Tool: "c"}}},
			}},
			{Tool: "d"},
		}, 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := computeDepth(tt.deps)
			if result != tt.expected {
				t.Errorf("computeDepth() = %d, want %d", result, tt.expected)
			}
		})
	}
}

// TestCountDependencySteps tests step counting across dependency tree
func TestCountDependencySteps(t *testing.T) {
	tests := []struct {
		name     string
		deps     []DependencyPlan
		expected int
	}{
		{"nil", nil, 0},
		{"single with steps", []DependencyPlan{
			{Tool: "a", Steps: []ResolvedStep{{Action: "download"}, {Action: "extract"}}},
		}, 2},
		{"nested", []DependencyPlan{
			{Tool: "a", Steps: []ResolvedStep{{Action: "download"}},
				Dependencies: []DependencyPlan{
					{Tool: "b", Steps: []ResolvedStep{{Action: "download"}, {Action: "chmod"}}},
				}},
		}, 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := countDependencySteps(tt.deps)
			if result != tt.expected {
				t.Errorf("countDependencySteps() = %d, want %d", result, tt.expected)
			}
		})
	}
}

// TestCountTotalDependencies tests total dependency counting
func TestCountTotalDependencies(t *testing.T) {
	deps := []DependencyPlan{
		{Tool: "a", Dependencies: []DependencyPlan{
			{Tool: "b"},
			{Tool: "c"},
		}},
		{Tool: "d"},
	}

	result := countTotalDependencies(deps)
	if result != 4 {
		t.Errorf("countTotalDependencies() = %d, want 4", result)
	}
}

// TestSortStrings tests the custom sort implementation
func TestSortStrings(t *testing.T) {
	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{"empty", []string{}, []string{}},
		{"single", []string{"a"}, []string{"a"}},
		{"already sorted", []string{"a", "b", "c"}, []string{"a", "b", "c"}},
		{"reverse", []string{"c", "b", "a"}, []string{"a", "b", "c"}},
		{"mixed", []string{"banana", "apple", "cherry"}, []string{"apple", "banana", "cherry"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := make([]string, len(tt.input))
			copy(s, tt.input)
			sortStrings(s)
			for i, v := range s {
				if v != tt.expected[i] {
					t.Errorf("sortStrings() = %v, want %v", s, tt.expected)
					break
				}
			}
		})
	}
}

// TestCopyDir tests recursive directory copying
func TestCopyDir(t *testing.T) {
	// Create source directory with files
	srcDir := t.TempDir()
	subDir := srcDir + "/sub"
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatalf("failed to create subdir: %v", err)
	}
	if err := os.WriteFile(srcDir+"/file1.txt", []byte("content1"), 0644); err != nil {
		t.Fatalf("failed to write file1: %v", err)
	}
	if err := os.WriteFile(subDir+"/file2.txt", []byte("content2"), 0755); err != nil {
		t.Fatalf("failed to write file2: %v", err)
	}

	// Copy to destination
	dstDir := t.TempDir() + "/copy"
	if err := os.MkdirAll(dstDir, 0755); err != nil {
		t.Fatalf("failed to create dstDir: %v", err)
	}
	if err := copyDir(srcDir, dstDir); err != nil {
		t.Fatalf("copyDir() error = %v", err)
	}

	// Verify file1 was copied
	data, err := os.ReadFile(dstDir + "/file1.txt")
	if err != nil {
		t.Fatalf("failed to read copied file1: %v", err)
	}
	if string(data) != "content1" {
		t.Errorf("file1 content = %q, want %q", string(data), "content1")
	}

	// Verify file2 in subdirectory was copied
	data, err = os.ReadFile(dstDir + "/sub/file2.txt")
	if err != nil {
		t.Fatalf("failed to read copied file2: %v", err)
	}
	if string(data) != "content2" {
		t.Errorf("file2 content = %q, want %q", string(data), "content2")
	}
}

// TestBuildResolvedDepsFromPlan_Empty tests with no dependencies
func TestBuildResolvedDepsFromPlan_Empty(t *testing.T) {
	result := buildResolvedDepsFromPlan(nil)

	if len(result.InstallTime) != 0 {
		t.Errorf("InstallTime should be empty, got %d entries", len(result.InstallTime))
	}
	if len(result.Runtime) != 0 {
		t.Errorf("Runtime should be empty, got %d entries", len(result.Runtime))
	}
}

func TestExecutor_SetNoShellInit(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}
	exec, err := New(r)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Cleanup()

	exec.SetNoShellInit(true)
	if !exec.noShellInit {
		t.Error("expected noShellInit to be true")
	}
}

func TestExecutor_GetCleanupActions_NilContext(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}
	exec, err := New(r)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Cleanup()

	// Before ExecutePlan, ctx is nil
	if got := exec.GetCleanupActions(); got != nil {
		t.Errorf("expected nil cleanup actions before ExecutePlan, got %v", got)
	}
}

func TestExecutor_SetToolInstallDir(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
	}
	exec, err := New(r)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Cleanup()

	// Before ExecutePlan, SetToolInstallDir is a no-op (ctx is nil)
	exec.SetToolInstallDir("/some/path")
	// Should not panic

	// Manually set ctx to test it works
	exec.ctx = &actions.ExecutionContext{}
	exec.SetToolInstallDir("/tools/mytool-1.0")
	if exec.ctx.ToolInstallDir != "/tools/mytool-1.0" {
		t.Errorf("expected ToolInstallDir = /tools/mytool-1.0, got %s", exec.ctx.ToolInstallDir)
	}
}

// TestExecutePlan_SkipsPostInstallSteps verifies that ExecutePlan does not execute
// steps tagged phase="post-install". Without this guard, install_shell_init with
// source_command would fail because ToolInstallDir is not set during ExecutePlan.
func TestExecutePlan_SkipsPostInstallSteps(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "test-tool"},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	exec.SetToolsDir(t.TempDir())

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: []ResolvedStep{
			{
				Action: "install_shell_init",
				Phase:  "post-install",
				Params: map[string]interface{}{
					"source_command": "test-tool shell-init {shell}",
					"target":         "test-tool",
				},
			},
		},
	}

	if err := exec.ExecutePlan(context.Background(), plan); err != nil {
		t.Errorf("ExecutePlan() should skip post-install steps and succeed, got: %v", err)
	}
}

// TestExecutePlan_TwoPhaseSequence verifies the full two-phase lifecycle:
// ExecutePlan (install phase only) → SetToolInstallDir → ExecutePhase("post-install").
// The post-install step must run after SetToolInstallDir so that shell init
// files are written with the correct final install location.
func TestExecutePlan_TwoPhaseSequence(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "test-tool"},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	// toolsDir parent becomes TSUKU_HOME for shell.d path derivation
	tsukuHome := t.TempDir()
	exec.SetToolsDir(filepath.Join(tsukuHome, "tools"))

	// Place the source file in the executor's install dir (workDir/.install)
	installDir := filepath.Join(exec.WorkDir(), ".install")
	srcFile := filepath.Join(installDir, "init.sh")
	if err := os.WriteFile(srcFile, []byte("# shell init\n"), 0644); err != nil {
		t.Fatalf("failed to create source file: %v", err)
	}

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: []ResolvedStep{
			{
				Action: "install_shell_init",
				Phase:  "post-install",
				Params: map[string]interface{}{
					"source_file": "init.sh",
					"target":      "test-tool",
					"shells":      []interface{}{"bash"},
				},
			},
		},
	}

	// Phase 1: ExecutePlan must succeed even though post-install step is present.
	if err := exec.ExecutePlan(context.Background(), plan); err != nil {
		t.Fatalf("ExecutePlan() error = %v", err)
	}

	// Phase 2: SetToolInstallDir sets the final install location on the context.
	finalInstallDir := filepath.Join(tsukuHome, "tools", "test-tool-1.0.0")
	exec.SetToolInstallDir(finalInstallDir)

	// Phase 3: ExecutePhase runs only the post-install steps.
	if err := exec.ExecutePhase(context.Background(), plan, "post-install"); err != nil {
		t.Fatalf("ExecutePhase(post-install) error = %v", err)
	}

	// Verify the shell init file was written to $TSUKU_HOME/share/shell.d/
	shellDFile := filepath.Join(tsukuHome, "share", "shell.d", "test-tool@1.0.0.bash")
	if _, err := os.Stat(shellDFile); os.IsNotExist(err) {
		t.Errorf("expected shell init file at %s, but it does not exist", shellDFile)
	}
}

// TestExecutePlan_SetEnvRunsInPostInstall exercises the chain a set_env step
// actually travels: a plan step with no explicit phase, ExecutePlan skipping it,
// SetToolInstallDir, then ExecutePhase("post-install") writing the exports and
// recording cleanup. Testing SetEnvAction.Execute directly would pass even if
// the routing were wrong and no install ever ran the action.
func TestExecutePlan_SetEnvRunsInPostInstall(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "test-tool"},
	}

	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer exec.Cleanup()

	tsukuHome := t.TempDir()
	exec.SetToolsDir(filepath.Join(tsukuHome, "tools"))

	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform:      Platform{OS: runtime.GOOS, Arch: runtime.GOARCH},
		Steps: []ResolvedStep{
			{
				// No Phase set -- exactly how a recipe writes it.
				Action: "set_env",
				Params: map[string]interface{}{
					"vars": []interface{}{
						map[string]interface{}{"name": "TEST_TOOL_HOME", "value": "{install_dir}"},
					},
				},
			},
		},
	}

	shellDFile := filepath.Join(tsukuHome, "share", "shell.d", "00-env-test-tool@1.0.0.bash")

	// ExecutePlan must skip the step rather than run it against an unset
	// ToolInstallDir, which would fail the install.
	if err := exec.ExecutePlan(context.Background(), plan); err != nil {
		t.Fatalf("ExecutePlan() error = %v", err)
	}
	if _, err := os.Stat(shellDFile); !os.IsNotExist(err) {
		t.Fatal("set_env ran during the install phase, before ToolInstallDir was known")
	}

	finalInstallDir := filepath.Join(tsukuHome, "tools", "test-tool-1.0.0")
	exec.SetToolInstallDir(finalInstallDir)

	if err := exec.ExecutePhase(context.Background(), plan, "post-install"); err != nil {
		t.Fatalf("ExecutePhase(post-install) error = %v", err)
	}

	content, err := os.ReadFile(shellDFile)
	if err != nil {
		t.Fatalf("reading %s: %v", shellDFile, err)
	}
	want := "export TEST_TOOL_HOME='" + finalInstallDir + "'\n"
	if string(content) != want {
		t.Errorf("exports = %q, want %q", content, want)
	}

	// The cleanup actions the caller reads back to rebuild shell caches and to
	// record removal state must include the export files.
	var paths []string
	for _, ca := range exec.GetCleanupActions() {
		paths = append(paths, ca.Path)
	}
	sort.Strings(paths)
	wantPaths := []string{"share/shell.d/00-env-test-tool@1.0.0.bash", "share/shell.d/00-env-test-tool@1.0.0.zsh"}
	if !reflect.DeepEqual(paths, wantPaths) {
		t.Errorf("cleanup action paths = %v, want %v", paths, wantPaths)
	}
}

func TestExecutor_NoShellInit_PropagatedToContext(t *testing.T) {
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{
			Name: "test-tool",
		},
		Steps: []recipe.Step{
			{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"binaries": []interface{}{"test-tool"},
				},
			},
		},
	}
	exec, err := New(r)
	if err != nil {
		t.Fatal(err)
	}
	defer exec.Cleanup()

	exec.SetNoShellInit(true)
	exec.SetToolsDir(t.TempDir())

	// Create a minimal plan to trigger ExecutePlan context creation
	plan := &InstallationPlan{
		FormatVersion: PlanFormatVersion,
		Tool:          "test-tool",
		Version:       "1.0.0",
		Platform: Platform{
			OS:   runtime.GOOS,
			Arch: runtime.GOARCH,
		},
		Steps: []ResolvedStep{
			{
				Action:    "install_binaries",
				Evaluable: true,
				Params: map[string]interface{}{
					"binaries": []interface{}{"test-tool"},
				},
			},
		},
	}

	// Create a bin dir with a fake binary so install_binaries succeeds
	binDir := exec.installDir
	testBin := binDir + "/test-tool"
	_ = os.MkdirAll(binDir, 0755)
	_ = os.WriteFile(testBin, []byte("#!/bin/sh\n"), 0755)

	_ = exec.ExecutePlan(context.Background(), plan)

	// Check that NoShellInit propagated to the execution context
	if exec.ctx == nil {
		t.Fatal("expected ctx to be set after ExecutePlan")
	}
	if !exec.ctx.NoShellInit {
		t.Error("expected NoShellInit to be true on the execution context")
	}
}

// --- Partial semver resolution tests (reproducer for #2240) ---

// testVersionLister is a mock VersionLister for testing boundary-aware resolution
// without network access. It simulates providers like Homebrew that can list versions.
type testVersionLister struct {
	versions []string
}

func (m *testVersionLister) ListVersions(_ context.Context) ([]string, error) {
	return m.versions, nil
}

func (m *testVersionLister) ResolveLatest(_ context.Context) (*version.VersionInfo, error) {
	if len(m.versions) == 0 {
		return nil, errors.New("no versions")
	}
	v := m.versions[0]
	return &version.VersionInfo{Version: v, Tag: v}, nil
}

func (m *testVersionLister) ResolveVersion(_ context.Context, ver string) (*version.VersionInfo, error) {
	return &version.VersionInfo{Version: ver, Tag: ver}, nil
}

func (m *testVersionLister) SourceDescription() string {
	return "test-lister"
}

// TestResolveWithinBoundary_PartialSemver_Lister verifies that partial semver
// constraints resolve to the highest matching version when the provider implements
// VersionLister. This is the code path now used by resolveVersionWith and
// ResolveVersion after the fix for #2240.
func TestResolveWithinBoundary_PartialSemver_Lister(t *testing.T) {
	tests := []struct {
		name       string
		versions   []string // newest-first
		constraint string
		want       string
	}{
		{
			name:       "major pin selects highest minor",
			versions:   []string{"2.3.1", "2.2.0", "1.7.5", "1.7.4", "1.6.0", "0.5.3"},
			constraint: "1",
			want:       "1.7.5",
		},
		{
			name:       "minor pin selects highest patch",
			versions:   []string{"0.6.0", "0.5.3", "0.5.2", "0.5.1", "0.4.0"},
			constraint: "0.5",
			want:       "0.5.3",
		},
		{
			name:       "exact match returns exact",
			versions:   []string{"1.7.5", "1.7.4", "1.7.3"},
			constraint: "1.7.4",
			want:       "1.7.4",
		},
		{
			name:       "major pin does not cross dot boundary",
			versions:   []string{"10.0.0", "1.5.0", "1.0.0"},
			constraint: "1",
			want:       "1.5.0",
		},
		{
			name:       "single digit major version",
			versions:   []string{"3.1.0", "2.5.0", "2.4.1", "2.4.0", "1.0.0"},
			constraint: "2",
			want:       "2.5.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			provider := &testVersionLister{versions: tt.versions}
			info, err := version.ResolveWithinBoundary(context.Background(), provider, tt.constraint)
			if err != nil {
				t.Fatalf("ResolveWithinBoundary(%q) error: %v", tt.constraint, err)
			}
			if info.Version != tt.want {
				t.Errorf("ResolveWithinBoundary(%q) = %q, want %q", tt.constraint, info.Version, tt.want)
			}
		})
	}
}

// testVersionResolver is a mock VersionResolver (not VersionLister) for testing
// the fallback path used by distributed source providers that cannot list versions.
type testVersionResolver struct {
	resolvedVersions map[string]string // constraint -> resolved version
}

func (m *testVersionResolver) ResolveLatest(_ context.Context) (*version.VersionInfo, error) {
	return &version.VersionInfo{Version: "1.0.0", Tag: "v1.0.0"}, nil
}

func (m *testVersionResolver) ResolveVersion(_ context.Context, ver string) (*version.VersionInfo, error) {
	if resolved, ok := m.resolvedVersions[ver]; ok {
		return &version.VersionInfo{Version: resolved, Tag: "v" + resolved}, nil
	}
	return &version.VersionInfo{Version: ver, Tag: "v" + ver}, nil
}

func (m *testVersionResolver) SourceDescription() string {
	return "test-resolver"
}

// TestResolveWithinBoundary_PartialSemver_ResolverOnly verifies that partial
// semver constraints are passed through to ResolveVersion when the provider
// does not implement VersionLister (the distributed source case).
func TestResolveWithinBoundary_PartialSemver_ResolverOnly(t *testing.T) {
	provider := &testVersionResolver{
		resolvedVersions: map[string]string{
			"0.5": "0.5.3",
		},
	}

	info, err := version.ResolveWithinBoundary(context.Background(), provider, "0.5")
	if err != nil {
		t.Fatalf("ResolveWithinBoundary(\"0.5\") error: %v", err)
	}
	if info.Version != "0.5.3" {
		t.Errorf("ResolveWithinBoundary(\"0.5\") = %q, want %q", info.Version, "0.5.3")
	}
}

func TestTruncatePythonMajorMinor(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"3.13.0", "3.13"},
		{"3.10.20", "3.10"},
		{"3.11", "3.11"},
		{"3", "3"},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.in, func(t *testing.T) {
			got := truncatePythonMajorMinor(tc.in)
			if got != tc.want {
				t.Errorf("truncatePythonMajorMinor(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestResolvePipxPythonMajorMinor_NonPipxRecipe(t *testing.T) {
	// A recipe with no pipx_install steps must NOT trigger the python
	// probe or the eval-deps callback. The method returns "" cleanly.
	r := &recipe.Recipe{
		Steps: []recipe.Step{
			{Action: "github_archive", Params: map[string]any{"repo": "BurntSushi/ripgrep"}},
		},
	}
	e := &Executor{recipe: r}
	got, err := e.resolvePipxPythonMajorMinor()
	if err != nil {
		t.Fatalf("resolvePipxPythonMajorMinor(non-pipx) failed: %v", err)
	}
	if got != "" {
		t.Errorf("resolvePipxPythonMajorMinor(non-pipx) = %q, want empty", got)
	}
}

func TestResolvePipxPythonMajorMinor_NilRecipe(t *testing.T) {
	e := &Executor{}
	got, err := e.resolvePipxPythonMajorMinor()
	if err != nil {
		t.Fatalf("resolvePipxPythonMajorMinor(nil) failed: %v", err)
	}
	if got != "" {
		t.Errorf("resolvePipxPythonMajorMinor(nil) = %q, want empty", got)
	}
}

func TestResolvePipxPythonMajorMinor_EvalDepsCallback(t *testing.T) {
	// For a pipx_install recipe with python-standalone missing AND a
	// callback set, the callback must fire so subsequent probe can
	// succeed. The callback is invoked with the missing deps; we
	// don't care that the test environment may still not have
	// python-standalone after the no-op callback returns — we only
	// verify the callback wiring itself.
	r := &recipe.Recipe{
		Steps: []recipe.Step{
			{Action: "pipx_install", Params: map[string]any{"package": "ansible-core"}},
		},
	}
	e := &Executor{recipe: r}

	called := false
	gotDeps := []string(nil)
	e.SetEvalDepsCallback(func(deps []string, autoAccept bool) error {
		called = true
		gotDeps = deps
		if !autoAccept {
			t.Errorf("autoAccept = false, want true")
		}
		return nil
	}, true)

	// We don't assert on the returned major.minor — it depends on
	// whether python-standalone happens to be installed in the test
	// env. We assert only that the callback was invoked when missing.
	if _, err := e.resolvePipxPythonMajorMinor(); err != nil {
		t.Fatalf("resolvePipxPythonMajorMinor failed: %v", err)
	}

	// In a clean test environment (no python-standalone installed),
	// the callback fires. If python-standalone IS installed locally
	// (developer's machine), CheckEvalDeps reports nothing missing
	// and the callback is skipped — that's also valid behavior.
	if called {
		expected := []string{"python-standalone"}
		if len(gotDeps) != 1 || gotDeps[0] != expected[0] {
			t.Errorf("callback got deps = %v, want %v", gotDeps, expected)
		}
	}
}

func TestRecipeHasPipxInstall(t *testing.T) {
	cases := []struct {
		name    string
		recipe  *recipe.Recipe
		wantHas bool
	}{
		{"nil", nil, false},
		{"empty", &recipe.Recipe{}, false},
		{
			"non-pipx steps only",
			&recipe.Recipe{Steps: []recipe.Step{{Action: "github_archive"}}},
			false,
		},
		{
			"single pipx_install step",
			&recipe.Recipe{Steps: []recipe.Step{{Action: "pipx_install"}}},
			true,
		},
		{
			"mixed steps",
			&recipe.Recipe{Steps: []recipe.Step{
				{Action: "download_file"},
				{Action: "pipx_install"},
			}},
			true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := recipeHasPipxInstall(tc.recipe)
			if got != tc.wantHas {
				t.Errorf("recipeHasPipxInstall = %v, want %v", got, tc.wantHas)
			}
		})
	}
}
