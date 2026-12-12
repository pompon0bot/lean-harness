// Command difftest runs the differential test: the same Lean snippets through
// both verifier backends (Go leanrepl in-process vs kimina over HTTP), then
// asserts the verdicts agree. This is the correctness gate for the leanrepl
// rewrite — no models involved, deterministic Lean-in/Lean-out.
//
// Usage:
//
//	difftest -kimina http://127.0.0.1:8010 \
//	         -repl-path workspace/repl/.lake/build/bin/repl \
//	         -project-dir workspace/mathlib4
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pompon0bot/lean-harness/internal/leanrepl"
	"github.com/pompon0bot/lean-harness/internal/verifier"
)

// Case is one differential test case.
type Case struct {
	Name string
	Code string
}

func main() {
	kiminaURL := flag.String("kimina", "http://127.0.0.1:8010", "kimina verifier base URL")
	replPath := flag.String("repl-path", "", "path to repl binary (required)")
	projectDir := flag.String("project-dir", "", "mathlib4 project dir (required)")
	memGB := flag.Int64("mem-gb", 12, "RLIMIT_AS per REPL in GB")
	minif2fDir := flag.String("minif2f", "", "optional: also diff N miniF2F Valid theorems (with 'by simp' proof)")
	minif2fN := flag.Int("minif2f-n", 5, "how many miniF2F theorems to include")
	timeoutSec := flag.Float64("timeout", 300, "per-check timeout seconds")
	outJSON := flag.String("out", "", "optional: write full comparison report to this JSON file")
	flag.Parse()

	if *replPath == "" || *projectDir == "" {
		fmt.Fprintln(os.Stderr, "error: -repl-path and -project-dir are required")
		os.Exit(2)
	}

	cases := builtInCases()
	if *minif2fDir != "" {
		mf, err := miniF2FCases(*minif2fDir, *minif2fN)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error loading miniF2F: %v\n", err)
			os.Exit(1)
		}
		cases = append(cases, mf...)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(float64(len(cases))*(*timeoutSec+30))*time.Second)
	defer cancel()

	// --- backends ---
	httpClient := verifier.New(*kiminaURL)
	if err := httpClient.Health(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "error: kimina health check failed: %v\n", err)
		os.Exit(1)
	}
	pool := leanrepl.NewPool(leanrepl.ReplConfig{
		ReplPath:    *replPath,
		ProjectDir:  *projectDir,
		MaxMemBytes: *memGB * 1024 * 1024 * 1024,
	}, 2, -1)
	defer pool.Close()
	goClient := leanrepl.NewClient(leanrepl.NewBackend(pool))

	fmt.Printf("differential test: %d cases\n", len(cases))
	fmt.Printf("  kimina:    %s\n", *kiminaURL)
	fmt.Printf("  leanrepl:  repl=%s project=%s\n\n", *replPath, *projectDir)

	type row struct {
		Name                  string
		GoVerdict, KimVerdict string
		GoDetail, KimDetail   string
		Agree                 bool
	}
	var rows []row
	agreements, disagreements := 0, 0

	for _, c := range cases {
		gv, gd := runOne(ctx, goClient, c.Code, *timeoutSec)
		kv, kd := runOne(ctx, httpClient, c.Code, *timeoutSec)
		agree := gv == kv
		if agree {
			agreements++
		} else {
			disagreements++
		}
		rows = append(rows, row{c.Name, gv, kv, gd, kd, agree})
		status := "AGREE"
		if !agree {
			status = "*** DISAGREE ***"
		}
		fmt.Printf("[%s] %-28s go=%-12s kimina=%-12s %s\n", status, c.Name, gv, kv, c.Name)
		if !agree {
			fmt.Printf("    go:    %s\n    kimina: %s\n", gd, kd)
		}
	}

	fmt.Printf("\n=== summary: %d agree, %d disagree (of %d) ===\n", agreements, disagreements, len(cases))

	if *outJSON != "" {
		report := map[string]any{
			"agreements": agreements, "disagreements": disagreements, "total": len(cases),
			"rows": rows,
		}
		b, _ := json.MarshalIndent(report, "", "  ")
		os.WriteFile(*outJSON, b, 0o644)
		fmt.Printf("report: %s\n", *outJSON)
	}

	if disagreements > 0 {
		os.Exit(1)
	}
}

// runOne returns (verdict, detail) for one snippet through one backend.
func runOne(ctx context.Context, v interface {
	CheckOne(ctx context.Context, id, code, infotree string, timeoutSec float64) (*verifier.CommandResponse, error)
}, code string, timeoutSec float64) (string, string) {
	resp, err := v.CheckOne(ctx, "diff", code, "", timeoutSec)
	if err != nil {
		return "error:" + truncate(err.Error(), 60), err.Error()
	}
	switch {
	case resp.IsProved():
		return "proved", ""
	case resp.HasError():
		return "lean_error", resp.ErrorText()
	case resp.HasSorry():
		return "sorry", resp.Goals()
	default:
		return "unknown", fmt.Sprintf("%+v", resp.Response)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// builtInCases are known-outcome snippets exercising every verdict path.
func builtInCases() []Case {
	return []Case{
		{"proved_decide", "example : 2 + 2 = 4 := by decide"},
		{"proved_simp", "example : 0 + n = n := by simp"},
		{"lean_error_decide", "example : 2 + 2 = 5 := by decide"},
		{"lean_error_typo", "example : 2 + 2 = 4 := by bogusTacticHere"},
		{"sorry_goal", "example : 2 + 2 = 5 := by sorry"},
		{"multi_sorry", "example : True ∧ True := by\n  constructor\n  · sorry\n  · sorry"},
		{"no_import_pure", "example : 1 + 1 = 2 := by rfl"},
		{"theorem_form", "theorem diff_test (n : ℕ) : n + 0 = n := by simp"},
	}
}

// miniF2FCases loads N Valid theorems and appends a wrong proof ("by simp"),
// so both backends must report the same Lean error / sorry behavior.
func miniF2FCases(dir string, n int) ([]Case, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "Valid"))
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".lean") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) > n {
		names = names[:n]
	}
	var out []Case
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, "Valid", name))
		if err != nil {
			return nil, err
		}
		code := string(b)
		// Replace the dataset's ":= by sorry" with a wrong proof so we test
		// error/sorry paths identically on both backends.
		code = strings.Replace(code, ":= by sorry", ":= by simp", 1)
		out = append(out, Case{Name: "minif2f_" + strings.TrimSuffix(name, ".lean"), Code: code})
	}
	return out, nil
}
