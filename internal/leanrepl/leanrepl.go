// Package leanrepl is a Go implementation of the Lean REPL backend: it
// spawns the leanprover-community/repl binary as a subprocess and speaks its
// line-delimited JSON protocol over stdio (the leanprover-community/repl
// contract; protocol details validated 2026-12-12 against a reference server).
//
// Protocol (validated 2026-12-12 against a reference server):
//
//	write:  {"cmd": "<lean code>"} + "\n\n"   (first command per REPL)
//	        {"cmd": ..., "env": 0, "gc": true} (subsequent commands)
//	read:  JSON response lines until a blank line (the "\n\n" terminator)
//
// A clean proof returns {"env": N} with no messages/sorries. Errors appear as
// messages with severity "error"; unresolved goals as entries in "sorries".
package leanrepl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Command is one request to the REPL.
type Command struct {
	Cmd      string `json:"cmd"`
	Env      *int   `json:"env,omitempty"`
	GC       *bool  `json:"gc,omitempty"`
	Infotree string `json:"infotree,omitempty"`
}

// Repl is one running REPL subprocess. Not safe for concurrent Send calls;
// the Pool serializes access.
type Repl struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  *bufio.Reader
	stderr  io.ReadCloser
	uses    int
	header  string // import header sent as first command, if any
	closed  bool
	memCap  int64 // RLIMIT_AS bytes applied at spawn (0 = unlimited)
	logPath string
}

// ReplConfig configures REPL spawning.
type ReplConfig struct {
	ReplPath    string // path to the repl binary (e.g. /repl/.lake/build/bin/repl)
	ProjectDir  string // cwd for the REPL (the mathlib4 project)
	LakePath    string // path to lake (default "lake", resolved via PATH)
	MaxMemBytes int64  // RLIMIT_AS per REPL (0 = unlimited)
}

