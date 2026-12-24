package actions

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pip_exec writes one wrapper text for Python scripts and another for compiled
// binaries. Both add the old PATH only when it is set.
func TestPipExecWrappersAddPathOnlyWhenSet(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TSUKU_HOME", home)

	// A stand-in python3 whose "-m venv <dir>" creates a pip that does nothing,
	// one script and one file without a shebang.
	pythonBin := filepath.Join(home, "tools", "python-standalone-20250101", "bin")
	if err := os.MkdirAll(pythonBin, 0755); err != nil {
		t.Fatal(err)
	}
	python := `#!/bin/sh
mkdir -p "$3/bin"
printf '#!/bin/sh\n' > "$3/bin/pip"
printf '#!/usr/bin/python3\n' > "$3/bin/script"
printf 'compiled' > "$3/bin/binary"
chmod 755 "$3"/bin/*
`
	if err := os.WriteFile(filepath.Join(pythonBin, "python3"), []byte(python), 0755); err != nil {
		t.Fatal(err)
	}

	installDir := t.TempDir()
	err := (&PipExecAction{}).Execute(&ExecutionContext{
		Context:    context.Background(),
		InstallDir: installDir,
		WorkDir:    t.TempDir(),
		Version:    "1.0.0",
	}, map[string]interface{}{
		"package":             "example",
		"version":             "1.0.0",
		"executables":         []interface{}{"script", "binary"},
		"locked_requirements": "example==1.0.0 --hash=sha256:00\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	for exe, kind := range map[string]string{"script": "(Python script)", "binary": "(binary)"} {
		data, err := os.ReadFile(filepath.Join(installDir, "bin", exe))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), kind) {
			t.Errorf("%s: want the wrapper for a %s, got:\n%s", exe, kind, data)
		}
		if want := "\nexport PATH=\"$VENV_DIR/bin${PATH:+:$PATH}\"\n"; !strings.Contains(string(data), want) {
			t.Errorf("%s: wrapper has no line %s, got:\n%s", exe, want, data)
		}
	}
}
