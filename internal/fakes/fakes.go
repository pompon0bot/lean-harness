// Package fakes provides in-process test doubles for the harness's external
// dependencies (verifier, LLM endpoints), so the full loop can be developed
// and tested without a GPU box, a Lean toolchain, or model quota.
package fakes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// FakeLLM is an OpenAI-compatible /v1 server that replies with scripted
// responses. Scripts are consumed in order per (model, call-index); when a
// script is exhausted it repeats the last entry.
type FakeLLM struct {
	mu       sync.Mutex
	scripts  map[string][]string // model -> ordered responses
	calls    map[string]int
	Server   *httptest.Server
	Requests []RecordedRequest
}

// RecordedRequest captures one incoming chat completion for assertions.
type RecordedRequest struct {
	Model    string
	Messages []map[string]string
}

// NewFakeLLM starts a fake /v1 endpoint.
func NewFakeLLM() *FakeLLM {
	f := &FakeLLM{
		scripts: map[string][]string{},
		calls:   map[string]int{},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

// Script registers the ordered responses a model should return.
func (f *FakeLLM) Script(model string, responses ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scripts[model] = responses
}

// URL is the base URL for an llm.Client (includes /v1).
func (f *FakeLLM) URL() string { return f.Server.URL + "/v1" }

// Close shuts the server down.
func (f *FakeLLM) Close() { f.Server.Close() }

// CallCount returns how many completions a model received.
func (f *FakeLLM) CallCount(model string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[model]
}

func (f *FakeLLM) handle(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	var req struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	f.mu.Lock()
	idx := f.calls[req.Model]
	f.calls[req.Model]++
	script := f.scripts[req.Model]
	var rec RecordedRequest
	rec.Model = req.Model
	for _, m := range req.Messages {
		rec.Messages = append(rec.Messages, map[string]string{"role": m.Role, "content": m.Content})
	}
	f.Requests = append(f.Requests, rec)
	f.mu.Unlock()

	reply := "fake completion"
	if len(script) > 0 {
		reply = script[min(idx, len(script)-1)]
	}
	resp := map[string]any{
		"choices": []map[string]any{{"message": map[string]string{"role": "assistant", "content": reply}}},
		"usage":   map[string]int{"prompt_tokens": 10, "completion_tokens": 10},
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

// FakeVerifier is a kimina-compatible /api/check + /health server with a
// programmable verdict function.
type FakeVerifier struct {
	mu      sync.Mutex
	verdict func(code string) FakeVerdict
	Server  *httptest.Server
	Calls   []string // codes it was asked to check
}

// FakeVerdict is what the fake verifier returns for a snippet.
type FakeVerdict struct {
	Proved bool
	Error  string // Lean error text when not proved
	Goals  string // goal state when not proved (infotree mode)
}

// NewFakeVerifier starts a fake verifier. verdict is called per snippet.
func NewFakeVerifier(verdict func(code string) FakeVerdict) *FakeVerifier {
	f := &FakeVerifier{verdict: verdict}
	f.Server = httptest.NewServer(http.HandlerFunc(f.handle))
	return f
}

// URL is the base URL for a verifier.Client.
func (f *FakeVerifier) URL() string { return f.Server.URL }

// Close shuts the server down.
func (f *FakeVerifier) Close() { f.Server.Close() }

func (f *FakeVerifier) handle(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/health"):
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok"}`))
	case strings.HasSuffix(r.URL.Path, "/api/check"):
		var req struct {
			Snippets []struct {
				ID   string `json:"id"`
				Code string `json:"code"`
			} `json:"snippets"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		f.mu.Lock()
		for _, s := range req.Snippets {
			f.Calls = append(f.Calls, s.Code)
		}
		f.mu.Unlock()

		results := []map[string]any{}
		for _, s := range req.Snippets {
			v := f.verdict(s.Code)
			// Real kimina shape: result nests the REPL payload under "response".
			payload := map[string]any{"env": 0}
			if !v.Proved {
				if v.Error != "" {
					payload["messages"] = []map[string]any{{
						"severity": "error",
						"pos":      map[string]int{"line": 1, "column": 1},
						"endPos":   map[string]int{"line": 1, "column": 10},
						"data":     v.Error,
					}}
				} else {
					payload["sorries"] = []map[string]any{{
						"pos":        map[string]int{"line": 2, "column": 1},
						"endPos":     map[string]int{"line": 2, "column": 6},
						"goal":       v.Goals,
						"proofState": 0,
					}}
				}
			}
			results = append(results, map[string]any{"id": s.ID, "time": 0.1, "response": payload})
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	default:
		http.NotFound(w, r)
	}
}
