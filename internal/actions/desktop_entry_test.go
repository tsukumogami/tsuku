package actions

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

// pngHeader returns the first bytes of a PNG of the given size: enough for
// iconSizeDir, which reads only the signature and the IHDR chunk.
func pngHeader(width, height uint32) []byte {
	var b bytes.Buffer
	b.Write(pngSignature)
	_ = binary.Write(&b, binary.BigEndian, uint32(13))
	b.WriteString("IHDR")
	_ = binary.Write(&b, binary.BigEndian, width)
	_ = binary.Write(&b, binary.BigEndian, height)
	b.Write([]byte{8, 6, 0, 0, 0, 0, 0, 0, 0}) // depth, color type, ..., CRC
	return b.Bytes()
}

type desktopFixture struct {
	ctx        *ExecutionContext
	dataHome   string
	home       string
	installDir string
	currentDir string
	marker     string // written by the stand-in update-desktop-database
	// iconCacheMarker gets one line per run of the stand-in
	// gtk-update-icon-cache, holding its arguments.
	iconCacheMarker string
}

// newDesktopFixture lays out an installed "myapp" in a temp directory and
// points HOME, XDG_DATA_HOME and PATH at temp directories, so nothing outside
// the test's own directory is read or written.
func newDesktopFixture(t *testing.T) *desktopFixture {
	t.Helper()
	tmp := t.TempDir()
	f := &desktopFixture{
		dataHome:   filepath.Join(tmp, "data"),
		home:       filepath.Join(tmp, "home"),
		installDir: filepath.Join(tmp, "work", ".install"),
		currentDir: filepath.Join(tmp, "tsuku home", "tools", "current"),
		marker:     filepath.Join(tmp, "update-desktop-database.args"),
	}
	binDir := filepath.Join(tmp, "bin")
	for _, d := range []string{f.home, filepath.Join(f.installDir, "myapp"), binDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", f.home)
	t.Setenv("XDG_DATA_HOME", f.dataHome)
	t.Setenv("PATH", binDir)
	t.Setenv("DESKTOP_MARKER", f.marker)

	// A stand-in that records its argument and fails, to show the failure
	// is ignored.
	script := "#!/bin/sh\nprintf '%s' \"$1\" > \"$DESKTOP_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "update-desktop-database"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	// The same for gtk-update-icon-cache, appending one line per run.
	f.iconCacheMarker = filepath.Join(tmp, "gtk-update-icon-cache.args")
	t.Setenv("ICON_CACHE_MARKER", f.iconCacheMarker)
	script = "#!/bin/sh\necho \"$*\" >> \"$ICON_CACHE_MARKER\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(binDir, "gtk-update-icon-cache"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "myapp"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.png"), pngHeader(256, 256), 0o644); err != nil {
		t.Fatal(err)
	}

	f.ctx = &ExecutionContext{
		Context:    context.Background(),
		InstallDir: f.installDir,
		CurrentDir: f.currentDir,
		OS:         "linux",
		Arch:       "amd64",
		Version:    "1.2.3",
		Recipe: &recipe.Recipe{
			Metadata: recipe.MetadataSection{Name: "myapp"},
			Steps: []recipe.Step{{
				Action: "install_binaries",
				Params: map[string]interface{}{
					"install_mode": "directory",
					"outputs":      []interface{}{"myapp/myapp"},
				},
			}},
		},
	}
	return f
}

func desktopParams() map[string]interface{} {
	return map[string]interface{}{
		"name":       "My App",
		"comment":    "Does things",
		"exec":       "myapp/myapp",
		"icon":       "myapp/icon.png",
		"categories": []interface{}{"Development", "Utility"},
	}
}

func TestDesktopEntryAction_Registered(t *testing.T) {
	action := Get("desktop_entry")
	if action == nil {
		t.Fatal("desktop_entry action not registered")
	}
	if action.Name() != "desktop_entry" {
		t.Errorf("Name() = %q", action.Name())
	}
	if !action.IsDeterministic() {
		t.Error("IsDeterministic() should be true")
	}
	if got := DefaultPhase("desktop_entry"); got != "install" {
		t.Errorf("DefaultPhase = %q, want install", got)
	}
}

