package main

import (
	"maps"

	"github.com/tsukumogami/tsuku/internal/recipe"
)

func loadRecipe(name string) (*recipe.Recipe, error) {
	return loader.Get(name, recipe.LoaderOptions{})
}

// linkOrder returns names, the dependencies of one recipe, in the order to
// install them. A library is linked only to the libraries that are already
// there, and one that it needs at run time isn't installed with it. So what
// brings such a library goes first. Otherwise the recipe's order stays.
func linkOrder(names []string, load func(name string) (*recipe.Recipe, error)) []string {
	if len(names) < 2 {
		return names
	}
	brings := make(map[string]map[string]bool) // what is installed with each name, itself included
	lacks := make(map[string]map[string]bool)  // what its libraries need beyond that
	for _, name := range names {
		brought, needed := make(map[string]bool), make(map[string]bool)
		var visit func(name string)
		visit = func(name string) {
			if brought[name] {
				return
			}
			brought[name] = true
			r, err := load(name)
			if err != nil {
				return // reported when it is installed
			}
			for _, dep := range r.Metadata.Dependencies {
				visit(dep)
			}
			for _, dep := range r.Metadata.RuntimeDependencies {
				if r.IsLibrary() {
					needed[dep] = true
				} else {
					visit(dep)
				}
			}
		}
		visit(name)
		maps.DeleteFunc(needed, func(dep string, _ bool) bool { return brought[dep] })
		brings[name], lacks[name] = brought, needed
	}

	order := make([]string, 0, len(names))
	seen := make(map[string]bool)
	var add func(name string)
	add = func(name string) {
		if seen[name] {
			return
		}
		seen[name] = true
		for _, other := range names {
			for dep := range lacks[name] {
				if brings[other][dep] {
					add(other)
				}
			}
		}
		order = append(order, name)
	}
	for _, name := range names {
		add(name)
	}
	return order
}
