# Contributing to Answerbit CLI

Thank you for your interest in contributing to `answerbit-cli`.

## Architectural Principles

`answerbit-cli` is intentionally a **thin protocol client**, not a local business-logic runtime:

- **Strict credential and route isolation**:
  - OpenAPI keys (`Authorization: Bearer sk-...`) are sent only to `/api/v1/*`.
  - Never mix multiple auth headers in a single HTTP request.
  - Never log, persist in receipts, or print plaintext API keys or tokens.
- **Public repository hygiene**:
  - Default endpoint is `https://answerbit.qq.com`.
  - Never hardcode private/internal endpoints or environment aliases; non-default environments must be configured via `--profile`, `--base-url`, or `ANSWERBIT_BASE_URL`.
- **Agent-native UX**:
  - Keep `stdout` strictly machine-consumable (final answer text or `--json` output); send progress and diagnostics to `stderr`.
  - Never block on interactive TTY prompts when required arguments are missing; fail fast with a stable exit code and an actionable hint.

## Development Setup

Requirements: Go 1.24+.

```bash
git clone git@github.com:answerbit-ai/answerbit-cli.git
cd answerbit-cli
make test
make vet
make build
```

## Coding Standards

- Follow idiomatic Go community conventions and run `gofmt -w .` before committing.
- Keep comments concise, clear, and written in English.
- Wrap errors with `%w` to preserve error chains; map user-facing failures to `internal/exitcode`.
- Follow the `Options -> complete -> validate -> run` pattern in `internal/cli/` and avoid package-level mutable globals.
- Add unit tests (using `httptest.Server` and `t.TempDir()`) for all new behavior and bug fixes.

## Pull Request Checklist

1. `gofmt` produces no diff and `go vet ./...` passes.
2. `go test -race -count=1 ./...` passes cleanly.
3. No secrets, tokens, or internal URLs appear in code, tests, or docs.
4. Update `README.md` and `CHANGELOG.md` when adding user-visible commands or flags.
