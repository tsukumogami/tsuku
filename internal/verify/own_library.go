package verify

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/realpath"
)

// systemSwiftDir holds macOS's own Swift libraries.
const systemSwiftDir = "/usr/lib/swift"

// libraryFinder looks for the libraries of one program or library file where the
// dynamic linker would look: along the file's own run path.
type libraryFinder struct {
	file      string   // the file, with symlinks resolved
	rpaths    []string // its run path, in order
	machO     bool
	tsukuHome string
}

// find returns the first file for dep that the dynamic linker would take, with
// symlinks resolved. It returns "" if there is none, and also if the linker would
// stop at a file that isn't a library. A file for another architecture is passed
// over, as the linker does.
func (f libraryFinder) find(dep string) string {
	for _, candidate := range f.candidates(dep) {
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		if info, err := os.Stat(resolved); err != nil || info.IsDir() {
			continue
		}
		_, err = ValidateHeader(resolved)
		if err == nil {
			return resolved
		}
		var verr *ValidationError
		if !errors.As(err, &verr) || verr.Category != ErrWrongArch {
			return ""
		}
	}
	return ""
}

// candidates lists the places where dep can be, in order. A name that begins with
// @rpath is looked up along the run path, and in an ELF file so is one without a
// slash. Any other name is the place itself.
func (f libraryFinder) candidates(dep string) []string {
	name, onRunPath := strings.CutPrefix(dep, "@rpath/")
	if !onRunPath && (f.machO || strings.Contains(dep, "/")) {
		if place := f.expand(dep); filepath.IsAbs(place) {
			return []string{place}
		}
		return nil
	}
	var places []string
	for _, entry := range f.rpaths {
		// A relative entry counts from the current directory, so it doesn't say
		// where the library is.
		if dir := f.expand(entry); filepath.IsAbs(dir) {
			places = append(places, filepath.Join(dir, name))
		}
	}
	return places
}

// expand puts the file's folder in place of the variable that path begins with.
// The file counts as the main program, so @executable_path means the same folder.
func (f libraryFinder) expand(path string) string {
	for _, variable := range []string{"$ORIGIN", "${ORIGIN}", "@loader_path", "@executable_path"} {
		if rest, ok := strings.CutPrefix(path, variable); ok && (rest == "" || rest[0] == '/') {
			return filepath.Dir(f.file) + rest
		}
	}
	return path
}

// isOwn reports whether library, a path from find, lies in the folder of the tool
// that the file belongs to, $TSUKU_HOME/tools/<name>-<version>.
func (f libraryFinder) isOwn(library string) bool {
	tools, err := realpath.Resolve(filepath.Join(f.tsukuHome, "tools"))
	if err != nil || !realpath.Within(f.file, tools) {
		return false
	}
	inTools, err := filepath.Rel(tools, f.file)
	if err != nil {
		return false
	}
	tool, _, inFolder := strings.Cut(filepath.ToSlash(inTools), "/")
	return inFolder && realpath.Within(library, filepath.Join(tools, tool))
}

// recordedLibrary returns the name and version of the installed library whose
// folder holds library, a path from find.
func (f libraryFinder) recordedLibrary(library string, state *install.State) (name, version string, found bool) {
	if state == nil {
		return "", "", false
	}
	for name, versions := range state.Libs {
		for version := range versions {
			dir, err := realpath.Resolve(filepath.Join(f.tsukuHome, "libs", name+"-"+version))
			if err == nil && realpath.Within(library, dir) {
				return name, version, true
			}
		}
	}
	return "", "", false
}

// inMacOS reports whether the run path leads to one of macOS's own libraries for
// dep. They live in the dyld shared cache, so none of them is on disk. Only known
// library names count, and everything in the system's framework folders.
func (f libraryFinder) inMacOS(dep string) bool {
	for _, candidate := range f.candidates(dep) {
		if filepath.Dir(candidate) == systemSwiftDir && strings.HasPrefix(filepath.Base(candidate), "libswift") {
			return true
		}
		for _, known := range DefaultRegistry.darwinSonamePatterns {
			if strings.HasPrefix(candidate, known) {
				return true
			}
		}
	}
	return false
}

// validateMachOReference checks a library that a macOS program names relative to
// itself or to its run path. Such a name says nothing about where the library
// comes from, so the library has to be found.
func (f libraryFinder) validateMachOReference(dep string, state *install.State) DepResult {
	result := DepResult{Soname: dep, Status: ValidationPass}
	library := f.find(dep)
	name, version, recorded := f.recordedLibrary(library, state)
	switch {
	case library != "" && recorded:
		result.Category, result.Recipe, result.Version = DepTsukuManaged, name, version
		result.ResolvedPath = library
	case library == "" && f.inMacOS(dep):
		result.Category = DepPureSystem
	case library == "":
		result.Category, result.Status = DepUnknown, ValidationFail
		result.Error = "no usable library where the program looks for it"
	default:
		result.Category, result.Status = DepUnknown, ValidationFail
		result.ResolvedPath = library
		result.Error = "found at " + library + ", which belongs neither to the tool nor to an installed library"
	}
	return result
}
