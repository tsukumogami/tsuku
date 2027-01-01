package actions

import (
	"debug/elf"
	"debug/macho"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tsukumogami/tsuku/internal/verify"
)

// MissingRunPaths returns the libraries in names that a file under dir, an
// installed tool or library, is linked to but doesn't find through its run
// paths or beside itself. A name that isn't installed in libsDir ($TSUKU_HOME/libs) is left out,
// since installing dir again wouldn't link it either.
func MissingRunPaths(dir, libsDir string, names []string) []string {
	providers := make(map[string][]string) // file name to the libraries that have it
	for _, name := range names {
		versions, err := installedLibraryVersions(libsDir, name)
		if err != nil {
			continue
		}
		for _, v := range versions {
			entries, _ := os.ReadDir(filepath.Join(libsDir, name+"-"+v, "lib"))
			for _, entry := range entries {
				providers[entry.Name()] = append(providers[entry.Name()], name)
			}
		}
	}
	if len(providers) == 0 {
		return nil
	}

	found := make(map[string]bool)
	for _, sub := range []string{"lib", "bin"} {
		_ = filepath.WalkDir(filepath.Join(dir, sub), func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return nil
			}
			for _, file := range neededThroughRunPaths(path) {
				if len(providers[file]) == 0 || foundThroughRunPaths(path, file) {
					continue
				}
				for _, name := range providers[file] {
					found[name] = true
				}
			}
			return nil
		})
	}

	var missing []string
	for _, name := range names {
		if found[name] {
			missing = append(missing, name)
			delete(found, name)
		}
	}
	return missing
}

// neededThroughRunPaths returns the names of the shared libraries path is
// linked to and looks up through its run paths. It is empty for a file that
// isn't an ELF or Mach-O binary.
func neededThroughRunPaths(path string) []string {
	if f, err := elf.Open(path); err == nil {
		defer func() { _ = f.Close() }()
		needed, _ := f.ImportedLibraries()
		return needed
	}
	f, err := macho.Open(path)
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()
	imported, _ := f.ImportedLibraries()
	var needed []string
	for _, lib := range imported {
		if name, ok := strings.CutPrefix(lib, "@rpath/"); ok {
			needed = append(needed, name)
		}
	}
	return needed
}

// foundThroughRunPaths reports whether one of path's run paths holds file. Run
// paths that can't be read count as found, so that nobody is sent to repair
// something that isn't known to be broken.
func foundThroughRunPaths(path, file string) bool {
	rpaths, err := verify.ExtractRpaths(path)
	if err != nil {
		return true
	}
	here := filepath.Dir(path)
	for _, rp := range append(rpaths, here) {
		for _, anchor := range []string{"$ORIGIN", "${ORIGIN}", "@loader_path"} {
			if rest, ok := strings.CutPrefix(rp, anchor); ok {
				rp = here + rest
				break
			}
		}
		if _, err := os.Stat(filepath.Join(rp, file)); err == nil {
			return true
		}
	}
	return false
}
