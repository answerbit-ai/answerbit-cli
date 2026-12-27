# Changelog

All notable changes to `answerbit-cli` will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- OpenAPI key profile management (`answerbit auth login`, `auth status`, `auth switch`, `auth logout`), profile preferences (`answerbit config show`, `config set-brand`), and environment diagnostics (`answerbit doctor`) with `0600` atomic config storage, `--api-key-stdin`, and environment overrides.
- Workspace and credit inspection commands (`answerbit workspace [--query]`, `answerbit credits [--query]`) with Charm `lipgloss` tables on TTYs and clean tab tables on pipes.
- Hosted GEO Agent execution (`answerbit run`) with idempotent `202 Accepted` submission, Charm `glamour` Markdown rendering on interactive TTYs (`--raw` for live raw streaming), inline braille spinner with folded tool progress (`NO_COLOR` compliant), `-c`/`--continue` latest-thread continuation, `-o`/`--output` report export, AG-UI SSE `Last-Event-ID` resume, graceful `Ctrl+C` cancellation, local thread history persistence (including async pending-turn reconciliation), and structured run receipts with token `usage` (`--json`, `--save-receipt`).
- Local thread inspection (`answerbit threads list`, `threads show`) and asynchronous run management (`answerbit runs list`, `runs get`, `runs events`, `runs wait`, `runs cancel`).
- Same-origin redirect credential protection and `429`/`Retry-After` handling in the OpenAPI transport.
- Structured JSON error output on `stderr` when `--json` is enabled, build metadata (`answerbit version`), and stable automation exit codes (`0`–`5`).
- CI, GoReleaser, and cross-platform installer (`scripts/install.sh`).