func TestDesktopEntryAction_Preflight(t *testing.T) {
	t.Parallel()
	with := func(key string, value interface{}) map[string]interface{} {
		p := desktopParams()
		if value == nil {
			delete(p, key)
		} else {
			p[key] = value
		}
		return p
	}
	tests := []struct {
		name    string
		params  map[string]interface{}
		wantErr string // substring of the one expected error; "" for none
	}{
		{"valid", desktopParams(), ""},
		{"valid without comment", with("comment", nil), ""},
		{"valid svg", with("icon", "share/icons/app.SVG"), ""},
		{"missing name", with("name", nil), "requires 'name'"},
		{"missing exec", with("exec", nil), "requires 'exec'"},
		{"missing icon", with("icon", nil), "requires 'icon'"},
		{"missing categories", with("categories", nil), "requires 'categories'"},
		{"absolute exec", with("exec", "/usr/bin/myapp"), "absolute path"},
		{"exec escapes", with("exec", "../myapp"), "'..'"},
		{"exec escapes midway", with("exec", "myapp/../../etc/passwd"), "'..'"},
		{"exec is dotdot", with("exec", ".."), "'..'"},
		{"exec is dot", with("exec", "./"), "must name a file"},
		{"absolute icon", with("icon", "/usr/share/icons/x.png"), "absolute path"},
		{"icon escapes", with("icon", "../../x.png"), "'..'"},
		{"icon wrong type", with("icon", "myapp/icon.jpg"), ".png or .svg"},
		{"name with newline", with("name", "My\nApp"), "control characters"},
		{"name injecting a key", with("name", "x\nExec=/bin/evil"), "control characters"},
		{"comment with carriage return", with("comment", "a\rb"), "control characters"},
		{"name with tab", with("name", "My\tApp"), "control characters"},
		{"name with leading space", with("name", " My App"), "whitespace"},
		{"empty name", with("name", ""), "must not be empty"},
		{"comment not a string", with("comment", 3), "must be a string"},
		{"category with separator", with("categories", []interface{}{"Dev;Utility"}), "category"},
		{"category with newline", with("categories", []interface{}{"Dev\n"}), "category"},
		{"empty categories", with("categories", []interface{}{}), "non-empty list"},
		{"categories not a list", with("categories", "Development"), "non-empty list"},
		{"valid startup_wm_class", with("startup_wm_class", "bunki"), ""},
		{"startup_wm_class not a string", with("startup_wm_class", 3), "'startup_wm_class' must be a string"},
		{"startup_wm_class empty", with("startup_wm_class", ""), "'startup_wm_class' must not be empty"},
		{"startup_wm_class with newline", with("startup_wm_class", "bunki\nExec=/bin/evil"), "'startup_wm_class' must not contain newlines"},
		{"startup_wm_class with escape", with("startup_wm_class", "bun\x1bki"), "'startup_wm_class' must not contain newlines or other control characters"},
	}
	action := &DesktopEntryAction{}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := action.Preflight(tt.params)
			if tt.wantErr == "" {
				if result.HasErrors() {
					t.Fatalf("unexpected errors: %v", result.Errors)
				}
				return
			}
			if len(result.Errors) != 1 || !strings.Contains(result.Errors[0], tt.wantErr) {
				t.Fatalf("errors = %v, want one containing %q", result.Errors, tt.wantErr)
			}
		})
	}

	// ValidateAction goes through the registry, as plan execution does.
	if r := ValidateAction("desktop_entry", with("exec", "/bin/sh")); !r.HasErrors() {
		t.Error("ValidateAction should reject an absolute exec")
	}
}

