package main

import (
	"context"
	"errors"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/telemetry"
)

// newEventBus constructs the install lifecycle bus and registers the
// in-process subscribers. Called from each command that constructs an
// install.Manager, in the foreground binary and in the auto-apply
// subprocess (which is the same binary re-invoked with a hidden
// subcommand).
//
// The telemetry client may be nil, as it is in the auto-apply subprocess;
// in that case the telemetry subscriber is skipped. The notices subscriber is always registered
// because the notice store is the user-visible source of truth and
// has no opt-out.
//
// Each process gets a fresh bus (constructed per command invocation).
// Subscribers are independent across processes: the foreground
// command's bus and the auto-apply subprocess's bus do not share
// state — they synchronize through the filesystem (notice files,
// state.json), identical to today's behavior.
func newEventBus(cfg *config.Config, tc *telemetry.Client) *installevents.Bus {
	bus := installevents.NewBus(nil)
	bus.Subscribe("notices", notices.NewSubscriber(notices.NoticesDir(cfg.HomeDir)))
	if tc != nil && !tc.IsDisabled() {
		bus.Subscribe("telemetry", telemetry.NewSubscriber(tc))
	}
	return bus
}

// newInstallBus is newEventBus for the installation of one tool or library. The
// caller passes the installation's outcome to finish and returns what finish
// returns.
//
// install.Manager publishes a success once the files are in place, and the new
// version is verified after that. So the success reaches the subscribers from
// finish, and only if the installation succeeded: another command run in between
// would otherwise tell the user that the update was applied. If the installation
// failed, the matching failure goes out in place of the success.
//
// A background update is different in two ways. Its failure isn't published
// here: updates.MaybeAutoApply does that, which knows the version it asked for.
// And the failures of a canceled run are dropped. They are taken to come from
// the cancellation and not from the tool, which the next run tries again.
//
// By hand, a cancellation during the verification is dropped too if the version
// from before is active again: whoever canceled the run knows about it.
//
// Everything else is passed on at once.
func newInstallBus(ctx context.Context, cfg *config.Config, tc *telemetry.Client, tool string) (bus *installevents.Bus, finish func(error) error) {
	held := &outcomeHold{
		ctx:        ctx,
		tool:       tool,
		background: installevents.SourceFromContext(ctx) == installevents.SourceAuto,
		next:       newEventBus(cfg, tc),
	}
	bus = installevents.NewBus(nil)
	bus.Subscribe("hold", held)
	return bus, held.finish
}

// outcomeHold passes events on to the next bus, except the success of one tool,
// which it keeps until finish, and the failures of a canceled background run,
// which it drops.
type outcomeHold struct {
	ctx        context.Context
	tool       string
	background bool
	next       *installevents.Bus
	success    installevents.Event
}

// Handle implements installevents.Subscriber.
func (h *outcomeHold) Handle(event installevents.Event) {
	switch e := event.(type) {
	case installevents.Installed:
		if e.Tool == h.tool {
			h.success = event
			return
		}
	case installevents.Updated:
		if e.Tool == h.tool {
			h.success = event
			return
		}
	case installevents.LibraryInstalled:
		if e.Library == h.tool {
			h.success = event
			return
		}
	case installevents.InstallFailed, installevents.UpdateFailed, installevents.LibraryInstallFailed:
		if h.background && h.ctx.Err() != nil {
			return
		}
	}
	h.next.Publish(event)
}

// finish publishes the outcome. An error whose failure it published comes back
// as an installevents.PublishedError.
func (h *outcomeHold) finish(err error) error {
	if h.success == nil {
		return err
	}
	if err == nil {
		h.next.Publish(h.success)
		return nil
	}
	if h.background {
		return err
	}
	now := time.Now()
	switch e := h.success.(type) {
	case installevents.Installed:
		h.next.Publish(installevents.InstallFailed{
			Tool: e.Tool, AttemptedVersion: e.Version, Err: err, Source: e.Source, Timestamp: now,
		})
	case installevents.Updated:
		active := e.ToVersion
		var failed *failedVerification
		if errors.As(err, &failed) {
			active = failed.after.Active
			if failed.canceled && active != e.ToVersion {
				return err
			}
		}
		h.next.Publish(installevents.UpdateFailed{
			Tool: e.Tool, AttemptedVersion: e.ToVersion, FromVersion: e.FromVersion, ActiveAfter: active,
			Err: err, Source: e.Source, Timestamp: now,
		})
	case installevents.LibraryInstalled:
		h.next.Publish(installevents.LibraryInstallFailed{
			Library: e.Library, AttemptedVersion: e.Version, Err: err, Source: e.Source, Timestamp: now,
		})
	}
	return &installevents.PublishedError{Tool: h.tool, Err: err}
}
