---
name: build-always-on-agent
description: Build an always-on Kubernetes agent on top of an events controller — issues, Gemini decisions, x-ray memory, a reflection loop, MCP, and a web UI with chat and voice — following this project's prompt order.
---

# Build an always-on agent from a controller

This is the order the alwayson agent was prompted and built. Each step is a slice you can implement, verify, and keep. Later steps assume the earlier ones are already running.

Work in the controller repo, edit in place, and rebuild `bin/alwayson` (not a stale binary next to `main.go`). Do not commit secrets, kubeconfigs, or API keys. Do not point the agent at a production cluster unless the owner names that context. Do not restart a controller the owner is already running unless they ask.

## Standing rules

These constraints showed up early and apply to every later step:

- The agent **opens** issues; it does not auto-close them. Closing, merging or rewriting issues is an explicit optional flag (`--reflection-issue-actions`, default off).
- x-ray `forget` is allowed only to replace a superseded note after the new `remember` succeeds, or for expire/reject decided by reflection.
- Never call `update_code_graph`.
- Blast radius and starting severity are ingest-side only. They are **never** sent to the decision model.
- `gemini-decision-1` is a decision model and goes through the Decisions API (API key). Vertex keeps the starting severity if Decisions is unavailable.
- If a decision call fails, times out, or is skipped, the starting severity stays.
- Configuration is flags-only. Logs go through zerolog. Do not print secret values.

## 1. Event controller and informer

**Prompt intent:** Watch Kubernetes Events the way `kubectl` does, log them, and stay running.

**Build:** A small Go controller (`cmd/alwayson`, `internal/controller`, `internal/kube`, `internal/logger`, `internal/config`) with a `SharedInformerFactory` registered only for `events.k8s.io/v1` Events (not `core/v1`). `Event.Regarding` is the involved object; `Event.Note` is the message; prefer `Event.Series.Count`. Flags for kubeconfig, context, namespace, resync, log level/format, and `--skip-info` (skip Normal adds, keep Warnings).

**Verify:** `make build && make test`. Run `./bin/alwayson --log-format=console --log-level=debug` against a non-production context and confirm Warning lines appear. SIGINT/SIGTERM should stop the informer after the cache has synced.

## 2. Deduplicate repeated Events

**Prompt intent:** Collapse the same Event firing over and over so the log and later pipeline are not flooded.

**Build:** `internal/controller/dedup.go`. Keys share type, reason, involved object, note, and reporting controller. `--dedup` (default on), `--dedup-window` (default 5m), `--dedup-max-keys`. The first occurrence is logged; later repeats in the window are suppressed and summarized when the window expires.

**Verify:** Unit tests on the key/window behaviour. In a live run, a tight Failed/Backoff loop should produce one line plus a summary, not a line per update.

## 3. MCP client and alwayson MCP server

**Prompt intent:** Talk to other tools over MCP, and expose this controller as an MCP server of its own.

**Build:**

- `internal/mcp/client` — repeatable `--mcp-server=name=url` (Streamable HTTP) or `name=cmd:…` (stdio), optional `--mcp-header`. An HTTP URL with an empty path gets `/mcp` appended.
- `internal/mcp/server` — `--mcp-listen :8090` serves Streamable HTTP at `/mcp`. Start with `get_version`; later steps add `get_issues`, `get_events`, `get_services`, `get_health`, `get_dependencies`, `get_usage`.

**Verify:** Listen on a free port (port 8090 may already be taken). An MCP client can list tools and call `get_version`. Connecting a missing upstream server should log clearly, not crash the controller.

## 4. x-ray client, service map, and memory

**Prompt intent:** Resolve a Warning to a service in the x-ray graph, and remember what happened.

**Build:** `internal/xray` talks to the `--xray-server` MCP (default name `xray`) for `search_graph`, `get_graph_node`, `remember`, `recall`, and memory search. `--xray-map` is the service catalog (for example a trial services map). `--xray-memory-map` defaults to `session` for history. `--workspace` stamps remembered notes (defaults to the kube context).

Ingest remembers Warning events in x-ray. Service lookups provide blast radius, tier, team, and dependencies for later issue opening — still never forwarded to the decision model.

**Verify:** With x-ray running locally and `--mcp-server=xray=http://127.0.0.1:8084 --xray-map=<catalog>`, a Warning for a known object should resolve to a service name and write a memory note. Confirm the note is in the session map, not the catalog map.

## 5. Issues and the EventAnalyzer pipeline

**Prompt intent:** Turn matched Warnings into issues with a starting severity, and keep them in one place.

**Build:** `internal/issue` (store, severity ranks info/warning/critical, clamp) and `internal/analyzer` (ingest → match → open or append → decide). Starting severity comes from blast-radius thresholds (`--threshold-warning=0.2`, `--threshold-critical=0.5`). Below warning, the event is remembered only. `OpenOrAppend` dedups by service + reason + involved object. Issues stay open until another flow closes them.

