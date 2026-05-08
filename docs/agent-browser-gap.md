# Vibium vs. agent-browser — Functional Gap Analysis

Comparing [Vercel Labs' agent-browser](https://github.com/vercel-labs/agent-browser) against Vibium's CLI surface (`skills/vibe-check/SKILL.md`) and `ROADMAP.md`. Gaps grouped by theme and ordered roughly by user-visible impact.

## High-impact gaps

**1. Network interception / mocking**
agent-browser: `network route --abort`, `network route --body <json>` (mock responses), `network requests` with filters (`--filter`, `--type`, `--method`, `--status`), `network har start/stop` for HAR recording, `network unroute`.
Vibium: JS/TS, Python, and Java clients expose request routing (`route.abort`, `route.fulfill`, `route.continue`) and `unroute`; CLI/MCP now expose `network route`, `network unroute`, `network routes`, buffered `network requests` listing with `--filter`, `--type`, `--method`, `--status`, and `--clear`, plus `network har start/stop`. HAR output includes available request/response header metadata from BiDi events and page-observable fetch/XHR request/response bodies, and session recording captures network events into the recording ZIP.

**2. Console / errors / debug capture**
agent-browser: `console` (with `--clear`, `--json`), `errors` (uncaught JS exceptions), `trace start/stop`, `profiler start/stop`, `inspect` (open DevTools).
Vibium: `console` and `errors` expose daemon-buffered `log.entryAdded` events in the CLI, and JS/Python/Java clients have console/error listeners. `record start/stop` covers Vibium's trace artifact. CLI/MCP now expose `profiler start/stop` using Chrome's CDP CPU profiler when a DevTools endpoint is available, with a PerformanceObserver fallback, and `inspect` prints the current page DevTools URL with `--open` support.

**3. Security feature suite**
agent-browser: auth vault (encrypted credentials, LLM never sees passwords), `--allowed-domains` (with sub-resource + WS blocking), `--action-policy` JSON, `--confirm-actions`, `--content-boundaries` (LLM injection defense), `--max-output`, AES-256-GCM at rest.
Vibium: `--allowed-domain` blocks navigation and intercepted sub-resource requests outside the allow-list, `--action-policy` supports JSON allow/deny command lists, `--confirm-actions` prompts before daemon-backed CLI actions, `--content-boundaries` wraps daemon text output in explicit untrusted-content markers, and `--max-output` truncates text output. `auth save/list/remove/login` now provides an AES-GCM encrypted local credential vault keyed by `VIBIUM_AUTH_KEY`, and `auth login` fills credentials without printing passwords. `storage -o state.json --encrypt` and `storage restore state.json --encrypted` provide AES-GCM encrypted storage-state files.

**4. Built-in AI chat**
agent-browser: `chat "<instruction>"` and an interactive REPL via Vercel AI Gateway — translates NL → commands → execution.
Vibium: `chat "<instruction>"` now builds current page context, calls an OpenAI-compatible chat endpoint configured with `VIBIUM_CHAT_API_KEY` / `VIBIUM_CHAT_BASE_URL` / `VIBIUM_CHAT_MODEL`, and executes the returned JSON array of Vibium commands. `chat --repl` provides a long-lived interactive loop, `--print-prompt` supports offline inspection, and `--plan` prints commands without executing.

**5. Observability dashboard**
agent-browser: `dashboard start` — local web UI on :4848 with live viewport (JPEG frames), command activity feed, console output, multi-session view, optional AI chat panel.
Vibium: `dashboard start` serves a local web UI on :4848 with live screenshot refresh, current URL/title, structured multi-session page cards with labels/user contexts/active-page state, recent command activity, console output, and an optional chat planning panel when chat environment variables are configured.

**6. React / framework introspection + Web Vitals**
agent-browser: `react tree`, `react inspect <fiberId>`, `react renders start/stop`, `react suspense`, `vitals` (LCP/CLS/TTFB/FCP/INP + React hydration).
Vibium: `vitals` now reports navigation timing, FCP, LCP when exposed, CLS when exposed, INP-like event timing when exposed, React hydration marks/measures when present, resource count, and transfer size from page Performance APIs. CLI/MCP now expose `react tree`, `react inspect`, `react renders start/stop`, and `react suspense` using the React DevTools global hook when present, with a DOM fiber scan fallback for React pages that do not expose the hook.

## Medium-impact gaps

**7. Auth/session richness**
agent-browser: Chrome profile reuse by name (`--profile Default` — copies your real Chrome profile r/o), persistent profile dirs, `--session-name` auto-save/restore, `--auto-connect` to a running Chrome, `auth save`/`auth login` vault.
Vibium: `storage` / `storage restore` plus optional encrypted storage exports, `--profile-dir` for persistent Chrome profile directories, `--session-name` for managed persistent session profiles, `--profile <Chrome profile name>` to copy and reuse a local Chrome profile, `--auto-connect` discovery for local WebDriver BiDi endpoints, and `auth save`/`auth login` for encrypted credential reuse.

**8. Cloud browser providers**
agent-browser: built-in `--provider` for AgentCore, Browserbase, Browserless, Browser Use, Kernel.
Vibium: `vibium start ws://…` connects to a remote BiDi endpoint, and `--provider` now resolves AgentCore, Browserbase, Browserless, Browser Use, and Kernel endpoints from provider-specific `*_WS_URL` / `*_CONNECT_URL` and `*_API_KEY` environment variables. If no endpoint is configured, Vibium can POST to provider-specific `*_CREATE_URL` endpoints with optional `*_CREATE_BODY` JSON and extract common WebSocket/connect URL fields from the response.

**9. Diff is shallower in Vibium**
agent-browser: `diff snapshot --baseline file`, `diff screenshot --baseline before.png` (pixel diff with `-t` threshold and output image), `diff url v1 v2` (compare two URLs, optional `--screenshot`).
Vibium: `diff map`, `diff snapshot --baseline file`, `diff screenshot --baseline before.png` with `-t/--threshold` and `-o`, and `diff url v1 v2` are now available. `map --format json` provides structured refs/selectors/labels/URLs in addition to text output.

**10. Batch execution**
agent-browser: `batch "open …" "snapshot" "click @e1"` (also `--json` stdin and `--bail`). One CLI invocation runs the whole sequence — eliminates per-command process startup.
Vibium: `batch "go …" "map" "click @e1"` now runs common browser commands in-process, including navigation, map/snapshot, click/fill/type/keys, text/title/url/eval, and viewport/device changes, with `--json-input` for a stdin JSON array and `--bail`. Other Vibium subcommands are supported through a same-binary fallback that forwards global flags and returns command output. Tradeoff: fallback commands still pay per-command process startup rather than sharing the in-process daemon call path.

**11. Init scripts**
agent-browser: `--init-script <path>`, `addinitscript`, `removeinitscript` for code that must run before first navigation (auth shims, instrumentation, blockers).
Vibium: JS/TS, Python, and Java clients expose `context.addInitScript`; CLI/MCP now expose startup `--init-script <path>`, `init-script add <file.js>`, and `init-script remove <script-id>` / `browser_add_init_script` and `browser_remove_init_script`.

**12. Configuration files**
agent-browser: `agent-browser.json` project + `~/.agent-browser/config.json` user, with JSON Schema, env-var overrides, `--config <path>`.
Vibium: `--config <path>` now loads JSON defaults; if omitted, Vibium discovers `vibium.json`, `agent-browser.json`, or a user config under the OS config directory. Supported keys include `headless`, `screenshotDir`, `profileDir`, `extensions`, `initScripts`, `connectUrl`, `connectApiKey`, `env`, and `commands` for command-specific flag defaults, and `docs/config.schema.json` publishes the current schema.

**13. Doctor**
agent-browser: `doctor` with `--fix`, `--offline`, `--quick`, `--json` — checks env, Chrome, daemon, configs, encryption key, providers, network, runs live launch test, auto-cleans stale daemon files.
Vibium: `doctor` now checks cache path/writability, Chrome for Testing, chromedriver, daemon socket/PID paths, daemon status, `VIBIUM_AUTH_KEY`, provider endpoint configuration when `--provider` is used, and non-quick live launch. It supports `--fix`, `--offline`, `--quick`, and structured output via the global `--json` flag.

**14. Clipboard**
agent-browser: `clipboard read/write/copy/paste`.
Vibium: CLI/MCP now expose `clipboard read`, `clipboard write`, `clipboard copy`, and `clipboard paste` / `browser_clipboard_*`.

## Lower-impact gaps

**15. Tab labels** — `page new --label docs` and `page switch docs` now support human-memorable handles in addition to positional `pages`.

**16. Snapshot filters** — `map` now supports `-i/--interactive`, `-u/--urls`, `-c/--compact`, `-d/--depth`, and `-s/--scope` in addition to `--selector`.

**17. Device presets** — `viewport --device` now supports a broader named preset catalog covering common iPhone, iPad, Pixel, Galaxy, tablet, and desktop sizes, including viewport, DPR, navigator user-agent, mobile, and touch metadata.

**18. Browser extensions** — `--extension <path>` is now repeatable and loads Chrome extension directories.

**19. Auto-dialog handling** — Vibium auto-accepts opened browser dialogs in daemon CLI/MCP sessions and exposes recent auto-handled dialogs with `dialog pending`, including a `warning` field. Explicit `dialog accept/dismiss` remains available for manually handled prompts.

**20. Keyboard primitives** — Vibium now has `keys type`, `keys down`, `keys up`, and `keys insert` in addition to `keys`/`press`.

**21. Streaming** — `stream enable --port` exposes a runtime WebSocket for external observers.

**22. Skills CLI** — `skills get [vibe-check]` now prints the skill content bundled with the Vibium binary; `add-skill` still installs it into Claude's skill directory.

**23. Engine choice** — agent-browser supports `--engine lightpanda` for a lightweight headless engine. Vibium now accepts `--engine chrome` (default) and `--engine lightpanda`; Lightpanda mode connects to a configured Lightpanda BiDi/WebSocket endpoint via `LIGHTPANDA_BIDI_URL`, `LIGHTPANDA_WS_URL`, or `LIGHTPANDA_CONNECT_URL`.

## Where Vibium is stronger / has clear differentiators

- **Multi-language clients** — JS/TS, Python, Java with sync + async APIs. agent-browser is CLI + AI gateway only; no library bindings.
- **WebDriver BiDi over CDP** — open W3C standard vs Chrome-controlled CDP. This is your core "standards-based" pitch.
- **Recording** — `record start/stop` packages screenshots + snapshots into a single ZIP. agent-browser has trace/HAR but not a ZIP-bundled session artifact.
- **MCP-first** — Vibium ships `vibium mcp` as a primary surface; agent-browser is CLI-first with MCP not advertised.

## Recommendations (rough ordering)

If you take only a few of these, the highest leverage for "agent productively debugging real apps" are: **network interception (1), console/errors capture (2), and init scripts (11)** — they're scoped, useful even without other changes, and don't require new infrastructure. The **security suite (3)** is the biggest gap if Vibium wants to be deployed in autonomous (non-supervised) agent contexts. The **dashboard (5)** and **AI chat (4)** are larger swings that change product positioning.

---

_Sources:_
- [vercel-labs/agent-browser README](https://github.com/vercel-labs/agent-browser/blob/main/README.md)
- Local: `skills/vibe-check/SKILL.md`, `ROADMAP.md`, `README.md`
