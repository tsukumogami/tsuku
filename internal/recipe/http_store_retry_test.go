package recipe

import (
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
