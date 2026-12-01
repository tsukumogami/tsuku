package validate

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// statusExpiredToken is the non-standard status GitHub's release asset host
// returns when the signed URL it was redirected to has already expired.
const statusExpiredToken = 618

// noRetryDelay removes the backoff between retries for the duration of a test.
func noRetryDelay(t *testing.T) {
	t.Helper()
	prev := preDownloadRetryBaseDelay
	preDownloadRetryBaseDelay = 0
	t.Cleanup(func() { preDownloadRetryBaseDelay = prev })
}

func TestPreDownloader_Download_RetriesExpiredToken(t *testing.T) {
	noRetryDelay(t)

	content := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  tool.tar.gz\n"
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			w.WriteHeader(statusExpiredToken)
			return
		}
		_, _ = w.Write([]byte(content))
	}))
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())

	result, err := p.Download(context.Background(), server.URL+"/checksums.txt")
	if err != nil {
		t.Fatalf("Download() error = %v, want nil after one 618", err)
	}
	defer func() { _ = result.Cleanup() }()

	if got := requests.Load(); got != 2 {
		t.Errorf("requests = %d, want 2", got)
	}
	if want := sha256sum(content); result.Checksum != want {
		t.Errorf("Checksum = %q, want %q", result.Checksum, want)
	}
	data, err := os.ReadFile(result.AssetPath)
	if err != nil {
		t.Fatalf("read downloaded file: %v", err)
	}
	if string(data) != content {
		t.Errorf("file content = %q, want %q", data, content)
	}
}

func TestPreDownloader_Download_GivesUpAfterRetryLimit(t *testing.T) {
	noRetryDelay(t)

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(statusExpiredToken)
	}))
	defer server.Close()

	tempDir := t.TempDir()
	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(tempDir)

	_, err := p.Download(context.Background(), server.URL+"/checksums.txt")
	if err == nil {
		t.Fatal("Download() error = nil, want an error")
	}
	if got, want := requests.Load(), int32(preDownloadMaxRetries+1); got != want {
		t.Errorf("requests = %d, want %d", got, want)
	}
	if !strings.Contains(err.Error(), "bad status: 618") {
		t.Errorf("error = %q, want it to name status 618", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("after %d retries", preDownloadMaxRetries)) {
		t.Errorf("error = %q, want it to say how many retries ran", err)
	}

	entries, _ := os.ReadDir(tempDir)
	if len(entries) != 0 {
		t.Errorf("temp dir not cleaned up, holds %d entries", len(entries))
	}
}

func TestPreDownloader_Download_DoesNotRetryNotFound(t *testing.T) {
	noRetryDelay(t)

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())

	_, err := p.Download(context.Background(), server.URL+"/checksums.txt")
	if err == nil {
		t.Fatal("Download() error = nil, want an error")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1 (404 must not be retried)", got)
	}
	if !strings.Contains(err.Error(), "bad status: 404") {
		t.Errorf("error = %q, want it to name status 404", err)
	}
	if strings.Contains(err.Error(), "retries") {
		t.Errorf("error = %q, want no mention of retries", err)
	}
}

