package updates

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/log"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/project"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

// InstallFunc is the callback type for the install flow.
// Injected by cmd/tsuku/main.go wrapping runInstall.
// Parameters: toolName, version (the resolved version to install), constraint (the Requested pin).
//
// It returns an error that wraps ErrCanceled when the background run was
// canceled before the installation succeeded.
type InstallFunc func(toolName, version, constraint string) error

// ErrCanceled marks an installation that ended because the whole background run
// was canceled, for example by a shutdown. It says nothing about the tool.
var ErrCanceled = errors.New("background run canceled")

// ApplyResult captures the outcome of a single auto-apply attempt.
// Returned by MaybeAutoApply for rendering by DisplayNotifications.
type ApplyResult struct {
	Tool       string
	OldVersion string
	NewVersion string
	Err        error
}

// effectivePin returns the version constraint to use for auto-apply filtering.
// Project config takes precedence over the cached global pin when the tool is declared.
//
// There is no validation here any more, and there are two independent reasons
// -- worth both being written down, because they fail differently.
//
// The weaker one is the cross-package invariant: a version reaching this
// function came out of a ProjectConfig, and project.parseConfigFile refuses a
// declaration whose version is not safe to compose into a path. That holds
// today, but nothing enforces it from this side. Someone relaxing
// pinsafe.ValidateRequested at the boundary -- to permit '+' for semver build
// metadata, say -- weakens this function with nothing here turning red.
//
// The stronger one does not depend on the boundary at all: this function's
// projectCfg branch is unreachable in production. MaybeAutoApply's only
// production caller passes nil (cmd/tsuku/cmd_apply_updates.go), so the
// returned pin is always entry.Requested, which came from the update cache
// rather than from a config file. The removed code was dead.
//
// And the value never reaches a path from here regardless -- it is used for
// pin-level comparison only.
//
// The fallback branch that went with it -- log at debug, silently use the
// cached global pin instead -- was a second, quieter opinion about what an
// invalid pin means. The boundary gives one answer: the declaration is refused
// and the user is told.
func effectivePin(tool string, entry UpdateCheckEntry, projectCfg *project.ConfigResult) string {
	if projectCfg != nil && projectCfg.Config != nil {
		if req, ok := projectCfg.Config.Tools[tool]; ok {
			return req.Version
		}
	}
	return entry.Requested
}