func TestDesktopEntryAction_ExecuteWritesEntryAndIcon(t *testing.T) {
	f := newDesktopFixture(t)

	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	entryPath := filepath.Join(f.dataHome, "applications", "tsuku-myapp.desktop")
	iconPath := filepath.Join(f.dataHome, "icons", "hicolor", "256x256", "apps", "tsuku-myapp.png")

	got, err := os.ReadFile(entryPath)
	if err != nil {
		t.Fatalf("entry not written: %v", err)
	}
	execPath := filepath.Join(f.currentDir, "myapp")
	want := "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Version=1.5\n" +
		"Name=My App\n" +
		"Comment=Does things\n" +
		"TryExec=" + execPath + "\n" +
		"Exec=\"" + execPath + "\"\n" +
		"Icon=tsuku-myapp\n" +
		"Terminal=false\n" +
		"Categories=Development;Utility;\n"
	if string(got) != want {
		t.Errorf("entry =\n%s\nwant\n%s", got, want)
	}

	icon, err := os.ReadFile(iconPath)
	if err != nil {
		t.Fatalf("icon not written: %v", err)
	}
	if !bytes.Equal(icon, pngHeader(256, 256)) {
		t.Error("icon content differs from the source")
	}
	for _, p := range []string{entryPath, iconPath} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o644 {
			t.Errorf("%s mode = %v, want 0644", p, info.Mode().Perm())
		}
	}

	if got := f.ctx.DesktopFiles; len(got) != 2 || got[0] != entryPath || got[1] != iconPath {
		t.Errorf("DesktopFiles = %v, want [%s %s]", got, entryPath, iconPath)
	}

	// update-desktop-database ran on the applications folder, and its
	// failure (the stand-in exits 1) didn't fail the step.
	args, err := os.ReadFile(f.marker)
	if err != nil {
		t.Fatalf("update-desktop-database was not run: %v", err)
	}
	if string(args) != filepath.Join(f.dataHome, "applications") {
		t.Errorf("update-desktop-database ran on %q", args)
	}

	// No temporary files left behind.
	entries, _ := os.ReadDir(filepath.Dir(entryPath))
	if len(entries) != 1 {
		t.Errorf("applications dir holds %d entries, want 1", len(entries))
	}
}

// TestDesktopEntryAction_RecipeValidationStartupWMClass runs a recipe through
// the same validation `tsuku validate` does, with the action registry plugged in.
func TestDesktopEntryAction_RecipeValidationStartupWMClass(t *testing.T) {
	t.Parallel()
	recipeWith := func(value string) []byte {
		return []byte(`[metadata]
name = "myapp"
description = "A GUI app"

[version]
source = "github_releases"
github_repo = "example/myapp"

[[steps]]
action = "download_archive"
url = "https://example.com/myapp-{version}-linux-x64.tar.gz"
install_mode = "directory"
binaries = ["myapp/myapp"]
when = { os = ["linux"] }

[[steps]]
action = "desktop_entry"
name = "My App"
exec = "myapp/myapp"
icon = "myapp/icon.png"
categories = ["Development"]
startup_wm_class = ` + value + `
when = { os = ["linux"] }

[verify]
command = "myapp --version"
`)
	}

	if result := recipe.ValidateBytes(recipeWith(`"myapp"`)); !result.Valid {
		t.Errorf("recipe with startup_wm_class should validate, got %v", result.Errors)
	}

	result := recipe.ValidateBytes(recipeWith(`3`))
	if result.Valid {
		t.Fatal("recipe with a non-string startup_wm_class should fail validation")
	}
	found := false
	for _, e := range result.Errors {
		if strings.Contains(e.String(), "startup_wm_class") {
			found = true
		}
	}
	if !found {
		t.Errorf("errors %v don't name startup_wm_class", result.Errors)
	}
}

