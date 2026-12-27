# Changelog

All notable changes to `answerbit-cli` will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed

- `scripts/install.sh`: resolve `latest` via the `/releases/latest` redirect before falling back to `api.github.com`, avoiding GitHub's 60 req/hr unauthenticated REST API rate limit on shared NAT/CI IPs.

## [0.1.0] - 2026-12-27

### Added

- **Authentication & profiles**: OpenAPI key management (`answerbit auth login`, `auth status`, `auth switch`, `auth logout`), OAuth 2.1 PKCE browser and headless `--remote` login (`answerbit auth login --oauth`) with automatic token refresh, profile preferences (`answerbit config show`, `config set-brand`), and environment diagnostics (`answerbit doctor`).
- **Workspace & credits**: `answerbit workspace` and `answerbit credits` with Charm `lipgloss` tables on TTYs and clean tab tables on pipes.
- **Hosted GEO Agent & interactive TUI**: `answerbit run` with idempotent `202 Accepted` submission, AG-UI SSE `Last-Event-ID` resume, Charm `glamour` Markdown rendering, `-c`/`--continue`, `-o`/`--output`, `--raw`, `--async`, `--json`, graceful `Ctrl+C` cancellation, local thread/receipt history (`answerbit threads`, `answerbit runs`), and full-screen Bubble Tea v2 interactive TUI (`answerbit` / `answerbit chat`).
- **Dynamic MCP projection**: `answerbit tools`, `answerbit schema`, and `answerbit call` dynamically discovering and invoking `/mcp` tools over Streamable HTTP (preserving server `prepare → commit` write guardrails and strict credential isolation from `/api/v1/*`).
- **Data API escape hatch & lifecycle**: `answerbit api` strictly scoped to `/api/v1/*`, `answerbit init` one-command setup + Agent Skill installer, `answerbit upgrade` with SHA256 verification and Windows two-step self-replacement, dynamic shell completions, and `ANSWERBIT_DEBUG=http` redacted diagnostics.
- **Release & CI infrastructure**: cross-platform GitHub Actions CI (`ubuntu`, `macos`, `windows`, `golangci-lint`, `govulncheck`), GoReleaser v2 archives + `checksums.txt`, and `scripts/install.sh`.
