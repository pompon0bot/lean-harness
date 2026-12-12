// Package minif2f loads the miniF2F benchmark (yangky11/miniF2F-lean4 port).
// The dataset is a directory of .lean files; each theorem is extracted as a
// statement + the imports it needs.
package minif2f

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Theorem is one benchmark problem.
type Theorem struct {
	ID                 string // e.g. "nat.add_comm0"
	File               string // source file
	Statement          string // full theorem signature + statement
	StatementWithSorry string // statement with ":= by sorry" (executor training form)
	Header             string // imports needed (e.g. "import Mathlib")
}

// theoremRe matches "theorem <name> ... :" up to the proof delimiter.
var theoremRe = regexp.MustCompile(`(?m)^theorem\s+([A-Za-z0-9_.']+)\s+`)

// Load reads all .lean files under dir and extracts theorem statements.
// Files follow the miniF2F-lean4 layout: one theorem per file is common, but
// we handle multiple theorems per file too.
func Load(dir string) ([]Theorem, error) {
	var out []Theorem
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".lean") {
			return nil
		}
		theorems, err := parseFile(path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, theorems...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func parseFile(path string) ([]Theorem, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var (
		imports    []string
		statements []string
		current    strings.Builder
		inThm      bool
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		line := sc.Text()
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "import ") {
			imports = append(imports, trimmed)
			continue
		}
		if !inThm && theoremRe.MatchString(line) {
			inThm = true
			current.Reset()
		}
		if inThm {
			current.WriteString(line)
			current.WriteString("\n")
			// statement ends at the proof delimiter (:= by, :=, or where)
			if strings.Contains(line, ":=") || strings.Contains(line, "where") {
				statements = append(statements, strings.TrimSpace(current.String()))
				inThm = false
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	header := strings.Join(dedup(imports), "\n")
	var out []Theorem
	base := strings.TrimSuffix(filepath.Base(path), ".lean")
	for i, stmt := range statements {
		id := base
		if m := theoremRe.FindStringSubmatch(stmt); len(m) > 1 {
			id = base + "." + m[1]
		}
		if len(statements) > 1 {
			id = fmt.Sprintf("%s#%d", id, i)
		}
		out = append(out, Theorem{
			ID:                 id,
			File:               path,
			Statement:          stripProof(stmt),
			StatementWithSorry: withSorry(stmt),
			Header:             header,
		})
	}
	return out, nil
}

// proofDelimRe matches the ":= by sorry" / ":= sorry" / ":= by <tactic>"
// that starts a proof body. The dataset ships ":= by sorry"; the harness needs
// the bare theorem signature so the model supplies the proof and the verifier
// tests it. We keep the ":=" so the proof attaches correctly (Lean requires
// "theorem ... := <proof>", not "theorem ... : <proof>").
var proofDelimRe = regexp.MustCompile(`(?s)\s*:=\s*(by\s+)?sorry\s*$`)

// stripProof removes the proof body (and any trailing sorry) from a theorem
// statement, leaving "theorem name ... :=".
func stripProof(stmt string) string {
	return strings.TrimRight(proofDelimRe.ReplaceAllString(stmt, " :="), " \n")
}

// withSorry returns the statement in the executor's trained form: the dataset
// already ships ":= by sorry", so this normalizes any proof body back to
// ":= by sorry" (Goedel-Prover-V2 keeps the sorry tail on the statement).
func withSorry(stmt string) string {
	s := strings.TrimRight(proofDelimRe.ReplaceAllString(stmt, ""), " \n")
	return s + " := by sorry"
}

func dedup(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