// TestPreDownloader_Download_RetryFollowsRedirectAfresh mirrors a GitHub
// release download: the original URL redirects to a signed asset URL, and the
// first signed URL has already expired. The retry must go back to the
// original URL and follow the new redirect, not reuse the expired target.
func TestPreDownloader_Download_RetryFollowsRedirectAfresh(t *testing.T) {
	noRetryDelay(t)

	content := "release asset"
	var originHits, assetHits atomic.Int32
	var mu sync.Mutex
	var tokensSeen []string

	mux := http.NewServeMux()
	mux.HandleFunc("/releases/download/v1.0.0/checksums.txt", func(w http.ResponseWriter, r *http.Request) {
		n := originHits.Add(1)
		http.Redirect(w, r, fmt.Sprintf("/asset?token=%d", n), http.StatusFound)
	})
	mux.HandleFunc("/asset", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		tokensSeen = append(tokensSeen, r.URL.Query().Get("token"))
		mu.Unlock()
		if assetHits.Add(1) == 1 {
			w.WriteHeader(statusExpiredToken)
			return
		}
		_, _ = w.Write([]byte(content))
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())

	result, err := p.Download(context.Background(), server.URL+"/releases/download/v1.0.0/checksums.txt")
	if err != nil {
		t.Fatalf("Download() error = %v, want nil", err)
	}
	defer func() { _ = result.Cleanup() }()

	if got := originHits.Load(); got != 2 {
		t.Errorf("original URL requested %d times, want 2", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"1", "2"}; strings.Join(tokensSeen, ",") != strings.Join(want, ",") {
		t.Errorf("asset tokens = %v, want %v (each attempt should get a fresh redirect)", tokensSeen, want)
	}
	if want := sha256sum(content); result.Checksum != want {
		t.Errorf("Checksum = %q, want %q", result.Checksum, want)
	}
}

func TestPreDownloader_Download_RetriesDroppedConnection(t *testing.T) {
	noRetryDelay(t)

	content := "payload"
	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if requests.Add(1) == 1 {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("response writer does not support hijacking")
				return
			}
			conn, _, err := hj.Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		_, _ = w.Write([]byte(content))
	}))
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())

	result, err := p.Download(context.Background(), server.URL+"/file.txt")
	if err != nil {
		t.Fatalf("Download() error = %v, want nil after a dropped connection", err)
	}
	defer func() { _ = result.Cleanup() }()

	if want := sha256sum(content); result.Checksum != want {
		t.Errorf("Checksum = %q, want %q", result.Checksum, want)
	}
}

func TestPreDownloader_Download_CancelDuringBackoff(t *testing.T) {
	// A backoff far longer than the test's deadline: Download must return
	// when the context ends, not when the wait would have finished.
	prev := preDownloadRetryBaseDelay
	preDownloadRetryBaseDelay = time.Hour
	t.Cleanup(func() { preDownloadRetryBaseDelay = prev })

	var requests atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(statusExpiredToken)
	}))
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err := p.Download(ctx, server.URL+"/checksums.txt")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Download() error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Errorf("Download() took %v, want it to stop when the context ended", elapsed)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("requests = %d, want 1", got)
	}
}

// TestDownloadDecompose_ChecksumURLRecoversFromExpiredToken drives the
// plan-time path from the bug report: the download action fetches the asset
// to compute its checksum, then fetches checksum_url through the same
// downloader to check it. A single 618 on the checksum file must not fail
// plan generation.
func TestDownloadDecompose_ChecksumURLRecoversFromExpiredToken(t *testing.T) {
	noRetryDelay(t)

	asset := "archive bytes"
	assetSum := sha256sum(asset)
	var checksumHits atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0.0/tool.tar.gz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(asset))
	})
	mux.HandleFunc("/v1.0.0/checksums.txt", func(w http.ResponseWriter, _ *http.Request) {
		if checksumHits.Add(1) == 1 {
			w.WriteHeader(statusExpiredToken)
			return
		}
		_, _ = fmt.Fprintf(w, "%s  tool.tar.gz\n", assetSum)
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()

	p := NewPreDownloader().WithHTTPClient(server.Client()).WithTempDir(t.TempDir())
	evalCtx := &actions.EvalContext{
		Context:    context.Background(),
		Version:    "1.0.0",
		VersionTag: "v1.0.0",
		OS:         "linux",
		Arch:       "amd64",
		Recipe:     &recipe.Recipe{},
		Downloader: NewPreDownloaderAdapter(p),
	}

	steps, err := (&actions.DownloadAction{}).Decompose(evalCtx, map[string]interface{}{
		"url":          server.URL + "/{version_tag}/tool.tar.gz",
		"checksum_url": server.URL + "/{version_tag}/checksums.txt",
	})
	if err != nil {
		t.Fatalf("Decompose() error = %v, want nil after one 618 on checksum_url", err)
	}
	if got := checksumHits.Load(); got != 2 {
		t.Errorf("checksum_url requested %d times, want 2", got)
	}
	if len(steps) == 0 {
		t.Fatal("Decompose() returned no steps")
	}
	if got := steps[0].Params["checksum"]; got != assetSum {
		t.Errorf("checksum = %v, want %s", got, assetSum)
	}
}
