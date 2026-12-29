package httputil

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
)

func TestWorthAnotherTry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		err    error
		want   bool
	}{
		{"500", 500, nil, true},
		{"503", 503, nil, true},
		{"200", 200, nil, false},
		{"304", 304, nil, false},
		{"404", 404, nil, false},
		{"429", 429, nil, false},
		{"timeout", 0, context.DeadlineExceeded, true},
		{"wrapped timeout", 0, &url.Error{Op: "Get", Err: context.DeadlineExceeded}, true},
		{"canceled", 0, context.Canceled, false},
		{"other error", 0, errors.New("connection refused"), false},
	} {
		if got := WorthAnotherTry(&http.Response{StatusCode: tc.status}, tc.err); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