// MaybeAutoApply reads cached update check entries and installs pending updates.
// It returns results for each attempted update so callers can render notifications.
//
// It uses a non-blocking TryLock on state.json.lock to avoid blocking when another
// tsuku process is running. If the lock can't be acquired, auto-apply silently skips
// and the cached entries persist for the next command invocation.
//
// On failure, auto-rollback activates the previous version and UpdateFailed is
// published on bus, unless install.Manager already published it. The notices
// subscriber turns the event into a notice in $TSUKU_HOME/notices/.
//
// A canceled run ends at the tool it was installing. That tool and the ones
// after it keep their entries, get no result and no event, and are tried again
// by the next run.
func MaybeAutoApply(cfg *config.Config, userCfg *userconfig.Config, projectCfg *project.ConfigResult, installFn InstallFunc, bus *installevents.Bus) []ApplyResult {
	if userCfg == nil || !userCfg.UpdatesAutoApplyEnabled() {
		return nil
	}

	cacheDir := CacheDir(cfg.HomeDir)

	// Read cached check entries
	entries, err := ReadAllEntries(cacheDir)
	if err != nil {
		log.Default().Debug("auto-apply: read cache entries", "error", err)
		return nil
	}

	// Filter for actionable entries
	var pending []UpdateCheckEntry
	for _, e := range entries {
		if IsPendingEntry(&e) {
			pending = append(pending, e)
		}
	}

	if len(pending) == 0 {
		return nil
	}

	// Apply project-level pin overrides
	if projectCfg != nil && projectCfg.Config != nil {
		var filtered []UpdateCheckEntry
		for _, entry := range pending {
			pin := effectivePin(entry.Tool, entry, projectCfg)
			pinLevel := install.PinLevelFromRequested(pin)
			if pinLevel == install.PinExact || pinLevel == install.PinChannel {
				log.Default().Debug("auto-apply: project pin suppresses update",
					"tool", entry.Tool, "pin", pin, "level", pinLevel)
				continue
			}
			if pin != "" && pin != "latest" && !install.VersionMatchesPin(entry.LatestWithinPin, pin) {
				log.Default().Debug("auto-apply: project pin narrows boundary",
					"tool", entry.Tool, "pin", pin, "candidate", entry.LatestWithinPin)
				continue
			}
			filtered = append(filtered, entry)
		}
		pending = filtered
		if len(pending) == 0 {
			return nil
		}
	}

	// Probe state lock (non-blocking): check if another tsuku process is running.
	// If the lock is held, skip auto-apply entirely. If free, release immediately
	// and proceed -- the install flow's own per-operation locking handles safety.
	lockPath := filepath.Join(cfg.HomeDir, "state.json.lock")
	lock := install.NewFileLock(lockPath)
	acquired, err := lock.TryLockExclusive()
	if err != nil {
		log.Default().Debug("auto-apply: try lock", "error", err)
		return nil
	}
	if !acquired {
		return nil
	}
	// Release probe lock immediately -- install flow acquires its own locks
	_ = lock.Unlock()

	mgr := install.New(cfg)
	var results []ApplyResult

	for _, entry := range pending {
		// Read current active version for rollback target
		ts, stateErr := mgr.GetState().GetToolState(entry.Tool)
		var previousVersion string
		if ts != nil {
			previousVersion = ts.ActiveVersion
		}

		applyErr := installFn(entry.Tool, entry.LatestWithinPin, entry.Requested)

		// Before anything else the error may say: a comparison of sources that
		// the cancellation cut short can't be trusted, and the next run makes it
		// again.
		if errors.Is(applyErr, ErrCanceled) {
			reactivate(mgr, entry.Tool, previousVersion)
			break
		}

		// The install stops before it changes the tool when the source changed
		// since the entry was written, or when the recipe shows its source
		// only in the plan. That's no failure, and there is nothing to roll
		// back.
		var held *toolsource.Held
		if errors.As(applyErr, &held) {
			reportSourceChange(mgr, notices.NoticesDir(cfg.HomeDir), held)
			_ = RemoveEntry(cacheDir, entry.Tool)
			continue
		}

		ar := ApplyResult{
			Tool:       entry.Tool,
			OldVersion: entry.ActiveVersion,
			NewVersion: entry.LatestWithinPin,
		}
		if applyErr != nil {
			ar.Err = fmt.Errorf("install %s@%s: %w", entry.Tool, entry.LatestWithinPin, applyErr)
		}
		results = append(results, ar)

		if applyErr == nil {
			// The success notice isn't written here: install.Manager
			// publishes the success on the install lifecycle bus when
			// installFn runs the install through it.
			//
			// Garbage-collect old version directories (the design's notice
			// store reconciliation handles notices; tool directories are
			// a separate concern).
			if stateErr != nil {
				// The read before the update failed, so previousVersion is empty
				// and wouldn't protect the rollback target. The next successful
				// background update of the tool reclaims again.
				log.Default().Debug("auto-apply: no garbage collection, state was unreadable before the update",
					"tool", entry.Tool, "error", stateErr)
			} else if gcErr := GarbageCollectVersions(mgr, cfg.ToolsDir, entry.Tool, entry.LatestWithinPin, previousVersion, userCfg.UpdatesVersionRetention(), time.Now()); gcErr != nil {
				// Reclamation failing is not a reason to fail the update that
				// just succeeded, but it should not vanish either: this fires
				// when state cannot be read, which stops reclamation entirely.
				log.Default().Debug("auto-apply: garbage collect", "tool", entry.Tool, "error", gcErr)
			}
		}

		if applyErr != nil {
			reactivate(mgr, entry.Tool, previousVersion)

			// Manager.Install publishes only its own failures. The recipe,
			// the plan, the steps and the verification fail outside it.
			if !installevents.FailurePublished(applyErr, entry.Tool) {
				var activeAfter string
				if ts, _ := mgr.GetState().GetToolState(entry.Tool); ts != nil {
					activeAfter = ts.ActiveVersion
				}
				bus.Publish(installevents.UpdateFailed{
					Tool:             entry.Tool,
					AttemptedVersion: entry.LatestWithinPin,
					FromVersion:      previousVersion,
					ActiveAfter:      activeAfter,
					Err:              applyErr,
					Source:           installevents.SourceAuto,
					Timestamp:        time.Now(),
				})
			}
		}

		// Remove consumed cache entry regardless of success/failure. A canceled
		// run doesn't get here.
		_ = RemoveEntry(cacheDir, entry.Tool)
	}

	return results
}

// reactivate goes back to the previous version after an installation that didn't
// succeed: the new one is already active when its verification fails. After any
// earlier failure state.json still names the previous version as active, and
// Activate returns without touching the symlinks. Activate publishes no bus
// event.
func reactivate(mgr *install.Manager, tool, previousVersion string) {
	if previousVersion == "" {
		return
	}
	// Not the run's own context, which may be canceled. Background defensive
	// rollback runs under SourceAuto: the bus requires a non-empty Source even
	// though Activate does not publish a lifecycle event itself.
	ctx := installevents.WithSource(context.Background(), installevents.SourceAuto)
	if err := mgr.Activate(ctx, tool, previousVersion); err != nil {
		log.Default().Debug("auto-apply: rollback failed", "tool", tool, "error", err)
	}
}

// IsPendingEntry reports whether an update check entry should be processed by
// auto-apply: not a self-update, has a resolved candidate version, no check
// error, not held back because of its source, and the candidate differs from
// the currently active version.
// All code paths that decide whether to act on a cache entry must call this
// predicate so filter changes stay consistent across callers.
func IsPendingEntry(e *UpdateCheckEntry) bool {
	if IsSelfUpdate(e) || e.HeldBack {
		return false
	}
	return e.LatestWithinPin != "" && e.Error == "" && e.LatestWithinPin != e.ActiveVersion
}
