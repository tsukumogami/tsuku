package httputil

import (
	"context"
	"errors"
	"net"
	"net/http"
)

// WorthAnotherTry reports whether a request failed in a way that's often gone a
// moment later: a 5xx answer or a timeout. Every other answer is final.
func WorthAnotherTry(resp *http.Response, err error) bool {
	if err != nil {
		var netErr net.Error
		return !errors.Is(err, context.Canceled) && errors.As(err, &netErr) && netErr.Timeout()
	}
	return resp.StatusCode >= http.StatusInternalServerError
}
