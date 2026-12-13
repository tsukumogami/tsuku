package executor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

const appBundleTestSHA = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"

// appBundleRecipe returns a recipe whose only step is an app_bundle reading
// its checksum from checksums.txt beside a version- and arch-templated zip.
func appBundleRecipe(baseURL string) *recipe.Recipe {
	return &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "demo"},
		Version:  recipe.VersionSection{Source: "github_releases", GitHubRepo: "o/r", TagPrefix: "v"},
		Steps: []recipe.Step{{
			Action: "app_bundle",
			Params: map[string]interface{}{
				"url":            baseURL + "/releases/download/v{version}/demo-{version}-macos-{arch}.zip",
				"checksum_asset": "checksums.txt",
				"app_name":       "demo.app",
				"arch_mapping":   map[string]interface{}{"amd64": "x64"},
			},
		}},
	}
}

// checksumServer serves body at /releases/download/v1.2.3/checksums.txt, or
// a 404 when body is empty, and records every path it was asked for.
func checksumServer(t *testing.T, body string) (*httptest.Server, *[]string) {
	t.Helper()
	var paths []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if body == "" || r.URL.Path != "/releases/download/v1.2.3/checksums.txt" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server, &paths
}

func generateAppBundlePlan(t *testing.T, r *recipe.Recipe, client *http.Client) (*InstallationPlan, error) {
	t.Helper()
	exec, err := New(r)
	if err != nil {
		t.Fatalf("New() error: %v", err)
	}
	t.Cleanup(exec.Cleanup)
	return exec.GeneratePlan(context.Background(), PlanConfig{
		OS:            "darwin",
		Arch:          "amd64",
		RecipeSource:  "test",
		PinnedVersion: "1.2.3",
		Downloader:    newTestDownloader(client),
	})
}

func TestGeneratePlan_AppBundleChecksumAsset(t *testing.T) {
	body := strings.Repeat("e", 64) + "  demo-1.2.3-macos-arm64.zip\n" +
		appBundleTestSHA + "  demo-1.2.3-macos-x64.zip\n"
	server, paths := checksumServer(t, body)

	plan, err := generateAppBundlePlan(t, appBundleRecipe(server.URL), server.Client())
	if err != nil {
		t.Fatalf("GeneratePlan() error: %v", err)
	}
	if len(plan.Steps) != 1 || plan.Steps[0].Action != "app_bundle" {
		t.Fatalf("plan steps = %+v, want one app_bundle step", plan.Steps)
	}
	step := plan.Steps[0]

	if got := step.Params["checksum"]; got != appBundleTestSHA {
		t.Errorf("checksum = %v, want %s", got, appBundleTestSHA)
	}
	if _, ok := step.Params["checksum_asset"]; ok {
		t.Errorf("checksum_asset left in plan params: %v", step.Params)
	}
	if want := server.URL + "/releases/download/v1.2.3/demo-1.2.3-macos-x64.zip"; step.Params["url"] != want {
		t.Errorf("url = %v, want %s", step.Params["url"], want)
	}
	// The checksum file is the only thing fetched: the archive itself is
	// downloaded and verified by Execute.
	if len(*paths) != 1 || (*paths)[0] != "/releases/download/v1.2.3/checksums.txt" {
		t.Errorf("server saw %v, want only the checksum file", *paths)
	}

	// The resolved step is one Execute can run with no checksum_asset work:
	// it carries a literal checksum, which preflight accepts on its own.
	if res := (&actions.AppBundleAction{}).Preflight(step.Params); len(res.Errors) != 0 {
		t.Errorf("Preflight(resolved params) errors = %v", res.Errors)
	}
}

