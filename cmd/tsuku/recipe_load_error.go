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
	case !canNameRecipe(name): // an alias can stand for such a name
		verb = "loaded"
	}
	message := fmt.Sprintf("recipe %q could not be %s: %v", name, verb, err)

	// Part of the message rather than a Suggestion, which --json leaves out
	var noDir *distributed.ErrNoRecipeDir
	if errors.As(err, &noDir) {
		message += fmt.Sprintf(". Try again, or run 'tsuku registry remove %s/%s' if you no longer need this source",
			noDir.Owner, noDir.Repo)
	}

	if regErr := fetchFailure(name, err); regErr != nil {
		err = regErr
	}
	return &recipeLoadError{message: message, err: err}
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
