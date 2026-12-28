package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"
	"github.com/tsukumogami/tsuku/internal/config"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/installevents"
	"github.com/tsukumogami/tsuku/internal/notices"
	"github.com/tsukumogami/tsuku/internal/progress"
	"github.com/tsukumogami/tsuku/internal/toolsource"
	"github.com/tsukumogami/tsuku/internal/updates"
	"github.com/tsukumogami/tsuku/internal/userconfig"
)

var applyUpdatesCmd = &cobra.Command{
	Use:           "apply-updates",
	Hidden:        true,
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Redirect stdout/stderr to devnull for truly silent background operation
		devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err == nil {
			defer devNull.Close()
			os.Stdout = devNull
			os.Stderr = devNull
		}

		cfg, err := config.DefaultConfig()
		if err != nil {
			return nil
		}

		userCfg, err := userconfig.Load()
		if err != nil {
			return nil
		}

		// Background auto-apply: tag every event with SourceAuto on the
		// context once so all downstream callsites read it via
		// installevents.SourceFromContext.
		ctx := installevents.WithSource(globalCtx, installevents.SourceAuto)

		mgr := install.New(cfg)
		installFn, flushNotices := autoApplyInstaller(
			mgr,
			notices.NoticesDir(cfg.HomeDir),
			stopWhenCanceled(ctx, func(args installArgs) error {
				// As in 'tsuku update': the recipe comes from the source the
				// tool was installed from, not from the first one that has
				// the name.
				state, err := mgr.GetState().Load()
				if err != nil {
					return err
				}
				if r, err := loadRecipeForTool(ctx, args.Tool, state, cfg); err == nil && r != nil {
					loader.CacheRecipe(args.Tool, r)
					if err := noUpdatesFor(args.Tool, r); err != nil {
						return err
					}
				}
				return runInstallWithReporter(ctx, args)
			}),
		)

		// The installs above get no telemetry client either: background
		// updates send no telemetry, for a success or a failure.
		updates.MaybeAutoApply(cfg, userCfg, nil, installFn, newEventBus(cfg, nil))
		flushNotices()

		return nil
	},
}

// stopWhenCanceled makes runInstall return updates.ErrCanceled once ctx is
// canceled, without starting another installation. The context decides, not the
// error: a step that the cancellation killed only says "signal: killed". An
// installation that succeeded all the same stays a success. And one that
// couldn't go back to the old version stays a failure: the new version is active
// without having passed its verification, so the next run has nothing to update,
// and nobody would be told.
func stopWhenCanceled(ctx context.Context, runInstall func(installArgs) error) func(installArgs) error {
	return func(args installArgs) error {
		if ctx.Err() != nil {
			return updates.ErrCanceled
		}
		err := runInstall(args)
		var failed *failedVerification
		if errors.As(err, &failed) && failed.stepBackErr != nil {
			return err
		}
		if err != nil && ctx.Err() != nil {
			return fmt.Errorf("%w: %w", updates.ErrCanceled, err)
		}
		return err
	}
}

// autoApplyInstaller builds the install callback the background apply path hands
// to MaybeAutoApply, plus the function that flushes what those installs had to
// say into $TSUKU_HOME/notices/.
//
// It takes the install itself as a parameter, rather than calling
// runInstallWithReporter directly, so the wiring below can be driven by a test
// that has no network.
//
// The stale-cleanup pass belongs here rather than inside MaybeAutoApply: that
// function decides which tools to update, and this callback decides how one gets
// installed. Bracketing it here gives the background path the same pass the two
// foreground ones run, through the same helper.
//
// Warnings do reach the user even though apply-updates sends stdout and stderr
// to /dev/null, because an InboxReporter accumulates them in memory and adds
// them to the update's notice on Stop(). That is what makes the ordering load-bearing: the
// reconcile has to happen inside the callback, before flushNotices runs, or the
// warning is composed after the only thing that would have persisted it.
func autoApplyInstaller(
	mgr *install.Manager,
	noticesDir string,
	runInstall func(installArgs) error,
) (updates.InstallFunc, func()) {
	var reporters []*progress.InboxReporter

	installFn := func(toolName, version, constraint string) error {
		reporter := progress.NewInboxReporter(toolName, noticesDir)

		err := updateWithCleanup(mgr, toolName, reporter.Warn, func() error {
			return runInstall(installArgs{
				Tool:              toolName,
				ReqVersion:        version,
				VersionConstraint: constraint,
				Reporter:          reporter,
			})
		})
		// Nothing was installed for a tool whose source changed, and
		// MaybeAutoApply writes the notice about that. A warning collected on
		// the way there would end up in the notice of an earlier failure. The
		// same goes for a canceled run, which leaves no notice at all.
		var held *toolsource.Held
		if !errors.As(err, &held) && !errors.Is(err, updates.ErrCanceled) {
			reporters = append(reporters, reporter)
		}
		return err
	}

	// Stopping the reporters is deferred until every update has its notice,
	// success or failure: a reporter with warnings adds them to that notice.
	return installFn, func() {
		for _, r := range reporters {
			r.Stop()
		}
	}
}

func init() {
	rootCmd.AddCommand(applyUpdatesCmd)
}