func TestDesktopEntryAction_ExecuteWritesStartupWMClass(t *testing.T) {
	f := newDesktopFixture(t)
	params := desktopParams()
	params["startup_wm_class"] = "bunki"

	if err := (&DesktopEntryAction{}).Execute(f.ctx, params); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got, err := os.ReadFile(filepath.Join(f.dataHome, "applications", "tsuku-myapp.desktop"))
	if err != nil {
		t.Fatalf("entry not written: %v", err)
	}
	group := ""
	count := 0
	for _, line := range strings.Split(string(got), "\n") {
		if strings.HasPrefix(line, "[") {
			group = line
			continue
		}
		if strings.HasPrefix(line, "StartupWMClass") {
			if line != "StartupWMClass=bunki" {
				t.Errorf("unexpected line %q", line)
			}
			if group != "[Desktop Entry]" {
				t.Errorf("StartupWMClass is in group %q, want [Desktop Entry]", group)
			}
			count++
		}
	}
	if count != 1 {
		t.Errorf("entry has %d StartupWMClass lines, want 1:\n%s", count, got)
	}
}

func TestDesktopEntryAction_ExecuteWithoutUpdateDesktopDatabase(t *testing.T) {
	f := newDesktopFixture(t)
	t.Setenv("PATH", t.TempDir()) // nothing on it

	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.dataHome, "applications", "tsuku-myapp.desktop")); err != nil {
		t.Errorf("entry not written: %v", err)
	}
}

// TestDesktopEntryAction_UpdateTouchesIconTheme is the update path of
// tsukumogami/bunki#120: a second install with a new icon of the same size
// replaces a file inside hicolor/<size>/apps, which changes only that folder's
// mtime. The desktop rescans the theme when the hicolor folder's own mtime
// changes, so the step has to move it or the old icon stays on screen.
func TestDesktopEntryAction_UpdateTouchesIconTheme(t *testing.T) {
	f := newDesktopFixture(t)
	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("install: Execute() error = %v", err)
	}
	themeDir := filepath.Join(f.dataHome, "icons", "hicolor")
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(themeDir, old, old); err != nil {
		t.Fatal(err)
	}

	// The new release ships a different icon of the same size.
	newIcon := append(pngHeader(256, 256), []byte("new release")...)
	if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.png"), newIcon, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("update: Execute() error = %v", err)
	}

	got, err := os.ReadFile(filepath.Join(themeDir, "256x256", "apps", "tsuku-myapp.png"))
	if err != nil || !bytes.Equal(got, newIcon) {
		t.Fatalf("update did not write the new icon (err %v)", err)
	}
	info, err := os.Stat(themeDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().After(old) {
		t.Errorf("no touch of the hicolor folder's mtime after the update: still %v", info.ModTime())
	}
}

// TestDesktopEntryAction_IconCacheRefresh covers gtk-update-icon-cache: with
// an icon-theme.cache in the user hicolor folder it is rewritten on install
// and again on update, after the touch; without one, none is created.
func TestDesktopEntryAction_IconCacheRefresh(t *testing.T) {
	t.Run("existing cache", func(t *testing.T) {
		f := newDesktopFixture(t)
		themeDir := filepath.Join(f.dataHome, "icons", "hicolor")
		if err := os.MkdirAll(themeDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(themeDir, "icon-theme.cache"), []byte("cache"), 0o644); err != nil {
			t.Fatal(err)
		}
		want := "--force --ignore-theme-index --quiet " + themeDir + "\n"

		// Install, then update; the stand-in exits 1 and neither fails.
		for i, step := range []string{"install", "update"} {
			if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
				t.Fatalf("%s: Execute() error = %v", step, err)
			}
			got, err := os.ReadFile(f.iconCacheMarker)
			if err != nil {
				t.Fatalf("%s: gtk-update-icon-cache was not run: %v", step, err)
			}
			if string(got) != strings.Repeat(want, i+1) {
				t.Errorf("%s: gtk-update-icon-cache runs =\n%s\nwant %d of\n%s", step, got, i+1, want)
			}
		}
	})

	t.Run("no cache", func(t *testing.T) {
		f := newDesktopFixture(t)
		if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
		if _, err := os.Stat(f.iconCacheMarker); !os.IsNotExist(err) {
			t.Errorf("gtk-update-icon-cache ran with no cache in the folder (stat err %v)", err)
		}
	})
}

