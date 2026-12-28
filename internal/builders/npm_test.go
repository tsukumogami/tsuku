package builders

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNpmBuilder_Name(t *testing.T) {
	builder := NewNpmBuilder(nil)
	if builder.Name() != "npm" {
		t.Errorf("Name() = %q, want %q", builder.Name(), "npm")
	}
}

func TestNpmBuilder_CanBuild(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prettier":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"prettier","description":"Prettier is an opinionated code formatter"}`))
		case "/rate-limited":
			w.WriteHeader(http.StatusTooManyRequests)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	ctx := context.Background()

	tests := []struct {
		name    string
		pkg     string
		wantOK  bool
		wantErr bool
		useReal bool
	}{
		{"valid package", "prettier", true, false, false},
		{"not found", "nonexistent", false, false, false},
		{"rate limited", "rate-limited", false, true, false},
		{"invalid name uppercase", "Prettier", false, false, true},
		{"invalid name path traversal", "../etc/passwd", false, false, true},
		{"scoped package format valid", "@types/node", false, false, false}, // not found but valid format
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b := builder
			if tc.useReal {
				b = NewNpmBuilder(nil)
			}
			canBuild, err := b.CanBuild(ctx, BuildRequest{Package: tc.pkg})
			if (err != nil) != tc.wantErr {
				t.Fatalf("CanBuild() error = %v, wantErr %v", err, tc.wantErr)
			}
			if canBuild != tc.wantOK {
				t.Errorf("CanBuild() = %v, want %v", canBuild, tc.wantOK)
			}
		})
	}
}