**Verify:** Unit tests for open/append, clamp, and thresholds. A live Failed event on a high-blast service should open `iss-N` at warning or critical; a repeat should append, not open a second issue.

## 6. Gemini decision model

**Prompt intent:** Let a decision model confirm or move severity, without giving it blast radius or the starting score.

**Build:** `internal/gemini` and `internal/analyzer/decision.go`. `--gemini` enables the client. `--gemini-auth` is `auto` (`GEMINI_API_KEY` or ADC), `apikey`, or `adc`. `gemini-decision-1` is called through the Decisions API (`--decisions-severity`, default on, `--decision-timeout` 20s). The verdict is clamped to at most one step from the start. Failures keep the starting severity. Every decision is logged at info (`component=decision`) with verdict, probability, clamp, fallback, and latency. The prompt is only at trace, truncated.

**Verify:** Tests for clamp and the fallback-on-error path. A live new issue should log a decision line. Turning `--decisions-severity=false` must leave starting severity unchanged.

## 7. Reflection loop

**Prompt intent:** A scheduled, tool-using LLM pass that reviews the workspace and decides what the platform should remember — not a second decision model for each event.

**Build:** `internal/reflection`. Default model `gemini-3.8-flash` (`--reflection-model`). Needs `--gemini` and the x-ray pipeline; `--reflection=false` disables it. Schedule: first check about 1m after start, then every `--reflection-check-interval` (10m); a full scheduled pass every `--reflection-interval` (3h) when there are open issues, pressure, or a summary older than `--reflection-stale-after` (6h). Early passes on a state fingerprint change are throttled by `--reflection-min-early-gap` (30m).

The model gets tools (`get_issues`, `get_events`, `get_services`, later `get_dependencies` and `get_usage`, plus memory recall/search) and must finish with `submit_reflection`. Caps: 3 memory writes, 3 messages, optional issue actions and temporary rules (both off by default). A 504/timeout on a shared 30s Gemini deadline is the wrong limit here: use `--reflection-call-timeout` (2m) and `--reflection-timeout` (5m), with one retry on 429/503/504.

**Verify:** `go test ./internal/reflection`. Logs should show `component=reflection` with `trigger=scheduled` or `trigger=change`. A forced `RunPass` writes a health summary reachable from `get_health`.

## 8. Keep the reflection prompt in x-ray memory

**Prompt intent:** The system prompt is not compiled in. Load it from x-ray, and only seed from a local file if it is missing.

**Build:** Prompt notes in `--xray-memory-map` with `type=prompt` and `memory_key=prompt:reflection-system-prompt` (`--reflection-prompt-key`). `--reflection-prompt-seed=docs/reflection-system-prompt.md` writes the file once when the note is absent. Cache with `--reflection-prompt-ttl`. Do not overwrite an existing x-ray prompt.

**Verify:** After a first run with the seed flag, the note exists in the session map. A second start with a different seed file must not replace it. A missing prompt should fail the pass clearly, not invent a substitute silently (except chat/voice, which have a short built-in fallback).

## 9. Run on a trial cluster

**Prompt intent:** Put the controller on a real non-production cluster and keep it running while later UI and reflection work continues.

**Build:** No special code path. Use the trial kube context, x-ray on localhost, and `./bin/alwayson --gemini --mcp-listen :8090 --mcp-server=xray=http://127.0.0.1:8084 --xray-map=<catalog>`. If something else already owns `127.0.0.1:8090`, bind another port or use the stack that is actually alwayson (IPv6 `*:8090` vs IPv4 can differ).

**Verify:** Read-only checks against the listen port: events are being ingested, issues open, `/mcp` answers, logs show decisions and reflection. Do not restart the owner's process unless they ask.

## 10. Web UI, chat, and voice

**Prompt intent:** A UI on the same `--mcp-listen` port as MCP: graph, events, issues, health, plus text chat and voice. Plain ES modules, no framework, no npm build.

**Build:** `internal/ui` embeds `internal/ui/static` (`go:embed`). `--ui` is on by default when `--mcp-listen` is set. `/` is the UI; `/mcp` is unchanged. REST `/api/*` reuses the MCP tool handlers. Conventions in `docs/ui-conventions.md`: no `innerHTML` with cluster data, CSP `default-src 'self'`.

- Chat: `POST /api/chat` (SSE), `--chat-model=gemini-3-flash-preview`, `--chat-timeout=2m`, read-only tools only. Prompt from x-ray (`--chat-prompt-seed=docs/chat-system-prompt.md`).
- Voice: WebSocket `/api/voice` proxied to `--voice-model` / `gemini-3.8-live`. The API key never reaches the browser. Mic requires localhost or HTTPS.

