# Flags

Complete flag reference for alwayson, taken from `./bin/alwayson -h`. Configuration is flags-only.

Environment variables used by some flags (set them in the shell, never in the repo):

- `KUBECONFIG` — default kubeconfig path if `--kubeconfig` is omitted.
- `GEMINI_API_KEY` — Developer API key when `--gemini-auth` is `auto` or `apikey`.
- `GOOGLE_CLOUD_PROJECT` — fallback Vertex project for `--gemini-project`.
- `MCP_<NAME>_TOKEN` — optional bearer token for the upstream MCP server named `<NAME>`.
- `GITHUB_PERSONAL_ACCESS_TOKEN` — token for a stdio `github`/`gh` server; if unset, `gh auth token` is used.

| Flag | Default | Description |
| --- | --- | --- |
| `--actor-actions` | `false` | Also offer suspend_actor and resume_actor to chat. Off by default. Scheduled jobs never get them. |
| `--actor-bin` | `ax` | Path to the ax CLI used for actor management (default ax). |
| `--actor-self` | `alwayson` | This agent's own AX task name, which suspend_actor refuses (default alwayson). |
| `--actor-server` | (empty) | ax-server URL (AX_SERVER) for actor management: chat tools list_actors and get_actor over AX tasks (Agent Substrate actors). Empty (default) turns actor tools off. |
| `--burst` | `100` | Burst size for API server rate limiting. |
| `--chat-model` | `gemini-3-flash-preview` | Gemini model for the UI chat (Models.GenerateContent with tool calling). Default gemini-3-flash-preview (Gemini 3 Flash). |
| `--chat-prompt-key` | `chat-system-prompt` | Name of the chat/voice system prompt in x-ray memory: type=prompt, memory_key=prompt:<key> in --xray-memory-map. Default chat-system-prompt. If missing, a short built-in prompt is used. |
| `--chat-prompt-seed` | (empty) | Local file that is the chat system prompt. On every start it is saved into x-ray memory under --chat-prompt-key, replacing the stored note when the text changed (unchanged text is skipped). Example: docs/chat-system-prompt.md. |
| `--chat-timeout` | `2m0s` | Timeout for one chat model turn (default 2m). A whole chat request gets twice that. |
| `--claude-bin` | `claude` | Path to the Claude Code CLI used by --llm=claude-cli (default claude). |
| `--claude-model` | `sonnet` | Claude model for --llm=claude-cli (alias like sonnet, haiku, opus, or a full id). Used wherever --reflection-model/--chat-model name a Gemini model. Default sonnet. |
| `--context` | (empty) | Kubeconfig context to use. Defaults to the current-context. |
| `--daily-cost-limit` | (empty) | Estimated USD cap across all models per calendar day. 0 (default) means unlimited. Clearly an estimate, not a billed amount. |
| `--decision-timeout` | `20s` | Timeout for a decision-model call (default 20s). On timeout the starting severity stays. |
| `--decisions-severity` | `true` | Run the decision model (gemini-decision-1) on new issues (decisions.severity). On by default. If off, Gemini is disabled, the call fails, or it exceeds --decision-timeout, the starting severity stays. |
| `--dedup` | `true` | Deduplicate repeated Events that share type, reason, involved object, note, and reporting controller. The first occurrence is logged; later adds/updates in --dedup-window are suppressed and summarized. |
| `--dedup-max-keys` | `10000` | Maximum number of Event keys to track for deduplication. Idle keys older than twice --dedup-window are dropped; if the cap is hit, the least recently updated keys are evicted. |
| `--dedup-window` | `5m0s` | Window for Event deduplication. After it expires, a summary line is logged for any suppressed repeats. |
| `--events-buffer` | `1000` | Number of recent Warning events kept for the get_events MCP tool (default 1000). Dedup repeats collapse into one entry. |
| `--gemini` | `false` | Enable the Gemini client at startup. Required for the EventAnalyzer decision loop (decisions.severity). Auth is --gemini-auth (auto, apikey, or adc). |
| `--gemini-auth` | `auto` | Gemini auth: auto (default; GEMINI_API_KEY if set, otherwise ADC), apikey (GEMINI_API_KEY, Developer API), or adc (gcloud application-default credentials, Vertex AI). |
| `--gemini-decision-model` | `gemini-decision-1` | Model ID for Decide (default gemini-decision-1, Decisions API). |
| `--gemini-fast-model` | `gemini-3.5-flash-lite` | Model ID for Summarize/Classify (default gemini-3.5-flash-lite). |
| `--gemini-live-model` | `gemini-3.8-live` | Model ID for Live sessions (default gemini-3.8-live). |
| `--gemini-location` | `global` | Vertex AI location for ADC auth. Defaults to global (use us-central1 if a model requires a regional endpoint). |
| `--gemini-project` | (empty) | Google Cloud project for ADC/Vertex. Defaults to $GOOGLE_CLOUD_PROJECT, then the current gcloud project. |
| `--gemini-timeout` | `30s` | Timeout for each Gemini request (default 30s). |
| `--github-owner` | `triageagent-dev` | Comma-separated GitHub owners (orgs or users) that a github/gh --mcp-server may read, for example to find the source of a container image. Calls naming another owner are refused. Empty allows any owner the token can see. |
| `--kubeconfig` | (empty) | Path to a kubeconfig file. Defaults to $KUBECONFIG or ~/.kube/config. If no file is found, in-cluster config is used. |
| `--llm` | `gemini` | Model backend for decisions, reflection and chat: gemini (default; needs --gemini) or claude-cli (runs the local Claude Code CLI with its own login, for testing; no --gemini needed). Voice always needs --gemini. |
| `--log-format` | `console` | Log format: json or console. |
| `--log-level` | `info` | Log level: trace, debug, info, warn, or error. |
| `--master` | (empty) | Optional Kubernetes API server URL, overriding the value in the selected context. |
| `--mcp-allow-tools` | (empty) | Limit which tools of an upstream MCP server chat, voice and reflection may use, repeatable. Format server=tool,tool,prefix_* (names as the server reports them, * wildcards allowed, bare * means all). A server without this flag exposes all its tools. |
| `--mcp-header` | (empty) | Extra HTTP header for an upstream MCP server, repeatable. Format name:Key=Value. A bearer token can also come from MCP_<NAME>_TOKEN. |
| `--mcp-listen` | (empty) | Listen address for the alwayson MCP server (Streamable HTTP at /mcp). Empty (default) disables it. Example: :8090. |
| `--mcp-server` | (empty) | Upstream MCP server to call, repeatable. Format name=url (Streamable HTTP) or name=cmd:command args (stdio). A URL with an empty path gets /mcp appended. |
| `--model-limit` | (empty) | Per-model usage cap, repeatable. Format name=rpm:10,tpm:200000,rph:200,tph:1000000,rpd:500,tpd:2000000,vpd:30,cpd:2. 0 means unlimited. name=default or * changes the conservative built-in defaults applied to every model. |
| `--model-price` | (empty) | Estimated USD rates, repeatable, for the cost cap and usage page. Format name=in:0.15,out:0.60,think:0.60,audio_min:0.01 (per 1M tokens / per voice minute). Estimates, not billed amounts. |
| `--namespace` | (empty) | Namespace to watch. Empty (default) watches Events in all namespaces. |
| `--qps` | `50` | Maximum queries per second to the API server. |
| `--reflection` | `true` | Run the reflection loop (needs --gemini and the x-ray pipeline). On by default; --reflection=false disables it entirely. |
| `--reflection-call-timeout` | `2m0s` | Timeout for one reflection model turn, bounded by the time left in the pass. Default 2m. Independent of --gemini-timeout (decision model). |
| `--reflection-check-interval` | `10m0s` | How often to check the current state for changes; a change can start an early pass. Default 10m. |
| `--reflection-critical-bypass` | `true` | New critical or warning (high) issues, and severity rises to high, bypass the early gap once. Other issue changes wait until the gap expires and are never dropped. Default true. |
| `--reflection-dry-run` | `false` | Log reflection issue actions and rules without applying them. |
| `--reflection-interval` | `3h0m0s` | Scheduled reflection pass interval for workspaces that need review (open issues, resource pressure, or an out-of-date summary). Default 3h. |
| `--reflection-issue-actions` | `false` | Allow reflection to open, close, merge or update issues (default off). Each action is validated against the workspace, capped at 3 per pass and logged. |
| `--reflection-issue-debounce` | `45s` | How long to batch issue status/severity changes before starting a reflection pass. Default 45s. |
| `--reflection-max-memory-writes` | `3` | Memory adds/replaces per pass, 1-3 (default and hard maximum 3). |
| `--reflection-max-messages` | `3` | Maximum team messages per pass after grouping by cause (default 3). Staying quiet is the normal answer. |
| `--reflection-min-early-gap` | `30m0s` | Minimum time between early (change-triggered) passes per workspace. Default 30m. |
| `--reflection-model` | `gemini-3.8-flash` | Gemini model for reflection passes (Models.GenerateContent with function calling). Default gemini-3.8-flash. |
| `--reflection-predictions` | `xray` | Prediction source: xray (read type=prediction notes from the memory map, default) or none. |
| `--reflection-prompt-key` | `reflection-system-prompt` | Name of the reflection system prompt in x-ray memory: a note in --xray-memory-map with type=prompt and memory_key=prompt:<key>. Default reflection-system-prompt. |
| `--reflection-prompt-qn` | (empty) | Exact qn of the reflection system prompt note (read with get_graph_node). Overrides --reflection-prompt-key. |
| `--reflection-prompt-seed` | (empty) | Local file to seed the system prompt into x-ray memory once, only if it is missing. Example: docs/reflection-system-prompt.md. |
| `--reflection-prompt-ttl` | `5m0s` | How long a loaded system prompt is cached before it is reloaded from x-ray (default 5m). |
| `--reflection-rule-max-ttl` | `6h0m0s` | Maximum lifetime of a reflection rule (default 6h). |
| `--reflection-rules` | `false` | Allow reflection to create temporary rules that suppress or downgrade matching events (default off). Rules are wired into the event pipeline only when on. |
| `--reflection-stale-after` | `6h0m0s` | A health summary older than this is out of date and needs review. Default 6h. |
| `--reflection-timeout` | `5m0s` | Timeout for one whole reflection pass (all model turns and tool calls). Default 5m. |
| `--resync` | (empty) | Informer resync period. 0 disables periodic resync (default). |
| `--scheduler` | `true` | Run scheduled agent jobs (chat tools schedule_task, list_scheduled_tasks, cancel_scheduled_task; UI Tasks page). Needs a model backend; jobs are saved in x-ray memory (type=scheduled_task) and reloaded on start. On by default. |
| `--scheduler-max-jobs` | `20` | Maximum pending scheduled jobs (default 20). |
| `--skip-info` | `true` | Skip logging events that would be written at info level (Normal event adds). Warning events and controller lifecycle logs are still written. Normal update/delete logs stay at debug and still follow --log-level. |
| `--threshold-critical` | `0.5` | Blast-radius lower bound for a critical issue (default 0.5, inclusive). |
| `--threshold-warning` | `0.2` | Blast-radius lower bound for a warning issue (default 0.2). Blast in [warning, critical) opens a warning issue; below this the event is only remembered. |
| `--ui` | `true` | Serve the web UI (service graph, events, issues, health, chat, voice) at / on the --mcp-listen server. On by default; needs --mcp-listen. |
| `--usage-flush-interval` | `1m0s` | How often to write dirty usage buckets to x-ray memory. Also flushed on shutdown. Default 1m. Not on every call. |
| `--usage-ttl` | `35d` | TTL for usage notes in --xray-memory-map (type=usage, memory_key=usage:<model>:<yyyy-mm-dd>). Default 35d. |
| `--voice-model` | (empty) | Gemini Live model for UI voice. Empty (default) uses --gemini-live-model (gemini-3.8-live). |
| `--workspace` | (empty) | Workspace name used as the decisions.severity config key and on remembered issues. Defaults to the kube context. |
| `--xray-map` | (empty) | x-ray graph map to search for services (search_graph map parameter). Empty (default) omits map and searches the server default. Example: trial-triage-services. get_graph_node does not send map; the qn already starts with the map name. |
| `--xray-memory-map` | `session` | x-ray map used to look up saved history before remember (search_graph map, default session). recall does not send map. Service details still use --xray-map. |
| `--xray-server` | `xray` | Name of the --mcp-server that exposes x-ray tools (search_graph, remember, recall, ...). Default xray. The ingest pipeline is enabled only when this name is configured as an --mcp-server. |

`0` on a usage cap means unlimited. `--model-limit` and `--model-price` are repeatable. `--mcp-server`, `--mcp-header` and `--mcp-allow-tools` are repeatable.
