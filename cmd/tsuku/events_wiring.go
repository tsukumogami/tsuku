package main

import (
	"context"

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

// newInstallBus is newEventBus for the installation of one tool. The caller
// passes the installation's outcome to finish.
//
// install.Manager publishes a success once the files are in place, and the new
// version is verified after that. A background update has no terminal to
// correct itself on: another command run in between would tell the user that the
// update was applied. So its success reaches the subscribers from finish, and
// only if the installation succeeded. Everything else is passed on at once,
// but for the failures of a canceled run: those are dropped. They are taken to
// come from the cancellation and not from the tool, which the next run tries
// again.
func newInstallBus(ctx context.Context, cfg *config.Config, tc *telemetry.Client, tool string) (bus *installevents.Bus, finish func(error)) {
	bus = newEventBus(cfg, tc)
	if installevents.SourceFromContext(ctx) != installevents.SourceAuto {
		return bus, func(error) {}
	}
	held := &successHold{ctx: ctx, tool: tool, next: bus}
	bus = installevents.NewBus(nil)
	bus.Subscribe("hold", held)
	return bus, held.finish
}

// successHold passes events on to the next bus, except the success of one tool,
// which it keeps until finish, and the failures of a canceled run, which it drops.
type successHold struct {
	ctx     context.Context
	tool    string
	next    *installevents.Bus
	success installevents.Event
}

// Handle implements installevents.Subscriber.
func (h *successHold) Handle(event installevents.Event) {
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
	case installevents.InstallFailed, installevents.UpdateFailed, installevents.LibraryInstallFailed:
		if h.ctx.Err() != nil {
			return
		}
	}
	h.next.Publish(event)
}

func (h *successHold) finish(err error) {
	if err == nil && h.success != nil {
		h.next.Publish(h.success)
	}
}
