package version

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"
)

// lookupRetryDelay is the pause before a failed request is sent again. A
// variable so tests don't have to wait.
var lookupRetryDelay = time.Second

// githubAnswerTimeout is how long GitHub may take to start its answer, the same
// as for the other sources. A variable so tests don't have to wait.
var githubAnswerTimeout = 10 * time.Second

// retryTransport sends a GET once more after a 5xx answer or a timeout, the two
// failures that are often gone a second later. Every other answer is final. The
// client's timeout and the request's context cover both tries together, so there's
// no second try once one of them has run out.
type retryTransport struct {
	next http.RoundTripper
}

// withRetry makes client send its GETs through a retryTransport.
func withRetry(client *http.Client) *http.Client {
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = &retryTransport{next: next}
	return client
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if req.Method != http.MethodGet || !isPassing(resp, err) {
		return resp, err
	}
	select {
	case <-req.Context().Done():
		return resp, err
	case <-time.After(lookupRetryDelay):
	}
	if resp != nil {
		_ = resp.Body.Close()
	}
	return t.next.RoundTrip(req)
}

// isPassing reports whether the failure is worth another try.
func isPassing(resp *http.Response, err error) bool {
	if err != nil {
		var netErr net.Error
		return !errors.Is(err, context.Canceled) && errors.As(err, &netErr) && netErr.Timeout()
	}
	return resp.StatusCode >= http.StatusInternalServerError
}
