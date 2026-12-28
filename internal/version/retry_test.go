package version

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestLookupIsTriedOnceMore(t *testing.T) {
	orig := lookupRetryDelay
	lookupRetryDelay = time.Millisecond
	t.Cleanup(func() { lookupRetryDelay = orig })

	for _, tc := range []struct {
		name     string
		statuses []int // the answers in order; the last one repeats
		asked    int
		err      string
	}{
		{"passing 503", []int{503, 200}, 2, ""},
		{"lasting 503", []int{503}, 2, "503"},
		{"404 is final", []int{404}, 1, "404"},
		{"401 is final", []int{401}, 1, "401"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				status := tc.statuses[min(asked, len(tc.statuses)-1)]
				asked++
				w.WriteHeader(status)
				_, _ = w.Write([]byte(`{"version": "1.2.3"}`))
			}))
			defer srv.Close()
			p, err := NewHTTPJSONProvider(New(), srv.URL, "version")
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.ResolveLatest(context.Background())
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error = %v, want %q in it", err, tc.err)
			}
			if asked != tc.asked {
				t.Errorf("asked %d times, want %d", asked, tc.asked)
			}
		})
	}
}

func TestLookupIsTriedOnceMoreAfterATimeout(t *testing.T) {
	orig := lookupRetryDelay
	lookupRetryDelay = time.Millisecond
	t.Cleanup(func() { lookupRetryDelay = orig })

	asked := 0
	client := withRetry(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		if asked++; asked == 1 {
			return nil, &timeoutError{}
		}
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	})})
	resp, err := client.Get("https://tsuku-fixture.invalid")
	if err != nil || asked != 2 {
		t.Fatalf("asked %d times, error %v; want a second try that succeeds", asked, err)
	}
	_ = resp.Body.Close()
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
