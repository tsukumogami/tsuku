package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/toolchain"
)

const handwrittenRecipe = `# Written by hand: keep this comment.
[metadata]
name = "madeup"
`

// cratesIO answers every request of the default HTTP transport in the place of
// crates.io, which has the crate "madeup". Everything else is not found. The
// search in other sources calls it from several goroutines at once.
type cratesIO struct {
	onCrate func() // called for each request for the crate
}

// recipeModel answers for GitHub, with a release of owner/madeup, and for the
// language model that turns it into a recipe.
type recipeModel struct{}

func (recipeModel) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, "{}"
	switch req.URL.Host + req.URL.Path {
	case "api.github.com/repos/owner/madeup/releases":
		status, body = http.StatusOK, `[{"tag_name":"v1.0.0","assets":[{"name":"madeup-linux-amd64.tar.gz"}]}]`
	case "api.github.com/repos/owner/madeup":
		status, body = http.StatusOK, `{"description":"stand-in","homepage":"https://example.com/madeup"}`
	case "api.anthropic.com/v1/messages":
		status, body = http.StatusOK, `{"id":"m","type":"message","role":"assistant","model":"stand-in","stop_reason":"tool_use",
			"usage":{"input_tokens":1,"output_tokens":1},
			"content":[{"type":"tool_use","id":"t","name":"extract_pattern","input":{"executable":"madeup","verify_command":"madeup --version",
				"mappings":[{"asset":"madeup-linux-amd64.tar.gz","os":"linux","arch":"amd64","format":"tar.gz"}]}}]}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

func (c *cratesIO) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, "{}"
	if req.URL.Host == "crates.io" && strings.HasPrefix(req.URL.Path, "/api/v1/crates/madeup") {
		if c.onCrate != nil {
			c.onCrate()
		}
		status = http.StatusOK
		body = `{"crate":{"name":"madeup","description":"stand-in","recent_downloads":1000000,"repository":"https://example.com/madeup"},
			"versions":[{"num":"1.0.0","bin_names":["madeup"]},{"num":"0.9.0","bin_names":["madeup"]},{"num":"0.8.0","bin_names":["madeup"]}]}`
	}
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
		Request:    req,
	}, nil
}

// localRecipeTest is a throwaway home with a stand-in for crates.io. The
// loader has an installable recipe for "madeup", so that an install can
// succeed or fail whatever was generated.
type localRecipeTest struct {
	cfg    *config.Config
	path   string // of the local recipe for "madeup"
	crates *cratesIO
}

func newLocalRecipeTest(t *testing.T, failingInstall bool) *localRecipeTest {
	t.Helper()
	t.Setenv("TSUKU_NO_TELEMETRY", "1")
	for _, key := range []string{"ANTHROPIC_API_KEY", "GOOGLE_API_KEY", "GEMINI_API_KEY"} {
		t.Setenv(key, "")
	}
	cfg := setupNoticeHome(t, linuxTarget)
	if err := os.MkdirAll(cfg.RecipesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	loader.CacheRecipe("madeup", noticeTestRecipe("madeup", nil, nil, failingInstall))

	lt := &localRecipeTest{cfg: cfg, path: filepath.Join(cfg.RecipesDir, "madeup.toml"), crates: &cratesIO{}}

	origTransport, origLookPath := http.DefaultTransport, toolchain.LookPathFunc
	origFrom, origForce, origDeterministic := installFrom, installForce, installDeterministicOnly
	origCreate := []any{createFrom, createForce, createAutoApprove, createSkipSandbox, createDeterministicOnly, createKeepExisting}
	t.Cleanup(func() {
		http.DefaultTransport, toolchain.LookPathFunc = origTransport, origLookPath
		installFrom, installForce, installDeterministicOnly = origFrom, origForce, origDeterministic
		createFrom, createForce = origCreate[0].(string), origCreate[1].(bool)
		createAutoApprove, createSkipSandbox = origCreate[2].(bool), origCreate[3].(bool)
		createDeterministicOnly, createKeepExisting = origCreate[4].(bool), origCreate[5].(bool)
	})
	http.DefaultTransport = lt.crates
	toolchain.LookPathFunc = func(name string) (string, error) { return "/stand-in/" + name, nil }
	installFrom, installForce, installDeterministicOnly = "", false, true
	createFrom, createForce, createAutoApprove, createSkipSandbox = "", false, false, true
	createKeepExisting = false
	return lt
}

func (lt *localRecipeTest) write(t *testing.T) {
	t.Helper()
	// Not Fatal: the stand-in calls this outside the test's goroutine
	if err := os.WriteFile(lt.path, []byte(handwrittenRecipe), 0o644); err != nil {
		t.Error(err)
	}
}

func (lt *localRecipeTest) content(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(lt.path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (lt *localRecipeTest) assertKept(t *testing.T) {
	t.Helper()
	if got := lt.content(t); got != handwrittenRecipe {
		t.Errorf("local recipe = %q, want it unchanged", got)
	}
}

func (lt *localRecipeTest) assertGenerated(t *testing.T) {
	t.Helper()
	if got := lt.content(t); !strings.Contains(got, `action = "cargo_install"`) || strings.Contains(got, "by hand") {
		t.Errorf("local recipe = %q, want the generated one", got)
	}
}

func (lt *localRecipeTest) install(t *testing.T) commandOutcome {
	t.Helper()
	return runCommandOutcome(t, func() error {
		installCmd.Run(installCmd, []string{"madeup"})
		return nil
	})
}

// answerYes answers one question at a terminal with yes.
func answerYes(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdin, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	origStdin, origInteractive := os.Stdin, isInteractive
	t.Cleanup(func() {
		os.Stdin, isInteractive = origStdin, origInteractive
		_ = stdin.Close()
	})
	os.Stdin, isInteractive = stdin, func() bool { return true }
}

func TestInstallFrom_KeepsLocalRecipe(t *testing.T) {
	for name, failing := range map[string]bool{"install would succeed": false, "install would fail": true} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, failing)
			lt.write(t)
			answerYes(t)
			installFrom = "crates.io"

			out := lt.install(t)

			lt.assertKept(t)
			if !out.exited || out.exit != ExitGeneral {
				t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitGeneral)
			}
			for _, want := range []string{lt.path, "'tsuku install madeup'", "'tsuku create madeup --from crates.io --force --deterministic-only'"} {
				if !strings.Contains(out.stderr, want) {
					t.Errorf("stderr = %q, want it to contain %q", out.stderr, want)
				}
			}
		})
	}
}

// The same command again finds the recipe it generated before.
func TestInstallFrom_Again(t *testing.T) {
	for name, tc := range map[string]struct {
		failing bool
		edit    func(string) string
		stops   bool
	}{
		"after a successful install": {},
		"after a failed install":     {failing: true},
		"sandbox used only once": {edit: func(s string) string {
			return strings.Replace(s, "  llm_validation = \"skipped\"\n", "", 1)
		}},
		"after adding a comment": {stops: true, edit: func(s string) string { return s + "# mine\n" }},
		"after changing a value": {stops: true, edit: func(s string) string {
			return strings.Replace(s, "stand-in", "my own", 1)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, tc.failing)
			installFrom = "crates.io"
			answerYes(t)
			first := lt.install(t)
			lt.assertGenerated(t)
			if tc.edit != nil {
				edited := tc.edit(lt.content(t))
				if edited == lt.content(t) {
					t.Fatal("the edit changed nothing")
				}
				if err := os.WriteFile(lt.path, []byte(edited), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			before := lt.content(t)
			fileBefore, err := os.Stat(lt.path)
			if err != nil {
				t.Fatal(err)
			}

			answerYes(t)
			again := lt.install(t)

			fileAfter, err := os.Stat(lt.path)
			if err != nil {
				t.Fatal(err)
			}
			if lt.content(t) != before || !os.SameFile(fileBefore, fileAfter) {
				t.Error("the local recipe was written again")
			}
			if stopped := strings.Contains(again.stderr, "recipe already exists at "+lt.path+" and differs"); stopped != tc.stops {
				t.Errorf("stopped at the recipe = %v, want %v; stderr = %q", stopped, tc.stops, again.stderr)
			}
			if tc.stops {
				if !again.exited || again.exit != ExitGeneral {
					t.Errorf("exited = %v with code %d, want %d", again.exited, again.exit, ExitGeneral)
				}
			} else if again.exited != first.exited || again.exit != first.exit {
				t.Errorf("second run: exited = %v with code %d, first run: %v with %d", again.exited, again.exit, first.exited, first.exit)
			}
		})
	}
}

func TestInstallFrom_ForceReplacesLocalRecipe(t *testing.T) {
	for name, failing := range map[string]bool{"install succeeds": false, "install fails": true} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, failing)
			lt.write(t)
			installFrom, installForce = "crates.io", true

			out := lt.install(t)

			lt.assertGenerated(t)
			if out.exited != failing {
				t.Errorf("exited = %v with code %d, stderr = %q", out.exited, out.exit, out.stderr)
			}
			if want := "Replaced the existing recipe " + lt.path; !strings.Contains(out.stderr, want) {
				t.Errorf("stderr = %q, want it to contain %q", out.stderr, want)
			}
		})
	}
}

// Generating a recipe takes a while, and the file can appear only then.
func TestInstallFrom_ForceTellsOfRecipeWrittenMeanwhile(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	lt.crates.onCrate = func() { lt.write(t) }
	installFrom, installForce = "crates.io", true

	out := lt.install(t)

	lt.assertGenerated(t)
	if want := "Replaced the existing recipe " + lt.path; !strings.Contains(out.stderr, want) {
		t.Errorf("stderr = %q, want it to contain %q", out.stderr, want)
	}
	if again := lt.install(t); !strings.Contains(again.stderr, "Replaced") {
		t.Errorf("stderr = %q, want the second file to be told as well", again.stderr)
	}
	lt.crates.onCrate = nil
	if same := lt.install(t); strings.Contains(same.stderr, "Replaced") {
		t.Errorf("stderr = %q, but the recipe is the same", same.stderr)
	}
}

func TestInstallFrom_RefusesDryRun(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	lt.write(t)
	origDryRun := installDryRun
	t.Cleanup(func() { installDryRun = origDryRun })
	installFrom, installForce, installDryRun = "crates.io", true, true

	out := lt.install(t)

	lt.assertKept(t)
	if !out.exited || out.exit != ExitUsage {
		t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitUsage)
	}
}

// A different recipe stops the install before anybody is asked about the
// generated one.
func TestInstallFrom_StopsBeforeThePreview(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	lt.write(t)
	t.Setenv("ANTHROPIC_API_KEY", "stand-in")
	http.DefaultTransport = recipeModel{}
	answerYes(t) // skips the sandbox
	installFrom, installDeterministicOnly = "github:owner/madeup", false

	out := lt.install(t)

	lt.assertKept(t)
	if !out.exited || out.exit != ExitGeneral || !strings.Contains(out.stderr, "differs from the generated one") {
		t.Errorf("exited = %v with code %d, stderr = %q", out.exited, out.exit, out.stderr)
	}
	if strings.Contains(out.stderr, "Error reading input") {
		t.Errorf("the preview asked: %q", out.stderr)
	}
}

func TestInstallFrom_WithoutLocalRecipe(t *testing.T) {
	for name, force := range map[string]bool{"without --force": false, "with --force": true} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, false)
			answerYes(t)
			installFrom, installForce = "crates.io", force

			out := lt.install(t)

			if out.exited {
				t.Fatalf("exited with code %d, stderr = %q", out.exit, out.stderr)
			}
			lt.assertGenerated(t)
			if strings.Contains(out.stderr, "Replaced") {
				t.Errorf("stderr = %q, want nothing about a replaced recipe", out.stderr)
			}
		})
	}
}

func TestInstallFrom_KeepsRecipeWrittenMeanwhile(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	lt.crates.onCrate = func() { lt.write(t) }
	answerYes(t)
	installFrom = "crates.io"

	out := lt.install(t)

	lt.assertKept(t)
	if !out.exited || out.exit != ExitGeneral || !strings.Contains(out.stderr, lt.path) {
		t.Errorf("exited = %v with code %d, stderr = %q, want code %d and the file", out.exited, out.exit, out.stderr, ExitGeneral)
	}
}

// Somebody can save a file while the preview of a recipe waits for an answer.
func TestInstallFrom_KeepsRecipeWrittenDuringPreview(t *testing.T) {
	for name, saves := range map[string]bool{"a file is saved": true, "no file is saved": false} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, false)
			t.Setenv("ANTHROPIC_API_KEY", "stand-in")
			http.DefaultTransport = recipeModel{}
			installFrom, installDeterministicOnly = "github:owner/madeup", false

			stdin, answer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			origStdin, origInteractive := os.Stdin, isInteractive
			os.Stdin, isInteractive = stdin, func() bool { return true }
			done := make(chan struct{})
			t.Cleanup(func() {
				os.Stdin, isInteractive = origStdin, origInteractive
				_ = stdin.Close() // ends a write nobody reads
				<-done
			})
			go func() {
				defer close(done)
				// The first line agrees to skip the sandbox. The rest is more
				// than a pipe holds, so the write returns only once the preview
				// is reading its answer.
				if _, err := io.WriteString(answer, "y\n"+strings.Repeat(" ", 1<<17)); err != nil {
					t.Errorf("the preview didn't ask: %v", err)
					return
				}
				if saves {
					lt.write(t)
				}
				_, _ = io.WriteString(answer, "i\n")
				_ = answer.Close()
			}()

			out := lt.install(t)

			if !saves {
				if out.exited || !strings.Contains(lt.content(t), "owner/madeup") {
					t.Errorf("exited = %v with code %d, stderr = %q, want the generated recipe", out.exited, out.exit, out.stderr)
				}
				return
			}
			lt.assertKept(t)
			if !out.exited || out.exit != ExitGeneral || !strings.Contains(out.stderr, lt.path) {
				t.Errorf("exited = %v with code %d, stderr = %q, want code %d and the file", out.exited, out.exit, out.stderr, ExitGeneral)
			}
		})
	}
}

// A search in other sources only starts when there is no local recipe, so the
// file has to appear while it's running. --force doesn't change the result: it
// replaces a recipe only together with --from.
func TestTryDiscoveryFallback_KeepsLocalRecipe(t *testing.T) {
	for name, force := range map[string]bool{"without --force": false, "with --force": true} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, false)
			lt.crates.onCrate = func() { lt.write(t) }
			answerYes(t)
			installForce = force

			out := runCommandOutcome(t, func() error {
				tryDiscoveryFallback("madeup")
				return nil
			})

			lt.assertKept(t)
			if !out.exited || out.exit != ExitGeneral || !strings.Contains(out.stderr, lt.path) {
				t.Errorf("exited = %v with code %d, stderr = %q, want code %d and the file", out.exited, out.exit, out.stderr, ExitGeneral)
			}
		})
	}
}

// A link whose target is gone is somebody's file too, although the loader
// finds no recipe behind it.
func TestTryDiscoveryFallback_KeepsLinkWithoutTarget(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	target := filepath.Join(t.TempDir(), "gone.toml")
	if err := os.Symlink(target, lt.path); err != nil {
		t.Fatal(err)
	}
	answerYes(t)

	out := runCommandOutcome(t, func() error {
		tryDiscoveryFallback("madeup")
		return nil
	})

	if got, err := os.Readlink(lt.path); err != nil || got != target {
		t.Errorf("link = %q, %v, want it unchanged", got, err)
	}
	if !out.exited || out.exit != ExitGeneral {
		t.Errorf("exited = %v with code %d, want %d", out.exited, out.exit, ExitGeneral)
	}
	// tsuku install madeup would end up here again
	if strings.Contains(out.stderr, "'tsuku install madeup'") || !strings.Contains(out.stderr, "'tsuku create madeup --from ") {
		t.Errorf("stderr = %q, want only the command that replaces the link", out.stderr)
	}
}

func TestTryDiscoveryFallback_WithoutLocalRecipe(t *testing.T) {
	lt := newLocalRecipeTest(t, false)
	answerYes(t)

	out := runCommandOutcome(t, func() error {
		tryDiscoveryFallback("madeup")
		return nil
	})

	if out.exited {
		t.Fatalf("exited with code %d, stderr = %q", out.exit, out.stderr)
	}
	lt.assertGenerated(t)
}

func TestCreate_LocalRecipe(t *testing.T) {
	for name, force := range map[string]bool{"without --force": false, "with --force": true} {
		t.Run(name, func(t *testing.T) {
			lt := newLocalRecipeTest(t, false)
			lt.write(t)
			answerYes(t)
			createFrom, createForce = "crates.io", force

			out := runCommandOutcome(t, func() error {
				runCreate(nil, []string{"madeup"})
				return nil
			})

			if force {
				lt.assertGenerated(t)
				if out.exited {
					t.Errorf("exited with code %d, stderr = %q", out.exit, out.stderr)
				}
				return
			}
			lt.assertKept(t)
			if !out.exited || out.exit != ExitGeneral || !strings.Contains(out.stderr, "Use --force to overwrite") {
				t.Errorf("exited = %v with code %d, stderr = %q", out.exited, out.exit, out.stderr)
			}
		})
	}
}
