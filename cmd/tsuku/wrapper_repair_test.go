package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tsukumogami/tsuku/internal/config"
)

// wrapper is what an earlier version wrote.
const wrapper = `#!/bin/sh
LD_LIBRARY_PATH="/h/libs/a-1/lib:$LD_LIBRARY_PATH"
export LD_LIBRARY_PATH
exec "/h/tools/x-1/bin/x" "$@"
`

// An ordinary command updates the wrappers when it starts. This needs the real
// binary, because repairWrappers does nothing in a test binary.
func TestStartUpdatesWrappers(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "tsuku")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build tsuku: %v\n%s", err, out)
	}
	home := filepath.Join(dir, "tsuku-home")
	path := filepath.Join(home, "tools", "current", "x")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(wrapper), 0755); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(binary, "list")
	// The whole environment, so that nothing reaches the user's own files.
	cmd.Env = []string{
		"HOME=" + dir,
		"TSUKU_HOME=" + home,
		"PATH=" + os.Getenv("PATH"),
		"TSUKU_NO_UPDATE_CHECK=1",
		"TSUKU_TELEMETRY=0",
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("tsuku list: %v\n%s", err, stderr.String())
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := `LD_LIBRARY_PATH="/h/libs/a-1/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"`; !strings.Contains(string(got), want) {
		t.Errorf("the wrapper has no line %s:\n%s", want, got)
	}
	const message = "tsuku: updated 1 tool wrapper written by an earlier version\n"
	if n := strings.Count(stderr.String(), message); n != 1 {
		t.Errorf("stderr has the message %d times, want once:\n%s", n, stderr.String())
	}
	if strings.Contains(stdout.String(), "written by an earlier version") {
		t.Errorf("stdout has the message:\n%s", stdout.String())
	}
}

// The message goes to stderr only, once, with the number of wrappers.
func TestRepairAndReport(t *testing.T) {
	for count, want := range map[int]string{
		0: "",
		1: "tsuku: updated 1 tool wrapper written by an earlier version\n",
		3: "tsuku: updated 3 tool wrappers written by an earlier version\n",
	} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			home := t.TempDir()
			cfg := &config.Config{HomeDir: home, CurrentDir: filepath.Join(home, "tools", "current")}
			if err := os.MkdirAll(cfg.CurrentDir, 0755); err != nil {
				t.Fatal(err)
			}
			for i := range count {
				if err := os.WriteFile(filepath.Join(cfg.CurrentDir, fmt.Sprint(i)), []byte(wrapper), 0755); err != nil {
					t.Fatal(err)
				}
			}

			stdout, stderr := captureStreams(t, func() {
				repairAndReport(cfg)
				repairAndReport(cfg)
			})
			if stdout != "" {
				t.Errorf("stdout = %q, want nothing", stdout)
			}
			if stderr != want {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
		})
	}
}
