package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// pypiHome is a TSUKU_HOME whose recipes take their versions from a stand-in for PyPI:
//   - current, old and young: the latest version is 2.0.0, and there is a 1.5.0
//   - silent: the registry answers 503
//   - partial: the versions are listed, but none is marked as the latest
//
// onLookup is called with the path of each request.
func pypiHome(t *testing.T, onLookup ...func(path string)) *config.Config {
	t.Helper()
	const releases = `"releases":{"1.0.0":[],"1.5.0":[],"2.0.0":[]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, f := range onLookup {
			f(r.URL.Path)
		}
		switch r.URL.Path {
		case "/pypi/silent/json":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/pypi/partial/json":
			fmt.Fprintf(w, `{%s}`, releases)
		default:
			fmt.Fprintf(w, `{"info":{"version":"2.0.0"},%s}`, releases)
		}
	}))
	t.Cleanup(srv.Close)

	orig := newVersionResolver
	t.Cleanup(func() { newVersionResolver = orig })
	newVersionResolver = func() *version.Resolver { return version.New(version.WithPyPIRegistry(srv.URL)) }

	recipes := make(map[string][]byte)
	for _, name := range []string{"current", "old", "silent", "partial", "young"} {
		recipes[name] = []byte(fmt.Sprintf(`[metadata]
name = %[1]q

[version]
source = "pypi"
package = %[1]q

[[steps]]
action = "pipx_install"
package = %[1]q
executables = [%[1]q]

[verify]
command = "%[1]s --version"
`, name))
	}
	return outdatedHome(t, &mockProvider{source: recipe.SourceRegistry, recipes: recipes})
}

func TestOutdatedLookup_CompleteCheck(t *testing.T) {
	cfg := pypiHome(t)
	recordInstalled(t, cfg, "current", "", "2.0.0")

	got := runOutdated(t, false)
	if !strings.Contains(got.stdout, allUpToDate) || got.stderr != "" {
		t.Errorf("stdout = %q, stderr = %q, want %q and nothing on stderr", got.stdout, got.stderr, allUpToDate)
	}

	got = runOutdated(t, true)
	if strings.Contains(got.stdout, "unchecked") || got.stderr != "" {
		t.Errorf("stdout = %q, stderr = %q, want no unchecked tools", got.stdout, got.stderr)
	}
}

// A failed lookup is reported, and the other tools are still checked.
func TestOutdatedLookup_FailedLookup(t *testing.T) {
	cfg := pypiHome(t)
	recordInstalled(t, cfg, "current", "", "2.0.0")
	recordInstalled(t, cfg, "silent", "", "1.0.0")

	got := runOutdated(t, false)
	if strings.Contains(got.stdout, allUpToDate) || !strings.Contains(got.stdout, "not every tool could be checked") {
		t.Errorf("stdout = %q, want it to say that the check wasn't complete", got.stdout)
	}
	if !strings.Contains(got.stderr, "  silent: ") || !strings.Contains(got.stderr, "503") {
		t.Errorf("stderr = %q, want silent with the cause", got.stderr)
	}
	if strings.Contains(got.stderr, "current") {
		t.Errorf("stderr = %q, want only silent", got.stderr)
	}

	origQuiet := quietFlag
	t.Cleanup(func() { quietFlag = origQuiet })
	quietFlag = true
	if got = runOutdated(t, false); !strings.Contains(got.stderr, "  silent: ") {
		t.Errorf("stderr = %q, want silent with --quiet too", got.stderr)
	}
	quietFlag = origQuiet

	// "young" comes after the tool whose lookup fails.
	recordInstalled(t, cfg, "old", "", "1.0.0")
	recordInstalled(t, cfg, "young", "", "1.0.0")
	got = runOutdated(t, false)
	if !strings.Contains(got.stdout, "\nold ") || !strings.Contains(got.stdout, "\nyoung ") {
		t.Errorf("stdout = %q, want old and young in the table", got.stdout)
	}
	if !strings.Contains(got.stderr, "  silent: ") {
		t.Errorf("stderr = %q, want silent beside a table too", got.stderr)
	}

	got = runOutdated(t, true)
	var out struct {
		Updates   []struct{ Name string }
		Unchecked []struct{ Name string }
	}
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("stdout = %q: %v", got.stdout, err)
	}
	if len(out.Updates) != 2 || len(out.Unchecked) != 1 || out.Unchecked[0].Name != "silent" {
		t.Errorf("updates = %v, unchecked = %v, want two updates and silent", out.Updates, out.Unchecked)
	}
}

// For a pinned tool, the latest version regardless of the pin is part of the
// check as well.
func TestOutdatedLookup_OverallVersionUnknown(t *testing.T) {
	cfg := pypiHome(t)
	recordInstalled(t, cfg, "partial", "1", "1.5.0")

	got := runOutdated(t, false)
	if strings.Contains(got.stdout, allUpToDate) {
		t.Errorf("stdout = %q, want no %q", got.stdout, allUpToDate)
	}
	if !strings.Contains(got.stderr, "  partial: latest version regardless of the pin to 1: ") {
		t.Errorf("stderr = %q, want partial with the cause", got.stderr)
	}
}

// A tool is looked up once and listed once, however many versions of it are
// installed, and only when its active version has an update.
func TestOutdatedLookup_OncePerTool(t *testing.T) {
	var mu sync.Mutex
	lookups := make(map[string]int)
	cfg := pypiHome(t, func(path string) {
		mu.Lock()
		defer mu.Unlock()
		lookups[path]++
	})
	// The active version is the last one.
	recordInstalled(t, cfg, "current", "", "1.0.0", "1.5.0", "2.0.0")
	recordInstalled(t, cfg, "old", "", "1.0.0", "1.2.0", "1.5.0")
	recordInstalled(t, cfg, "young", "", "2.0.0", "1.0.0") // after a rollback

	for name, jsonOutput := range map[string]bool{"text": false, "json": true} {
		t.Run(name, func(t *testing.T) {
			clear(lookups)
			got := runOutdated(t, jsonOutput)

			for _, tool := range []string{"current", "old", "young"} {
				if n := lookups["/pypi/"+tool+"/json"]; n != 1 {
					t.Errorf("%s was looked up %d times, want once", tool, n)
				}
			}

			var rows []string
			if jsonOutput {
				var out struct {
					Updates []struct{ Name, Current, Latest string }
				}
				if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
					t.Fatalf("stdout = %q: %v", got.stdout, err)
				}
				for _, u := range out.Updates {
					rows = append(rows, u.Name+" "+u.Current+" "+u.Latest)
				}
			} else {
				_, table, _ := strings.Cut(got.stdout, "LATEST")
				for _, line := range strings.Split(table, "\n") {
					if f := strings.Fields(line); len(f) == 3 {
						rows = append(rows, strings.Join(f, " "))
					}
				}
			}
			if want := []string{"old 1.5.0 2.0.0", "young 1.0.0 2.0.0"}; !slices.Equal(rows, want) {
				t.Errorf("rows = %q, want %q", rows, want)
			}
		})
	}
}

// A tool whose active version is gone from disk can't be compared with the
// latest one, so it isn't passed over.
func TestOutdatedLookup_ActiveVersionMissing(t *testing.T) {
	cfg := pypiHome(t)
	recordInstalled(t, cfg, "old", "", "1.0.0", "1.2.0", "1.5.0")
	if err := os.RemoveAll(cfg.ToolDir("old", "1.5.0")); err != nil {
		t.Fatal(err)
	}

	got := runOutdated(t, false)
	if strings.Contains(got.stdout, allUpToDate) {
		t.Errorf("stdout = %q, want no %q", got.stdout, allUpToDate)
	}
	if n := strings.Count(got.stderr, "  old: "); n != 1 {
		t.Errorf("stderr names old %d times, want once: %q", n, got.stderr)
	}
}