**Verify:** Open `http://localhost:<port>/`. Chat should stream text and tool calls. Voice should connect and show a clear listening state. `node --check` on the ES modules (treat them as modules, or a `package.json` with `"type": "module"`, or a SyntaxError in a handler can slip through).

## 11. Service graph, style, and in-browser search

**Prompt intent:** The graph should show the catalog even before events match, look like a dark chord graph with a treemap toggle, and be filterable in the browser.

**Build:** `internal/ui/static/graph.js`. Load the full x-ray catalog, not only services that already have events. Dark card, circular layout, curved edges, severity colours, Graph/Treemap toggle. Search box matches name, namespace, team, domain or qn; non-matches dim; optional 1-hop neighbours; title shows `Service graph (3/150)`. Keys: `/` focuses, Enter opens the first match, Esc clears. Search persists in the URL hash.

**Verify:** After a restart with an empty event buffer, the catalog still renders. Typing a service name filters without a server round trip.

## 12. Dependency tools

**Prompt intent:** Chat was unable to answer upstream/downstream questions because `get_services` had no edges.

**Build:** `get_services` returns `upstream`, `downstream`, and dependent counts. An exact lookup reads the full x-ray node. New read-only `get_dependencies` takes a service and direction (`up`, `down`, or `both`) with depth 1–3. MCP, chat, voice, and reflection all get the tool (`internal/mcp/server/dependencies.go`).

**Verify:** Unit tests for walk depth and direction. In chat, asking "what does this service depend on?" should call `get_dependencies` or show edges from `get_services`.

## 13. Usage caps, persisted in x-ray, plus a Usage page

**Prompt intent:** Cap and measure per-model usage, show it in the UI, and keep the counts across restarts.

**Build:** `internal/usage` and `internal/gemini/usage.go`. Repeatable `--model-limit 'name=rpm:10,tpm:200000,rpd:500'` with optional `vpd` (voice minutes) and `cpd` (estimated daily cost). Conservative built-in defaults; `default` or `*` replaces them; `0` means unlimited. A capped call is blocked before it reaches Gemini, with a "resets at" time. Counts are `type=usage` notes in the session map, one per model per day, flushed about every minute and on shutdown, loaded at startup. If x-ray is down, keep counting and retry the save. UI Usage tab at `/` plus `/api/usage` and `get_usage`.

**Verify:** `go test ./internal/usage`. Hit a tiny `rpm` cap and confirm the next call is blocked with a reset time. Restart the process and confirm today's daily counts come back from x-ray.

## 14. Chat presentation (buttons and Markdown)

**Prompt intent:** Voice and send controls were easy to mix up; model replies arrived as raw Markdown.

**Build:** Send is a filled arrow (disabled while empty); the mic is outlined and turns red with a pulsing "Listening… tap to stop" hint. Order: Send, then mic. A small, dependency-free Markdown renderer (`internal/ui/static/markdown.js`) for model and voice transcripts only: headings, lists, tables, code with Copy, http(s) links, `iss-*` chips, backtick service chips. No library, no raw HTML. Tests with `node --test`.

**Verify:** Hard-reload the UI. Type Markdown-like chat output and confirm it renders. `node --test internal/ui/static/markdown.test.mjs`.

## 15. Issue-change-triggered reflection and a truthful health banner

**Prompt intent:** The health banner said the workspace was healthy while two critical issues were already open. A status change should start a reflection LLM call.

**Root cause to expect:** a scheduled pass can run while there are still zero issues; issues that open a minute later do not wait for the 10-minute poll, and the 30-minute early gap can block the next summary. Fix the trigger, then guard the text.

**Build:**

- `issue.Store.OnChange` fires on open, close, merge, and severity up/down (not on mere event appends). Reflection debounces bursts (`--reflection-issue-debounce`, default 45s) and logs `trigger=issue_change` with issue ids.
- New warning/critical issues, and severity rises to those levels, bypass the early gap once (`--reflection-critical-bypass`, default true). Other changes wait until the gap expires and are **never dropped**.
- The first reflection turn includes a facts block (counts by severity, top services, ids). If the model still claims "healthy" / "no open issues" while high issues are open, reject and re-ask once; a second bad answer is replaced with a deterministic line such as `Degraded: 2 open critical issues on ate-api-server (iss-1, iss-2).`
- Snapshots treat an empty issue workspace as the controller default. Service columns fall back to `Service.Name` when `Key.Service` is empty.
- The UI banner shows live open counts from `/api/issues`, "updated … ago", and a stale marker when the summary is older than the latest issue change.

**Verify:** `go test ./internal/issue ./internal/reflection`. Open a critical issue in tests or on the trial cluster; after the debounce, logs should show `trigger=issue_change` and the banner should no longer say healthy. An info-only change inside the 30-minute gap should be queued, not dropped.

## What this skill does not cover

Installing a local Kubernetes or GitHub MCP and wiring it through `--mcp-server` is a later, optional step. Keep those servers read-only until the owner names the repo or cluster scope.
