package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/discover"
	"github.com/tsukumogami/tsuku/internal/install"
)

const interrupt = "Ctrl-C" // stands for an interrupt instead of an answer

// previewHome is a home in which tsuku generates a recipe for "madeup" with a
// stand-in for the language model, and so shows its preview.
func previewHome(t *testing.T) *localRecipeTest {
	t.Helper()
	lt := newLocalRecipeTest(t, false)
	t.Setenv("ANTHROPIC_API_KEY", "stand-in")
	http.DefaultTransport = recipeModel{}
	installFrom, installDeterministicOnly = "github:owner/madeup", false

	// What the search in other sources finds
	entry := filepath.Join(lt.cfg.RegistryDir, "discovery", discover.RegistryEntryPath("madeup"))
	if err := os.MkdirAll(filepath.Dir(entry), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte(`{"builder":"github","source":"owner/madeup"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	return lt
}

// installOld puts version 1.0.0 in place, installed as a gem. The loader's
// recipe installs another version in another way.
func (lt *localRecipeTest) installOld(t *testing.T) {
	t.Helper()
	bin := filepath.Join(lt.cfg.ToolDir("madeup", "1.0.0"), "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "madeup"), []byte("#!/bin/sh\necho 1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := install.New(lt.cfg).GetState().UpdateTool("madeup", func(ts *install.ToolState) {
		ts.IsExplicit = true
		ts.ActiveVersion, ts.Version = "1.0.0", "1.0.0"
		ts.Versions = map[string]install.VersionState{"1.0.0": {
			Binaries: []string{"bin/madeup"},
			Plan: &install.Plan{Version: "1.0.0", Steps: []install.PlanStep{
				{Action: "gem_exec", Params: map[string]any{"gem": "madeup"}}}},
		}}
	})
	if err != nil {
		t.Fatal(err)
	}
}

// snapshot describes the recipes folder, the tools on disk, and what the state
// says about "madeup": its versions, the active one, and their sources.
func (lt *localRecipeTest) snapshot(t *testing.T) string {
	t.Helper()
	var out strings.Builder
	for _, dir := range []string{lt.cfg.RecipesDir, lt.cfg.ToolsDir} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			out.WriteString(path + "\n")
			if d.Type().IsRegular() {
				info, err := d.Info()
				if err != nil {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				out.WriteString(info.ModTime().String() + "\n" + string(data) + "\n")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	ts, err := install.New(lt.cfg).GetToolState("madeup")
	if err != nil {
		t.Fatal(err)
	}
	state, err := json.Marshal(ts)
	if err != nil {
		t.Fatal(err)
	}
	return out.String() + string(state)
}

// answerPreview runs command and gives the preview one answer. An answer
// without a line break is followed by the end of the input.
func answerPreview(t *testing.T, answer string, command func()) commandOutcome {
	t.Helper()
	var cancel context.CancelFunc
	globalCtx, cancel = context.WithCancel(lifecycleCtx())
	defer cancel()

	stdin, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	origStdin, origInteractive := os.Stdin, isInteractive
	os.Stdin, isInteractive = stdin, func() bool { return true }
	ended, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = input.Close() }()
		// The first line agrees to skip the sandbox. The spaces are more than
		// a pipe holds, so the write returns only once the preview is reading.
		if _, err := io.WriteString(input, "y\n"+strings.Repeat(" ", 1<<17)); err != nil {
			t.Errorf("the preview didn't ask: %v", err)
			return
		}
		if answer != interrupt {
			_, _ = io.WriteString(input, answer)
			return
		}
		cancel() // what main does at the first Ctrl-C
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Error("still waiting for an answer after Ctrl-C")
			_, _ = io.WriteString(input, "i\n")
		}
	}()

	out := runCommandOutcome(t, func() error {
		command()
		return nil
	})

	close(ended)
	os.Stdin, isInteractive = origStdin, origInteractive
	_ = stdin.Close() // ends a write nobody reads
	<-done
	return out
}

func TestRecipePreview_NotApproved(t *testing.T) {
	commands := []struct {
		name     string
		run      func()
		declined int // exit code after a cancel
	}{
		{"install --from", func() { installCmd.Run(installCmd, []string{"madeup"}) }, ExitUserDeclined},
		{"install after a search", func() { tryDiscoveryFallback("madeup") }, ExitUserDeclined},
		{"create", func() {
			createFrom, createForce = installFrom, true
			runCreate(createCmd, []string{"madeup"})
		}, ExitSuccess},
	}
	homes := map[string]func(*testing.T, *localRecipeTest){
		"not installed": func(*testing.T, *localRecipeTest) {},
		"installed":     func(t *testing.T, lt *localRecipeTest) { lt.installOld(t) },
		"installed, with the same recipe there": func(t *testing.T, lt *localRecipeTest) {
			lt.installOld(t)
			answerPreview(t, "i\n", func() { commands[2].run() })
			if !strings.Contains(lt.content(t), "owner/madeup") {
				t.Fatal("no recipe was generated")
			}
		},
	}
	answers := map[string]string{
		"c": "c\n", "cancel": "cancel\n", "n": "n\n", "no": "No\n", "Enter": "\n",
		"another answer first": "x\nn\n",
		"end of input":         "",
		"no line break":        "i",
		interrupt:              interrupt,
	}
	for _, command := range commands {
		for home, prepare := range homes {
			for name, answer := range answers {
				t.Run(command.name+"/"+home+"/"+name, func(t *testing.T) {
					lt := previewHome(t)
					prepare(t, lt)
					before := lt.snapshot(t)

					out := answerPreview(t, answer, command.run)

					if after := lt.snapshot(t); after != before {
						t.Errorf("before:\n%s\nafter:\n%s", before, after)
					}
					want := command.declined
					switch {
					case answer == interrupt:
						want = ExitCancelled
					case !strings.HasSuffix(answer, "\n"):
						want = ExitGeneral
						if !strings.Contains(out.stderr, "Error reading input") {
							t.Errorf("stderr = %q, want the reading error", out.stderr)
						}
					case !strings.Contains(out.stdout, "Canceled."):
						t.Errorf("stdout = %q, want it to say that the run was canceled", out.stdout)
					}
					if out.exit != want {
						t.Errorf("exit code %d, want %d; stderr = %q", out.exit, want, out.stderr)
					}
				})
			}
		}
	}
}

func TestRecipePreview_Approved(t *testing.T) {
	for name, run := range map[string]func(){
		"install --from":         func() { installCmd.Run(installCmd, []string{"madeup"}) },
		"install after a search": func() { tryDiscoveryFallback("madeup") },
	} {
		t.Run(name, func(t *testing.T) {
			lt := previewHome(t)
			lt.installOld(t)

			out := answerPreview(t, "v\ni\n", run)

			if out.exited || !strings.Contains(lt.content(t), "owner/madeup") {
				t.Fatalf("exited = %v with code %d, stderr = %q", out.exited, out.exit, out.stderr)
			}
			ts, err := install.New(lt.cfg).GetToolState("madeup")
			if err != nil || ts == nil || ts.ActiveVersion == "1.0.0" {
				t.Errorf("state = %+v, %v, want the new version active", ts, err)
			}
		})
	}
}

// interruptedLate has ended, but a select that has an answer too took the
// answer.
type interruptedLate struct{ context.Context }

func (interruptedLate) Err() error { return context.Canceled }

// An answer that arrives together with Ctrl-C doesn't count.
func TestReadLine_InterruptWins(t *testing.T) {
	line, err := readLine(interruptedLate{context.Background()}, bufio.NewReader(strings.NewReader("i\n")))
	if line != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("got %q, %v", line, err)
	}
}