// Start spawns the REPL binary via `lake env <repl>` in the project dir.
func Start(ctx context.Context, cfg ReplConfig, header string) (*Repl, error) {
	lake := cfg.LakePath
	if lake == "" {
		lake = "lake"
	}
	cmd := exec.CommandContext(ctx, lake, "env", cfg.ReplPath)
	cmd.Dir = cfg.ProjectDir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("leanrepl: stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("leanrepl: stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("leanrepl: stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("leanrepl: start %s: %w", lake, err)
	}

	r := &Repl{
		cmd:    cmd,
		stdin:  stdin,
		stdout: bufio.NewReaderSize(stdout, 1<<20),
		stderr: stderr,
		header: header,
		memCap: cfg.MaxMemBytes,
	}
	// Note: RLIMIT_AS is applied via a wrapper when MaxMemBytes > 0 and the
	// platform supports it; see applyMemCap. For now we rely on the caller's
	// environment (the gotcha we hit: 8G cap kills Mathlib import silently).
	if cfg.MaxMemBytes > 0 {
		if err := r.applyMemCap(cfg.MaxMemBytes); err != nil {
			r.Close()
			return nil, err
		}
	}

	// If a header was provided, send it as the first command (reference parity:
	// headers don't count toward uses).
	if strings.TrimSpace(header) != "" {
		if _, err := r.sendRaw(ctx, Command{Cmd: header}); err != nil {
			r.Close()
			return nil, fmt.Errorf("leanrepl: header command: %w", err)
		}
	}
	return r, nil
}

// applyMemCap sets RLIMIT_AS on the child. Done via SysProcAttr isn't directly
// supported, so we re-exec under a tiny sh -c 'ulimit -v ...' wrapper is NOT
// used (keeps the binary path clean); instead we set it on the current process
// group is wrong too. The correct approach: exec.Command with SysProcAttr
// doesn't carry rlimits, so we spawn via `bash -c 'ulimit -v N && exec lake ...'`.
func (r *Repl) applyMemCap(bytes int64) error {
	// ulimit -v takes kilobytes.
	kb := bytes / 1024
	// Re-spawn under a shell that sets the limit then execs the real command.
	// This mirrors the reference server's setrlimit(RLIMIT_AS) approach.
	r.cmd.Process.Kill()
	r.cmd.Wait()

	args := r.cmd.Args // [lake env replpath]
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = shellQuote(a)
	}
	inner := strings.Join(quoted, " ")
	wrapped := exec.Command("bash", "-c", fmt.Sprintf("ulimit -v %d && exec %s", kb, inner))
	wrapped.Dir = r.cmd.Dir
	wrapped.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := wrapped.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := wrapped.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := wrapped.StderrPipe()
	if err != nil {
		return err
	}
	if err := wrapped.Start(); err != nil {
		return err
	}
	r.cmd = wrapped
	r.stdin = stdin
	r.stdout = bufio.NewReaderSize(stdout, 1<<20)
	r.stderr = stderr
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// Send runs one command and returns the parsed response.
func (r *Repl) Send(ctx context.Context, code, infotree string, timeout time.Duration) (*Response, error) {
	if r.closed {
		return nil, fmt.Errorf("leanrepl: REPL closed")
	}
	c := Command{Cmd: code}
	if infotree != "" {
		c.Infotree = infotree
	}
	// Subsequent commands (not the first) get env:0 + gc:true (reference parity).
	if r.uses > 0 {
		zero := 0
		t := true
		c.Env = &zero
		c.GC = &t
	}

	sendCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		sendCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	resp, err := r.sendRaw(sendCtx, c)
	if err != nil {
		return nil, err
	}
	r.uses++
	return resp, nil
}

// sendRaw writes the JSON payload and reads the response until the blank-line
// terminator, then drains stderr (reference impl raises on non-empty stderr).
func (r *Repl) sendRaw(ctx context.Context, c Command) (*Response, error) {
	payload, err := json.Marshal(c)
	if err != nil {
		return nil, err
	}
	// The repl protocol: JSON line + "\n\n" terminator (reference parity).
	payload = append(payload, '\n', '\n')

	if err := sendWithDone(ctx, r.stdin, payload); err != nil {
		return nil, fmt.Errorf("leanrepl: write: %w", err)
	}

	// Read response lines until blank line or EOF.
	var buf bytes.Buffer
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			line, err := r.stdout.ReadBytes('\n')
			if len(line) > 0 {
				trimmed := strings.TrimSpace(string(line))
				if trimmed == "" {
					return // blank line = terminator
				}
				buf.Write(line)
			}
			if err != nil {
				return // EOF or read error
			}
		}
	}()

	select {
	case <-done:
	case <-ctx.Done():
		r.Close() // kill the REPL so a blocked read unblocks
		return nil, ctx.Err()
	}

	raw := buf.Bytes()
	if len(bytes.TrimSpace(raw)) == 0 {
		// Empty response: check stderr for the real error (reference parity —
		// this is exactly the 8G-cap failure mode: REPL dies silently).
		errTxt := r.drainStderr()
		if errTxt != "" {
			return nil, fmt.Errorf("leanrepl: REPL produced no output; stderr: %s", errTxt)
		}
		return nil, fmt.Errorf("leanrepl: REPL produced no output (possible memory-cap kill)")
	}

	var resp Response
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("leanrepl: JSON decode error: %w (raw: %.200s)", err, raw)
	}
	return &resp, nil
}

// sendWithDone writes payload, returning early if ctx is done.
//
// NOTE: the write itself is NOT cancellable — a pipe write can block until the
// reader drains, and the REPL may legitimately take minutes to consume a
// command (cold Mathlib import) before reading more. Aborting the write on
// ctx.Done() would kill the REPL mid-command (the observed "write: context
// deadline exceeded"). So we always wait for the write to complete; timeouts
// are enforced on the READ side, where the REPL's actual processing shows up.
func sendWithDone(ctx context.Context, w io.WriteCloser, payload []byte) error {
	done := make(chan error, 1)
	go func() {
		_, err := w.Write(payload)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Write is in progress and not abortable; wait for it rather than
		// killing the REPL mid-command. The read phase enforces the timeout.
		return <-done
	}
}

// drainStderr reads whatever the REPL wrote to stderr (non-blocking best effort).
func (r *Repl) drainStderr() string {
	if r.stderr == nil {
		return ""
	}
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(r.stderr, 1<<16))
		ch <- result{b, err}
	}()
	select {
	case res := <-ch:
		return strings.TrimSpace(string(res.b))
	case <-time.After(200 * time.Millisecond):
		return ""
	}
}

// Uses returns how many commands this REPL has run (header excluded).
func (r *Repl) Uses() int { return r.uses }

// Close kills the REPL process group and waits.
func (r *Repl) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	r.stdin.Close()
	if r.cmd.Process != nil {
		// Kill the whole process group (reference parity: kill process group SIGKILL).
		syscall.Kill(-r.cmd.Process.Pid, syscall.SIGKILL)
	}
	return r.cmd.Wait()
}

