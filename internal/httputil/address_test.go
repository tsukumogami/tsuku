package httputil

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPrintableURL(t *testing.T) {
	for address, want := range map[string]string{
		"https://example.com/recipes/a.toml":                            "https://example.com/recipes/a.toml",
		"https://example-user:example-password@example.com:8443/a.toml": "https://example.com:8443/a.toml",
		"https://example-token@example.com/a.toml":                      "https://example.com/a.toml",
		"https://example.com/a.toml?token=example-token#example-token":  "https://example.com/a.toml",
		"https:///example-user:example-password@example.com/recipes/a":  "https:",
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if got := PrintableURL(u); got != want {
			t.Errorf("PrintableURL(%q) = %q, want %q", address, got, want)
		}
	}
}

func TestHideLogin_AddressThatIsNoURL(t *testing.T) {
	for address, want := range map[string]string{
		"http://registry.invalid:port":                      "invalid port after host",
		"http://example-user:example-password":              "invalid port after host",
		"http://example-user:example-password%40localhost":  "invalid",
		"http://example-user:example-password/x@localhost":  "invalid port after host",
		"http://example-user:example-password%zz@localhost": "invalid URL escape",
		"http://example-token\"example-token@localhost":     "invalid",
		"http://example-token\x7f@localhost":                "invalid control character in URL",
	} {
		_, err := http.NewRequest(http.MethodGet, address, nil)
		if err == nil {
			t.Fatalf("NewRequest(%q) succeeded", address)
		}
		got := HideLogin(err).Error()
		if !strings.Contains(got, want) || strings.Contains(got, "example-") {
			t.Errorf("HideLogin(%q) = %q, want %q and no login", err, got, want)
		}
	}
}

func TestHideLogin_KeepsTheTypeAndTheCause(t *testing.T) {
	cause := errors.New("connection refused")
	err := HideLogin(&url.Error{Op: "Get", URL: "http://example-token@example.com/a?token=example-token", Err: cause})

	var urlErr *url.Error
	if !errors.As(err, &urlErr) || !errors.Is(err, cause) {
		t.Fatalf("HideLogin() = %#v, want a *url.Error with its cause", err)
	}
	if want := `Get "http://example.com/a": connection refused`; err.Error() != want {
		t.Errorf("HideLogin() = %q, want %q", err, want)
	}

	// A failed redirect can leave an address without a host.
	err = HideLogin(&url.Error{Op: "Get", URL: "/example-token", Err: cause})
	if want := `Get "address left out": connection refused`; err.Error() != want {
		t.Errorf("HideLogin() = %q, want %q", err, want)
	}

	if got := HideLogin(cause); got != cause {
		t.Errorf("HideLogin() = %v, want another kind of error unchanged", got)
	}
}
