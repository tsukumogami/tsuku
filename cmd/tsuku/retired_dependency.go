package main

import (
	"errors"
	"fmt"
	"runtime"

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
	opts               recipe.LoaderOptions
	goos, goarch, libc string

	// installed reports whether a dependency is there already. Such a one is
	// passed over, with all it needs: whether an install looks at its recipe
	// depends on more than can be told without installing.
	installed func(name string, r *recipe.Recipe) bool

	seen map[string]bool
}

// refuseRetiredDependency returns the refusal of the first retired recipe that
// r needs on the given platform, directly or through another dependency, and
// nil if there is none. It takes nothing as installed.
func refuseRetiredDependency(r *recipe.Recipe, opts recipe.LoaderOptions, goos, goarch, linuxFamily string) error {
	libc := ""
	if goos == "linux" && linuxFamily != "" {
		libc = platform.LibcForFamily(linuxFamily)
	} else if goos == "linux" {
		libc = platform.DetectLibc()
	}
	d := retiredDependencies{
		opts: opts, goos: goos, goarch: goarch, libc: libc, seen: map[string]bool{},
		installed: func(string, *recipe.Recipe) bool { return false },
	}
	return d.find(r)
}

// refuseMissingRetiredDependency is refuseRetiredDependency for a dry run on
// this machine: it looks only at dependencies that aren't installed here.
func refuseMissingRetiredDependency(r *recipe.Recipe) error {
	cfg, err := config.DefaultConfig()
	if err != nil {
		return err
	}
	mgr := install.New(cfg)
	state, err := mgr.GetState().Load()
	if err != nil {
		return err
	}
	d := retiredDependencies{
		goos: runtime.GOOS, goarch: runtime.GOARCH, seen: map[string]bool{},
		installed: func(name string, r *recipe.Recipe) bool {
			if r.IsLibrary() {
				return mgr.GetInstalledLibraryVersion(name) != ""
			}
			return len(state.Installed[name].Versions) > 0
		},
	}
	if d.goos == "linux" {
		d.libc = platform.DetectLibc()
	}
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
	if err != nil || d.installed(name, r) {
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

// dryRunExitCode is the exit code of "tsuku install --dry-run" for an error. A
// retired recipe ends it as it would end the install.
func dryRunExitCode(err error) int {
	var unsupported *recipe.UnsupportedPlatformError
	if errors.As(err, &unsupported) && unsupported.Retired {
		code, _ := classifyInstallError(err)
		return code
	}
	return ExitInstallFailed
}
