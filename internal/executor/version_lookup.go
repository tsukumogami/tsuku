package executor

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// DevVersion stands in for the version of a tool that has none: its recipe has
// no version source and doesn't use a version.
const DevVersion = "dev"

// ErrUnversioned is returned by ResolveVersion when DevVersion may stand in for
// the missing version. Any other error has to stop the install: a download or a
// package named after a version that was never looked up is the wrong one.
var ErrUnversioned = errors.New("the tool has no version")

// UnversionedNotice says that tool goes on with DevVersion.
func UnversionedNotice(tool string) string {
	return fmt.Sprintf("%s has no version, using '%s'", tool, DevVersion)
}

// versionLookup is a version that was looked up, and what was asked for.
type versionLookup struct {
	constraint string
	info       *version.VersionInfo
}

// lookUpVersion resolves constraint for the recipe. It remembers the answer, so
// that the plan is made for the version the install started with, and a second
// lookup can't fail or find another one.
//
// For pipx_install recipes, the executor first ensures python-standalone
// is installed (via the eval-deps callback set by SetEvalDepsCallback)
// and then probes its major.minor so PyPI's per-release requires_python
// filtering runs at the cache-key seam. See
// docs/designs/current/DESIGN-pipx-pypi-version-pinning.md.
func (e *Executor) lookUpVersion(ctx context.Context, resolver *version.Resolver, constraint string) (*version.VersionInfo, error) {
	if e.lookup != nil && e.lookup.constraint == constraint {
		return e.lookup.info, nil
	}

	pythonMajorMinor, err := e.resolvePipxPythonMajorMinor()
	if err != nil {
		return nil, err
	}

	provider, err := version.NewProviderFactory().ProviderFromRecipeForPipx(resolver, e.recipe, pythonMajorMinor)
	if err != nil {
		return nil, e.unversioned(constraint, err)
	}

	// Use boundary-aware resolution so that partial semver constraints
	// (e.g., "1.7", "2") match the highest version within that prefix
	// for providers that implement VersionLister.
	info, err := version.ResolveWithinBoundary(ctx, provider, constraint)
	if err != nil {
		return nil, err
	}
	if info.Version == "" {
		return nil, fmt.Errorf("%s gave no version", provider.SourceDescription())
	}

	e.lookup = &versionLookup{constraint: constraint, info: info}
	return info, nil
}

// unversioned turns the error for a missing version source into ErrUnversioned
// when the recipe can do without a version and nobody asked for one. "latest"
// names no version, and neither does DevVersion, which an update asks for when
// that is what is installed.
func (e *Executor) unversioned(constraint string, err error) error {
	if !errors.Is(err, version.ErrNoVersionSource) {
		return err
	}
	if constraint != "" && constraint != "latest" && constraint != DevVersion {
		return fmt.Errorf("can't look up version %s: %w", constraint, err)
	}
	if action := versionedStep(e.recipe); action != "" {
		return fmt.Errorf("the %s step needs a version: %w", action, err)
	}
	return fmt.Errorf("%w: %w", ErrUnversioned, err)
}

// versionedStep returns the action of the first step that has a version in one
// of its parameters, or "" when there's none. The verify section doesn't count,
// since it installs nothing.
func versionedStep(r *recipe.Recipe) string {
	for _, step := range r.Steps {
		if strings.Contains(fmt.Sprint(step.Params), "{version") {
			return step.Action
		}
	}
	return ""
}
