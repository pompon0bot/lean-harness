# lean-harness

LLM theorem-proving harness: benchmarks and evolves proof search on miniF2F,
targeting a planner/executor/replanner stack for hard theorems.

## Architecture

- **Verifier:** in-process Go `leanrepl` backend — spawns leanprover-community/repl directly (stdio JSON protocol, REPL pool), no server layer.
  Built from source with pinned SHAs — see `VERSIONS`. Docker is NOT usable in
  the dev sandbox (seccomp-blocked); the server runs host-direct there and in
  a container on the deploy host.
- **Harness:** Go, model-agnostic (OpenAI-compatible /v1 only).
- **Executors:** specialized prover models (Goedel-Prover-V2-8B etc.).
- **Planner:** general model (Qwen4-35B-A3B).
- **Search:** SOTA cascade — whole-proof generate+revise with Lean error
  feedback; best-first search fallback; agentic toolbox tier.

## Building (Bazel, hermetic, no docker daemon required)

```sh
bazel build //cmd/harness:harness_tarball   # image -> docker-load tarball
bazel build //cmd/harness:static_gate       # enforces static linking
```

Policy: **nothing dynamically linked** — enforced by the `static_gate` genrule
(fails the build on ELF interpreter / NEEDED deps). A static binary cannot
dlopen, so this is a definitive guarantee, verified in both directions.

## Running in restricted environments

Images built here run under **proot** (ptrace-based chroot emulation) for
smoke-testing where real containers are impossible. See VERSIONS for the
extract-and-run pipeline and its caveats.

## Layout

| Path | What |
|---|---|
| `cmd/harness/` | harness binary + image build + static gate |
| `workspace/` | (gitignored) pinned Lean stack: repl, mathlib4, miniF2F dataset |
| `VERSIONS` | every pin: toolchains, SHAs, image digests, gotchas |

## CI

- `ci.yml` (every push/PR): bazel build + static gate + compose schema
  validation + harness image build/push to ghcr.io. Fast.
- `compose-e2e.yml` (manual/nightly): full `docker compose up` with the real
