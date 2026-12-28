package toolsource

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"

	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
	"github.com/tsukumogami/tsuku/internal/version"
)

// Verdict is the outcome of comparing an installed version with a recipe.
type Verdict int

const (
	// NoRecord means the installed version has no stored plan, so there is
	// nothing to compare with. Such a tool updates the way it always did.
	NoRecord Verdict = iota
	// Same means the recipe still installs from the recorded source.
	Same
	// Changed means the recipe installs from another source now.
	Changed
	// Unknown means one side is there but doesn't say what its source is, or
	// that all the recipe has is a command of its own, which has changed.
	Unknown
	// Deferred means the recipe learns its address from the version lookup.
	// ComparePlan decides once the plan exists.
	Deferred
)

// What an Unknown comparison couldn't read.
const (
	unreadablePlan   = "plan"
	unreadableRecipe = "recipe"
	changedCommand   = "command"
)

// Comparison is the source of a tool's active version beside the source its
// recipe names now.
type Comparison struct {
	Verdict   Verdict
	Tool      string
	Installed string // active version
	Was       Set    // from the stored plan
	Now       Set    // from the recipe, or from a plan made from it

	unreadable string
	registry   string // "owner/repo" when the tool's recipe comes from there
}

// Stops reports whether an update has to stop for the person to decide.
func (c Comparison) Stops() bool {
	return c.Verdict == Changed || c.Verdict == Unknown
}

// Key identifies this change, so that it's announced once and a later, other
// change is announced again.
func (c Comparison) Key() string {
	if c.Verdict == Unknown {
		key := "unknown " + c.unreadable
		for _, src := range c.Now {
			key += " " + src.key()
		}
		return key
	}
	return c.Was.String() + " -> " + c.Now.String()
}

// Reason says in one line why an update stopped.
func (c Comparison) Reason() string {
	if c.Verdict == Unknown {
		return fmt.Sprintf("%s wasn't updated: tsuku can't tell whether the recipe still installs the same program.", c.Tool)
	}
	return fmt.Sprintf("%s now comes from a different source and wasn't updated.", c.Tool)
}

// CompareRecipe compares the active version of a tool with its recipe, on
// this machine's platform.
func CompareRecipe(tool string, ts *install.ToolState, r *recipe.Recipe) Comparison {
	return compareRecipe(tool, ts, r, hostTarget())
}

func compareRecipe(tool string, ts *install.ToolState, r *recipe.Recipe, target platform.Target) Comparison {
	c, plan := start(tool, ts)
	if plan == nil {
		return c
	}
	now, late := ofRecipe(r, target)
	if late {
		c.Verdict = Deferred
		return c
	}
	return c.finish(now)
}

// ComparePlan compares the active version of a tool with a plan made from its
// recipe.
func ComparePlan(tool string, ts *install.ToolState, plan *install.Plan) Comparison {
	c, stored := start(tool, ts)
	if stored == nil || plan == nil {
		return c
	}
	return c.finish(ofPlan(plan))
}

// PlanFits reports whether a stored plan installs from the source the recipe
// names. It is false only when both sides name a source and the two differ.
func PlanFits(plan *install.Plan, r *recipe.Recipe) bool {
	if plan == nil {
		return true
	}
	now, late := ofRecipe(r, hostTarget())
	was := ofPlan(plan)
	return late || len(now) == 0 || len(was) == 0 || was.matches(now)
}

func start(tool string, ts *install.ToolState) (Comparison, *install.Plan) {
	c := Comparison{Tool: tool}
	// A hidden tool is there only because another one needs it. Nobody chose
	// it by name, so it goes on without a question.
	if ts == nil || ts.IsHidden {
		return c, nil
	}
	c.Installed = ts.ActiveVersion
	if c.Installed == "" {
		c.Installed = ts.Version
	}
	if strings.Contains(ts.Source, "/") {
		c.registry = ts.Source
	}
	active, ok := ts.Versions[c.Installed]
	plan := active.Plan
	if !ok && len(ts.Versions) > 0 {
		// The state contradicts itself. That isn't a version without a plan.
		plan = &install.Plan{}
	}
	if plan != nil {
		c.Was = ofPlan(plan)
	}
	return c, plan
}

func (c Comparison) finish(now Set) Comparison {
	c.Now = now
	switch {
	case len(c.Was) == 0:
		c.Verdict, c.unreadable = Unknown, unreadablePlan
	case len(now) == 0:
		c.Verdict, c.unreadable = Unknown, unreadableRecipe
	case c.Was.matches(now):
		c.Verdict = Same
	case c.Was.onlyCommands() && now.onlyCommands():
		// An edited command may fetch the same program as before.
		c.Verdict, c.unreadable = Unknown, changedCommand
	default:
		c.Verdict = Changed
	}
	return c
}

