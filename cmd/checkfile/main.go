// Throwaway checker: verify a single .lean file through the leanrepl backend.
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/pompon0bot/lean-harness/internal/leanrepl"
)

func main() {
	pool := leanrepl.NewPool(leanrepl.ReplConfig{
		ReplPath:    "/home/user/lean-harness/workspace/repl/.lake/build/bin/repl",
		ProjectDir:  "/home/user/lean-harness/workspace/mathlib4",
		MaxMemBytes: 12 * 1024 * 1024 * 1024,
	}, 1, -1)
	defer pool.Close()

	b, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Println("read error:", err)
		os.Exit(1)
	}
	// No deadlines at all: cold Mathlib import can take 5+ min on this box.
	// (~2-4 min); the REPL-internal timeout bounds the command instead.
	ctx := context.Background()
	resp, err := pool.Get(ctx, "", string(b), "full", 0)
	if err != nil {
		fmt.Println("VERIFY ERROR:", err)
		os.Exit(1)
	}
	fmt.Printf("proved=%v error=%v sorry=%v\n", resp.IsProved(), resp.HasError(), resp.HasSorry())
	if resp.HasError() {
		fmt.Println("--- errors ---")
		fmt.Println(resp.ErrorText())
	}
	if resp.HasSorry() {
		fmt.Println("--- goals ---")
		fmt.Println(resp.Goals())
	}
	for _, m := range resp.Messages {
		if m.Severity == "warning" {
			fmt.Printf("warning: %s\n", m.Data)
		}
	}
}