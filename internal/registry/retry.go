package registry

import (
	"context"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/tsukumogami/tsuku/internal/httputil"
)

// retryPauses are the pauses before the second and the third try. A variable so
// tests don't have to wait.
var retryPauses = []time.Duration{500 * time.Millisecond, time.Second}

// retryLimit is how long a request may take with all its tries and pauses. The
// caller may hold an expired copy that it only uses once the last try has
// failed, so the limit is short. It still leaves room for a second try after a
// server has let the first one run into the ten-second header timeout. A
// variable so tests don't have to wait.
var retryLimit = 15 * time.Second

// retryTransport sends a GET again after a 5xx answer or a timeout before the
// answer starts, and returns the last answer if none is better. retryLimit only
// cuts pauses and later tries: the first try has the time it would have without
// this transport.
//
// Once a request has used up its tries, later requests are sent once, until one
// ends in anything but a 5xx answer or a timeout. A command that loads many
// recipes while the registry is down would otherwise wait for each of them.
type retryTransport struct {
	next   http.RoundTripper
	isDown atomic.Bool
}

func (t *retryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	deadline := time.Now().Add(retryLimit)
	resp, err := t.next.RoundTrip(req)
	if req.Method != http.MethodGet || t.isDown.Load() && httputil.WorthAnotherTry(resp, err) {
		return resp, err
	}
	for _, pause := range retryPauses {
		if !httputil.WorthAnotherTry(resp, err) || time.Until(deadline) <= pause {
			break
		}
		select {
		case <-req.Context().Done():
			return resp, err
		case <-time.After(pause):
		}
		if resp != nil {
			_ = resp.Body.Close()
		}
		ctx, cancel := context.WithDeadline(req.Context(), deadline)
		resp, err = t.next.RoundTrip(req.WithContext(ctx))
		if err != nil {
			cancel()
		} else {
			resp.Body = &cancelingBody{resp.Body, cancel}
		}
	}
	t.isDown.Store(httputil.WorthAnotherTry(resp, err))
	return resp, err
}

// cancelingBody releases a try's context once its answer has been read.
type cancelingBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelingBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}
