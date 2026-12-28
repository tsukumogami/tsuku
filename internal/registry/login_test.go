package registry

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The registry's address can hold a login. No error prints it, and the kind of
// the error stays the same.
func TestRegistry_ErrorsLeaveOutTheLogin(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	host := strings.TrimPrefix(gone.URL, "http://")

	for name, tc := range map[string]struct {
		base     string
		wantType ErrorType
	}{
		"name and password": {"http://example-user:example-password@" + host, ErrTypeConnection},
		"name alone":        {"http://example-token@" + host, ErrTypeConnection},
		"query":             {"http://" + host + "/x?token=example-token", ErrTypeConnection},
		"bad address":       {"http://example-user:example-password/x@localhost", ErrTypeNetwork},
	} {
		t.Run(name, func(t *testing.T) {
			reg := &Registry{BaseURL: tc.base, CacheDir: t.TempDir(), client: &http.Client{}}
			_, recipeErr := reg.FetchRecipe(t.Context(), "sometool")
			_, entryErr := reg.FetchDiscoveryEntry(t.Context(), "s/so/sometool.json")

			for _, err := range []error{recipeErr, entryErr} {
				var regErr *RegistryError
				if !errors.As(err, &regErr) {
					t.Fatalf("error = %v, want a *RegistryError", err)
				}
				if regErr.Type != tc.wantType {
					t.Errorf("type = %v, want %v", regErr.Type, tc.wantType)
				}
				if strings.Contains(err.Error(), "example-") {
					t.Errorf("error = %q, want it without the login", err)
				}
			}
		})
	}
}

// The recipe list has an address of its own, which can hold a login too.
func TestFetchManifest_ErrorsLeaveOutTheLogin(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	host := strings.TrimPrefix(gone.URL, "http://")

	for name, address := range map[string]string{
		"no server":   "http://example-token@" + host + "/recipes.json",
		"bad address": "http://example-user:example-password%zz@localhost/recipes.json",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvManifestURL, address)
			reg := &Registry{BaseURL: DefaultRegistryURL, CacheDir: t.TempDir(), client: &http.Client{}}
			_, err := reg.FetchManifest(t.Context())
			if err == nil {
				t.Fatal("FetchManifest() succeeded")
			}
			if strings.Contains(err.Error(), "example-") {
				t.Errorf("error = %q, want it without the login", err)
			}
		})
	}
}

// With a local registry the recipe list is a file. A web address there is an
// error that says so, and it doesn't repeat the address.
func TestFetchManifest_WebAddressWithALocalRegistry(t *testing.T) {
	t.Setenv(EnvRegistryURL, t.TempDir())
	t.Setenv(EnvManifestURL, "https://example-user:example-password@registry.invalid/recipes.json")

	_, err := New(t.TempDir()).FetchManifest(t.Context())
	if err == nil {
		t.Fatal("FetchManifest() succeeded")
	}
	if !strings.Contains(err.Error(), "has to be a file path") || strings.Contains(err.Error(), "example-") {
		t.Errorf("error = %q, want it to ask for a file path, without the login", err)
	}
}

func TestFetchManifest_NoWebAddressWithAWebRegistry(t *testing.T) {
	t.Setenv(EnvRegistryURL, "https://registry.invalid")
	for _, address := range []string{"/srv/recipes.json", "example-token:example-password@registry.invalid/recipes.json"} {
		t.Setenv(EnvManifestURL, address)

		_, err := New(t.TempDir()).FetchManifest(t.Context())
		if err == nil {
			t.Fatalf("FetchManifest() with %q succeeded", address)
		}
		if !strings.Contains(err.Error(), "TSUKU_MANIFEST_URL has to be a web address") || strings.Contains(err.Error(), "example-") {
			t.Errorf("error = %q, want it to ask for a web address, without the login", err)
		}
	}
}
