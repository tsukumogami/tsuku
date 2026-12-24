package actions

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// When no tsuku-managed tool is installed, these actions use the system's one.
// The folder they put first in PATH must then be that tool's folder. The bare
// command name would give ".".
func TestFallbackCommandFolderIsAbsolute(t *testing.T) {
	tests := []struct {
		command string
		action  Action
		params  map[string]interface{}
	}{
		{"gem", &GemInstallAction{}, map[string]interface{}{"gem": "example"}},
		{"npm", &NpmInstallAction{}, map[string]interface{}{"package": "example"}},
		{"cargo", &CargoInstallAction{}, map[string]interface{}{"crate": "example"}},
		{"cargo", &CargoBuildAction{}, map[string]interface{}{"source_dir": "."}},
	}

	for _, tt := range tests {
		t.Run(tt.action.Name(), func(t *testing.T) {
			t.Setenv("TSUKU_HOME", t.TempDir())

			// A stand-in command that records the PATH it is given.
			systemBin := t.TempDir()
			record := filepath.Join(t.TempDir(), "path")
			script := "#!/bin/sh\necho \"$PATH\" > '" + record + "'\n"
			if err := os.WriteFile(filepath.Join(systemBin, tt.command), []byte(script), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", systemBin+":"+os.Getenv("PATH"))

			installDir, workDir := t.TempDir(), t.TempDir()
			exe := filepath.Join(installDir, "bin", "example")
			if err := os.MkdirAll(filepath.Dir(exe), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(exe, []byte("#!/bin/sh\n"), 0755); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"Cargo.toml", "Cargo.lock"} {
				if err := os.WriteFile(filepath.Join(workDir, name), nil, 0644); err != nil {
					t.Fatal(err)
				}
			}

			tt.params["executables"] = []interface{}{"example"}
			err := tt.action.Execute(&ExecutionContext{
				Context:    context.Background(),
				Version:    "1.0.0",
				InstallDir: installDir,
				WorkDir:    workDir,
			}, tt.params)

			got, readErr := os.ReadFile(record)
			if readErr != nil {
				t.Fatalf("the command did not run: %v (Execute: %v)", readErr, err)
			}
			entries := strings.Split(strings.TrimSpace(string(got)), ":")
			if entries[0] == "." || !slices.Contains(entries, systemBin) || !filepath.IsAbs(entries[0]) {
				t.Errorf("PATH = %q, want it to start with an absolute folder", got)
			}

			if tt.command == "gem" {
				wrapper, err := os.ReadFile(exe)
				if err != nil {
					t.Fatal(err)
				}
				if want := `export PATH="` + systemBin + `${PATH:+:$PATH}"`; !strings.Contains(string(wrapper), want) {
					t.Errorf("wrapper has no line %s:\n%s", want, wrapper)
				}
			}
		})
	}
}
