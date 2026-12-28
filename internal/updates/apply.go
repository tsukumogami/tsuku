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
	"github.com/tsukumogami/tsuku/internal/telemetry"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

// InstallFunc is the callback type for the install flow.
// Injected by cmd/tsuku/main.go wrapping runInstall.
// Parameters: toolName, version (the resolved version to install), constraint (the Requested pin).
type InstallFunc func(toolName, version, constraint string) error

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
// On install failure, auto-rollback activates the previous version and writes a
// failure notice to $TSUKU_HOME/notices/.
func MaybeAutoApply(cfg *config.Config, userCfg *userconfig.Config, projectCfg *project.ConfigResult, installFn InstallFunc, tc *telemetry.Client) []ApplyResult {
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
		ts, _ := mgr.GetState().GetToolState(entry.Tool)
		var previousVersion string
		if ts != nil {
			previousVersion = ts.ActiveVersion
		}

		applyErr := applyUpdate(entry, installFn)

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
			Err:        applyErr,
		}
		results = append(results, ar)

		if applyErr == nil {
			// Telemetry success event and the on-disk success notice are
			// emitted from install.Manager via the install lifecycle bus
			// when applyUpdate runs the install through Manager.Install.
			// This loop no longer writes them directly.
			//
			// Garbage-collect old version directories (the design's notice
			// store reconciliation handles notices; tool directories are
			// a separate concern).
			retention := userCfg.UpdatesVersionRetention()
			if gcErr := GarbageCollectVersions(mgr, cfg.ToolsDir, entry.Tool, entry.LatestWithinPin, previousVersion, retention, time.Now()); gcErr != nil {
				// Reclamation failing is not a reason to fail the update that
				// just succeeded, but it should not vanish either: this fires
				// when state cannot be read, which stops reclamation entirely.
				log.Default().Debug("auto-apply: garbage collect", "tool", entry.Tool, "error", gcErr)
			}
		}

		if applyErr != nil {
			// Manager.Install has already published UpdateFailed (or
			// InstallFailed) via the bus; the telemetry and notices
			// subscribers receive it. This loop no longer emits telemetry
			// or writes notices directly.
			//
			// Defensive symlink restore: Manager.Install's failure leaves
			// state.json untouched (atomic rename), but a partial symlink
			// update could have left current/ pointing at a now-deleted
			// new-version directory. Activate(previousVersion) re-creates
			// the symlinks for the prior version. Activate is internal;
			// no additional bus event is published.
			if previousVersion != "" {
				// Background defensive rollback runs under SourceAuto:
				// the bus requires a non-empty Source even though Activate
				// does not publish a lifecycle event itself.
				rollbackCtx := installevents.WithSource(context.Background(), installevents.SourceAuto)
				if rollbackErr := mgr.Activate(rollbackCtx, entry.Tool, previousVersion); rollbackErr != nil {
					log.Default().Debug("auto-apply: rollback failed",
						"tool", entry.Tool, "error", rollbackErr)
				}
			}
		}

		// Remove consumed cache entry regardless of success/failure
		_ = RemoveEntry(cacheDir, entry.Tool)
	}

	return results
}

// applyUpdate attempts to install a single tool update via the callback.
func applyUpdate(entry UpdateCheckEntry, installFn InstallFunc) error {
	if err := installFn(entry.Tool, entry.LatestWithinPin, entry.Requested); err != nil {
		return fmt.Errorf("install %s@%s: %w", entry.Tool, entry.LatestWithinPin, err)
	}
	return nil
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
