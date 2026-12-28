package main

import (
	"fmt"
	"slices"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// retiredDependencies looks for a retired recipe among the dependencies of a
// recipe. An install finds one while it installs the dependencies. This is for
// the commands that install none: a dry run looks at no dependency, and a plan
// holds no runtime dependencies.
//
// It words an error as the install does, since the exit code depends on the
// words. A recipe that can't be loaded is left to whoever needs it: this says
// nothing about it.
type retiredDependencies struct {
	opts         recipe.LoaderOptions
	goos, goarch string

	// cfg is where the dependencies are installed. An install doesn't look at
	// the recipe of one it leaves as it is. Nil means nothing is installed.
	cfg *config.Config

	seen map[string]bool
}

// refuseRetiredDependency returns the refusal of the first retired recipe that
// r needs on the given platform, directly or through another dependency, and
// nil if there is none. It takes nothing as installed.
func refuseRetiredDependency(r *recipe.Recipe, opts recipe.LoaderOptions, goos, goarch string) error {
	d := retiredDependencies{opts: opts, goos: goos, goarch: goarch, seen: map[string]bool{}}
	return d.find(r)
}

// refuseRetiredDependencyHere is refuseRetiredDependency for an install on this
// machine, with what is installed here.
func refuseRetiredDependencyHere(r *recipe.Recipe) error {
	cfg, err := config.DefaultConfig()
	if err != nil {
		return err
	}
	target, err := platform.DetectTarget()
	if err != nil {
		return err
	}
	d := retiredDependencies{goos: target.OS(), goarch: target.Arch(), cfg: cfg, seen: map[string]bool{}}
	if err := d.find(r); err != nil {
		return err
	}
	// The plan holds the install-time dependencies, installed or not.
	return d.findInPlan(r, target, map[string]bool{})
}

func (d *retiredDependencies) find(r *recipe.Recipe) error {
	for _, name := range r.Metadata.Dependencies {
		if err := d.check(name, false); err != nil {
			return fmt.Errorf("failed to install dependency '%s': %w", name, err)
		}
	}
	if r.IsLibrary() {
		return nil // installLibrary leaves its runtime dependencies alone
	}
	for _, name := range r.Metadata.RuntimeDependencies {
		if err := d.check(name, true); err != nil {
			return fmt.Errorf("failed to install runtime dependency '%s': %w", name, err)
		}
	}
	return nil
}

func (d *retiredDependencies) check(name string, runtime bool) error {
	if d.seen[name] {
		return nil
	}
	r, err := loader.Get(name, d.opts)
	if err != nil {
		return nil
	}
	if !runtime && d.toolInstalled(name) {
		return nil
	}
	if err := r.RetiredError(); err != nil {
		return err
	}
	if runtime && !r.SupportsPlatform(d.goos, d.goarch) {
		return nil
	}
	d.seen[name] = true
	if d.leftAlone(name, r, runtime) {
		return nil
	}
	return d.find(r)
}

func (d *retiredDependencies) toolInstalled(name string) bool {
	if d.cfg == nil {
		return false
	}
	tools, err := install.New(d.cfg).List()
	return err == nil && slices.ContainsFunc(tools, func(t install.InstalledTool) bool { return t.Name == name })
}

// leftAlone reports whether an install uses what is there of a dependency that
// isn't retired: an installed library, or a hidden tool that it only shows.
func (d *retiredDependencies) leftAlone(name string, r *recipe.Recipe, runtime bool) bool {
	if d.cfg == nil {
		return false
	}
	if r.IsLibrary() {
		return install.New(d.cfg).GetInstalledLibraryVersion(name) != ""
	}
	hidden, err := install.IsHidden(d.cfg, name)
	return runtime && err == nil && hidden
}

// findInPlan looks where the plan generator does.
func (d *retiredDependencies) findInPlan(r *recipe.Recipe, target platform.Target, seen map[string]bool) error {
	for name := range actions.ResolveDependenciesForTarget(r, target.OS(), target).InstallTime {
		if seen[name] {
			continue
		}
		seen[name] = true
		dep, err := loader.Get(name, d.opts)
		if err != nil {
			continue
		}
		err = dep.RetiredError()
		if err == nil {
			err = d.findInPlan(dep, target, seen)
		}
		if err != nil {
			return fmt.Errorf("failed to generate plan for dependency %s: %w", name, err)
		}
	}
	return nil
}