// TestDesktopEntryAction_WithoutDesktopTools: with neither
// gtk-update-icon-cache nor update-desktop-database on PATH, an update still
// succeeds, writes the new icon and touches the theme folder.
func TestDesktopEntryAction_WithoutDesktopTools(t *testing.T) {
	f := newDesktopFixture(t)
	t.Setenv("PATH", t.TempDir()) // nothing on it
	themeDir := filepath.Join(f.dataHome, "icons", "hicolor")
	if err := os.MkdirAll(themeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(themeDir, "icon-theme.cache"), []byte("cache"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("install: Execute() error = %v", err)
	}
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(themeDir, old, old); err != nil {
		t.Fatal(err)
	}
	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("update: Execute() error = %v", err)
	}
	info, err := os.Stat(themeDir)
	if err != nil {
		t.Fatal(err)
	}
	if !info.ModTime().After(old) {
		t.Errorf("theme folder mtime not moved without the tools: %v", info.ModTime())
	}
	if _, err := os.Stat(f.iconCacheMarker); !os.IsNotExist(err) {
		t.Errorf("a stand-in ran though PATH is empty (stat err %v)", err)
	}
}

func TestDesktopEntryAction_ExecuteSVGGoesToScalable(t *testing.T) {
	f := newDesktopFixture(t)
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
	if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.svg"), svg, 0o644); err != nil {
		t.Fatal(err)
	}
	params := desktopParams()
	params["icon"] = "myapp/icon.svg"

	if err := (&DesktopEntryAction{}).Execute(f.ctx, params); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	want := filepath.Join(f.dataHome, "icons", "hicolor", "scalable", "apps", "tsuku-myapp.svg")
	if len(f.ctx.DesktopFiles) != 2 || f.ctx.DesktopFiles[1] != want {
		t.Errorf("DesktopFiles = %v, want icon %q", f.ctx.DesktopFiles, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Error(err)
	}
}

func TestDesktopEntryAction_ExecuteDefaultsToLocalShare(t *testing.T) {
	for _, value := range []string{"", "relative/data"} {
		t.Run("XDG_DATA_HOME="+value, func(t *testing.T) {
			f := newDesktopFixture(t)
			t.Setenv("XDG_DATA_HOME", value)

			if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			want := filepath.Join(f.home, ".local", "share", "applications", "tsuku-myapp.desktop")
			if len(f.ctx.DesktopFiles) != 2 || f.ctx.DesktopFiles[0] != want {
				t.Errorf("DesktopFiles = %v, want entry %q", f.ctx.DesktopFiles, want)
			}
		})
	}
}

func TestDesktopEntryAction_ExecuteSkippedOffLinux(t *testing.T) {
	f := newDesktopFixture(t)
	f.ctx.OS = "darwin"

	if err := (&DesktopEntryAction{}).Execute(f.ctx, desktopParams()); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if f.ctx.DesktopFiles != nil {
		t.Errorf("DesktopFiles = %v, want nil", f.ctx.DesktopFiles)
	}
	if _, err := os.Stat(f.dataHome); !os.IsNotExist(err) {
		t.Errorf("data home was touched on darwin: %v", err)
	}
	if _, err := os.Stat(f.marker); !os.IsNotExist(err) {
		t.Error("update-desktop-database ran on darwin")
	}
}

