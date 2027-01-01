package executor

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// NameSharedDependencies fills in SharedDependencies in a plan that an older
// tsuku made and stored. It loads the recipes of the plan's dependencies and
// downloads nothing else.
func NameSharedDependencies(ctx context.Context, plan *InstallationPlan, loader actions.RecipeLoader, requireEmbedded bool) error {
	if loader == nil {
		return nil
	}
	return nameSharedDependencies(ctx, plan.Tool, plan.Dependencies, PlanConfig{
		OS:              plan.Platform.OS,
		Arch:            plan.Platform.Arch,
		LinuxFamily:     plan.Platform.LinuxFamily,
		RecipeLoader:    loader,
		RequireEmbedded: requireEmbedded,
	})
}

// nameSharedDependencies sets SharedDependencies in deps, the dependency plans
// of root. A plan holds each dependency once, so an entry that needs one that
// was already there doesn't have it below itself.
func nameSharedDependencies(ctx context.Context, root string, deps []DependencyPlan, cfg PlanConfig) error {
	target := planTarget(cfg)
	versions := make(map[string]string)
	walkDependencies(deps, func(dep *DependencyPlan) { versions[dep.Tool] = dep.Version })

	needs := make(map[string][]string) // install-time dependencies by recipe
	needsOf := func(name string) ([]string, error) {
		if names, ok := needs[name]; ok {
			return names, nil
		}
		r, err := cfg.RecipeLoader.GetWithContext(ctx, name, recipe.LoaderOptions{RequireEmbedded: cfg.RequireEmbedded})
		if err != nil {
			return nil, &actions.DependencyRecipeError{Name: name, Err: err}
		}
		names := slices.Collect(maps.Keys(actions.ResolveDependenciesForTarget(r, target.OS(), target).InstallTime))
		needs[name] = names
		return names, nil
	}

	// above holds the entries that the current one is below. They're installed
	// after it, so a dependency that leads back to one of them is left out.
	above := map[string]bool{root: true}
	var visit func(deps []DependencyPlan) error
	visit = func(deps []DependencyPlan) error {
		for i := range deps {
			dep := &deps[i]
			above[dep.Tool] = true
			if err := visit(dep.Dependencies); err != nil {
				return err
			}

			below := make(map[string]bool)
			walkDependencies(dep.Dependencies, func(d *DependencyPlan) { below[d.Tool] = true })
			shared := make(map[string]string)
			reached := make(map[string]bool)
			var reach func(name string) error
			reach = func(name string) error {
				names, err := needsOf(name)
				if err != nil {
					return err
				}
				for _, n := range names {
					version, planned := versions[n]
					if !planned || above[n] || reached[n] {
						continue
					}
					reached[n] = true
					if !below[n] {
						shared[n] = version
					}
					if err := reach(n); err != nil {
						return err
					}
				}
				return nil
			}
			if err := reach(dep.Tool); err != nil {
				return err
			}
			if len(shared) > 0 {
				dep.SharedDependencies = shared
			}
			delete(above, dep.Tool)
		}
		return nil
	}
	return visit(deps)
}

// walkDependencies calls f for every entry in deps, children first.
func walkDependencies(deps []DependencyPlan, f func(*DependencyPlan)) {
	for i := range deps {
		walkDependencies(deps[i].Dependencies, f)
		f(&deps[i])
	}
}

