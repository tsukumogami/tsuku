// Command queue-maintain performs queue maintenance in four steps:
//
//  0. Reconcile: mark open entries success when an existing recipe already
//     covers them (by name, source, alias or [metadata.satisfies] key).
//  1. Mark failures: read failure JSONL data and set queue entry statuses
//     to failed/blocked; expire backoffs on failed entries past next_retry_at.
//     An entry whose named dependencies all have a recipe is failed, not blocked.
//  2. Requeue: flip blocked entries to pending when their blocking
//     dependencies have been resolved (status "success" in queue, or a recipe
//     in the checkout).
//  3. Reorder: sort entries within each priority level by transitive
//     blocking impact.
//
// All steps run by default; use --skip-reconcile, --skip-mark-failures,
// --skip-requeue, or --skip-reorder to skip individual steps.
//
// Usage:
//
//	queue-maintain [-queue path] [-failures-dir path] [-recipes-dir path] [-embedded-dir path]
//	               [-output path] [-dry-run] [-json]
//	               [-skip-reconcile] [-skip-mark-failures] [-skip-requeue] [-skip-reorder]
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/tsukumogami/tsuku/internal/batch"
	"github.com/tsukumogami/tsuku/internal/markfailures"
	"github.com/tsukumogami/tsuku/internal/reorder"
	"github.com/tsukumogami/tsuku/internal/requeue"
)

// maintainResult holds the combined results from all steps for JSON output.
type maintainResult struct {
	Reconcile    *batch.ReconcileResult `json:"reconcile,omitempty"`
	MarkFailures *markfailures.Result   `json:"mark_failures,omitempty"`
	Requeue      *requeue.Result        `json:"requeue,omitempty"`
	Reorder      *reorder.Result        `json:"reorder,omitempty"`
}

// options says where the recipes and failure records are and which steps to skip.
type options struct {
	failuresDir, recipesDir, embeddedDir string

	skipReconcile, skipMarkFailures, skipRequeue, skipReorder bool
}

