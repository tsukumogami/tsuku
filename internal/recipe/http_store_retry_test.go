package recipe

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/registry"
)

// storeAnswering returns a store with the central registry's client and a
// counter of the requests its server got. The server gives the statuses in
// order and repeats the last one.
func storeAnswering(t *testing.T, statuses ...int) (*HTTPStore, *int) {
	t.Helper()
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		status := statuses[min(asked, len(statuses)-1)]
		asked++
		w.WriteHeader(status)
		_, _ = w.Write([]byte("content"))
	}))
	t.Cleanup(srv.Close)
	return NewHTTPStore(HTTPStoreConfig{
		BaseURL:  srv.URL,
		CacheDir: t.TempDir(),
		TTL:      time.Nanosecond, // every copy has expired by the next Get
		MaxSize:  1024 * 1024,
		MaxStale: time.Hour,
		Client:   registry.NewRegistryHTTPClient(),
	}), &asked
}

func TestRecipeDownloadIsTriedAgain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		statuses []int
		asked    int
		err      string
	}{
		{"passing 503", []int{503, 200}, 2, ""},
		{"lasting 503", []int{500, 502, 503}, 3, "HTTP 503 from"},
		{"404 is final", []int{404, 200}, 1, "HTTP 404 from"},
		{"429 is final", []int{429, 200}, 1, "HTTP 429"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, asked := storeAnswering(t, tc.statuses...)
			data, err := store.Get(t.Context(), "j/just.toml")
			if tc.err == "" && (err != nil || string(data) != "content") {
				t.Errorf("Get() = %q, %v; want the file", data, err)
			}
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error = %v, want %q in it", err, tc.err)
			}
			if *asked != tc.asked {
				t.Errorf("asked %d times, want %d", *asked, tc.asked)
			}
		})
	}
}

func TestExpiredCopyIsUsedWhenEveryTryFails(t *testing.T) {
	store, asked := storeAnswering(t, 200, 503)
	for range 2 {
		data, err := store.Get(t.Context(), "j/just.toml")
		if err != nil || string(data) != "content" {
			t.Fatalf("Get() = %q, %v; want the file", data, err)
		}
	}
	if *asked != 4 {
		t.Errorf("asked %d times, want 1 for the file and 3 for the failure", *asked)
	}
}

// Get takes no context, so canceling the one given to SetContext has to end the
// download. That it ends a pause too is tested in internal/registry.
func TestCancelingTheLoaderEndsTheWait(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	asked := make(chan struct{}, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		asked <- struct{}{}
		cancel()
	}))
	t.Cleanup(srv.Close)
	t.Setenv("TSUKU_REGISTRY_URL", srv.URL)
	loader := NewLoader(NewCentralRegistryProvider(registry.New(t.TempDir())))
	loader.SetContext(ctx)

	if _, err := loader.Get("just", LoaderOptions{}); err == nil {
		t.Error("Get() found a recipe, want the failed download")
	}
	if len(asked) != 1 {
		t.Errorf("asked %d times, want no further try after the cancel", len(asked))
	}
}
