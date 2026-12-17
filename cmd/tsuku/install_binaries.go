package main

import (
	"github.com/tsukumogami/tsuku/internal/executor"
	"github.com/tsukumogami/tsuku/internal/platform"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// installBinaries returns the binaries an install of r with the given plan
// records in state, links under $TSUKU_HOME/tools/current and checksums.
// Only the steps that apply to the plan's platform count, so a binary that
// only a step limited by a when clause installs (os = ["linux"], say) is not
// listed on a platform that step skips.
func installBinaries(r *recipe.Recipe, plan *executor.InstallationPlan) []string {
	return executor.BinariesForTarget(r, planTarget(plan.Platform))
}

// planTarget rebuilds the target a local plan was generated for. The plan
// records OS, arch and, for recipes with family-specific steps, the Linux
// family; the libc and GPU vendor are worked out as GeneratePlan does for a
// local install, so step filtering here keeps the same steps the plan kept.
func planTarget(p executor.Platform) platform.Target {
	family := p.LinuxFamily
	var libc string
	if p.OS == "linux" {
		if family == "" {
			if detected, err := platform.DetectFamily(); err == nil {
				family = detected
			}
		}
		if family != "" {
			libc = platform.LibcForFamily(family)
		} else {
			libc = platform.DetectLibc()
		}
	}
	return platform.NewTarget(p.OS+"/"+p.Arch, family, libc, platform.DetectGPU())
}