func main() {
	queueFile := flag.String("queue", "data/queues/priority-queue.json", "path to unified priority queue file")
	failuresDir := flag.String("failures-dir", "data/failures", "directory containing failures JSONL files")
	recipesDir := flag.String("recipes-dir", "recipes", "registry recipes directory")
	embeddedDir := flag.String("embedded-dir", "internal/recipe/recipes", "embedded recipes directory")
	output := flag.String("output", "", "output file path (default: overwrite queue file)")
	dryRun := flag.Bool("dry-run", false, "compute and report changes without writing")
	jsonOutput := flag.Bool("json", false, "output result as JSON")
	skipReconcile := flag.Bool("skip-reconcile", false, "skip the reconcile step")
	skipMarkFailures := flag.Bool("skip-mark-failures", false, "skip the mark-failures step")
	skipRequeue := flag.Bool("skip-requeue", false, "skip the requeue step")
	skipReorder := flag.Bool("skip-reorder", false, "skip the reorder step")
	flag.Parse()

	// Load queue once
	queue, err := batch.LoadUnifiedQueue(*queueFile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: load queue: %v\n", err)
		os.Exit(1)
	}

	combined, err := maintain(queue, options{
		failuresDir:      *failuresDir,
		recipesDir:       *recipesDir,
		embeddedDir:      *embeddedDir,
		skipReconcile:    *skipReconcile,
		skipMarkFailures: *skipMarkFailures,
		skipRequeue:      *skipRequeue,
		skipReorder:      *skipReorder,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	if *jsonOutput {
		data, err := json.MarshalIndent(combined, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "error marshaling result: %v\n", err)
			os.Exit(1)
		}
		fmt.Println(string(data))
		if *dryRun {
			return
		}
	} else {
		printHumanOutput(combined, *dryRun)
	}

	// Write once
	if !*dryRun {
		outputPath := *output
		if outputPath == "" {
			outputPath = *queueFile
		}
		if err := batch.SaveUnifiedQueue(outputPath, queue); err != nil {
			fmt.Fprintf(os.Stderr, "error: save queue: %v\n", err)
			os.Exit(1)
		}
		if !*jsonOutput {
			fmt.Fprintf(os.Stderr, "\nQueue written to: %s\n", outputPath)
		}
	}
}

// maintain runs the steps on the queue in memory.
func maintain(queue *batch.UnifiedQueue, opts options) (maintainResult, error) {
	var combined maintainResult

	registry, warnings, err := batch.ScanRecipeIdentities(opts.recipesDir)
	if err != nil {
		return combined, fmt.Errorf("scan recipes: %w", err)
	}
	embedded, more, err := batch.ScanRecipeIdentities(opts.embeddedDir)
	if err != nil {
		return combined, fmt.Errorf("scan recipes: %w", err)
	}
	for _, w := range append(warnings, more...) {
		fmt.Fprintf(os.Stderr, "warning: skipping %s\n", w)
	}

	// Step 0: Reconcile with recipes on disk
	if !opts.skipReconcile {
		if len(registry)+len(embedded) == 0 {
			// Reconciling against nothing would silently report zero changes.
			return combined, fmt.Errorf("reconcile: no recipes found in %s or %s", opts.recipesDir, opts.embeddedDir)
		}
		combined.Reconcile = batch.Reconcile(queue, append(registry[:len(registry):len(registry)], embedded...))
	}

	solved := batch.SolvedDependencies(queue, registry, embedded)

	// Step 1: Mark failures
	if !opts.skipMarkFailures {
		combined.MarkFailures, err = markfailures.Run(queue, opts.failuresDir, solved)
		if err != nil {
			return combined, fmt.Errorf("mark-failures: %w", err)
		}
	}

	// Step 2: Requeue
	if !opts.skipRequeue {
		combined.Requeue, err = requeue.Run(queue, opts.failuresDir, solved)
		if err != nil {
			return combined, fmt.Errorf("requeue: %w", err)
		}
	}

	// Step 3: Reorder
	if !opts.skipReorder {
		combined.Reorder, err = reorder.Run(queue, opts.failuresDir)
		if err != nil {
			return combined, fmt.Errorf("reorder: %w", err)
		}
	}

	return combined, nil
}

func printHumanOutput(combined maintainResult, dryRun bool) {
	if combined.Reconcile != nil {
		r := combined.Reconcile
		fmt.Fprintf(os.Stderr, "Reconcile complete\n")
		fmt.Fprintf(os.Stderr, "  Recipes compared: %d\n", r.Recipes)
		fmt.Fprintf(os.Stderr, "  Open entries: %d\n", r.Open)
		fmt.Fprintf(os.Stderr, "  Entries marked success: %d\n", r.Reconciled)
		for _, c := range r.Changes {
			fmt.Fprintf(os.Stderr, "  - %s (%s): %s -> success, covered by %s (%s)\n", c.Name, c.Source, c.FromStatus, c.Recipe, c.Rule)
		}
	}

	if combined.MarkFailures != nil {
		fmt.Fprintf(os.Stderr, "Mark failures complete\n")
		fmt.Fprintf(os.Stderr, "  Entries marked failed: %d\n", combined.MarkFailures.MarkedFailed)
		fmt.Fprintf(os.Stderr, "  Entries marked blocked: %d\n", combined.MarkFailures.MarkedBlocked)
		fmt.Fprintf(os.Stderr, "  Entries retried (backoff expired): %d\n", combined.MarkFailures.Retried)
		for _, c := range combined.MarkFailures.Details {
			fmt.Fprintf(os.Stderr, "  - %s: %s -> %s\n", c.Name, c.FromState, c.ToState)
		}
	}

	if combined.Requeue != nil {
		fmt.Fprintf(os.Stderr, "Requeue complete\n")
		fmt.Fprintf(os.Stderr, "  Entries requeued: %d\n", combined.Requeue.Requeued)
		fmt.Fprintf(os.Stderr, "  Entries still blocked: %d\n", combined.Requeue.Remaining)
		for _, c := range combined.Requeue.Details {
			fmt.Fprintf(os.Stderr, "  - %s (resolved by: %v)\n", c.Name, c.ResolvedBy)
		}
	}

	if combined.Reorder != nil {
		fmt.Fprintf(os.Stderr, "Reorder complete\n")
		fmt.Fprintf(os.Stderr, "  Total entries: %d\n", combined.Reorder.TotalEntries)
		fmt.Fprintf(os.Stderr, "  Entries moved: %d\n", combined.Reorder.Reordered)
		for tier, count := range combined.Reorder.ByTier {
			fmt.Fprintf(os.Stderr, "  Tier %d: %d entries\n", tier, count)
		}

		if len(combined.Reorder.TopScores) > 0 {
			fmt.Fprintf(os.Stderr, "\nTop blocking scores:\n")
			for _, s := range combined.Reorder.TopScores {
				fmt.Fprintf(os.Stderr, "  %-30s score=%-4d tier=%d\n", s.Name, s.Score, s.Tier)
			}
		}
	}

	if dryRun {
		fmt.Fprintf(os.Stderr, "\n(dry-run: no files written)\n")
	}
}