// Response is the REPL's reply to one command.
type Response struct {
	Env      int       `json:"env"`
	Messages []Message `json:"messages,omitempty"`
	Sorries  []Sorry   `json:"sorries,omitempty"`
}

// Message is one Lean diagnostic.
type Message struct {
	Severity string `json:"severity"`
	Pos      Pos    `json:"pos"`
	EndPos   Pos    `json:"endPos"`
	Data     string `json:"data"`
}

// Pos is a source position.
type Pos struct {
	Line   uint32 `json:"line"`
	Column uint32 `json:"column"`
}

// Sorry is an unresolved goal.
type Sorry struct {
	Pos        Pos    `json:"pos"`
	EndPos     Pos    `json:"endPos"`
	Goal       string `json:"goal"`
	ProofState int    `json:"proofState"`
}

// HasError reports a Lean error message.
func (r *Response) HasError() bool {
	for _, m := range r.Messages {
		if m.Severity == "error" {
			return true
		}
	}
	return false
}

// HasSorry reports unresolved goals.
func (r *Response) HasSorry() bool { return len(r.Sorries) > 0 }

// IsProved reports a clean success.
func (r *Response) IsProved() bool { return !r.HasError() && !r.HasSorry() }

// Goals joins open goals.
func (r *Response) Goals() string {
	var parts []string
	for _, s := range r.Sorries {
		parts = append(parts, s.Goal)
	}
	return strings.Join(parts, "\n")
}

// ErrorText joins error messages.
func (r *Response) ErrorText() string {
	var parts []string
	for _, m := range r.Messages {
		if m.Severity == "error" {
			parts = append(parts, fmt.Sprintf("%d:%d %s", m.Pos.Line, m.Pos.Column, m.Data))
		}
	}
	return strings.Join(parts, "\n")
}

// Pool manages a set of REPLs (Go port of the reference server's REPL manager).
type Pool struct {
	cfg        ReplConfig
	MaxRepls   int
	MaxUses    int // per-REPL command budget before recycling (-1 = unlimited)
	mu         sync.Mutex
	free       map[string][]*Repl // header -> free REPLs
	busy       int
	headerHist map[string]time.Time
}

// NewPool creates a REPL pool.
func NewPool(cfg ReplConfig, maxRepls, maxUses int) *Pool {
	if maxRepls <= 0 {
		maxRepls = 4
	}
	return &Pool{
		cfg:        cfg,
		MaxRepls:   maxRepls,
		MaxUses:    maxUses,
		free:       map[string][]*Repl{},
		headerHist: map[string]time.Time{},
	}
}

// Get checks code using a REPL for the given header. It acquires a REPL
// (reusing a free one with a matching header when possible), runs the header
// if needed, sends the command, and releases the REPL.
func (p *Pool) Get(ctx context.Context, header, code, infotree string, timeout time.Duration) (*Response, error) {
	r, err := p.acquire(ctx, header)
	if err != nil {
		return nil, err
	}
	resp, err := r.Send(ctx, code, infotree, timeout)
	p.release(r)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (p *Pool) acquire(ctx context.Context, header string) (*Repl, error) {
	p.mu.Lock()
	// Reuse a free REPL with a matching header.
	if list := p.free[header]; len(list) > 0 {
		r := list[len(list)-1]
		p.free[header] = list[:len(list)-1]
		p.busy++
		p.mu.Unlock()
		return r, nil
	}
	// Spawn a new one if under the cap.
	if p.busy < p.MaxRepls {
		p.busy++
		p.mu.Unlock()
		r, err := Start(ctx, p.cfg, header)
		if err != nil {
			p.mu.Lock()
			p.busy--
			p.mu.Unlock()
			return nil, err
		}
		p.headerHist[header] = time.Now()
		return r, nil
	}
	p.mu.Unlock()
	return nil, fmt.Errorf("leanrepl: pool exhausted (%d busy, max %d)", p.busy, p.MaxRepls)
}

func (p *Pool) release(r *Repl) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy--
	// Recycle when the use budget is spent (reference: exhausted REPLs close).
	if p.MaxUses >= 0 && r.uses >= p.MaxUses {
		go r.Close()
		return
	}
	p.free[r.header] = append(p.free[r.header], r)
}

// Close shuts down all pooled REPLs.
func (p *Pool) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, list := range p.free {
		for _, r := range list {
			r.Close()
		}
	}
	p.free = map[string][]*Repl{}
}
