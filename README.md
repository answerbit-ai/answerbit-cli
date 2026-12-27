# Answerbit CLI (`answerbit`)

[![CI](https://github.com/answerbit-ai/answerbit-cli/actions/workflows/ci.yml/badge.svg)](https://github.com/answerbit-ai/answerbit-cli/actions/workflows/ci.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Official lightweight CLI for the **[Answerbit](https://answerbit.qq.com)** GEO Agent and OpenAPI.

Designed for both human operators in interactive terminals and automation/AI coding agents (Claude Code, Codex, Cursor):

- **Interactive TUI & dual-mode CLI**: running `answerbit` (or `answerbit chat`) opens a full-screen interactive workspace powered by Charm `bubbletea/v2`, `bubbles/v2`, `lipgloss/v2`, and `glamour/v2` with live reasoning/tool/subagent timelines, streaming Markdown, and `/brand` `/threads` `/new` slash commands; piped runs, `--raw`, `--json`, or `NO_COLOR=1` automatically switch to zero-ANSI streaming or structured JSON.
- **Resilient AG-UI streaming**: idempotent run creation (`Idempotency-Key`), cursor-based SSE resume (`Last-Event-ID`), `429`/`Retry-After` handling, and graceful `Ctrl+C` cancellation (`POST /cancel`).
- **Multi-turn continuity**: automatically persists local thread history so `answerbit run -c` or `--thread <id>` continues conversations seamlessly (even across `--async` + `runs wait`).
- **Strict credential boundary**: OpenAPI keys (`Authorization: Bearer sk-...`) are sent exclusively to `/api/v1/*`, while OAuth 2.1 Bearer tokens (`answerbit auth login --oauth`) are sent exclusively to `/mcp`, both with same-origin redirect protection.
- **Dynamic MCP projection**: `tools`, `schema`, and `call` discover and invoke all tools directly from Answerbit `/mcp` over Streamable HTTP without hardcoding a local tool catalog, preserving two-step `prepare → commit` write confirmation.

## Installation

### Prebuilt binary (macOS / Linux)

```bash
curl -fsSL https://raw.githubusercontent.com/answerbit-ai/answerbit-cli/main/scripts/install.sh | sh
```

Installs to `~/.local/bin/answerbit` without `sudo` (override with `INSTALL_DIR` or pin with `VERSION=v0.1.0`). Windows archives are available on [GitHub Releases](https://github.com/answerbit-ai/answerbit-cli/releases).

### Build from source (Go 1.26+)

```bash
go install github.com/answerbit-ai/answerbit-cli/cmd/answerbit@latest
```

Or build locally:

```bash
make build
./bin/answerbit version
```

## Quick Start

1. **Bootstrap credentials and install the Answerbit Agent Skill**

```bash
# One-command setup (configure auth and install answerbit-ai/answerbit-mcp skill)
answerbit init --api-key "$ANSWERBIT_API_KEY"
answerbit doctor
```

Or manage credentials explicitly:

```bash
echo "$ANSWERBIT_API_KEY" | answerbit auth login --api-key-stdin
```

Target a regional or custom deployment with `--base-url` / `--profile`, and switch profiles anytime:

```bash
answerbit auth login --profile custom --base-url https://your-answerbit-host.example.com --api-key sk-...
answerbit auth switch default
```

2. **Find a brand and optionally set it as default**

```bash
answerbit workspace --query acme
answerbit config set-brand <brand_id>
answerbit credits
```

3. **Launch the interactive workspace or run one-shot prompts**

Start the full-screen interactive Agent workspace:

```bash
answerbit
# or resume the latest conversation directly:
answerbit chat -c
```

Or run one-shot / scripted prompts:

```bash
answerbit run "Analyze our brand visibility trends over the last 30 days" --brand <brand_id>
```

Continue the most recent conversation without copying a thread ID:

```bash
answerbit run "Break that down by AI platform" -c
```

Save the raw Markdown report to a file or emit structured JSON (errors are also emitted as JSON to `stderr`):

```bash
answerbit run "Generate this week's GEO report" -o report.md
answerbit run "Summarize citation drops this week" --json
```

Submit asynchronously and wait later:

```bash
RUN_ID=$(answerbit run "Generate a 30-day competitor comparison" --async --json | jq -r .run_id)
answerbit runs wait "$RUN_ID" --json
```

Inspect local history, streams, and runs:

```bash
answerbit threads list
answerbit threads show <thread_id>
answerbit runs list
answerbit runs get <run_id>
answerbit runs events <run_id>
answerbit runs cancel <run_id>
```

4. **Connect Answerbit MCP via OAuth 2.1 (dynamic tools)**

```bash
# Browser PKCE login (or add --remote on headless SSH servers)
answerbit auth login --oauth

# Dynamically discover, inspect, and invoke any MCP tool on /mcp
answerbit tools
answerbit tools --query visibility
answerbit schema get_brand_visibility
answerbit call list_workspaces
answerbit call get_brand_visibility --arg brand="Acme" --arg scope.date_range.start=2026-01-01
```

5. **Call any OpenAPI v1 Data API endpoint & keep the CLI updated**

```bash
# Low-level escape hatch strictly scoped to /api/v1/*
answerbit api GET /api/v1/workspace
answerbit api POST /api/v1/reports/overview -d '{"brand_id":"<brand_id>"}'

# Check or apply verified GitHub Releases upgrades (SHA256-checked)
answerbit upgrade --check
answerbit upgrade
```

## Configuration & Environment Variables

Configuration is stored with `0600` permissions under `~/.config/answerbit/config.json` (or `$XDG_CONFIG_HOME/answerbit/config.json`).

| Variable | Purpose |
| --- | --- |
| `ANSWERBIT_API_KEY` | OpenAPI key override for `/api/v1/*` (takes precedence over saved profile) |
| `ANSWERBIT_OAUTH_TOKEN` | OAuth 2.1 Bearer token override exclusively for `/mcp` |
| `ANSWERBIT_BASE_URL` | API base URL override (default: `https://answerbit.qq.com`) |
| `ANSWERBIT_PROFILE` | Active profile name override |
| `ANSWERBIT_BRAND_ID` | Default brand ID override |
| `ANSWERBIT_CONFIG_DIR` | Override directory for config, threads, and receipts |
| `ANSWERBIT_DEBUG` | Set `http` to emit redacted HTTP/MCP debug traces to `stderr` |
| `NO_COLOR` | Disable ANSI colors and decorative styling |
| `GLAMOUR_STYLE` | Override Glamour Markdown theme (e.g. `dark`, `light`, `notty`) |

## Exit Codes

| Code | Meaning |
| --- | --- |
| `0` | Success |
| `1` | General client, transport, or server error |
| `2` | Invalid arguments, flags, or local state prerequisite |
| `3` | Authentication failed, unauthorized, or access revoked |
| `4` | Canceled by signal/user or timed out |
| `5` | Insufficient workspace or brand credits |

## Shell Completion

Enable Tab autocompletion (including dynamic MCP tool names, profile names, thread IDs, and run IDs):

```bash
# zsh
answerbit completion zsh > "${fpath[1]}/_answerbit"

# bash
answerbit completion bash | sudo tee /etc/bash_completion.d/answerbit >/dev/null

# fish
answerbit completion fish > ~/.config/fish/completions/answerbit.fish
```

## Release Status

- **v0.1.0 (ready)**:
  - Interactive full-screen TUI workspace (`answerbit` / `answerbit chat`) with brand pixel icon, collapsible thinking, tool/subagent trees, streaming Markdown, and `/brand`, `/threads`, `/tools`, `/new`, `/copy`.
  - Resilient AG-UI Agent CLI (`run`, `runs`, `threads`) with 202 + `Idempotency-Key`, `Last-Event-ID` resume, `Ctrl+C` server cancel, brand name resolution, and JSON error envelopes.
  - OAuth 2.1 (Discovery + DCR + PKCE S256 + `--remote` headless + auto-refresh) & dynamic MCP projection (`tools`, `schema`, `call` with `prepare → commit` guardrails).
  - OpenAPI v1 escape hatch (`api`), workspace/credits inspection, `init` (Agent Skill installer), `doctor`, and SHA256-verified self-updater (`upgrade`).
- **Planned next**:
  - OS Keychain integration with headless `0600` file fallback.
  - Homebrew Tap & Scoop/Winget package manager distribution.

## Contributing & Security

- See [CONTRIBUTING.md](CONTRIBUTING.md) for architecture guardrails and local development instructions.
- See [SECURITY.md](SECURITY.md) for vulnerability disclosure and credential handling guidelines.
- See [CHANGELOG.md](CHANGELOG.md) for release history.
