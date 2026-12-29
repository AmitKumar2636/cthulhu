# Go AT-SPI Backend Concurrency & Safety Audit

**Scope:** Pure-Go AT-SPI backend files (`internal/atspi/*_go.go`, `internal/atspi/dbus_*.go`, `internal/atspi/helpers_shared.go`, `internal/atspi/types_shared.go`, and `internal/atspi/adapter_go_ops.go`)  
**Commit:** `35c731f8` (`go-atspi-backend`)  
**Primitives Audited:** `go func`, `chan`, `sync.Mutex`, `sync.RWMutex`, `sync.WaitGroup`, `sync.Once`, `atomic.*`, `time.NewTicker`, `time.NewTimer`, `time.After`, `select`

---

## Executive Summary

Overall concurrency discipline in the pure-Go backend is strong: there are **zero** `time.After` calls in loops, **zero** leaked `time.NewTicker` instances, **zero** locks held inside `GoEventDispatcher` / `GoEventFilter` callbacks, and non-blocking event/signal queues prevent the signal reader from stalling. The most actionable issues are:

1. **Unbounded goroutine leak** in `DialP2P` when `ctx` cancels while `dbus.Dial` is blocked.
2. **Mutexes held across D-Bus I/O** (`RegistryClient.opMu` and `providerRecord.resolveMutex`) that bypass callers' `ctx` deadlines during contention/shutdown.
3. **Non-atomic read-modify-write** on `GoAdapter.foreground` / `GoAdapter.foregroundTitle` (lost updates / epoch rollback under concurrent callers).
4. **Post-cancellation dispatch** in `BatchCall` due to Go `select` randomness, plus unnecessary goroutine/channel allocation on every single-call `CallProvider`.
5. **Dead `sync.WaitGroup` (`run.wg`)** and unawaited post-close goroutine exit in `GoAdapter.Stop`.

---

## Findings by Severity

### High

#### H1. Unbounded goroutine leak on canceled `DialP2P`
- **Location:** `internal/atspi/dbus_fetch.go:378-395`
- **Details:** `DialP2P` calls `dbus.Dial(address)` inside a goroutine with no context or socket cancellation mechanism. When `ctx.Done()` fires first, a second goroutine is spawned to wait indefinitely on `<-dialed` and close `result.conn`. If the peer socket stalls or hangs, **both goroutines leak permanently** (2 goroutines per canceled attempt).
- **Recommendation:** Dial using `net.Dialer.DialContext` (for `unix:`/`tcp:` addresses) and wrap the resulting `net.Conn` via `dbus.NewConn`, or enforce an OS-level socket deadline so cancellation unblocks the dial immediately without orphan goroutines.

---

### Medium

#### M1. `RegistryClient.opMu` held across D-Bus I/O (blocks `Stop(ctx)`)
- **Location:** `internal/atspi/dbus_registry.go:44`, `179`, `240`, `470`
- **Details:** `opMu` is held across `addMatch`, `registerRemote` (up to 3 signature-fallback D-Bus round trips), rollback `removeMatch`, `deregisterRemote`, and the entire sequential deregistration/removal loop in `Stop`. If a slow or unresponsive registry daemon stalls `RegisterEvent`, a concurrent `Stop(ctx)` blocks on `opMu.Lock()` and **cannot honor its own `ctx` deadline** until the earlier call returns.
- **Recommendation:** Accept `ctx` cancellation while waiting to serialize operations (or use a cancellable channel/semaphore instead of a raw `sync.Mutex`), or allow `Stop` to interrupt in-flight registration contexts via a client-owned `baseCtx` / `cancel`.

#### M2. `providerRecord.resolveMutex` held across `discoverRoute` D-Bus I/O and `DialP2P`
- **Location:** `internal/atspi/dbus_provider.go:83`, `449-450`
- **Details:** `ResolveRoute` holds `record.resolveMutex` while executing `discoverRoute` (which issues `GetApplicationBusAddress` and calls `DialP2P`). If multiple goroutines resolve the same provider concurrently and the leader hangs or uses a long timeout, followers with shorter `ctx` deadlines block on `record.resolveMutex.Lock()` with no way to exit on `<-ctx.Done()`.
- **Note:** `ProviderRegistry.mu` itself is *never* held across D-Bus I/O or `closeRoute()` — that lock discipline is clean.
- **Recommendation:** Use singleflight-style waiting with `select { case <-ctx.Done(): ... case <-flight.done: ... }` so followers can respect their own cancellation deadlines while still deduplicating discovery.