func TestNpmBuilder_Build(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/prettier":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "prettier",
				"description": "Prettier is an opinionated code formatter",
				"homepage": "https://prettier.io",
				"dist-tags": {"latest": "3.0.0"},
				"versions": {
					"3.0.0": {
						"bin": {"prettier": "./bin/prettier.cjs"}
					}
				}
			}`))
		case "/no-bin":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "no-bin",
				"description": "Package without bin",
				"dist-tags": {"latest": "1.0.0"},
				"versions": {"1.0.0": {}}
			}`))
		case "/with-repo-object":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "with-repo-object",
				"description": "Package with repo object",
				"repository": {"type": "git", "url": "git+https://github.com/test/repo.git"},
				"dist-tags": {"latest": "1.0.0"},
				"versions": {"1.0.0": {"bin": {"mytool": "./bin/mytool.js"}}}
			}`))
		case "/with-repo-string":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "with-repo-string",
				"description": "Package with repo string",
				"repository": "https://github.com/test/repo",
				"dist-tags": {"latest": "1.0.0"},
				"versions": {"1.0.0": {"bin": {"mytool": "./bin/mytool.js"}}}
			}`))
		case "/multiple-bins":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "multiple-bins",
				"description": "Package with multiple binaries",
				"dist-tags": {"latest": "1.0.0"},
				"versions": {"1.0.0": {"bin": {"tool1": "./bin/tool1.js", "tool2": "./bin/tool2.js"}}}
			}`))
		case "/no-latest":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "no-latest",
				"description": "Package without latest tag",
				"dist-tags": {},
				"versions": {}
			}`))
		case "/string-bin-unscoped":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "string-bin-unscoped",
				"description": "Package with string bin field",
				"dist-tags": {"latest": "1.0.0"},
				"versions": {"1.0.0": {"bin": "./bin/tool.js"}}
			}`))
		case "/@scope/string-bin-scoped":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "@scope/string-bin-scoped",
				"description": "Scoped package with string bin field",
				"dist-tags": {"latest": "2.0.0"},
				"versions": {"2.0.0": {"bin": "./bin/tool.js"}}
			}`))
		case "/typescript":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "typescript",
				"description": "TypeScript language",
				"dist-tags": {"latest": "5.0.0"},
				"versions": {"5.0.0": {"bin": {"tsc": "bin/tsc", "tsserver": "bin/tsserver"}}}
			}`))
		case "/@angular/cli":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"name": "@angular/cli",
				"description": "Angular CLI",
				"dist-tags": {"latest": "16.0.0"},
				"versions": {"16.0.0": {"bin": {"ng": "./bin/ng"}}}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	ctx := context.Background()

	t.Run("build prettier recipe", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "prettier"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if result.Recipe == nil {
			t.Fatal("result.Recipe is nil")
		}
		if result.Recipe.Metadata.Name != "prettier" {
			t.Errorf("Metadata.Name = %q, want %q", result.Recipe.Metadata.Name, "prettier")
		}
		if result.Recipe.Version.Source != "" {
			t.Errorf("Version.Source = %q, want empty (inferred from action)", result.Recipe.Version.Source)
		}
		if result.Recipe.Steps[0].Action != "npm_install" {
			t.Errorf("Steps[0].Action = %q, want %q", result.Recipe.Steps[0].Action, "npm_install")
		}
		if result.Source != "npm:prettier" {
			t.Errorf("Source = %q, want %q", result.Source, "npm:prettier")
		}
		if result.Recipe.Metadata.Homepage != "https://prettier.io" {
			t.Errorf("Homepage = %q, want %q", result.Recipe.Metadata.Homepage, "https://prettier.io")
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 1 || executables[0] != "prettier" {
			t.Errorf("executables = %v, want [\"prettier\"]", executables)
		}
	})

	t.Run("fallback when no bin field", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "no-bin"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if len(result.Warnings) == 0 {
			t.Error("expected warning about no bin field")
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 1 || executables[0] != "no-bin" {
			t.Errorf("executables = %v, want [\"no-bin\"]", executables)
		}
	})

	t.Run("repository object URL", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "with-repo-object"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if result.Recipe.Metadata.Homepage != "https://github.com/test/repo" {
			t.Errorf("Homepage = %q, want %q", result.Recipe.Metadata.Homepage, "https://github.com/test/repo")
		}
	})

	t.Run("repository string URL", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "with-repo-string"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if result.Recipe.Metadata.Homepage != "https://github.com/test/repo" {
			t.Errorf("Homepage = %q, want %q", result.Recipe.Metadata.Homepage, "https://github.com/test/repo")
		}
	})

	t.Run("multiple binaries", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "multiple-bins"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 2 {
			t.Errorf("expected 2 executables, got %d: %v", len(executables), executables)
		}
	})

	t.Run("fallback when no latest tag", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "no-latest"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		if len(result.Warnings) == 0 {
			t.Error("expected warning about no latest version")
		}
	})

	t.Run("invalid package name returns error", func(t *testing.T) {
		_, err := builder.Build(ctx, BuildRequest{Package: "../invalid"})
		if err == nil {
			t.Error("Build() should fail for invalid package name")
		}
	})

	t.Run("not found returns error", func(t *testing.T) {
		_, err := builder.Build(ctx, BuildRequest{Package: "nonexistent"})
		if err == nil {
			t.Error("Build() should fail for nonexistent package")
		}
	})

	t.Run("string bin unscoped package", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "string-bin-unscoped"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 1 || executables[0] != "string-bin-unscoped" {
			t.Errorf("executables = %v, want [\"string-bin-unscoped\"]", executables)
		}
		if len(result.Warnings) != 0 {
			t.Errorf("unexpected warnings: %v", result.Warnings)
		}
	})

	t.Run("string bin scoped package", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "@scope/string-bin-scoped"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 1 || executables[0] != "string-bin-scoped" {
			t.Errorf("executables = %v, want [\"string-bin-scoped\"]", executables)
		}
		if len(result.Warnings) != 0 {
			t.Errorf("unexpected warnings: %v", result.Warnings)
		}
	})

	t.Run("map bin with multiple executables", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "typescript"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 2 {
			t.Fatalf("expected 2 executables, got %d: %v", len(executables), executables)
		}
		names := make(map[string]bool)
		for _, e := range executables {
			names[e] = true
		}
		if !names["tsc"] || !names["tsserver"] {
			t.Errorf("executables = %v, want tsc and tsserver", executables)
		}
	})

	t.Run("map bin scoped package uses map keys", func(t *testing.T) {
		result, err := builder.Build(ctx, BuildRequest{Package: "@angular/cli"})
		if err != nil {
			t.Fatalf("Build() error = %v", err)
		}
		executables := result.Recipe.Steps[0].Params["executables"].([]string)
		if len(executables) != 1 || executables[0] != "ng" {
			t.Errorf("executables = %v, want [\"ng\"]", executables)
		}
	})
}

//nolint:dupl // Test structure similar to other builder tests by design
func TestNpmBuilder_fetchPackageInfo(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/valid":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"name":"valid","description":"Test"}`))
		case "/rate-limited":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/server-error":
			w.WriteHeader(http.StatusInternalServerError)
		case "/wrong-content":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>not json</html>`))
		case "/bad-json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{invalid json`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	ctx := context.Background()

	tests := []struct {
		name    string
		pkg     string
		wantErr string
	}{
		{"valid", "valid", ""},
		{"not found", "notfound", "not found"},
		{"rate limited", "rate-limited", "rate limit"},
		{"server error", "server-error", "status 500"},
		{"wrong content type", "wrong-content", "content-type"},
		{"invalid json", "bad-json", "parse response"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := builder.fetchPackageInfo(ctx, tc.pkg)
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("fetchPackageInfo() unexpected error = %v", err)
				}
			} else {
				if err == nil {
					t.Errorf("fetchPackageInfo() expected error containing %q", tc.wantErr)
				}
			}
		})
	}
}

