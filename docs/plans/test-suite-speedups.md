# Test Suite Speedup Plan

Date: 2026-04-27

This note summarizes a timing pass over `make test` and the highest-leverage ways to reduce wall time. The reference run that prompted this was 10m15s; warm local timing in this workspace showed the same shape, with almost all time spent in JavaScript and Python browser tests.

## Timing Snapshot

Warm local measurements:

| Target | Time | Notes |
| --- | ---: | --- |
| `make test-js` | 5m39s | Main cost: async 228s, sync 98s, process 13s |
| Python pytest suite | 3m28s | `381 passed`; rerun used `--durations=60` |
| `make test-cli` | 10s | About half is process cleanup |
| `make test-mcp` | 14s | Not a major lever |
| `make test-java` | 0.7s up-to-date, 35.8s forced | Gradle XML test bodies total about 14s |
| `make build` | 1.9s | Warm build; not meaningful overhead |
| `make install-browser` | 0.3s | Cached Chrome install check |

Conclusion: build/setup is not the problem on a warm machine. The suite is dominated by browser process lifecycle, fixed waits, and a few slow sync-client action paths.

## Main Findings

### 1. JavaScript Is The Largest Slice

`make test-js` took 5m39s:

- Async JS tests: 228s.
- Sync JS tests: 98s.
- JS process tests: 13s.

The async run is dominated by files that start and stop a fresh browser for many individual test cases:

- `tests/js/async/lifecycle.test.js`: about 32s.
- `tests/js/async/websocket.test.js`: about 29s.
- `tests/js/async/recording.test.js`: about 25s.
- `tests/js/async/cookies.test.js`: about 21s.
- `tests/js/async/download-file.test.js` and download tutorials: about 20s combined.
- `tests/js/async/auto-wait.test.js`: about 15s.

### 2. Browser Starts Are Expensive And Frequent

I counted 103 explicit browser starts across JS and Python tests, excluding Java class-level starts. A browser launch/stop cycle commonly costs about 2.5 seconds.

Examples with per-test browser launches:

- `tests/js/async/lifecycle.test.js`
- `tests/js/async/cookies.test.js`
- `tests/js/async/recording.test.js`
- `tests/js/async/websocket.test.js`
- `tests/js/async/download-file.test.js`
- `tests/py/test_process.py`
- `tests/py/test_browser_modes.py`

Several of these do not need a fresh browser per test. A fresh context or fresh page would usually isolate state enough.

### 3. Fixed Waits Add Up

I counted 190 fixed waits in JS/Python tests totaling about 97 seconds of declared wait time.

Common examples:

- WebSocket tests wait 500-1500ms after creating sockets or sending messages.
- Download tests wait 1000-2000ms after clicking download links.
- Console/network tests wait 300-500ms after emitting events.
- Frame tests wait 500-1000ms for frame discovery.

These should generally be replaced by event-driven waits, capture helpers, or polling predicates with short intervals.

### 4. Intentional Timeout Tests Are Too Slow

`tests/js/async/auto-wait.test.js` took about 15s. Several tests intentionally use 1000ms timeouts, and the dynamic loading fixture waits 500ms before inserting an element.

For timeout/error-path coverage, 100-250ms is usually enough. For local dynamic fixtures, a 25-50ms delay is enough to prove waiting behavior.

### 5. JS Sync API Has A 5-Second Action Pattern

Several tests in `tests/js/sync/sync-api.test.js` took roughly 5.1s each:

- `click() navigates via link`
- `type() appends text`
- `check() and uncheck()`
- `hover()`
- `mouse.click() clicks at coordinates`
- `onDialog("accept") auto-accepts alerts`

That looks like a sync bridge/action implementation waiting for a timeout path, not normal browser work. This is worth investigating separately because fixing it could remove 30s+ from `make test-js`.

### 6. Python Mirrors The Same Pattern

Python passed on rerun in 3m28s. Slowest reported durations:

- `test_process.py`: three tests at about 5.1s each.
- Download tutorial sync: 4.6s.
- Download tutorial async: 3.6s.
- Browser mode tests: about 2.6s each.
- Browser/page shutdown teardown entries: many at about 2.1s.
- WebSocket message/close tests: about 1.6-2.2s each.