#### M3. Non-atomic read-modify-write in `GoAdapter.SetForeground` and `SetForegroundTitle`
- **Location:** `internal/atspi/adapter_go_ops.go:139-162`, `187-205`
- **Details:** `SetForeground` loads `prev := a.Foreground()`, increments `next.Epoch`, clears window state under `stateMu`, and writes `a.foreground.Store(&next)` **outside any lock**. Concurrent callers can interleave, lose updates, or move `Epoch` backward. `SetForegroundTitle` has the same pattern (reading `Foreground()` and `ForegroundTitle()` separately before storing `&value`).
- **Related:** `applyForeground` (`internal/atspi/foreground_loop_go.go:255-275`) updates `a.SetForeground(client)` and then `a.filter.SetForeground(...)` in separate steps, allowing concurrent callers to leave the adapter and filter temporarily out of sync.
- **Recommendation:** Serialize `SetForeground`, `SetForegroundTitle`, and the `applyForeground` filter publish under `stateMu` (or a dedicated lightweight mutex), keeping `Foreground()` / `ForegroundTitle()` reads lock-free via `atomic.Pointer`.

#### M4. `BatchCall` can dispatch extra calls after `ctx` is already canceled
- **Location:** `internal/atspi/dbus_fetch.go:132-139`
- **Details:** Inside the dispatch loop:
  ```go
  select {
  case <-ctx.Done():
      results[index] = unansweredDBusResult(ctx.Err())
  case jobs <- index:
  }
  ```
  In Go, when both `<-ctx.Done()` and `jobs <- index` are ready, `select` chooses pseudo-randomly. After `ctx` is canceled, `BatchCall` can still feed remaining indices to workers instead of fast-failing them.
- **Recommendation:** Add a `if ctx.Err() != nil { results[index] = unansweredDBusResult(ctx.Err()); continue }` fast check immediately before the `select`.

#### M5. Unbounded wait on `<-helloDone` / `<-authDone` after `conn.Close()`
- **Location:** `internal/atspi/helpers_shared.go:47-55`, `internal/atspi/dbus_fetch.go:406-414`
- **Details:** On `ctx.Done()`, both `connectDBusWithSetupContext` and `DialP2P` call `_ = conn.Close()` and immediately block on `<-helloDone` / `<-authDone` with no timeout fallback. While godbus normally unblocks on close, a stuck write/read in a faulty transport or custom driver would hang cancellation indefinitely.
- **Recommendation:** Keep the wait short and well-documented, or detach the drain after a short grace timer only if an OS-level stall is observed in practice.

---

### Low

#### L1. Unused `sync.WaitGroup` (`run.wg`) in `goAdapterRun`
- **Location:** `internal/atspi/lifecycle_go.go:120`; `internal/atspi/foreground_loop_go.go:140`, `145`, `150`, `156`, `163`, `190`, `212`, `220`
- **Details:** `run.wg.Add(1)` / `defer run.wg.Done()` is only maintained by the foreground monitor goroutines, never by `runSignalReader` or `runOwner`, and `run.wg.Wait()` is never called anywhere. Shutdown instead waits sequentially on `[]chan struct{}{run.readerDone, run.ownerDone, run.fgDone, run.titleDone}` (`lifecycle_go.go:1362`).
- **Recommendation:** Remove `run.wg` to avoid misleading dead state (or consolidate all four goroutines onto it).

#### L2. Post-close shutdown check in `GoAdapter.Stop` is a no-op
- **Location:** `internal/atspi/lifecycle_go.go:1388-1398`
- **Details:** After `Stop` times out waiting for goroutines and closes the registry/transport, it runs:
  ```go
  select {
  case <-done:
  default:
  }
  ```
  This consumes no time and reports nothing; it does not actually verify or wait for the close to unblock any lingering goroutine.
- **Recommendation:** Either remove the no-op block or report which loops were still running via structured logging / joined error when `timedOut` is true.

#### L3. Redundant `drainEvents` call in `GoAdapter.SetSecureInputActive`
- **Location:** `internal/atspi/adapter_go_ops.go:246-254`
- **Details:** `SetSecureInputActive` calls `a.ResetSecureState()` (which calls `a.dispatcher.AdvanceSecureEpoch()`, already draining `d.events` under `d.mu`), and immediately calls `drainEvents(a.dispatcher.events)` a second time. Safe, but redundant.
- **Recommendation:** Remove the duplicate `drainEvents` call in `SetSecureInputActive`.

#### L4. `GoAdapter.Start` / `Stop` assume caller-supplied `WatchForeground` / `WatchTitle` honor `ctx`
- **Location:** `internal/atspi/foreground_loop_go.go:161-185`, `218-241`
- **Details:** If a custom `WatchForeground` or `WatchTitle` callback ignores `run.ctx` cancellation and never returns, `runForegroundWatch` / `runTitleWatch` will stay alive after `Stop` times out.
- **Note:** The default `defaultWatchForeground` (`foreground_loop_go.go:44-70`) *does* properly honor `ctx.Done()`, uses a coalescing size-1 buffer, stops its `time.NewTicker`, and closes `ch` via `defer`.