func TestIsValidNpmPackageNameForBuilder(t *testing.T) {
	tests := []struct {
		name  string
		valid bool
	}{
		{"prettier", true},
		{"lodash", true},
		{"@types/node", true},
		{"@scope/package", true},
		{"package-name", true},
		{"package_name", true},
		{"package.name", true},
		{"a", true},
		{"", false},
		{"Prettier", false},  // uppercase not allowed
		{"PRETTIER", false},  // uppercase not allowed
		{"../path", false},   // path traversal
		{"path\\win", false}, // backslash
		// 215 characters (too long)
		{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := isValidNpmPackageNameForBuilder(tc.name)
			if got != tc.valid {
				t.Errorf("isValidNpmPackageNameForBuilder(%q) = %v, want %v", tc.name, got, tc.valid)
			}
		})
	}
}

func TestParseBinField(t *testing.T) {
	tests := []struct {
		name        string
		bin         any
		packageName string
		wantNames   []string // nil means expect nil/empty result
	}{
		// Nil bin field
		{"nil", nil, "anything", nil},

		// String bin, unscoped package
		{"string unscoped", "./bin/tool.js", "my-tool", []string{"my-tool"}},

		// String bin, scoped package -- scope stripped
		{"string scoped", "./bin/tool.js", "@scope/tool", []string{"tool"}},

		// Map bin, unscoped package
		{"single map", map[string]any{"tool": "./bin/tool.js"}, "some-pkg", []string{"tool"}},
		{"multiple map", map[string]any{"tsc": "bin/tsc", "tsserver": "bin/tsserver"}, "typescript", []string{"tsc", "tsserver"}},

		// Map bin, scoped package (map keys are the authoritative names)
		{"map scoped", map[string]any{"ng": "./bin/ng"}, "@angular/cli", []string{"ng"}},

		// Invalid type
		{"invalid type", 123, "anything", nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseBinField(tc.bin, tc.packageName)
			if tc.wantNames == nil {
				if len(got) != 0 {
					t.Errorf("parseBinField() = %v, want nil/empty", got)
				}
				return
			}
			if len(got) != len(tc.wantNames) {
				t.Fatalf("parseBinField() returned %d names %v, want %d names %v", len(got), got, len(tc.wantNames), tc.wantNames)
			}
			// Build a set of expected names for order-independent comparison
			want := make(map[string]bool, len(tc.wantNames))
			for _, n := range tc.wantNames {
				want[n] = true
			}
			for _, n := range got {
				if !want[n] {
					t.Errorf("parseBinField() returned unexpected name %q; want one of %v", n, tc.wantNames)
				}
			}
		})
	}
}