// InstallOrder returns every entry in deps in the order to install them: what
// an entry needs at install time comes before it, whether it's below it or
// elsewhere in the plan. So do the libraries it needs at run time, since it is
// linked only to those already installed, unless they need the entry
// themselves.
func InstallOrder(deps []DependencyPlan) []*DependencyPlan {
	byName := make(map[string]*DependencyPlan)
	byVersion := make(map[string]*DependencyPlan)
	walkDependencies(deps, func(dep *DependencyPlan) {
		if byName[dep.Tool] == nil {
			byName[dep.Tool] = dep
		}
		if key := dep.Tool + "@" + dep.Version; byVersion[key] == nil {
			byVersion[key] = dep
		}
	})

	var order []*DependencyPlan
	started := make(map[*DependencyPlan]bool)
	done := make(map[*DependencyPlan]bool)

	// waitsFor reports whether dep is, or needs, an entry that has been
	// started but isn't done.
	var waitsFor func(dep *DependencyPlan, seen map[*DependencyPlan]bool) bool
	waitsFor = func(dep *DependencyPlan, seen map[*DependencyPlan]bool) bool {
		if done[dep] || seen[dep] {
			return false
		}
		if started[dep] {
			return true
		}
		seen[dep] = true
		for i := range dep.Dependencies {
			if waitsFor(&dep.Dependencies[i], seen) {
				return true
			}
		}
		for name, version := range dep.SharedDependencies {
			if s := byVersion[name+"@"+version]; s != nil && waitsFor(s, seen) {
				return true
			}
		}
		return false
	}

	var add func(dep *DependencyPlan)
	add = func(dep *DependencyPlan) {
		if started[dep] {
			return
		}
		started[dep] = true
		for _, name := range slices.Sorted(maps.Keys(dep.SharedDependencies)) {
			if s := byVersion[name+"@"+dep.SharedDependencies[name]]; s != nil {
				add(s)
			}
		}
		for i := range dep.Dependencies {
			add(&dep.Dependencies[i])
		}
		for _, name := range dep.RuntimeDependencies {
			lib := byName[name]
			if lib != nil && lib.RecipeType == "library" && !waitsFor(lib, make(map[*DependencyPlan]bool)) {
				add(lib)
			}
		}
		done[dep] = true
		order = append(order, dep)
	}
	for i := range deps {
		add(&deps[i])
	}
	return order
}

// sharedLibraries returns the libraries among shared, the SharedDependencies
// of tool. All of shared has to be installed by now: a run path to a library
// that isn't there would go nowhere, and nobody would see it.
func (e *Executor) sharedLibraries(tool string, shared map[string]string) (map[string]string, error) {
	libraries := make(map[string]string)
	for _, name := range slices.Sorted(maps.Keys(shared)) {
		dir := name + "-" + shared[name]
		if _, err := os.Stat(filepath.Join(filepath.Dir(e.toolsDir), "libs", dir)); err == nil {
			libraries[name] = shared[name]
			continue
		}
		if _, err := os.Stat(filepath.Join(e.toolsDir, dir)); err != nil {
			return nil, fmt.Errorf("the plan says that %s needs %s %s, but that version is neither in the plan nor installed", tool, name, shared[name])
		}
	}
	return libraries, nil
}

// warnMissingRunPaths checks the run paths of a dependency that is already
// installed in dir. An install doesn't touch it, so one that an older tsuku
// left without a run path would stay that way with nobody noticing.
func (e *Executor) warnMissingRunPaths(dep *DependencyPlan, dir string) {
	installTime := buildResolvedDepsFromPlan(dep.Dependencies, dep.RuntimeOnlyDependencies...).InstallTime
	maps.Copy(installTime, dep.SharedDependencies)
	WarnMissingRunPaths(e.getReporter(), filepath.Join(filepath.Dir(e.toolsDir), "libs"), dir, dep.Tool, dep.Version,
		dep.RuntimeDependencies, slices.Sorted(maps.Keys(installTime)))
}

// warnedRunPaths holds the folders WarnMissingRunPaths has warned about, since
// one install can come across a library several times.
var warnedRunPaths sync.Map

// WarnMissingRunPaths warns if the library installed in dir doesn't find
// another one that a new installation would link it to: those it needs at run
// time, and on macOS those it needs at install time too.
func WarnMissingRunPaths(reporter progress.Reporter, libsDir, dir, name, version string, runtimeDeps, installTimeDeps []string) {
	names := slices.Clone(runtimeDeps)
	if runtime.GOOS == "darwin" {
		names = append(names, installTimeDeps...)
	}
	missing := actions.MissingRunPaths(dir, libsDir, names)
	if len(missing) == 0 {
		return
	}
	if _, warned := warnedRunPaths.LoadOrStore(dir, true); warned {
		return
	}
	reporter.Warn("%s %s is installed without a run path to %s, so programs that use it may not start. To repair it, run: tsuku install %s@%s --reinstall",
		name, version, strings.Join(missing, ", "), name, version)
}
