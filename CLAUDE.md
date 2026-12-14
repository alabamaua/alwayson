# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

`alwayson` is a single Go binary (Go 1.27, module `github.com/triageagent-dev/alwayson`) that watches Kubernetes `events.k8s.io/v1` Events, turns Warnings into issues, remembers them in an external x-ray MCP server, asks Gemini to confirm severity, runs a periodic LLM "reflection" loop, and serves an MCP server plus a read-only web UI (graph, events, issues, usage, chat, voice). Configuration is flags only (no config file); logging is zerolog.

## Commands

```bash
make build            # bin/alwayson, stripped + trimpath (run ./bin/alwayson, NOT cmd/alwayson/alwayson - stale binary)
make test             # go test ./...
make vet              # also `make lint`
make tidy
make run ARGS='--gemini --mcp-listen :8091 --mcp-server=xray=http://127.0.0.1:8084 --xray-map=<map>'

go test ./internal/analyzer -run TestName -v      # single test
node --test internal/ui/static/markdown.test.mjs   # the only JS test (no npm install needed)
```

Keep symbols for debugging: `make build LDFLAGS='-X github.com/triageagent-dev/alwayson/internal/version.Version=dev'`.

Running for real needs a kubeconfig, Gemini auth (`GEMINI_API_KEY` or ADC) and an x-ray MCP server. Don't point it at a production cluster. `docs/flags.md` is the complete flag reference (generated from `-h`); update it when adding or changing a flag in `internal/config/config.go`.

## Architecture

Everything is wired in `cmd/alwayson/main.go` (`run()`), which builds the shared components below and passes them around; read it first. Data flow:

1. **`controller`** — SharedInformer on Events, with dedup (`--dedup*`) so repeats collapse into one entry.
2. **`analyzer`** — ingest: matches an Event to a service from the x-ray service map, opens an `issue` in the in-memory `issue.Store`, then runs the decision loop (Gemini Decisions API, `gemini-decision-1`) to confirm/adjust severity. On timeout, error, or Gemini disabled, the starting severity stays (`issue/severity.go` clamps). An optional rule `Gate` (from `internal/rules`) can suppress events; note `gateOrNil` in main.go keeps it a true nil interface when rules are off.
3. **`reflection`** — scheduled and change-triggered (debounced) loop using `--reflection-model` with function calling over the in-process MCP tools. It can write capped x-ray memory notes, post capped team messages, create temporary event `rules`, and (only with `--reflection-issue-actions`) open/close/merge issues. Its system prompt lives in x-ray memory, not in the repo (`docs/*-system-prompt.md` are seeds, loaded with `--reflection-prompt-seed` / `--chat-prompt-seed`).
4. **`xray`** — client over the upstream MCP manager for the x-ray service catalog (graph), memory (search/remember/recall), and prompts. Also persists usage counters.
5. **`mcp/client`** (upstream servers via `--mcp-server`, URL or stdio) and **`mcp/server`** (alwayson's own MCP at `/mcp`). `server/internal.go` holds the in-process tools (`get_issues`, `get_events`, `get_services`, `get_health`, `get_usage`); `gateway.go` combines them with upstream tools for chat, voice and reflection; `--mcp-allow-tools server=tool,...` limits one upstream server's tools (no flag = all tools). alwayson's own `/mcp` serves only the in-process tools. The same tool handlers back reflection, chat, and the UI's `/api/*` endpoints, so changing a tool's schema affects all of them (see `schema_test.go`).
6. **`gemini`** (Decisions API + GenerateContent + Live, auth `auto|apikey|adc`) and **`llm`** (per-call timeouts and retries used by reflection/chat). Every model call goes through **`usage`**, which enforces per-model rpm/tpm/rpd/etc. caps and an estimated daily cost cap, persisted to x-ray memory.
7. **`observe`** — event ring buffer and service cache shared by tools and UI.
8. **`actors`** / **`scheduler`** — chat-only extras wired by `startAgentTools` in main.go via `mcpserver.WithExtra`: `actors` runs the `ax` CLI against `--actor-server` (list/describe AX tasks; suspend/resume only with `--actor-actions`, never `--actor-self`); `scheduler` runs deferred/repeating jobs ("cluster report in 5 min") through a headless `chat.Engine` whose tools exclude scheduling and actor writes, logs the result, saves it as x-ray `type=report`, persists jobs as `type=scheduled_task` (memory_key `scheduled_task:<id>`) and reloads them on start. Reflection does not get these tools.
9. **`ui`** — embeds `internal/ui/static` via `go:embed`; serves `/api/*`, SSE chat (`/api/chat`), and a WebSocket voice proxy to Gemini Live (`/api/voice`; API key never reaches the browser).

## Conventions that bite

- **UI** (`docs/ui-conventions.md`): plain ES modules, no build step/npm/framework. Never use `innerHTML` with data — build nodes with `el()`/`svg()` from `dom.js` and `textContent`. CSP is `default-src 'self'` (no inline scripts/styles, no CDNs). Only `api.js` talks to the server. The UI has no controls that change issues, rules or memory (chat may call write tools unless `--mcp-allow-tools` limits them). Static files are embedded, so rebuild the binary after editing them.
- Model-dependent features (decisions, reflection, chat, voice) require `--gemini`, or `--llm=claude-cli` for local testing (`internal/llm/claudecli.go` runs `claude -p` and emulates function calling through a JSON reply; voice stays Gemini-only). The code must degrade gracefully when no model is on or a call fails.
- `skills/build-always-on-agent/SKILL.md` documents how the project was built step by step; it is a guide, not a spec of current behaviour.
