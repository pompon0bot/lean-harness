// Command difftest validates the verifier backends against the known
// input/output corpus (internal/difftest) and, when -kimina is given,
// checks the Go leanrepl backend agrees with kimina on every case.
//
// This is the correctness gate for the leanrepl rewrite — no models
// involved, deterministic Lean-in/Lean-out.
//
// Usage:
//
//	difftest -repl-path workspace/repl/.lake/build/bin/repl \
//	         -project-dir workspace/mathlib4 \
//	         [-kimina http://127.0.0.1:8010]   # optional cross-check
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

	"github.com/pompon0bot/lean-harness/internal/difftest"
	"github.com/pompon0bot/lean-harness/internal/leanrepl"
	"github.com/pompon0bot/lean-harness/internal/verifier"
)

func main() {
	replPath := flag.String("repl-path", "", "path to repl binary (required)")
	projectDir := flag.String("project-dir", "", "mathlib4 project dir (required)")
	kiminaURL := flag.String("kimina", "", "optional: kimina URL to cross-check against")
	memGB := flag.Int64("mem-gb", 12, "RLIMIT_AS per REPL in GB")
	minif2fDir := flag.String("minif2f", "", "optional: also validate N miniF2F Valid theorems (wrong-proof variants)")
	minif2fN := flag.Int("minif2f-n", 5, "how many miniF2F theorems to include")
	timeoutSec := flag.Float64("timeout", 300, "per-check timeout seconds")
	outJSON := flag.String("out", "", "optional: write full report to this JSON file")
	flag.Parse()

	if *replPath == "" || *projectDir == "" {
		fmt.Fprintln(os.Stderr, "error: -repl-path and -project-dir are required")
		os.Exit(2)
	}

	// Build the case list: corpus + optional miniF2F variants.
	cases := difftest.Cases()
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

	// --- Go leanrepl backend (the one under test) ---
	pool := leanrepl.NewPool(leanrepl.ReplConfig{
		ReplPath:    *replPath,
		ProjectDir:  *projectDir,
		MaxMemBytes: *memGB * 1024 * 1024 * 1024,
	}, 2, -1)
	defer pool.Close()
	goClient := leanrepl.NewClient(leanrepl.NewBackend(pool))

	// --- optional kimina cross-check ---
	var kiminaClient *verifier.Client
	if *kiminaURL != "" {
		kiminaClient = verifier.New(*kiminaURL)
		if err := kiminaClient.Health(ctx); err != nil {
			fmt.Fprintf(os.Stderr, "error: kimina health check failed: %v\n", err)
			os.Exit(1)
		}
	}

	fmt.Printf("difftest: %d cases against known input/output pairs\n", len(cases))
	fmt.Printf("  leanrepl: repl=%s project=%s\n", *replPath, *projectDir)
	if kiminaClient != nil {
		fmt.Printf("  kimina cross-check: %s\n", *kiminaURL)
	}
	fmt.Println()

	type row struct {
		Name       string
		Want       string
		GoVerdict  string
		KimVerdict string
		GoDetail   string
		ExpectedOK bool
		KimAgrees  bool
	}
	var rows []row
	pass, fail := 0, 0

	for _, c := range cases {
		gv, gd := runOne(ctx, goClient, c.Code, *timeoutSec)
		// Want=="" means "consistency check only" (miniF2F cases where the
		// exact verdict text varies); skip the fixed-expectation check.
		expectedOK := c.Want == "" || gv == c.Want

		kv := ""
		kimAgrees := true // trivially true when no kimina configured
		if kiminaClient != nil {
			var kd string
			kv, kd = runOne(ctx, kiminaClient, c.Code, *timeoutSec)
			kimAgrees = kv == gv
			_ = kd
		}

		ok := expectedOK && kimAgrees
		if ok {
			pass++
		} else {
			fail++
		}
		rows = append(rows, row{c.Name, c.Want, gv, kv, gd, expectedOK, kimAgrees})

		status := "PASS"
		if !ok {
			status = "*** FAIL ***"
		}
		line := fmt.Sprintf("[%s] %-28s want=%-11s go=%-11s", status, c.Name, c.Want, gv)
		if kiminaClient != nil {
			line += fmt.Sprintf(" kimina=%-11s", kv)
		}
		fmt.Println(line)
		if !expectedOK {
			fmt.Printf("    expected %q but got %q: %s\n", c.Want, gv, gd)
		}
		if kiminaClient != nil && !kimAgrees {
			fmt.Printf("    kimina disagrees with leanrepl\n")
		}
	}

	fmt.Printf("\n=== summary: %d pass, %d fail (of %d) ===\n", pass, fail, len(cases))

	if *outJSON != "" {
		report := map[string]any{"pass": pass, "fail": fail, "total": len(cases), "rows": rows}
		b, _ := json.MarshalIndent(report, "", "  ")
		os.WriteFile(*outJSON, b, 0o644)
		fmt.Printf("report: %s\n", *outJSON)
	}

	if fail > 0 {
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

// miniF2FCases loads N Valid theorems with a wrong proof ("by simp").
// Expected verdict is derived: these are hard theorems, so "by simp" will
// not close them — we accept either lean_error or sorry as valid outcomes
// (Want is set to "" meaning "any deterministic verdict", checked for
// consistency across backends instead).
func miniF2FCases(dir string, n int) ([]difftest.Case, error) {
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
	var out []difftest.Case
	for _, name := range names {
		b, err := os.ReadFile(filepath.Join(dir, "Valid", name))
		if err != nil {
			return nil, err
		}
		code := string(b)
		code = strings.Replace(code, ":= by sorry", ":= by simp", 1)
		// Want="" -> consistency check only (leanrepl vs kimina), no fixed
		// expectation, since the exact error text varies.
		out = append(out, difftest.Case{Name: "minif2f_" + strings.TrimSuffix(name, ".lean"), Code: code, Want: ""})
	}
	return out, nil
}
