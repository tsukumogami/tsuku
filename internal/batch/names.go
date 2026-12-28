package batch

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// maxNameLength is npm's limit, the longest any of the registries allows for a
// name. Go module paths are the exception, see maxModuleLength.
const (
	maxNameLength   = 214
	maxModuleLength = 256
)

// generalName is the pattern for a registry without one of its own.
var generalName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+@-]*$`)

// namePatterns holds each registry's pattern for a package name. An npm name
// may have a scope, and a Homebrew name may have a tap ("user/repository/").
// The npm pattern wants a lowercase letter or a digit first; the npm builder
// wants the whole name in lowercase.
var namePatterns = map[string]*regexp.Regexp{
	"npm":       regexp.MustCompile(`^(@[a-z0-9][A-Za-z0-9_.-]*/)?[a-z0-9][A-Za-z0-9_.-]*$`),
	"crates.io": regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`),
	"rubygems":  regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`),
	"pypi":      regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]*[A-Za-z0-9])?$`),
	"homebrew":  regexp.MustCompile(`^([a-z0-9][a-z0-9_.-]*/[a-z0-9][a-z0-9_.-]*/)?[a-z0-9][a-z0-9_.+@-]*$`),
}

// locationPatterns holds the ecosystems whose sources name a place instead of
// a package: a repository on GitHub, or the path of a Go module. Like the Go
// builder, the Go pattern wants a host that starts with a letter, and a path.
var locationPatterns = map[string]*regexp.Regexp{
	"github": regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/\.?[A-Za-z0-9_][A-Za-z0-9._-]*$`),
	"go":     regexp.MustCompile(`^[A-Za-z][A-Za-z0-9.-]*(/[A-Za-z0-9_][A-Za-z0-9._~-]*)+$`),
}

// recipeFileName is the pattern for a recipe's file name without its ending.
// It's the same as NAME in .github/scripts/batch-import.py.
var recipeFileName = regexp.MustCompile(`^(?:[A-Za-z0-9][A-Za-z0-9._+@-]{0,127})$`)

// IsRecipeFileName reports whether a recipe of this name can have a file in
// the registry. A name with a slash can't, such as an npm name with a scope.
func IsRecipeFileName(name string) bool {
	return recipeFileName.MatchString(name) && !strings.Contains(name, "..")
}

// ecosystemPattern is the part of a source before the colon.
var ecosystemPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)

// CheckName reports whether name fits the registry's pattern. An ecosystem
// without a pattern of its own gets the general one.
func CheckName(ecosystem, name string) error {
	pattern, ok := namePatterns[normalizeEcosystem(ecosystem)]
	if !ok {
		pattern = generalName
	}
	return checkPattern(pattern, ecosystem, name, maxNameLength)
}

// CheckSource reports whether a source ("ecosystem:identifier") names a
// package that fits its registry's pattern, or a GitHub repository or Go
// module path of the expected form.
func CheckSource(source string) error {
	ecosystem, identifier, ok := strings.Cut(source, ":")
	if !ok || !ecosystemPattern.MatchString(ecosystem) {
		return fmt.Errorf("source %q doesn't start with an ecosystem", source)
	}
	if pattern, ok := locationPatterns[ecosystem]; ok {
		return checkPattern(pattern, ecosystem, identifier, maxModuleLength)
	}
	return CheckName(ecosystem, identifier)
}

func checkPattern(pattern *regexp.Regexp, ecosystem, name string, limit int) error {
	if len(name) > limit || strings.Contains(name, "..") || !pattern.MatchString(name) {
		return fmt.Errorf("%q doesn't fit the pattern for %q", name, ecosystem)
	}
	return nil
}

// CheckNames reports whether an entry's name and source fit. The name is the
// tool's and can come from another registry than the source, so it may fit any
// registry's pattern.
func (e *QueueEntry) CheckNames() error {
	if err := checkToolName(e.Name); err != nil {
		return err
	}
	return CheckSource(e.Source)
}

func checkToolName(name string) error {
	err := checkPattern(generalName, "any registry", name, maxNameLength)
	if err == nil {
		return nil
	}
	for ecosystem := range namePatterns {
		if CheckName(ecosystem, name) == nil {
			return nil
		}
	}
	return err
}

// PathInside joins dir and the parts and returns the path if it lies inside
// dir. It compares cleaned paths and doesn't resolve symlinks.
func PathInside(dir string, parts ...string) (string, error) {
	path := filepath.Join(append([]string{dir}, parts...)...)
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return "", fmt.Errorf("compare %q with %q: %w", path, dir, err)
	}
	if rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%q isn't inside %q", path, dir)
	}
	return path, nil
}