func TestDesktopEntryAction_ExecuteRejects(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, f *desktopFixture, params map[string]interface{})
		wantErr string
	}{
		{
			name: "exec escaping the install dir",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				params["exec"] = "../outside"
			},
			wantErr: "'..'",
		},
		{
			name: "absolute icon",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				params["icon"] = filepath.Join(f.installDir, "myapp", "icon.png")
			},
			wantErr: "absolute path",
		},
		{
			name: "icon symlink pointing outside the install dir",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				outside := filepath.Join(filepath.Dir(f.dataHome), "secret.png")
				if err := os.WriteFile(outside, pngHeader(64, 64), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(outside, filepath.Join(f.installDir, "myapp", "link.png")); err != nil {
					t.Fatal(err)
				}
				params["icon"] = "myapp/link.png"
			},
			wantErr: "icon",
		},
		{
			name: "exec not among the recipe's binaries",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "helper"), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
				params["exec"] = "myapp/helper"
			},
			wantErr: "not one of the recipe's binaries",
		},
		{
			name: "exec missing",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.Remove(filepath.Join(f.installDir, "myapp", "myapp")); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "exec",
		},
		{
			name: "exec not executable",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.Chmod(filepath.Join(f.installDir, "myapp", "myapp"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "not an executable file",
		},
		{
			name: "PNG of a size the theme lacks",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.png"), pngHeader(1024, 1024), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "hicolor theme only has sizes",
		},
		{
			name: "non-square PNG",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.png"), pngHeader(256, 128), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "must be square",
		},
		{
			name: "icon that isn't a PNG",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				if err := os.WriteFile(filepath.Join(f.installDir, "myapp", "icon.png"), []byte("GIF89a"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: "not a PNG file",
		},
		{
			name: "name with a newline",
			setup: func(t *testing.T, f *desktopFixture, params map[string]interface{}) {
				params["name"] = "App\nExec=/bin/evil"
			},
			wantErr: "control characters",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newDesktopFixture(t)
			params := desktopParams()
			tt.setup(t, f, params)

			err := (&DesktopEntryAction{}).Execute(f.ctx, params)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Execute() error = %v, want one containing %q", err, tt.wantErr)
			}
			if f.ctx.DesktopFiles != nil {
				t.Error("DesktopFiles set after a failure")
			}
			if _, err := os.Stat(f.dataHome); !os.IsNotExist(err) {
				t.Errorf("files written under the data home after a failure: %v", err)
			}
		})
	}
}

func TestRenderDesktopEntry_Escaping(t *testing.T) {
	t.Parallel()
	got, err := renderDesktopEntry(desktopEntry{
		Name:       `Back\slash`,
		Exec:       `/home/a b/"q"/$x/` + "`c`" + `/100%/d\e/app`,
		Icon:       "tsuku-app",
		Categories: []string{"Development"},
	})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(got), "\n")
	wantLines := map[string]bool{
		`Name=Back\\slash`: true,
		`TryExec=/home/a b/"q"/$x/` + "`c`" + `/100%/d\\e/app`: true,
		// Quote-level escapes (\" \$ \` \\), then %% for '%', then the
		// string-level doubling of every backslash.
		`Exec="/home/a b/\\"q\\"/\\$x/\\` + "`c\\\\`" + `/100%%/d\\\\e/app"`: true,
	}
	for line := range wantLines {
		found := false
		for _, l := range lines {
			if l == line {
				found = true
			}
		}
		if !found {
			t.Errorf("missing line %s in\n%s", line, got)
		}
	}
	if strings.Contains(string(got), "Comment=") {
		t.Error("empty comment should be omitted")
	}
	if strings.Contains(string(got), "StartupWMClass") {
		t.Error("empty StartupWMClass should be omitted")
	}

	got, err = renderDesktopEntry(desktopEntry{
		Name:           "App",
		Exec:           "/x",
		Icon:           "i",
		Categories:     []string{"A"},
		StartupWMClass: `a\b`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "\n"+`StartupWMClass=a\\b`+"\n") {
		t.Errorf("StartupWMClass not escaped:\n%s", got)
	}

	for _, bad := range []desktopEntry{
		{Name: "a", Exec: "/x", Icon: "i", Categories: []string{"A"}, StartupWMClass: "a\nb"},
		{Name: "a", Exec: "/x", Icon: "i", Categories: []string{"A"}, StartupWMClass: "a\x00b"},
		{Name: "a\nb", Exec: "/x", Icon: "i", Categories: []string{"A"}},
		{Name: "a", Exec: "/x\n", Icon: "i", Categories: []string{"A"}},
		{Name: "a", Exec: "/x", Icon: "i", Categories: []string{"A;B"}},
	} {
		if _, err := renderDesktopEntry(bad); err == nil {
			t.Errorf("renderDesktopEntry(%+v) should fail", bad)
		}
	}
}
