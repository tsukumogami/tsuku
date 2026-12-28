package main

import (
	"context"
	"errors"
	"testing"

	"github.com/tsukumogami/tsuku/internal/updates"
)

func TestStopWhenCanceled(t *testing.T) {
	failure := errors.New("signal: killed")
	for _, tc := range []struct {
		name                  string
		before, during        bool
		err                   error
		wantStart, wantCancel bool
	}{
		{name: "success", wantStart: true},
		{name: "failure", err: failure, wantStart: true},
		{name: "canceled before", before: true},
		{name: "failure of a canceled install", during: true, err: failure, wantStart: true, wantCancel: true},
		{name: "success all the same", during: true, wantStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.before {
				cancel()
			}
			started := false
			err := stopWhenCanceled(ctx, func(installArgs) error {
				started = true
				if tc.during {
					cancel()
				}
				return tc.err
			})(installArgs{})
			if started != tc.wantStart {
				t.Errorf("started = %v, want %v", started, tc.wantStart)
			}
			if got := errors.Is(err, updates.ErrCanceled); got != (tc.wantCancel || tc.before) {
				t.Errorf("err = %v, canceled = %v", err, got)
			}
			if tc.err != nil && !errors.Is(err, tc.err) {
				t.Errorf("err = %v lost %v", err, tc.err)
			}
			if !tc.before && !tc.wantCancel && err != tc.err {
				t.Errorf("err = %v, want %v", err, tc.err)
			}
		})
	}
}