// hostTarget is the platform the recipe's steps are chosen for. Where the
// Linux family can't be told, plan generation goes on without one, and so
// does this.
var hostTarget = sync.OnceValue(func() platform.Target {
	target, err := platform.DetectTarget()
	if err != nil {
		return platform.NewTarget(runtime.GOOS+"/"+runtime.GOARCH, "", platform.DetectLibc(), platform.DetectGPU())
	}
	return target
})

// Held is the error an update returns when it stopped because of the tool's
// source. The installed version stays active and unchanged.
type Held struct {
	Comparison
	// Offered is the version the recipe would install, or empty when it
	// couldn't be determined.
	Offered string
	// Pin is the version constraint the command to switch carries. It is
	// empty when the new source is known to have no version within the
	// installed one's constraint.
	Pin string
}

func (h *Held) Error() string { return h.Reason() }

// Hold fills in what a stopped update tells the person: the version the
// recipe offers now, and the constraint the command to switch carries.
// requested is the version constraint the update was to stay within.
func Hold(ctx context.Context, c Comparison, r *recipe.Recipe, requested string) *Held {
	provider, err := version.NewProviderFactory().ProviderFromRecipe(version.New(), r)
	if err != nil {
		return &Held{Comparison: c}
	}
	return holdFrom(ctx, c, provider, requested)
}

// holdFrom is Hold with the provider that looks up the versions.
func holdFrom(ctx context.Context, c Comparison, provider version.VersionResolver, requested string) *Held {
	h := &Held{Comparison: c}
	level := install.PinLevelFromRequested(requested)
	pinned := level != install.PinLatest && level != install.PinExact
	if pinned {
		v, err := version.ResolveWithinBoundary(ctx, provider, requested)
		if err == nil {
			h.Offered, h.Pin = v.Version, requested
			return h
		}
		var unread *version.ReleaseListError
		if errors.As(err, &unread) {
			// The latest version may still be found, but it would say nothing
			// about the versions within the pin.
			h.Pin = requested
			return h
		}
	}
	if v, err := provider.ResolveLatest(ctx); err == nil {
		h.Offered = v.Version
	} else if pinned {
		// The lookup failed altogether, so nothing is known about the pin.
		h.Pin = requested
	}
	return h
}

// Check compares a tool with its recipe and returns nil when an update may go
// on. A tool whose source can't be told is held only when the recipe is known
// to offer another version, because without one there is nothing to decide. An
// install compares once more when its plan names the version.
//
// constraint is the version constraint the caller asks for. If it's empty, the
// one recorded with the active version counts.
func Check(ctx context.Context, tool string, ts *install.ToolState, r *recipe.Recipe, constraint string) *Held {
	c := CompareRecipe(tool, ts, r)
	if !c.Stops() {
		return nil
	}
	h := Hold(ctx, c, r, Constraint(ts, constraint))
	if c.Verdict == Unknown && (h.Offered == "" || h.Offered == c.Installed) {
		return nil
	}
	return h
}

// Constraint is the version constraint an update of the tool stays within: the
// one asked for, or else the one recorded with the active version.
func Constraint(ts *install.ToolState, asked string) string {
	if asked != "" {
		return asked
	}
	return ts.Versions[ts.ActiveVersion].Requested
}

// Lines is what the person reads: what changed, which command goes on, and
// which one stays.
func (h *Held) Lines() []string {
	command := h.Tool
	if h.registry != "" {
		// The bare name would find the central registry's recipe first.
		command = h.registry + ":" + h.Tool
	}
	if h.Pin != "" {
		command += "@" + h.Pin
	}
	if h.Verdict == Unknown {
		why := fmt.Sprintf("  The recipe for %s doesn't show where the program comes from.", h.Tool)
		switch h.unreadable {
		case unreadablePlan:
			why = fmt.Sprintf("  The plan stored with %s %s doesn't show where it came from.", h.Tool, h.Installed)
		case changedCommand:
			why = fmt.Sprintf("  The recipe for %s installs it with a command of its own, and that command has changed.", h.Tool)
		}
		return []string{
			h.Reason(),
			why,
			"To update it anyway, run: tsuku install " + command,
			fmt.Sprintf("To keep %s, do nothing.", h.Installed),
		}
	}
	how := "To switch, run: tsuku install " + command
	if h.Now.onlySystem() {
		how = fmt.Sprintf("To switch, install it with this system's package manager, then run: tsuku remove %s", h.Tool)
	}
	return []string{
		h.Reason(),
		fmt.Sprintf("  installed: %s from %s", h.Installed, h.Was),
		"  recipe:    " + strings.TrimSpace(h.Offered+" from "+h.Now.String()),
		how,
		fmt.Sprintf("To keep %s, do nothing.", h.Installed),
	}
}
