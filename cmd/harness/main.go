// Command harness is the lean-harness benchmark runner: it drives the
// tier-3 agentic proof-search loop over miniF2F (or a custom theorem set)
// using a planner model, an executor model, and a Lean verifier.
//
// Usage:
//
//	harness [flags]
//
// All model access is OpenAI-compatible /v1; the verifier is a
// kimina-compatible HTTP endpoint. Nothing here is vendor-specific.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/pompon0bot/lean-harness/internal/agent"
	"github.com/pompon0bot/lean-harness/internal/leanrepl"
	"github.com/pompon0bot/lean-harness/internal/llm"
	"github.com/pompon0bot/lean-harness/internal/minif2f"
	"github.com/pompon0bot/lean-harness/internal/verifier"
)

func main() {
	var (
		datasetDir      = flag.String("dataset", "", "miniF2F-lean4 directory (required unless -theorem given)")
		theoremFile     = flag.String("theorem", "", "single theorem .lean file (alternative to -dataset)")
		verifierURL     = flag.String("verifier", getenv("VERIFIER_URL", "http://127.0.0.1:8010"), "kimina-compatible verifier base URL")
		plannerURL      = flag.String("planner-url", getenv("OPENAI_BASE_URL", ""), "planner OpenAI-compatible base URL")
		plannerModel    = flag.String("planner-model", getenv("PLANNER_MODEL", ""), "planner model name")
		executorURL     = flag.String("executor-url", getenv("OPENAI_BASE_URL", ""), "executor OpenAI-compatible base URL")
		executorModel   = flag.String("executor-model", getenv("EXECUTOR_MODEL", ""), "executor model name")
		apiKey          = flag.String("api-key", getenv("OPENAI_API_KEY", "not-needed"), "OpenAI API key")
		maxTheorems     = flag.Int("limit", 0, "max theorems to run (0 = all)")
		maxSteps        = flag.Int("max-steps", 24, "max actions per theorem")
		beamWidth       = flag.Int("beam", 4, "beam width")
		outDir          = flag.String("out", "results", "directory for run artifacts")
		verifierBackend = flag.String("verifier-backend", getenv("VERIFIER_BACKEND", "http"), "verifier backend: http (kimina) | inprocess (Go leanrepl)")
		replPath        = flag.String("repl-path", "", "inprocess: path to the repl binary")
		projectDir      = flag.String("project-dir", "", "inprocess: mathlib4 project dir (REPL cwd)")
		replMemGB       = flag.Int64("repl-mem-gb", 12, "inprocess: RLIMIT_AS per REPL in GB (8G kills Mathlib import)")
		replPoolSize    = flag.Int("repl-pool", 4, "inprocess: max concurrent REPLs")
		replMaxUses     = flag.Int("repl-max-uses", -1, "inprocess: commands per REPL before recycle (-1 = unlimited)")
	)
	flag.Parse()

	if *plannerURL == "" || *plannerModel == "" || *executorModel == "" {
		fmt.Fprintln(os.Stderr, "error: -planner-url, -planner-model, -executor-model are required")
		flag.Usage()
		os.Exit(2)
	}
	if *datasetDir == "" && *theoremFile == "" {
		fmt.Fprintln(os.Stderr, "error: -dataset or -theorem is required")
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// --- load theorems -----------------------------------------------------
	var theorems []agent.Theorem
	if *theoremFile != "" {
		loaded, err := minif2f.Load(filepath.Dir(*theoremFile))
		if err != nil {
			fatal("load theorem: %v", err)
		}
		for _, t := range loaded {
			if t.File == *theoremFile {
				theorems = append(theorems, agent.Theorem{ID: t.ID, Statement: t.Statement, Header: t.Header, SourcePath: t.File})
			}
		}
	} else {
		loaded, err := minif2f.Load(*datasetDir)
		if err != nil {
			fatal("load dataset: %v", err)
		}
		theorems = make([]agent.Theorem, 0, len(loaded))
		for _, t := range loaded {
			theorems = append(theorems, agent.Theorem{ID: t.ID, Statement: t.Statement, Header: t.Header, SourcePath: t.File})
		}
	}
	if *maxTheorems > 0 && len(theorems) > *maxTheorems {
		theorems = theorems[:*maxTheorems]
	}
	if len(theorems) == 0 {
		fatal("no theorems found")
	}
	fmt.Printf("loaded %d theorems\n", len(theorems))

	// --- wire the loop -----------------------------------------------------
	// Verifier backend: "http" = kimina server over HTTP; "inprocess" = the Go
	// leanrepl package spawning the repl binary directly (no network layer).
	var v agent.Verifier
	switch *verifierBackend {
	case "http":
		hc := verifier.New(*verifierURL)
		if err := hc.Health(ctx); err != nil {
			fatal("verifier health check failed (%s): %v", *verifierURL, err)
		}
		v = hc
	case "inprocess":
		if *replPath == "" || *projectDir == "" {
			fatal("-verifier-backend=inprocess requires -repl-path and -project-dir")
		}
		pool := leanrepl.NewPool(leanrepl.ReplConfig{
			ReplPath:    *replPath,
			ProjectDir:  *projectDir,
			MaxMemBytes: *replMemGB * 1024 * 1024 * 1024,
		}, *replPoolSize, *replMaxUses)
		defer pool.Close()
		_ = pool // keep reference for clarity
		v = leanrepl.NewClient(leanrepl.NewBackend(pool))
		fmt.Printf("in-process leanrepl: repl=%s project=%s mem=%dGB pool=%d\n",
			*replPath, *projectDir, *replMemGB, *replPoolSize)
	default:
		fatal("unknown -verifier-backend %q (want http|inprocess)", *verifierBackend)
	}
	policy := &agent.ModelPolicy{
		Planner:   llm.New(*plannerURL, *apiKey, *plannerModel),
		Executor:  llm.New(*executorURL, *apiKey, *executorModel),
		MaxTokens: 4096,
	}
	loop := agent.New(v, policy, agent.Config{
		MaxSteps:       *maxSteps,
		BeamWidth:      *beamWidth,
		StepTimeoutSec: 120,
		TheoremTimeout: 30 * time.Minute,
	})

	// --- run ---------------------------------------------------------------
	os.MkdirAll(*outDir, 0o755)
	runID := time.Now().UTC().Format("20060102T150405Z")
	runStart := time.Now()

	var outcomes []agent.Outcome
	proved := 0
	for i, th := range theorems {
		if ctx.Err() != nil {
			fmt.Printf("\ninterrupted after %d/%d\n", i, len(theorems))
			break
		}
		fmt.Printf("[%d/%d] %s ... ", i+1, len(theorems), th.ID)
		out := loop.Prove(ctx, th)
		outcomes = append(outcomes, out)
		if out.Proved {
			proved++
			fmt.Printf("PROVED in %d steps (%.1fs)\n", out.Steps, out.Elapsed.Seconds())
		} else {
			fmt.Printf("failed: %s (%.1fs)\n", out.Error, out.Elapsed.Seconds())
		}
	}

	// --- record artifacts --------------------------------------------------
	elapsed := time.Since(runStart)
	summary := map[string]any{
		"run_id":          runID,
		"started":         runStart.UTC(),
		"elapsed_sec":     elapsed.Seconds(),
		"theorems":        len(theorems),
		"proved":          proved,
		"pass_rate":       float64(proved) / float64(len(theorems)),
		"theorems_per_hr": float64(proved) / elapsed.Hours(),
		"planner":         map[string]string{"url": *plannerURL, "model": *plannerModel},
		"executor":        map[string]string{"url": *executorURL, "model": *executorModel},
		"verifier":        *verifierURL,
		"budget":          map[string]int{"max_steps": *maxSteps, "beam": *beamWidth},
	}
	if len(outcomes) > 0 {
		per := make([]map[string]any, 0, len(outcomes))
		for _, o := range outcomes {
			per = append(per, map[string]any{
				"id": o.TheoremID, "proved": o.Proved, "steps": o.Steps,
				"elapsed_sec": o.Elapsed.Seconds(), "error": o.Error,
			})
		}
		summary["outcomes"] = per
	}
	summaryBytes, _ := json.MarshalIndent(summary, "", "  ")
	summaryPath := filepath.Join(*outDir, runID+".json")
	os.WriteFile(summaryPath, summaryBytes, 0o644)

	// traces
	for _, o := range outcomes {
		tr := loop.Trace(o.TheoremID)
		if len(tr) == 0 {
			continue
		}
		tb, _ := json.MarshalIndent(tr, "", "  ")
		os.WriteFile(filepath.Join(*outDir, runID+"."+o.TheoremID+".trace.json"), tb, 0o644)
	}

	fmt.Printf("\n=== run %s ===\n", runID)
	fmt.Printf("proved %d/%d (%.1f%%) in %.1f min — %.1f theorems/hr\n",
		proved, len(theorems), 100*float64(proved)/float64(len(theorems)),
		elapsed.Minutes(), float64(proved)/elapsed.Hours())
	fmt.Printf("artifacts: %s\n", summaryPath)

	// non-zero exit if nothing proved (useful in CI/scripts)
	if proved == 0 && len(theorems) > 0 {
		os.Exit(1)
	}
}

func getenv(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "error: "+format+"\n", args...)
	os.Exit(1)
}

// keep sort import used for deterministic ordering if needed later
var _ = sort.Strings
var _ = strings.TrimSpace
