package registry

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Many tests let the registry fail; none should wait for the real pauses.
func TestMain(m *testing.M) {
	retryPauses = []time.Duration{time.Millisecond, time.Millisecond}
	os.Exit(m.Run())
}

func setRetry(t *testing.T, limit time.Duration, pauses ...time.Duration) {
	t.Helper()
	origPauses, origLimit := retryPauses, retryLimit
	retryPauses, retryLimit = pauses, limit
	t.Cleanup(func() { retryPauses, retryLimit = origPauses, origLimit })
}

// serve answers the nth request (from 1) with answer and counts the requests.
func serve(t *testing.T, answer func(n int32, w http.ResponseWriter, req *http.Request)) (string, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		answer(asked.Add(1), w, req)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &asked
}

func hang(_ int32, _ http.ResponseWriter, req *http.Request) { <-req.Context().Done() }

func TestRetry_AfterATimeout(t *testing.T) {
	setRetry(t, 10*time.Second, time.Millisecond, time.Millisecond)
	url, asked := serve(t, func(n int32, w http.ResponseWriter, req *http.Request) {
		if n == 1 {
			hang(n, w, req)
			return
		}
		_, _ = w.Write([]byte("content"))
	})
	client := NewRegistryHTTPClient()
	client.Transport.(*retryTransport).next.(*http.Transport).ResponseHeaderTimeout = 100 * time.Millisecond

	resp, err := client.Get(url)
	if err != nil {
		t.Fatalf("Get(): %v, want the second try's answer", err)
	}
	defer resp.Body.Close()
	if data, err := io.ReadAll(resp.Body); err != nil || string(data) != "content" {
		t.Errorf("body = %q, %v", data, err)
	}
	if asked.Load() != 2 {
		t.Errorf("asked %d times, want 2", asked.Load())
	}
}

// The limit isn't there for the first try, and it doesn't end with the answer's
// header: a later try's file is still read to its end.
func TestRetry_LimitLeavesTheFileAlone(t *testing.T) {
	file := bytes.Repeat([]byte("0123456789abcdef"), 1<<17)
	for _, tt := range []struct {
		name  string
		limit time.Duration
		first func(w http.ResponseWriter)
		asked int32
	}{
		{"a first try slower than the limit", 50 * time.Millisecond, func(w http.ResponseWriter) {
			time.Sleep(200 * time.Millisecond)
			_, _ = w.Write(file)
		}, 1},
		{"a large file on the second try", 10 * time.Second, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			setRetry(t, tt.limit, time.Millisecond)
			url, asked := serve(t, func(n int32, w http.ResponseWriter, _ *http.Request) {
				if n == 1 {
					tt.first(w)
					return
				}
				_, _ = w.Write(file)
			})
			resp, err := NewRegistryHTTPClient().Get(url)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if data, err := io.ReadAll(resp.Body); err != nil || !bytes.Equal(data, file) {
				t.Errorf("read %d bytes, error %v; want the whole file", len(data), err)
			}
			if asked.Load() != tt.asked {
				t.Errorf("asked %d times, want %d", asked.Load(), tt.asked)
			}
		})
	}
}

// The limit ends a later try that hangs, and leaves out a try that couldn't
// start in time.
func TestRetry_LimitOnTheWholeWait(t *testing.T) {
	t.Run("a try that hangs", func(t *testing.T) {
		setRetry(t, 300*time.Millisecond, time.Millisecond, time.Millisecond)
		url, asked := serve(t, func(n int32, w http.ResponseWriter, req *http.Request) {
			if n == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			hang(n, w, req)
		})
		start := time.Now()
		resp, err := NewRegistryHTTPClient().Get(url)
		if err == nil {
			_ = resp.Body.Close()
		}
		if !errors.Is(err, context.DeadlineExceeded) || asked.Load() != 2 {
			t.Errorf("asked %d times, error %v; want the second try to time out", asked.Load(), err)
		}
		if took := time.Since(start); took < 250*time.Millisecond || took > 5*time.Second {
			t.Errorf("took %v, want about 300ms", took)
		}
	})
	t.Run("no time for another try", func(t *testing.T) {
		setRetry(t, 300*time.Millisecond, time.Minute)
		url, asked := serve(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
		start := time.Now()
		resp, err := NewRegistryHTTPClient().Get(url)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("took %v, want no pause", took)
		}
		if err != nil || resp.StatusCode != http.StatusServiceUnavailable || asked.Load() != 1 {
			t.Fatalf("asked %d times, answer %v, error %v; want the first 503", asked.Load(), resp, err)
		}
		_ = resp.Body.Close()
	})
}

func TestRetry_StopsWhenCancelled(t *testing.T) {
	setRetry(t, time.Hour, time.Minute)
	ctx, cancel := context.WithCancel(t.Context())
	url, asked := serve(t, func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		time.AfterFunc(100*time.Millisecond, cancel)
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	resp, err := NewRegistryHTTPClient().Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	if took := time.Since(start); took > 10*time.Second || asked.Load() != 1 {
		t.Errorf("asked %d times in %v, want one request and no full pause", asked.Load(), took)
	}
}

// While the registry is down, only the first request is tried again. One that
// gets through brings the tries back.
func TestRetry_OnceWhileTheRegistryIsDown(t *testing.T) {
	setRetry(t, 10*time.Second, time.Millisecond, time.Millisecond)
	status := http.StatusServiceUnavailable
	url, asked := serve(t, func(_ int32, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	client := NewRegistryHTTPClient()
	for i, step := range []struct {
		status int
		asked  int32
	}{{503, 3}, {503, 1}, {404, 1}, {503, 3}} {
		status = step.status
		asked.Store(0)
		resp, err := client.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if asked.Load() != step.asked {
			t.Errorf("request %d (%d): asked %d times, want %d", i+1, step.status, asked.Load(), step.asked)
		}
	}
}
