package actions

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// DesktopEntryAction makes a Linux GUI app show up in the desktop launcher. It
// writes a freedesktop.org desktop entry to
// $XDG_DATA_HOME/applications/tsuku-<tool>.desktop and copies the app's icon
// into the hicolor theme under $XDG_DATA_HOME/icons.
//
// The entry's Exec line points at $TSUKU_HOME/tools/current/<binary>, the link
// (or wrapper) the install manager maintains for the active version, so the
// entry keeps working across `tsuku update` and `tsuku activate` without being
// rewritten. That only works when exec is one of the binaries the recipe
// installs, which Execute checks when the recipe lists them.
//
// It is the Linux counterpart of app_bundle and is skipped everywhere else.
// Like app_bundle it runs in the install phase and reports what it wrote
// through ExecutionContext.DesktopFiles (the entry, then the icon), so the
// install records the two paths in state and `tsuku remove` deletes them.
type DesktopEntryAction struct{ BaseAction }

// IsDeterministic returns true: the files written depend only on the params,
// the installed files and the install location.
func (DesktopEntryAction) IsDeterministic() bool { return true }

// Name returns the action name.
func (a *DesktopEntryAction) Name() string { return "desktop_entry" }

// maxDesktopIconSize caps how much of an icon file is read. Launcher icons are
// a few hundred kilobytes at most; anything larger is not an icon.
const maxDesktopIconSize = 8 << 20

// hicolorPNGSizes are the fixed-size directories the hicolor theme's
// index.theme declares. An icon in any other size directory is never found by
// the launcher, so a PNG of another size is rejected rather than installed
// where nothing looks.
var hicolorPNGSizes = map[uint32]bool{
	16: true, 22: true, 24: true, 32: true, 36: true, 48: true, 64: true,
	72: true, 96: true, 128: true, 192: true, 256: true, 512: true,
}

var (
	// Registered and additional ("X-...") categories are ASCII words; ';'
	// separates them, so it can't appear in one.
	desktopCategoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	// The tool name becomes part of two file names and the Icon value.
	desktopToolNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)
	pngSignature           = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
)

// Preflight validates parameters without side effects.
func (a *DesktopEntryAction) Preflight(params map[string]interface{}) *PreflightResult {
	result := &PreflightResult{}

	if name, ok := GetString(params, "name"); !ok {
		result.AddError("desktop_entry action requires 'name' parameter")
	} else if err := checkDesktopText("name", name); err != nil {
		result.AddError(err.Error())
	}

	if _, present := params["comment"]; present {
		if comment, ok := GetString(params, "comment"); !ok {
			result.AddError("desktop_entry 'comment' must be a string")
		} else if err := checkDesktopText("comment", comment); err != nil {
			result.AddError(err.Error())
		}
	}

	if _, present := params["startup_wm_class"]; present {
		if class, ok := GetString(params, "startup_wm_class"); !ok {
			result.AddError("desktop_entry 'startup_wm_class' must be a string")
		} else if err := checkDesktopText("startup_wm_class", class); err != nil {
			result.AddError(err.Error())
		}
	}

	if execPath, ok := GetString(params, "exec"); !ok {
		result.AddError("desktop_entry action requires 'exec' parameter")
	} else if err := checkInstallRelPath("exec", execPath); err != nil {
		result.AddError(err.Error())
	}

	if icon, ok := GetString(params, "icon"); !ok {
		result.AddError("desktop_entry action requires 'icon' parameter")
	} else if err := checkInstallRelPath("icon", icon); err != nil {
		result.AddError(err.Error())
	} else if ext := strings.ToLower(filepath.Ext(icon)); ext != ".png" && ext != ".svg" {
		result.AddErrorf("desktop_entry 'icon' must be a .png or .svg file, got %q", icon)
	}

	if _, present := params["categories"]; !present {
		result.AddError("desktop_entry action requires 'categories' parameter")
	} else if categories, ok := GetStringSlice(params, "categories"); !ok || len(categories) == 0 {
		result.AddError("desktop_entry 'categories' must be a non-empty list of strings")
	} else {
		for _, c := range categories {
			if !desktopCategoryPattern.MatchString(c) {
				result.AddErrorf("desktop_entry category %q must contain only letters, digits, '-' and '_'", c)
			}
		}
	}

	return result
}

