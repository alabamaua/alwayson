# alwayson

alwayson is a Kubernetes Events controller that turns cluster Warnings into issues, remembers them in [x-ray](https://github.com/triageagent-dev/x-ray), and keeps a live view of the workspace.

It watches `events.k8s.io/v1` Events, matches them to services in an x-ray service map, opens issues, and asks Gemini (`gemini-decision-1` via the Decisions API) to confirm or adjust severity. A reflection loop reviews the workspace on a schedule and whenever issue status changes. The same process serves an MCP server and a read-only web UI: service graph, events, issues, usage, chat (Gemini 3 Flash), and voice (Gemini 3.8 Live). Per-model usage caps are enforced and persisted in x-ray memory.

Configuration is flags-only. Logs go through [zerolog](https://github.com/rs/zerolog).

## Requirements

- Go 1.27 or later
- A kubeconfig context that can reach the target cluster, or an in-cluster ServiceAccount
- For decisions, reflection, chat and voice: Gemini auth (`GEMINI_API_KEY` or application-default credentials)
- For ingest, memory and the service graph: a running [x-ray](https://github.com/triageagent-dev/x-ray) MCP server

## Build

```bash
make tidy
make build          # writes a trimmed, stripped bin/alwayson
make test
make vet
```

`make build` uses `-trimpath -ldflags="-s -w"` so the binary is about a third smaller, with no change in behaviour. To keep symbols: `make build LDFLAGS='-X github.com/triageagent-dev/alwayson/internal/version.Version=dev'`.

Run `./bin/alwayson`, not `cmd/alwayson/alwayson` (that path is a stale local binary and is not built by `make`).

## Quick start

Watch Events with Gemini decisions, x-ray memory, reflection, MCP and the UI:

```bash
./bin/alwayson \
  --gemini \
  --mcp-listen :8091 \
  --mcp-server=xray=http://127.0.0.1:8084 \
  --xray-map=trial-triage-services \
  --log-level debug
```

- UI: `http://localhost:8091/`
- MCP: `http://localhost:8091/mcp`
- Optional caps: `--model-limit 'gemini-3.8-flash=rpm:10,rpd:500'`

`--kubeconfig` defaults to `$KUBECONFIG` or `~/.kube/config`. `--context` defaults to the current context. SIGINT and SIGTERM stop the informer cleanly.

The reflection system prompt lives in the x-ray `session` map (`memory_key=prompt:reflection-system-prompt`). Seed it once with `--reflection-prompt-seed=docs/reflection-system-prompt.md` if it is missing. Chat and voice use `prompt:chat-system-prompt` the same way (`--chat-prompt-seed=docs/chat-system-prompt.md`).

Do not point this agent at a production cluster unless you explicitly mean to.

### Kubernetes and GitHub MCP (image → source version)

Attach a `k8s` and a `gh` upstream server so chat and reflection can read a pod's running image and match its tag to a GitHub release, tag or commit:

```bash
./bin/alwayson ... \
  --github-owner=triageagent-dev \
  --mcp-server="k8s=cmd:npx -y kubernetes-mcp-server@latest --config $PWD/docs/k8s-mcp.toml" \
  --mcp-server='gh=cmd:docker run -i --rm -e GITHUB_PERSONAL_ACCESS_TOKEN -e GITHUB_READ_ONLY=1 -e GITHUB_TOOLSETS=repos ghcr.io/github/github-mcp-server'
```

- The names matter: `k8s`/`kubernetes`/`kube` and `github`/`gh` turn on the guards. k8s calls are pinned to `--context`. GitHub calls naming an owner outside `--github-owner` are refused.
- Both servers run read-only (`docs/k8s-mcp.toml` also denies Secrets; `GITHUB_READ_ONLY=1`). Keep those settings: alwayson's own write-tool filter is name-based and does not catch every noun-first write tool.
- Tools appear as `k8s_<tool>` and `gh_<tool>`. The image-lookup steps are in `docs/*-system-prompt.md`. Seeding only writes a prompt that is missing, so if `prompt:chat-system-prompt` / `prompt:reflection-system-prompt` already exist in x-ray memory, update them there to pick up the new steps.
- `kubernetes-mcp-server` 0.1.x reads its settings only from `--config`; older flags like `--read-only` make it exit at startup.

## Docs and skills

- [docs/always-on.html](docs/always-on.html) — how this agent was built, as a slide-style chat replay (open in a browser)
- [docs/flags.md](docs/flags.md) — complete flag reference
- [docs/ui-conventions.md](docs/ui-conventions.md) — plain ES-module UI rules
- [docs/reflection-system-prompt.md](docs/reflection-system-prompt.md) and [docs/chat-system-prompt.md](docs/chat-system-prompt.md) — seed prompts
- [skills/](skills/) — how this agent was built, step by step, from the original prompts

## Layout

```
cmd/alwayson/          entrypoint, flags, signal handling
internal/controller/   SharedInformerFactory + Event handlers, dedup
internal/analyzer/     ingest, decision loop, announcer, rule gate
internal/issue/        in-memory issue store and severity clamp
internal/reflection/   reflection loop, schedule, issue-change hook
internal/rules/        temporary event rules created by reflection
internal/xray/         x-ray MCP client (search, remember, recall)
internal/gemini/       Gemini client (Decisions API + GenerateContent)
internal/llm/          per-call timeouts and retries for reflection/chat
internal/mcp/          upstream MCP client and alwayson MCP server
internal/observe/      event buffer and service cache
internal/usage/        per-model usage caps, persisted to x-ray
internal/ui/           embedded web UI, chat, and voice proxy
internal/config/       flag definitions
docs/                  flags, prompts, UI conventions
skills/                step-by-step build guide
```

## Docker

```bash
make docker
docker run --rm -v "$HOME/.kube/config":/kube/config:ro alwayson \
  --kubeconfig=/kube/config --context=your-context
```
