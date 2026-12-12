package install

import (
	"os"
	"path/filepath"
	"strings"
)

// Desktop files are the launcher entry and icon a desktop_entry step writes
// under $XDG_DATA_HOME. They live outside $TSUKU_HOME, so they are recorded as
// absolute paths in VersionState.DesktopFiles rather than as cleanup actions,
// the same way app_bundle records its ~/Applications symlink.
//
// Every version of a tool writes the same two paths (tsuku-<tool>.desktop and
// its icon), and the entry runs the tool through $TSUKU_HOME/tools/current, so
// it serves whichever version is active. Removing one version must therefore
// leave the files alone while another version still records them.

// desktopFilesOfOtherVersions returns the desktop files recorded by every
// version of the tool other than version.
func desktopFilesOfOtherVersions(toolState *ToolState, version string) map[string]bool {
	keep := make(map[string]bool)
	if toolState == nil {
		return keep
	}
	for v, vs := range toolState.Versions {
		if v == version {
			continue
		}
		for _, f := range vs.DesktopFiles {
			keep[f] = true
		}
	}
	return keep
}

// removeDesktopFiles deletes the recorded desktop files not in keep. A path
// that doesn't look like one desktop_entry writes is left alone: state.json is
// the only source of these paths, and deleting whatever it names would make a
// damaged state file able to remove arbitrary files.
func removeDesktopFiles(files []string, keep map[string]bool) {
	for _, f := range files {
		if keep[f] || !isDesktopFilePath(f) {
			continue
		}
		_ = os.Remove(f)
	}
}

// isDesktopFilePath reports whether path has the shape of a file
// desktop_entry writes: absolute, named tsuku-<tool>, ending in .desktop,
// .png or .svg.
func isDesktopFilePath(path string) bool {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return false
	}
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "tsuku-") {
		return false
	}
	switch filepath.Ext(base) {
	case ".desktop", ".png", ".svg":
		return true
	}
	return false
}