// Execute writes the desktop entry and icon.
//
// Parameters:
//   - name (required): Name shown in the launcher
//   - exec (required): Path of the app's binary, relative to the install directory
//   - icon (required): Path of a .png or .svg icon, relative to the install directory
//   - categories (required): Desktop menu categories (e.g., ["Development"])
//   - comment (optional): Tooltip text
//   - startup_wm_class (optional): The app window's WM_CLASS, written as
//     StartupWMClass so the dock groups the window with the launcher entry
func (a *DesktopEntryAction) Execute(ctx *ExecutionContext, params map[string]interface{}) error {
	reporter := ctx.GetReporter()
	if ctx.OS != "linux" {
		reporter.Log("   Skipping desktop_entry: Linux only")
		return nil
	}

	if result := a.Preflight(params); result.HasErrors() {
		return result.ToError()
	}
	name, _ := GetString(params, "name")
	comment, _ := GetString(params, "comment")
	startupWMClass, _ := GetString(params, "startup_wm_class")
	execRel, _ := GetString(params, "exec")
	iconRel, _ := GetString(params, "icon")
	categories, _ := GetStringSlice(params, "categories")
	execRel = filepath.Clean(execRel)
	iconRel = filepath.Clean(iconRel)

	toolName := ""
	if ctx.Recipe != nil {
		toolName = ctx.Recipe.Metadata.Name
	}
	if !desktopToolNamePattern.MatchString(toolName) {
		return fmt.Errorf("desktop_entry: unsupported tool name %q", toolName)
	}
	if ctx.InstallDir == "" || ctx.CurrentDir == "" {
		return fmt.Errorf("desktop_entry: InstallDir and CurrentDir must be set in the execution context")
	}

	// The Exec line names tools/current/<basename>, which only exists when the
	// install manager links exec there. It links exactly the recipe's binaries.
	// A plan-only install has no recipe steps to check against; there the
	// existence check below is all there is.
	if ctx.Recipe != nil {
		if binaries := ctx.Recipe.ExtractBinaries(); len(binaries) > 0 && !containsCleanPath(binaries, execRel) {
			return fmt.Errorf("desktop_entry: exec %q is not one of the recipe's binaries %v; the launcher runs it through $TSUKU_HOME/tools/current, which only links those", execRel, binaries)
		}
	}

	// Read through an os.Root so a symlink inside the install directory
	// can't point the action at a file outside it.
	root, err := os.OpenRoot(ctx.InstallDir)
	if err != nil {
		return fmt.Errorf("desktop_entry: open install directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	execInfo, err := root.Stat(execRel)
	if err != nil {
		return fmt.Errorf("desktop_entry: exec %q: %w", execRel, err)
	}
	if !execInfo.Mode().IsRegular() || execInfo.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("desktop_entry: exec %q is not an executable file", execRel)
	}

	iconData, err := readInstallFile(root, iconRel)
	if err != nil {
		return fmt.Errorf("desktop_entry: icon %q: %w", iconRel, err)
	}
	ext := strings.ToLower(filepath.Ext(iconRel))
	sizeDir, err := iconSizeDir(ext, iconData)
	if err != nil {
		return fmt.Errorf("desktop_entry: icon %q: %w", iconRel, err)
	}

	dataHome, err := xdgDataHome()
	if err != nil {
		return fmt.Errorf("desktop_entry: %w", err)
	}

	baseName := "tsuku-" + toolName
	appsDir := filepath.Join(dataHome, "applications")
	iconDir := filepath.Join(dataHome, "icons", "hicolor", sizeDir, "apps")
	entryPath := filepath.Join(appsDir, baseName+".desktop")
	iconPath := filepath.Join(iconDir, baseName+ext)

	content, err := renderDesktopEntry(desktopEntry{
		Name:           name,
		Comment:        comment,
		Exec:           filepath.Join(ctx.CurrentDir, filepath.Base(execRel)),
		Icon:           baseName,
		Categories:     categories,
		StartupWMClass: startupWMClass,
	})
	if err != nil {
		return fmt.Errorf("desktop_entry: %w", err)
	}

	if err := writeFileReplacing(iconPath, iconData); err != nil {
		return fmt.Errorf("desktop_entry: write icon: %w", err)
	}
	if err := writeFileReplacing(entryPath, content); err != nil {
		_ = os.Remove(iconPath)
		return fmt.Errorf("desktop_entry: write entry: %w", err)
	}
	reporter.Log("   Desktop entry: %s", entryPath)
	reporter.Log("   Icon: %s", iconPath)

	refreshIconTheme(ctx.Context, filepath.Join(dataHome, "icons", "hicolor"))
	refreshDesktopDatabase(ctx.Context, appsDir)

	ctx.DesktopFiles = []string{entryPath, iconPath}
	return nil
}

// desktopEntry holds the values written to a desktop entry file.
type desktopEntry struct {
	Name       string
	Comment    string
	Exec       string // absolute path of the program
	Icon       string // icon name, looked up in the icon theme
	Categories []string
	// StartupWMClass is the window class the app's windows carry; empty
	// leaves the key out.
	StartupWMClass string
}

// renderDesktopEntry formats e as a Desktop Entry Specification file. String
// values are escaped by the spec's rules; control characters, which the spec
// can't carry in a value, are refused.
func renderDesktopEntry(e desktopEntry) ([]byte, error) {
	for field, v := range map[string]string{"name": e.Name, "comment": e.Comment, "icon": e.Icon, "startup_wm_class": e.StartupWMClass} {
		if containsControl(v) {
			return nil, fmt.Errorf("%s contains a control character", field)
		}
	}
	execValue, err := quoteDesktopExec(e.Exec)
	if err != nil {
		return nil, err
	}

	var b bytes.Buffer
	b.WriteString("[Desktop Entry]\n")
	b.WriteString("Type=Application\n")
	b.WriteString("Version=1.5\n")
	b.WriteString("Name=" + escapeDesktopString(e.Name) + "\n")
	if e.Comment != "" {
		b.WriteString("Comment=" + escapeDesktopString(e.Comment) + "\n")
	}
	// TryExec hides the entry if the program is gone, e.g. when the tool was
	// removed by something other than tsuku remove.
	b.WriteString("TryExec=" + escapeDesktopString(e.Exec) + "\n")
	b.WriteString("Exec=" + execValue + "\n")
	b.WriteString("Icon=" + escapeDesktopString(e.Icon) + "\n")
	b.WriteString("Terminal=false\n")
	b.WriteString("Categories=")
	for _, c := range e.Categories {
		if !desktopCategoryPattern.MatchString(c) {
			return nil, fmt.Errorf("invalid category %q", c)
		}
		b.WriteString(c + ";")
	}
	b.WriteString("\n")
	if e.StartupWMClass != "" {
		b.WriteString("StartupWMClass=" + escapeDesktopString(e.StartupWMClass) + "\n")
	}
	return b.Bytes(), nil
}

// escapeDesktopString applies the spec's escaping for string values. Only the
// backslash needs it once control characters are excluded: \s, \n, \t and \r
// are the other escapes, and their characters never reach this point.
func escapeDesktopString(s string) string {
	return strings.ReplaceAll(s, `\`, `\\`)
}

// quoteDesktopExec turns a program path into an Exec value. The path is always
// double-quoted, with the four characters the spec reserves inside quotes
// backslash-escaped; '%' is doubled so it isn't read as a field code; and the
// result gets the string-value escaping, which readers undo first. So a
// literal backslash in the path ends up as four.
func quoteDesktopExec(path string) (string, error) {
	if path == "" || containsControl(path) || !utf8.ValidString(path) {
		return "", fmt.Errorf("unsupported program path %q", path)
	}
	quoted := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "`", "\\`", `$`, `\$`).Replace(path)
	quoted = `"` + quoted + `"`
	quoted = strings.ReplaceAll(quoted, "%", "%%")
	return escapeDesktopString(quoted), nil
}

// checkDesktopText validates a string value (Name, Comment, StartupWMClass).
func checkDesktopText(field, s string) error {
	switch {
	case s == "":
		return fmt.Errorf("desktop_entry '%s' must not be empty", field)
	case !utf8.ValidString(s):
		return fmt.Errorf("desktop_entry '%s' must be valid UTF-8", field)
	case containsControl(s):
		return fmt.Errorf("desktop_entry '%s' must not contain newlines or other control characters", field)
	case strings.TrimSpace(s) != s:
		return fmt.Errorf("desktop_entry '%s' must not start or end with whitespace", field)
	}
	return nil
}

// checkInstallRelPath validates a path that must stay inside the install
// directory: relative, without '..' components, naming something.
func checkInstallRelPath(field, p string) error {
	switch {
	case p == "":
		return fmt.Errorf("desktop_entry '%s' must not be empty", field)
	case containsControl(p):
		return fmt.Errorf("desktop_entry '%s' must not contain control characters", field)
	case filepath.IsAbs(p) || strings.HasPrefix(p, "/"):
		return fmt.Errorf("desktop_entry '%s' must be relative to the install directory, got absolute path %q", field, p)
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return fmt.Errorf("desktop_entry '%s' must not contain '..', got %q", field, p)
		}
	}
	if filepath.Clean(p) == "." {
		return fmt.Errorf("desktop_entry '%s' must name a file, got %q", field, p)
	}
	return nil
}

func containsControl(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func containsCleanPath(paths []string, want string) bool {
	for _, p := range paths {
		if filepath.Clean(p) == want {
			return true
		}
	}
	return false
}

// readInstallFile reads a regular file through root, refusing anything larger
// than maxDesktopIconSize.
func readInstallFile(root *os.Root, rel string) ([]byte, error) {
	f, err := root.Open(rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDesktopIconSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxDesktopIconSize {
		return nil, fmt.Errorf("larger than %d bytes", maxDesktopIconSize)
	}
	return data, nil
}

// iconSizeDir returns the hicolor directory an icon belongs in: "scalable"
// for SVG, "<n>x<n>" for a square PNG of a size the theme declares, with the
// size read from the PNG's IHDR chunk.
func iconSizeDir(ext string, data []byte) (string, error) {
	if ext == ".svg" {
		return "scalable", nil
	}
	// Signature (8), IHDR length (4), "IHDR" (4), width (4), height (4).
	if len(data) < 24 || !bytes.Equal(data[:8], pngSignature) || string(data[12:16]) != "IHDR" {
		return "", errors.New("not a PNG file")
	}
	width := binary.BigEndian.Uint32(data[16:20])
	height := binary.BigEndian.Uint32(data[20:24])
	if width != height {
		return "", fmt.Errorf("PNG is %dx%d; launcher icons must be square", width, height)
	}
	if !hicolorPNGSizes[width] {
		return "", fmt.Errorf("PNG is %dx%d; the hicolor theme only has sizes 16, 22, 24, 32, 36, 48, 64, 72, 96, 128, 192, 256 and 512", width, height)
	}
	return fmt.Sprintf("%dx%d", width, height), nil
}

// xdgDataHome returns $XDG_DATA_HOME, or ~/.local/share when it is unset,
// empty or relative, as the XDG Base Directory Specification says.
func xdgDataHome() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); dir != "" && filepath.IsAbs(dir) {
		return dir, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot find the home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share"), nil
}

// writeFileReplacing writes data to path with mode 0644 through a temporary
// file in the same directory, so a reader never sees a half-written file.
func writeFileReplacing(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tsuku-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// refreshIconTheme tells the desktop that an icon in the theme at themeDir
// changed. GTK and GNOME Shell keep the icons they have loaded until the theme
// folder's own mtime changes. Replacing an icon only changes its size
// folder's apps/ directory, so an update that keeps the icon's name and size
// would leave the old icon on screen until the next login; setting the theme
// folder's mtime makes them rescan it.
//
// When the folder already holds an icon-theme.cache, gtk-update-icon-cache
// rewrites it, so the cache is newer than the folder again and stays in use.
// The touch comes first for that reason. A folder without a cache doesn't get
// one: nothing else that installs icons there would keep it current.
//
// Both steps only speed up what the next login would do anyway, so a missing
// program or a failure is ignored.
func refreshIconTheme(parent context.Context, themeDir string) {
	now := time.Now()
	if err := os.Chtimes(themeDir, now, now); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(themeDir, "icon-theme.cache")); err != nil {
		return
	}
	// --ignore-theme-index: a user theme folder usually has no index.theme,
	// which the program otherwise requires.
	runDesktopTool(parent, "gtk-update-icon-cache", "--force", "--ignore-theme-index", "--quiet", themeDir)
}

// refreshDesktopDatabase runs update-desktop-database on dir when the program
// exists. It only refreshes a cache; launchers read the entry without it, so
// a missing program or a failure is ignored.
func refreshDesktopDatabase(parent context.Context, dir string) {
	runDesktopTool(parent, "update-desktop-database", dir)
}

// runDesktopTool runs a desktop cache tool from PATH with a short timeout. A
// missing program or a failure is ignored: callers use it only for caches the
// desktop rebuilds on its own.
func runDesktopTool(parent context.Context, name string, args ...string) {
	program, err := exec.LookPath(name)
	if err != nil {
		return
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, program, args...).Run()
}
