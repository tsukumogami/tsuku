package main

import (
	"fmt"

	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// retiredDependencies looks for a retired recipe among the dependencies of a
// recipe. An install finds one while it installs the dependencies. This is for
// the commands that only make a plan, which holds no runtime dependencies.
//
// A recipe that can't be loaded is left to whoever needs it: this says nothing
// about it.
type retiredDependencies struct {
	opts               recipe.LoaderOptions
	goos, goarch, libc string

	seen map[string]bool
}

// refuseRetiredDependency returns the refusal of the first retired recipe that
// r names as a dependency on the given platform, directly or through another
// one, and nil if there is none. It takes nothing as installed.
func refuseRetiredDependency(r *recipe.Recipe, opts recipe.LoaderOptions, goos, goarch, linuxFamily string) error {
	libc := ""
	if goos == "linux" && linuxFamily != "" {
		libc = platform.LibcForFamily(linuxFamily)
	} else if goos == "linux" {
		libc = platform.DetectLibc()
	}
	d := retiredDependencies{opts: opts, goos: goos, goarch: goarch, libc: libc, seen: map[string]bool{}}
	return d.find(r)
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

func (d *retiredDependencies) check(name string, atRuntime bool) error {
	if d.seen[name] {
		return nil
	}
	r, err := loader.Get(name, d.opts)
	if err != nil {
		return nil
	}
	if err := r.RetiredError(); err != nil {
		return err
	}
	// An install skips a runtime dependency that leaves out the platform.
	if atRuntime && !r.SupportsPlatformWithLibc(d.goos, d.goarch, d.libc) {
		return nil
	}
	d.seen[name] = true
	return d.find(r)
}
