package actions

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

type packedFile struct{ name, content string }

func tarGz(t *testing.T, entries ...packedFile) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0755, Size: int64(len(e.content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func zipArchive(t *testing.T, entries ...packedFile) string {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

// newDirectoryInstall returns a context whose install directory is inside its
// work directory, as in a real install, with files written to the latter.
func newDirectoryInstall(t *testing.T, files ...packedFile) *ExecutionContext {
	t.Helper()
	workDir := t.TempDir()
	installDir := filepath.Join(workDir, ".install")
	if err := os.Mkdir(installDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(workDir, f.name), []byte(f.content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	return &ExecutionContext{
		Context:    context.Background(),
		WorkDir:    workDir,
		InstallDir: installDir,
		Version:    "1.0.0",
		OS:         "linux",
		Arch:       "amd64",
		Recipe:     &recipe.Recipe{Verify: &recipe.VerifySection{Command: "tool --version"}},
	}
}

func extractArchive(t *testing.T, ctx *ExecutionContext, params map[string]any) {
	t.Helper()
	if err := (&ExtractAction{}).Execute(ctx, params); err != nil {
		t.Fatalf("extract: %v", err)
	}
}

func installDirectory(t *testing.T, ctx *ExecutionContext, outputs ...any) []string {
	t.Helper()
	err := (&InstallBinariesAction{}).Execute(ctx, map[string]any{
		"outputs":      outputs,
		"install_mode": "directory",
	})
	if err != nil {
		t.Fatalf("install_binaries: %v", err)
	}
	return filesUnder(t, ctx.InstallDir)
}

func filesUnder(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files = append(files, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

func wantFiles(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("installed files = %v, want %v", got, want)
	}
}

func TestDirectoryInstall_LeavesOutExtractedArchive(t *testing.T) {
	t.Parallel()
	tool := packedFile{"bin/tool", "tool"}
	for format, content := range map[string]string{
		"tar.gz": tarGz(t, tool),
		"zip":    zipArchive(t, tool),
	} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			ctx := newDirectoryInstall(t, packedFile{"tool." + format, content})
			extractArchive(t, ctx, map[string]any{"archive": "tool." + format, "format": format})
			wantFiles(t, installDirectory(t, ctx, "bin/tool"), "bin/tool")

			// Later steps can still read it.
			if _, err := os.Stat(filepath.Join(ctx.WorkDir, "tool."+format)); err != nil {
				t.Errorf("the archive is gone from the work directory: %v", err)
			}
		})
	}
}

func TestDirectoryInstall_KeepsFilesThatWereNotExtracted(t *testing.T) {
	t.Parallel()
	ctx := newDirectoryInstall(t,
		packedFile{"tool.tar.gz", tarGz(t,
			packedFile{"bin/tool", "tool"},
			packedFile{"share/tool.tar.gz", "same name, another folder"},
			packedFile{"share/data.zip", "part of the tool"})},
		packedFile{"plugin.tar.gz", "downloaded and never extracted"})
	extractArchive(t, ctx, map[string]any{"archive": "tool.tar.gz", "format": "tar.gz"})
	wantFiles(t, installDirectory(t, ctx, "bin/tool"),
		"bin/tool", "share/tool.tar.gz", "share/data.zip", "plugin.tar.gz")
}

// A file the archive holds under the archive's own path replaces it. That file
// is content.
func TestDirectoryInstall_KeepsContentThatReplacedTheArchive(t *testing.T) {
	t.Parallel()
	ctx := newDirectoryInstall(t, packedFile{"data.tar.gz", tarGz(t,
		packedFile{"bin/tool", "tool"},
		packedFile{"data.tar.gz", "the tool's own data"})})
	extractArchive(t, ctx, map[string]any{"archive": "data.tar.gz", "format": "tar.gz"})
	wantFiles(t, installDirectory(t, ctx, "bin/tool"), "bin/tool", "data.tar.gz")
	got, err := os.ReadFile(filepath.Join(ctx.InstallDir, "data.tar.gz"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "the tool's own data" {
		t.Errorf("installed data.tar.gz = %q, want the extracted file", got)
	}
}

// A step can put content of the same size at the archive's path right after the
// extraction, before the file's modification time can show it.
func TestDirectoryInstall_KeepsContentOfTheSameSize(t *testing.T) {
	t.Parallel()
	ctx := newDirectoryInstall(t, packedFile{"data.tar.gz", tarGz(t, packedFile{"bin/tool", "tool"})})
	archive := filepath.Join(ctx.WorkDir, "data.tar.gz")
	info, err := os.Stat(archive)
	if err != nil {
		t.Fatal(err)
	}
	extractArchive(t, ctx, map[string]any{"archive": "data.tar.gz", "format": "tar.gz"})
	if err := os.WriteFile(archive, bytes.Repeat([]byte("x"), int(info.Size())), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(archive, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	wantFiles(t, installDirectory(t, ctx, "bin/tool"), "bin/tool", "data.tar.gz")
}

func TestDirectoryInstall_KeepsArchiveNamedInOutputs(t *testing.T) {
	t.Parallel()
	ctx := newDirectoryInstall(t, packedFile{"tool-1.0.0.zip", zipArchive(t, packedFile{"bin/tool", "tool"})})
	extractArchive(t, ctx, map[string]any{"archive": "tool-1.0.0.zip", "format": "zip"})
	wantFiles(t, installDirectory(t, ctx, "bin/tool", "tool-{version}.zip"), "bin/tool", "tool-1.0.0.zip")
}

// Each archive counts for itself, one that came out of another included, and
// only after its own extraction succeeded.
func TestDirectoryInstall_SeveralArchives(t *testing.T) {
	t.Parallel()
	inner := tarGz(t, packedFile{"lib/inner", "inner"})
	ctx := newDirectoryInstall(t,
		packedFile{"outer.tar.gz", tarGz(t,
			packedFile{"bin/tool", "tool"},
			packedFile{"inner.tar.gz", inner},
			packedFile{"untouched.tar.gz", inner})},
		packedFile{"broken.tar.gz", "not an archive"})
	extractArchive(t, ctx, map[string]any{"archive": "outer.tar.gz", "format": "tar.gz"})
	extractArchive(t, ctx, map[string]any{"archive": "inner.tar.gz", "format": "tar.gz"})
	if err := (&ExtractAction{}).Execute(ctx, map[string]any{"archive": "broken.tar.gz", "format": "tar.gz"}); err == nil {
		t.Fatal("extracting a broken archive succeeded")
	}
	wantFiles(t, installDirectory(t, ctx, "bin/tool"),
		"bin/tool", "lib/inner", "untouched.tar.gz", "broken.tar.gz")
}

// download_archive has a directory copy of its own, for plans that name it.
func TestDownloadArchive_ExtractedArchive(t *testing.T) {
	t.Parallel()
	const url = "https://example.invalid/tool.tar.gz"
	for name, tt := range map[string]struct {
		binaries []any
		want     []string
	}{
		"left out":          {[]any{"bin/tool"}, []string{"bin/tool"}},
		"named in binaries": {[]any{"bin/tool", "tool.tar.gz"}, []string{"bin/tool", "tool.tar.gz"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := filepath.Join(t.TempDir(), "tool.tar.gz")
			if err := os.WriteFile(src, []byte(tarGz(t, packedFile{"bin/tool", "tool"})), 0644); err != nil {
				t.Fatal(err)
			}
			ctx := newDirectoryInstall(t)
			ctx.DownloadCacheDir = filepath.Join(t.TempDir(), "downloads")
			if err := NewDownloadCache(ctx.DownloadCacheDir).Save(url, src, ""); err != nil {
				t.Fatal(err)
			}
			err := (&DownloadArchiveAction{}).Execute(ctx, map[string]any{
				"url":          url,
				"binaries":     tt.binaries,
				"install_mode": "directory",
			})
			if err != nil {
				t.Fatalf("download_archive: %v", err)
			}
			wantFiles(t, filesUnder(t, ctx.InstallDir), tt.want...)
		})
	}
}