The first `make test-python` run failed once at 2m07s while starting another fresh browser with `BrowserCrashedError: timed out waiting for ready signal`. The rerun passed. That points to resource/startup churn, which browser reuse would also reduce.

## Recommended Work

### Phase 1: Parallelize Safe JS Files

The Makefile currently forces `--test-concurrency=1` for all Node groups. Keep process and daemon/lifecycle-sensitive files serial, but run independent browser files in parallel.

A probe with three heavy independent async files passed:

```sh
node --test --test-timeout=60000 --test-force-exit --test-concurrency=3 \
  tests/js/async/cookies.test.js \
  tests/js/async/lifecycle.test.js \
  tests/js/async/websocket.test.js
```

That took 32.5s, compared with about 81s of sequential file time. This is the fastest low-code lever if the suite remains stable under moderate concurrency.

Suggested approach:

- Split JS files into safe-parallel and serial groups.
- Keep process cleanup tests serial.
- Keep daemon tests serial.
- Consider keeping recording tests serial at first, then test them independently.
- Start with `--test-concurrency=3` or `4`, not unlimited concurrency.

### Phase 2: Reuse Browsers Inside Test Files

Refactor heavy files to use one browser per file and isolate with new pages or contexts.

Good first candidates:

- `tests/js/async/cookies.test.js`
- `tests/js/async/storage.test.js`
- `tests/js/async/download-file.test.js`
- `tests/js/async/websocket.test.js`
- `tests/js/async/recording.test.js`
- `tests/py/test_download_file.py`
- `tests/py/test_websocket.py`

Keep true lifecycle and process tests intentionally launching/stopping browsers, but consolidate redundant launch/stop cases where possible.

### Phase 3: Replace Fixed Waits With Event-Driven Helpers

Useful replacements:

- For downloads: use `capture.download()` or an explicit download promise rather than `wait(1000)`.
- For WebSockets: add a helper like `waitUntil(() => observed.length >= n)` or expose a capture/wait helper for websocket events.
- For console/error/network: use event collection promises or `capture.event(...)`.
- For frames: wait until `frames().length` or target frame lookup succeeds.

Even reducing the 97s of fixed waits by half would be visible in full-suite runtime.

### Phase 4: Tighten Timeout Tests

Reduce deliberately failing waits:

- Change 1000ms negative waits to 100-250ms.
- Reduce local dynamic fixture delays from 500ms to 25-50ms where the test only needs async appearance.
- Avoid external invalid-domain navigation when a local, deterministic failure can test the same error path.

### Phase 5: Investigate JS Sync Action Latency

The repeated 5.1s sync action cost should be treated like a bug until proven otherwise.

Likely places to inspect:

- `clients/javascript/src/sync/bridge.ts`
- `clients/javascript/src/sync/worker.ts`
- `clients/javascript/src/sync/page.ts`
- `clients/javascript/src/sync/element.ts`
- actionability and interaction handlers under `clicker/internal/api/`

Check whether sync commands are waiting for bridge callback handling, command timeout slices, navigation readiness, or unconsumed events.

## Suggested Success Metrics

Short-term target:

- Bring `make test-js` under 3 minutes.
- Bring Python under 2 minutes.
- Keep CLI/MCP/Java roughly unchanged.

Medium-term target:

- Bring warm `make test` under 5 minutes without losing browser/process coverage.

## Commands Used During Analysis

Representative commands:

```sh
make test-cli
make test-js
make test-mcp
make test-java

env VIBIUM_BIN_PATH=/private/tmp/vibium.VNYWX6/vibium/clicker/bin/vibium \
  clients/python/.venv/bin/python -m pytest tests/py -q --tb=short -x --durations=60

env VIBIUM_BIN_PATH=/private/tmp/vibium.VNYWX6/vibium/clicker/bin/vibium \
  clients/java/gradlew -p clients/java test --rerun-tasks

node --test --test-timeout=60000 --test-force-exit --test-concurrency=3 \
  tests/js/async/cookies.test.js \
  tests/js/async/lifecycle.test.js \
  tests/js/async/websocket.test.js
```
