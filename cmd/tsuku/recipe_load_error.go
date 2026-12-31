package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strings"
	"unicode"

	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/registry"
)

// recipeLoadError is a loader error other than "not found", worded for the
// person who asked for the recipe.
type recipeLoadError struct {
	message string
	err     error
}

func (e *recipeLoadError) Error() string { return e.message }

func (e *recipeLoadError) Unwrap() error { return e.err }

// missingDependencyError is the loader's "not found" for a dependency's
// recipe. It has the loader's text and adds the name.
type missingDependencyError struct {
	name string
	err  error
}

func (e *missingDependencyError) Error() string { return e.err.Error() }

func (e *missingDependencyError) Unwrap() error { return e.err }

// maxRecipeNameLength is what a file system leaves for a name before ".toml".
const maxRecipeNameLength = 255 - len(".toml")

// canNameRecipe reports whether a recipe can have this name at all. A recipe's
// name becomes a file name and a part of an address, so a source must not be
// asked for a name that doesn't fit there.
func canNameRecipe(name string) bool {
	return recipe.IsValidRecipeName(name) &&
		len(name) <= maxRecipeNameLength &&
		!strings.Contains(name, "%") && // starts an escape in an address
		!strings.ContainsFunc(name, unicode.IsControl)
}

// newRecipeLoadError describes why the recipe name could not be loaded. A
// failed request gets the registry error type of its cause, which is what
// classifyInstallError picks the exit code by; the loader's own errors carry
// none.
func newRecipeLoadError(name string, err error) error {
	verb := "fetched"
	switch {
	case isUnreadableRecipe(err):
		verb = "read"
	case !canNameRecipe(withoutSource(name)): // an alias can stand for such a name
		verb = "loaded"
	}
	message := fmt.Sprintf("recipe %q could not be %s: %v", name, verb, err)

	message += missingSourceHint(err)

	if regErr := fetchFailure(name, err); regErr != nil {
		err = regErr
	}
	return &recipeLoadError{message: message, err: err}
}

// namedRecipeFailure returns the error for a tool that was asked for by name
// and whose recipe couldn't be loaded. It returns nil when there's no such
// recipe, which includes a name that no recipe can have; each command has its
// own words for that.
func namedRecipeFailure(name string, err error) error {
	if err == nil || recipe.IsNotFound(err) || !canNameRecipe(withoutSource(name)) {
		return nil
	}
	return newRecipeLoadError(name, err)
}

// stopAtRecipeFailure ends the command if namedRecipeFailure has an error. The
// exit code is the one 'tsuku install' has for the same cause.
func stopAtRecipeFailure(name string, err error) {
	loadErr := namedRecipeFailure(name, err)
	if loadErr == nil {
		return
	}
	printError(loadErr)
	code, _ := classifyInstallError(loadErr)
	exitWithCode(code)
}

// withoutSource returns the recipe's name in owner/repo:name, and any other
// name as it is. The loader tells the two apart by the same rule.
func withoutSource(name string) string {
	source, recipeName, _ := strings.Cut(name, ":")
	owner, repo, _ := strings.Cut(source, "/")
	if recipeName == "" || owner == "" || repo == "" || strings.Contains(repo, "/") {
		return name
	}
	return recipeName
}

// missingSourceHint says what to do about a source without recipes, or returns
// "" when err isn't about one. It's part of the message rather than a
// Suggestion, which --json leaves out.
func missingSourceHint(err error) string {
	var noDir *distributed.ErrNoRecipeDir
	if !errors.As(err, &noDir) {
		return ""
	}
	return fmt.Sprintf(". Try again, or run 'tsuku registry remove %s/%s' if you no longer need this source",
		noDir.Owner, noDir.Repo)
}

// explainDependencyFailure adds missingSourceHint to an error from plan
// generation or dependency resolution, and returns any other error as it is.
func explainDependencyFailure(err error) error {
	var depErr *actions.DependencyRecipeError
	if !errors.As(err, &depErr) {
		return err
	}
	hint := missingSourceHint(depErr)
	if hint == "" || strings.Contains(err.Error(), hint) {
		return err
	}
	return &recipeLoadError{message: err.Error() + hint, err: err}
}

// dependencyRecipeFailure returns the error that kept a dependency's recipe
// from being loaded, or nil when err is about something else.
func dependencyRecipeFailure(err error) error {
	var depErr *actions.DependencyRecipeError
	if errors.As(err, &depErr) {
		return depErr
	}
	// installWithDependencies loads a dependency's recipe the way it loads the
	// named tool's; only the text around the error tells the two apart.
	var loadErr *recipeLoadError
	if errors.As(err, &loadErr) && (strings.Contains(err.Error(), "failed to install dependency") ||
		strings.Contains(err.Error(), "failed to install runtime dependency")) {
		return loadErr
	}
	return nil
}

// recipeFailureSubcategory says in one word why a recipe couldn't be loaded,
// or returns "" when the cause isn't known.
func recipeFailureSubcategory(err error) string {
	if isUnreadableRecipe(err) {
		return "recipe_unreadable"
	}
	var rateLimited *distributed.ErrRateLimited
	if _, ok := httpStatus(err); ok || errors.As(err, &rateLimited) {
		return "http_error"
	}
	if regErr := fetchFailure("", err); regErr != nil {
		if _, subcategory := classifyRegistryError(regErr); subcategory != "" {
			return subcategory
		}
		return "connection_error" // lost before the answer was complete
	}
	return ""
}

// isUnreadableRecipe reports whether the recipe is there but could not be
// read or parsed.
func isUnreadableRecipe(err error) bool {
	var parseErr *recipe.ParseError
	if errors.As(err, &parseErr) {
		return true
	}
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && !requestGotNoAnswer(err)
}

// fetchFailure gives a failed request its registry error type, or returns nil
// when err isn't one. HTTP statuses are typed as the registry client does.
func fetchFailure(name string, err error) *registry.RegistryError {
	if isUnreadableRecipe(err) {
		return nil
	}
	const message = "failed to fetch recipe"
	typed := func(errType registry.ErrorType) *registry.RegistryError {
		return &registry.RegistryError{Type: errType, Recipe: name, Message: message, Err: err}
	}
	if status, ok := httpStatus(err); ok {
		switch {
		case status == http.StatusTooManyRequests:
			return typed(registry.ErrTypeRateLimit)
		case status >= 400 && status < 500:
			return typed(registry.ErrTypeValidation)
		case status >= 500:
			return typed(registry.ErrTypeNetwork)
		}
		return nil
	}
	if requestGotNoAnswer(err) {
		return registry.WrapNetworkError(err, name, message)
	}
	return nil
}

// httpStatus returns the status a recipe source answered with, if err carries one.
func httpStatus(err error) (int, bool) {
	var httpErr *recipe.HTTPError
	if errors.As(err, &httpErr) {
		return httpErr.StatusCode, true
	}
	var statusErr *distributed.ErrUnexpectedStatus
	if errors.As(err, &statusErr) {
		return statusErr.StatusCode, true
	}
	return 0, false
}

// requestGotNoAnswer reports whether a request was sent and got no complete
// answer. The loader's own transport check is narrower: it only has to know
// the types whose text could read like a missing recipe.
func requestGotNoAnswer(err error) bool {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Op != "parse" // a URL that didn't parse was never requested
	}
	var opErr *net.OpError
	var distErr *distributed.ErrNetwork
	return errors.As(err, &opErr) || errors.As(err, &distErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}