func TestUnscopedPackageName(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"my-tool", "my-tool"},
		{"@scope/tool", "tool"},
		{"@angular/cli", "cli"},
		{"@types/node", "node"},
		{"plain", "plain"},
		{"@a/b", "b"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			got := unscopedPackageName(tc.input)
			if got != tc.want {
				t.Errorf("unscopedPackageName(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestExtractRepositoryURL(t *testing.T) {
	tests := []struct {
		name string
		repo any
		want string
	}{
		{"nil", nil, ""},
		{"string URL", "https://github.com/test/repo", "https://github.com/test/repo"},
		{"string with .git", "https://github.com/test/repo.git", "https://github.com/test/repo"},
		{"git+ prefix", "git+https://github.com/test/repo.git", "https://github.com/test/repo"},
		{"git:// protocol", "git://github.com/test/repo.git", "https://github.com/test/repo"},
		{"object with url", map[string]any{"type": "git", "url": "git+https://github.com/test/repo.git"}, "https://github.com/test/repo"},
		{"object without url", map[string]any{"type": "git"}, ""},
		{"invalid type", 123, ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := extractRepositoryURL(tc.repo)
			if got != tc.want {
				t.Errorf("extractRepositoryURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNpmBuilder_Discover_Success(t *testing.T) {
	searchResponse := `{
		"objects": [
			{"package": {"name": "eslint"}},
			{"package": {"name": "prettier"}}
		],
		"total": 2
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/-/v1/search":
			_, _ = w.Write([]byte(searchResponse))
		case r.URL.Path == "/downloads/point/last-week/eslint":
			_, _ = w.Write([]byte(`{"downloads": 5000000}`))
		case r.URL.Path == "/downloads/point/last-week/prettier":
			_, _ = w.Write([]byte(`{"downloads": 3000000}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	candidates, err := builder.Discover(context.Background(), 10)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}

	if len(candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(candidates))
	}

	if candidates[0].Name != "eslint" || candidates[0].Downloads != 5000000 {
		t.Errorf("candidates[0] = %+v, want eslint/5000000", candidates[0])
	}
	if candidates[1].Name != "prettier" || candidates[1].Downloads != 3000000 {
		t.Errorf("candidates[1] = %+v, want prettier/3000000", candidates[1])
	}
}

func TestNpmBuilder_Discover_LimitRespected(t *testing.T) {
	searchResponse := `{
		"objects": [
			{"package": {"name": "a"}},
			{"package": {"name": "b"}},
			{"package": {"name": "c"}}
		],
		"total": 3
	}`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/-/v1/search" {
			_, _ = w.Write([]byte(searchResponse))
		} else {
			_, _ = w.Write([]byte(`{"downloads": 100}`))
		}
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	candidates, err := builder.Discover(context.Background(), 2)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}

	if len(candidates) != 2 {
		t.Fatalf("expected 2 candidates, got %d", len(candidates))
	}
}

func TestNpmBuilder_Discover_ZeroLimit(t *testing.T) {
	builder := NewNpmBuilder(nil)
	candidates, err := builder.Discover(context.Background(), 0)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if len(candidates) != 0 {
		t.Errorf("expected 0 candidates, got %d", len(candidates))
	}
}

func TestNpmBuilder_Discover_RateLimitError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	_, err := builder.Discover(context.Background(), 10)
	if err == nil {
		t.Fatal("expected error for 429 response")
	}
}

func TestNpmBuilder_Discover_ServerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	_, err := builder.Discover(context.Background(), 10)
	if err == nil {
		t.Fatal("expected error for 500 response")
	}
}

func TestNpmBuilder_Discover_MalformedResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{invalid json`))
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	_, err := builder.Discover(context.Background(), 10)
	if err == nil {
		t.Fatal("expected error for malformed JSON response")
	}
}

func TestNpmBuilder_Discover_EmptyResults(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objects": [], "total": 0}`))
	}))
	defer server.Close()

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	candidates, err := builder.Discover(context.Background(), 10)
	if err != nil {
		t.Fatalf("Discover() error = %v", err)
	}
	if len(candidates) != 0 {
		t.Errorf("expected 0 candidates, got %d", len(candidates))
	}
}

func TestNpmBuilder_Discover_ContextCanceled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"objects": [{"package": {"name": "a"}}], "total": 500}`))
	}))
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately.

	builder := NewNpmBuilderWithBaseURL(nil, server.URL)
	_, err := builder.Discover(ctx, 500)
	if err == nil {
		t.Fatal("expected error for canceled context")
	}
}

func TestCleanRepositoryURL(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"https://github.com/test/repo", "https://github.com/test/repo"},
		{"https://github.com/test/repo.git", "https://github.com/test/repo"},
		{"git+https://github.com/test/repo.git", "https://github.com/test/repo"},
		{"git://github.com/test/repo.git", "https://github.com/test/repo"},
	}

	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			got := cleanRepositoryURL(tc.input)
			if got != tc.want {
				t.Errorf("cleanRepositoryURL(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

// A map has no order, but the same package has to give the same recipe.
func TestParseBinField_SameOrderEachTime(t *testing.T) {
	bin := map[string]any{"delta": "d", "alpha": "a", "charlie": "c", "bravo": "b"}
	for range 50 {
		if got := strings.Join(parseBinField(bin, "pkg"), " "); got != "alpha bravo charlie delta" {
			t.Fatalf("parseBinField() = %q, want the names sorted", got)
		}
		// The verify command uses the first one
		if got := strings.Join(parseBinField(bin, "@scope/charlie"), " "); got != "charlie alpha bravo delta" {
			t.Fatalf("parseBinField() = %q, want the package's own name first", got)
		}
	}
}
