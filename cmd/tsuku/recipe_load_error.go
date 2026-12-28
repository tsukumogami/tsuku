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

	"github.com/tsukumogami/tsuku/internal/distributed"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/registry"
)

// recipeLoadError is a loader error other than "not found", worded for the
// person who asked for the recipe.
type recipeLoadError struct {
	message    string
	suggestion string
	err        error
}

func (e *recipeLoadError) Error() string { return e.message }

func (e *recipeLoadError) Unwrap() error { return e.err }

// Suggestion implements errmsg.Suggester.
func (e *recipeLoadError) Suggestion() string { return e.suggestion }

// newRecipeLoadError describes why the recipe name could not be loaded. A
// failed request gets the registry error type of its cause, which is what
// classifyInstallError picks the exit code by; the loader's own errors carry
// none.
func newRecipeLoadError(name string, err error) error {
	verb := "fetched"
	if isUnreadableRecipe(err) {
		verb = "read"
	}
	loadErr := &recipeLoadError{
		message: fmt.Sprintf("recipe %q could not be %s: %v", name, verb, err),
		err:     err,
	}

	var noDir *distributed.ErrNoRecipeDir
	if errors.As(err, &noDir) {
		loadErr.suggestion = fmt.Sprintf(
			"Try again, or run 'tsuku registry remove %s/%s' if you no longer need this source",
			noDir.Owner, noDir.Repo)
		return loadErr
	}

	if regErr := fetchFailure(name, err); regErr != nil {
		loadErr.err = regErr
	}
	return loadErr
}

// isUnreadableRecipe reports whether the recipe is there but could not be
// read or parsed.
func isUnreadableRecipe(err error) bool {
	var parseErr *recipe.ParseError
	if errors.As(err, &parseErr) {
		return true
	}
	var pathErr *fs.PathError
	return errors.As(err, &pathErr) && !isTransportFault(err)
}

// fetchFailure gives a failed request its registry error type, or returns nil
// when err isn't one. HTTP statuses are typed as the registry client does.
func fetchFailure(name string, err error) *registry.RegistryError {
	if isUnreadableRecipe(err) {
		return nil
	}
	const message = "failed to fetch recipe"
	if status, ok := httpStatus(err); ok {
		errType := registry.ErrTypeNetwork
		switch {
		case status == http.StatusTooManyRequests:
			errType = registry.ErrTypeRateLimit
		case status >= 400 && status < 500:
			errType = registry.ErrTypeValidation
		}
		return &registry.RegistryError{Type: errType, Recipe: name, Message: message, Err: err}
	}
	if isTransportFault(err) {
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

// isTransportFault reports whether a request got no answer, or lost the
// connection while reading it.
func isTransportFault(err error) bool {
	var urlErr *url.Error
	var opErr *net.OpError
	var distErr *distributed.ErrNetwork
	return errors.As(err, &urlErr) || errors.As(err, &opErr) || errors.As(err, &distErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, context.DeadlineExceeded)
}
