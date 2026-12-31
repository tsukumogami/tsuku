package executor

import (
	"github.com/tsukumogami/tsuku/internal/actions"
	"github.com/tsukumogami/tsuku/internal/install"
	"github.com/tsukumogami/tsuku/internal/recipe"
)

// CarriesSignatures reports whether steps, the stored plan of r, hold the key's
// fingerprint once for each download that r names a signature of for target. A
// plan made from an earlier recipe, with another key or fewer signatures,
// doesn't.
func CarriesSignatures(r *recipe.Recipe, target recipe.Matchable, steps []install.PlanStep) bool {
	carried := map[string]int{}
	for _, step := range steps {
		if fingerprint, ok := actions.GetString(step.Params, actions.SignatureFingerprintParam); ok {
			carried[fingerprint]++
		}
	}
	for _, step := range r.Steps {
		if step.Action != "download" || step.When != nil && !step.When.Matches(target) {
			continue
		}
		if !actions.NamesSignature(step.Params) {
			continue
		}
		named, _ := actions.GetString(step.Params, actions.SignatureFingerprintParam)
		fingerprint, err := actions.ParseFingerprint(named)
		if err != nil || carried[fingerprint] == 0 {
			return false
		}
		carried[fingerprint]--
	}
	return true
}