func TestGeneratePlan_AppBundleChecksumAssetFailures(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		wantErr string
	}{
		{
			name:    "checksum file missing",
			body:    "",
			wantErr: "fetching",
		},
		{
			name:    "no line for the archive",
			body:    appBundleTestSHA + "  demo-1.2.3-macos-arm64.zip\n",
			wantErr: `no line for "demo-1.2.3-macos-x64.zip"`,
		},
		{
			name:    "matching line is not a SHA-256",
			body:    "abc123  demo-1.2.3-macos-x64.zip\n",
			wantErr: "not a 64-character hex SHA-256",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, _ := checksumServer(t, tt.body)
			plan, err := generateAppBundlePlan(t, appBundleRecipe(server.URL), server.Client())
			if err == nil {
				t.Fatalf("GeneratePlan() = %+v, want error", plan)
			}
			if plan != nil {
				t.Errorf("GeneratePlan() returned a plan alongside error %v", err)
			}
			msg := err.Error()
			for _, want := range []string{`"checksums.txt"`, `"demo-1.2.3-macos-x64.zip"`, tt.wantErr} {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
		})
	}
}

// A recipe with a literal checksum never fetches anything at plan time and
// its params reach the plan exactly as before checksum_asset existed.
func TestGeneratePlan_AppBundleLiteralChecksumUnchanged(t *testing.T) {
	server, paths := checksumServer(t, "")
	r := &recipe.Recipe{
		Metadata: recipe.MetadataSection{Name: "demo"},
		Version:  recipe.VersionSection{Source: "github_releases", GitHubRepo: "o/r", TagPrefix: "v"},
		Steps: []recipe.Step{{
			Action: "app_bundle",
			Params: map[string]interface{}{
				"url":      server.URL + "/releases/download/v{version}/demo-{version}.zip",
				"checksum": "sha256:" + appBundleTestSHA,
				"app_name": "demo.app",
			},
		}},
	}
	plan, err := generateAppBundlePlan(t, r, server.Client())
	if err != nil {
		t.Fatalf("GeneratePlan() error: %v", err)
	}
	want := map[string]interface{}{
		"url":      server.URL + "/releases/download/v1.2.3/demo-1.2.3.zip",
		"checksum": "sha256:" + appBundleTestSHA,
		"app_name": "demo.app",
	}
	got, _ := json.Marshal(plan.Steps[0].Params)
	wantJSON, _ := json.Marshal(want)
	if string(got) != string(wantJSON) {
		t.Errorf("params = %s, want %s", got, wantJSON)
	}
	if plan.Steps[0].Checksum != "" || plan.Steps[0].URL != "" {
		t.Errorf("step Checksum/URL = %q/%q, want empty as before", plan.Steps[0].Checksum, plan.Steps[0].URL)
	}
	if len(*paths) != 0 {
		t.Errorf("server saw %v, want no requests", *paths)
	}
}

// A plan stored before checksum_asset existed carries app_bundle with a
// literal checksum. It must still validate, stay non-decomposed, and pass
// app_bundle's own preflight unchanged.
func TestValidatePlan_StoredAppBundleLiteralChecksum(t *testing.T) {
	stored := `{
  "format_version": 3,
  "tool": "iterm2",
  "version": "3.5.0",
  "platform": {"os": "` + runtime.GOOS + `", "arch": "` + runtime.GOARCH + `"},
  "steps": [
    {
      "action": "app_bundle",
      "params": {
        "app_name": "iTerm.app",
        "checksum": "` + appBundleTestSHA + `",
        "url": "https://iterm2.com/downloads/stable/iTerm2-3_5_0.zip"
      },
      "evaluable": true,
      "deterministic": true
    }
  ]
}`
	var plan InstallationPlan
	if err := json.Unmarshal([]byte(stored), &plan); err != nil {
		t.Fatalf("unmarshal stored plan: %v", err)
	}
	if err := ValidatePlan(&plan); err != nil {
		t.Fatalf("ValidatePlan() error: %v", err)
	}
	if actions.IsDecomposable("app_bundle") {
		t.Error("app_bundle must stay non-decomposable")
	}
	if res := (&actions.AppBundleAction{}).Preflight(plan.Steps[0].Params); len(res.Errors) != 0 {
		t.Errorf("Preflight(stored params) errors = %v", res.Errors)
	}
}
