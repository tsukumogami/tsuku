package executor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// A dependency has an executor of its own, so the check and the key folder have
// to reach it as they reach the tool.
func TestGeneratePlan_ChecksSignatureOfDependency(t *testing.T) {
	key, err := crypto.GenerateKey("Test", "test@example.com", "x25519", 0)
	if err != nil {
		t.Fatal(err)
	}
	public, err := key.GetArmoredPublicKey()
	if err != nil {
		t.Fatal(err)
	}
	ring, err := crypto.NewKeyRing(key)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := ring.SignDetached(crypto.NewPlainMessageFromString("good"))
	if err != nil {
		t.Fatal(err)
	}

	for _, content := range []string{"good", "evil"} {
		t.Run(content, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/lib.tar.gz":
					_, _ = w.Write([]byte(content))
				case "/lib.tar.gz.sig":
					_, _ = w.Write(sig.GetBinary())
				case "/key.asc":
					_, _ = w.Write([]byte(public))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			lib := &recipe.Recipe{
				Metadata: recipe.MetadataSection{Name: "lib"},
				Steps: []recipe.Step{{Action: "download", Params: map[string]interface{}{
					"url":                       server.URL + "/lib.tar.gz",
					"signature_url":             server.URL + "/lib.tar.gz.sig",
					"signature_key_url":         server.URL + "/key.asc",
					"signature_key_fingerprint": strings.ToUpper(key.GetFingerprint()),
				}}},
			}
			tool := &recipe.Recipe{
				Metadata: recipe.MetadataSection{Name: "tool", Dependencies: []string{"lib"}},
				Steps:    []recipe.Step{{Action: "chmod", Params: map[string]interface{}{"files": []interface{}{"tool"}}}},
			}
			exec, err := New(tool)
			if err != nil {
				t.Fatal(err)
			}
			defer exec.Cleanup()
			keyDir := filepath.Join(t.TempDir(), "keys")
			exec.SetKeyCacheDir(keyDir)

			plan, err := exec.GeneratePlan(context.Background(), PlanConfig{
				OS: "linux", Arch: "amd64", LinuxFamily: "debian",
				Downloader:    newTestDownloader(server.Client()),
				DownloadCache: actions.NewDownloadCache(filepath.Join(t.TempDir(), "downloads")),
				RecipeLoader:  &mockRecipeLoader{recipes: map[string]*recipe.Recipe{"lib": lib}},
			})
			if content == "evil" {
				if err == nil || !strings.Contains(err.Error(), "signature verification failed") {
					t.Fatalf("err = %v, want the signature to stop the plan", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Dependencies) != 1 || plan.Dependencies[0].Steps[0].Checksum == "" {
				t.Errorf("dependencies = %+v, want lib with its checksum", plan.Dependencies)
			}
			if stored := ToStoragePlan(plan); !CarriesSignatures(lib, recipe.NewMatchTarget("linux", "amd64", "debian", "glibc", ""), stored.Dependencies[0].Steps) {
				t.Errorf("the stored plan doesn't show the signature: %+v", stored.Dependencies[0].Steps)
			}
			if keys, err := os.ReadDir(keyDir); err != nil || len(keys) != 1 {
				t.Errorf("key folder holds %v (%v), want the key", keys, err)
			}
		})
	}
}

func TestCarriesSignatures(t *testing.T) {
	const keyA, keyB = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	signed := func(fingerprint string, when *recipe.WhenClause) recipe.Step {
		return recipe.Step{Action: "download", When: when, Params: map[string]interface{}{
			"signature_url": "https://example.com/tool.asc", "signature_key_fingerprint": fingerprint,
		}}
	}
	carrying := func(fingerprints ...string) []install.PlanStep {
		steps := []install.PlanStep{{Action: "download_file", Params: map[string]interface{}{"checksum": "abc"}}}
		for _, fingerprint := range fingerprints {
			steps = append(steps, install.PlanStep{Action: "download_file",
				Params: map[string]interface{}{"signature_key_fingerprint": fingerprint}})
		}
		return steps
	}
	darwin := &recipe.WhenClause{OS: []string{"darwin"}}
	noAddress := signed(keyA, nil)
	delete(noAddress.Params, "signature_url")
	archive := signed(keyA, nil)
	archive.Action = "download_archive"

	tests := []struct {
		name   string
		recipe []recipe.Step
		plan   []install.PlanStep
		want   bool
	}{
		{"names none", []recipe.Step{{Action: "download"}}, carrying(), true},
		{"same key", []recipe.Step{signed(keyA, nil)}, carrying(keyA), true},
		{"same key in another spelling", []recipe.Step{signed(strings.ToLower(keyA[:4])+" "+keyA[4:], nil)}, carrying(keyA), true},
		{"plan without a key", []recipe.Step{signed(keyA, nil)}, carrying(), false},
		{"plan with another key", []recipe.Step{signed(keyA, nil)}, carrying(keyB), false},
		{"one of two keys", []recipe.Step{signed(keyA, nil), signed(keyB, nil)}, carrying(keyA), false},
		{"one key for two downloads", []recipe.Step{signed(keyA, nil), signed(keyA, nil)}, carrying(keyA, keyA), true},
		{"one of two downloads", []recipe.Step{signed(keyA, nil), signed(keyA, nil)}, carrying(keyA), false},
		{"no signature address", []recipe.Step{noAddress}, carrying(), false},
		{"step for another platform", []recipe.Step{signed(keyA, darwin)}, carrying(), true},
		{"no usable fingerprint", []recipe.Step{signed("abc", nil)}, carrying("abc"), false},
		{"action that doesn't check", []recipe.Step{archive}, carrying(), true},
	}
	target := recipe.NewMatchTarget("linux", "amd64", "debian", "glibc", "")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CarriesSignatures(&recipe.Recipe{Steps: tt.recipe}, target, tt.plan); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}