---

### Optimizations (Go Idioms, Latency & Allocations)

#### O1. Fast-path single calls in `CallProvider` / `BatchCall`
- **Location:** `internal/atspi/dbus_provider.go:845-858`, `internal/atspi/dbus_fetch.go:110-143`
- **Details:** Every single `CallProvider` RPC calls `BatchProvider(ctx, busName, []DBusCall{call}, 1, timeout)`. That allocates:
  - `[]DBusCall{call}`
  - `routed := make([]DBusCall, 1)`
  - `results := make([]DBusBatchResult, 1)`
  - an unbuffered `jobs := make(chan int)`
  - a `sync.WaitGroup`
  - **1 worker goroutine** spawned and joined just to execute one synchronous D-Bus call.
- **Opportunity:** Add a `len(calls) == 1` fast path in `BatchCall` (calling `invokeDBusCall` directly on the caller's goroutine) and a direct single-call helper for `CallProvider` to eliminate goroutine/channel overhead across every node/property/text/action RPC.

#### O2. Buffer `jobs` channel in `BatchCall`
- **Location:** `internal/atspi/dbus_fetch.go:122`
- **Details:** For multi-call batches, `jobs := make(chan int)` forces a rendezvous handshake between producer and worker on every job index.
- **Opportunity:** Size `jobs` to `len(calls)` (or `limit`) so workers never stall on producer scheduling.

#### O3. Reuse `time.Timer` inside retry/typing loops
- **Location:** `internal/atspi/keyboard_go.go:177`, `internal/atspi/dbus_cache.go:789`
- **Details:** Both loops allocate a new `time.NewTimer` on every iteration (once per typed character / once per cache wait sleep). Both properly call `timer.Stop()` on `<-ctx.Done()`, so there is no leak.
- **Opportunity:** Hoist and reuse a single `time.Timer` across loop iterations (modeled after `runOwner`'s `idleTimer` in `internal/atspi/lifecycle_go.go:1441-1465`).

#### O4. Lock-free reads in `GoEventFilter`
- **Location:** `internal/atspi/event_filter_go.go:49-125`
- **Details:** `GoEventFilter.Foreground()` and `Epoch()` acquire `sync.RWMutex.RLock()` on every event dispatched.
- **Opportunity:** Store `GoForegroundState` in an `atomic.Pointer[GoForegroundState]` (with `SetForeground` / `AdvanceEpoch` still serialized by a `sync.Mutex`) to make event-filter hot-path reads completely lock-free.

#### O5. `sync.Pool` for hot decode paths (profile-gated)
- **Location:** `internal/atspi/dbus_fetch.go`, `internal/atspi/dbus_cache.go`, `internal/atspi/snapshot_go.go`
- **Opportunity:** If heap profiling shows significant churn in `DecodeCacheItems` / `BatchProvider` result slices, pooling temporary buffers can reduce GC pressure. Tackle **O1** first, as it removes guaranteed per-RPC goroutine and channel allocations.

---

## Verified Clean Areas (No Issues Found)

| Area | Location | Verification |
|---|---|---|
| `time.After` in loops | All audited files | 0 occurrences |
| `time.NewTicker` cleanup | `foreground_loop_go.go:107`, `192` | Both use `defer ticker.Stop()` |
| `runOwner` idle timer | `lifecycle_go.go:1441-1465` | Lazily created once, stopped in `defer`, drained before `Reset` |
| `runSignalReader` backpressure | `lifecycle_go.go:1408-1439` | Non-blocking send with `overflow.Add(1)` drop counter; exits on `ctx.Done()` or closed `signals` |
| `failPendingRequests` | `lifecycle_go.go:1486-1495` | `req.result` has capacity 1, single writer; cannot block |
| `GoEventDispatcher` callbacks | `event_dispatch_go.go:175-236` | `Now`, `Invalidate`, `Enrich`, `Filter`, `OnSecureReset` all run with no lock held; queue send is non-blocking |
| `GoEventFilter` callbacks | `event_filter_go.go:138-200` | `LookupSnapshot`, `IsWinePublisher`, `OnSelectedTab` all run with no lock held |
| `CacheBarrier` + `ProviderCache` | `dbus_cache.go:630-690` | Strict lock ordering (`barrier.mu -> cache.mu`), no D-Bus I/O under lock |
| `GoDocumentSlots` release | `references_go.go:167-230` | `release` callbacks invoked strictly outside `s.mu` |
| `GoSnapshotFetcher.appMu` | `snapshot_go.go:94`, `1036`, `1180` | Held only for single map read/write |
| `pureGoVersionOnce` | `version_go.go:49`, `69` | Standard `sync.Once`, no recursion or external lock interaction |
