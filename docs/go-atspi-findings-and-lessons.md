# Pure-Go AT-SPI2 Backend — Findings, Benchmarks & Lessons Learned

> **Branch:** `go-atspi-backend`  
> **Range:** `64c9dce2` → `09e2ff55` (13 commits after checkpoint, HEAD `09e2ff55`)  
> **Purpose:** Single durable knowledge base recording every live AT-SPI2 wire/runtime bug caught beyond unit tests, hard-verified benchmark and binary proofs, workflow failure modes, and a transfer playbook for future Go or Rust + Tokio (`zbus`) AT-SPI2 backends.

## Document Map

`CLAUDE.md` intentionally remains a thin `@AGENTS.md` wrapper so `AGENTS.md` stays the single source of truth across all tools (and upstream's tester notes in `CLAUDE.md` stay clean for `upstream/testing` merges).

| Document | Status | Date / Commit | Purpose |
| --- | --- | --- | --- |
| [go-atspi-findings-and-lessons.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-findings-and-lessons.md) | **Living hub** | Ongoing (`go-atspi-backend`) | Single active hub: wire/runtime bugs, benchmarks, red-team checklist, shortcomings log, and open items |
| [go-atspi-backend.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-backend.md) | **Point-in-time snapshot** | 2026-12-28 / `64c9dce2` | Milestone 0 architecture spec, invariants, and recorded decisions |
| [go-atspi-cgo-inventory.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-cgo-inventory.md) | **Point-in-time snapshot** | 2026-12-28 / `d9b2000c` | CGO/header inventory (`37` `CgoFiles`, `8` `.c`/`.h` files) and `atspi.Version()` contract |
| [go-atspi-m5-audit.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-m5-audit.md) | **Point-in-time snapshot** | 2026-12-28 / `d9b2000c` | External surface cutover audit (136 symbols/methods across 6 caller packages) |
| [go-atspi-concurrency-audit.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-concurrency-audit.md) | **Point-in-time snapshot** | 2026-12-29 / `35c731f8` | Concurrency, cancellation, lock-scope, and allocation audit |
| [go-atspi-upstream-parity.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-upstream-parity.md) | **Point-in-time snapshot** | 2026-12-29 / `35c731f8` | `upstream/master..upstream/testing` 35-commit parity matrix (merge base `ce3e4c7a`) |

---

## Living Red-Team Checklist

Run through this checklist before committing any significant wave on `go-atspi-backend`. When a new class of miss is found, add one rule here and one regression test in the same commit.

### Wiring & Producer↔Consumer
- [ ] Every D-Bus signal handler has a matching production `AddMatch` rule registered via `RegistryClient.RegisterMatchRule` and removed on `Stop` — never rely only on direct signal injection in tests.
- [ ] Every `RegisterEventListener` / live event enrichment path is verified against both cache hits and cache misses (including `ActiveDescendantEvent`, `CaretEvent`, `FocusedStateEvent`).
- [ ] Check `bash tests/check_purego_gates.sh` for zero CGO files under `-tags atspi_purego` and track the `!atspi_purego` gated test count burn-down.

### Cross-Package Contracts
- [ ] Test `internal/app` contracts under **non-default state**: `Epoch >= 1`, locked screen, nested iframe, and slow provider — not just `Epoch == 0`.
- [ ] Verify root resolution semantics: `resolveGoDocumentRoot` stops at the registry root and returns the outermost `TopLevel`; `CaptureReviewWindow` scopes to the owning top-level window via `resolveGoWindowRoot` instead of walking the whole app bus.
- [ ] Verify desktop-root non-settled cache re-query so late-appearing apps (e.g. cold Firefox) are not masked by an early empty snapshot.

### Fail-Closed Security
- [ ] When `Role == ""` or metadata is unknown/unreadable, **fail closed** (do not expose caret text, value, or Braille context that might belong to a password field).
- [ ] Sensitive/secure-input signals and `submitCapture` gates drop or suppress output when locked or secure.

### Errors & Permanent Latches
- [ ] Single-call `batch(1)` paths propagate provider/transport errors identically to multi-call batches — no silent swallowing special cases.
- [ ] Short caller timeouts (e.g. 250 ms `enrichCtx`) must never poison shared cache warm state (`CacheStateExpired`) or strand concurrent waiters.
- [ ] `InvalidArgs` fails only that call — never latches an entire D-Bus interface as unsupported; capability caches never poison across provider name-owner generations.

### Live Regression & Evidence
- [ ] Report results strictly in 3 buckets: **Verified** (exact command, build tag, test names, timings), **Failing / regressed**, and **Not tested / gated / unwired**.
- [ ] Never use unbacked shorthand like `"6/6 parity"` to imply full desktop parity from a narrow smoke run.
- [ ] Run `-race` on affected packages plus the relevant live private-Xvfb regression tests before claiming wire or event parity.

### Parallel Agent Hygiene
- [ ] Check whether target files already exist before writing/overwriting (avoid clobbering shared test helpers).
- [ ] Assign strict disjoint file ownership per subagent and avoid duplicate helper names.
- [ ] Remove any stray `*.test` binaries before committing (verified by `tests/check_purego_gates.sh`).
- [ ] Review author headers on newly added `*_go.go` files so AI/OpenCode-authored files are not misattributed.

---

## Shortcomings → New Rule Log

| Incident / Miss | What Went Wrong | Permanent Rule Added | Regression Test / Check |
| --- | --- | --- | --- |
| `feedback.txt` audit | Earlier `"6/6"` smoke pass missed multiple P0/P1 live/security/wiring defects | Mandatory Red-Team Reviewer pass + 3-bucket reporting before claiming parity | `docs/go-atspi-findings-and-lessons.md` Section 6 + 8-test private-Xvfb suite |
| Missing `AddMatch` rules | `Cache` and `NameOwnerChanged` signals worked only when injected directly, not on a live bus | Every signal handler must register a production `AddMatch` rule via `RegistryClient.RegisterMatchRule` and remove on `Stop` | `internal/atspi/dbus_registry_test.go`, `internal/atspi/lifecycle_go_test.go` |
| `Epoch == 0` vs `Epoch >= 1` | Tests using default `Epoch == 0` missed foreground stamping and stale-epoch guard bugs | Test cross-package contracts under `Epoch >= 1` (and locked screen, nested iframe, slow provider) | `internal/atspi/event_filter_go_test.go`, `internal/atspi/event_dispatch_go_test.go` |
| `Role == ""` password leak | Cache-miss `CaretEvent` could expose caret text before `Role` was fetched | Fail closed on empty/unknown `Role`; resolve `FetchNode` metadata first | `internal/atspi/lifecycle_go_test.go` (`ce81c53f`) |
| 250 ms timeout poisoning `CacheStateExpired` | Short `enrichCtx` timeout canceled `prepareBusCache` and poisoned shared cache warm state | Decouple shared cache warms from short caller timeouts; support `AbandonWait` / `ResetExpired` | `internal/atspi/dbus_cache_test.go` (`ce81c53f`) |
| `batch(1)` error swallowing | `GoSnapshotFetcher.batch()` special-cased 1-call batches through `CallProvider` and dropped errors | Propagate errors identically for `batch(1)` and multi-call batches | `internal/atspi/snapshot_go_test.go` (`ce81c53f`) |
| Innermost doc root | `resolveGoDocumentRoot` could return an inner document/iframe instead of the outermost `TopLevel` | Return the outermost `TopLevel` and stop at the registry root without an extra `Name` query | `internal/atspi/lifecycle_go_test.go` (`ce81c53f`) |
| `CaptureReviewWindow` app-bus walk | `CaptureReviewWindow` risked capturing beyond the owning top-level window | Scope `CaptureReviewWindow` to the owning top-level window via `resolveGoWindowRoot` | `internal/atspi/lifecycle_go_test.go` (`TestGoAdapterCaptureReviewWindow`) |
| `helpers_shared_test.go` overwrite | Parallel/repeated writes risked clobbering existing test helpers | Always check if target files exist before writing/overwriting; enforce disjoint file ownership | Red-Team / pre-wave checklist rule |
| `ActiveDescendantEvent` / `TestNativeGUIListTableSpeech` | Direct `FocusedStateEvent` and `ActiveDescendantEvent` lacked table/Braille context | Enrich `ActiveDescendantEvent` table context and `BrailleContext` fallback for direct `FocusedStateEvent` | `TestNativeGUIListTableSpeech`, `internal/atspi/lifecycle_go_test.go` (`b489ecb9`) |
| Desktop root settled cache / `TestNativeFirefoxBaseline` | Early empty desktop snapshot stayed cached and hid newly launched Firefox | Re-query non-settled desktop root cache until populated | `TestNativeFirefoxBaseline`, `internal/atspi/lifecycle_go_test.go` (`b489ecb9`) |
| Unbacked `"6/6"` shorthand | Narrow smoke check summary was written in a way that read like full desktop parity | Use 3-bucket reporting with exact commands, build tags, test names, and timings | `AGENTS.md` 3-bucket rule |
| `!atspi_purego` gated tests | `go test -tags atspi_purego` silently reported `[no tests to run]` for gated legacy tests | Track exact count of `//go:build !atspi_purego` test files on every preflight run | `tests/check_purego_gates.sh` |
| Author headers on `*_go.go` files | Newly added AI/OpenCode-authored files risked carrying copied upstream author headers (`Storm Dragon` / `Angus Kola`) | Audit author headers on newly added `internal/atspi/*_go.go` files before commit | `tests/check_purego_gates.sh` (non-fatal warning) |
| Unbound worker RPC contexts | `recoverGoForeground` & `enrichEvent` lacked `a.secureCtx` binding, allowing in-flight worker RPCs to survive secure-input transitions | Derive all background worker RPC contexts via `secureDerivedContext` so `SetSecureInputActive(true)` cancels them immediately | `internal/atspi/lifecycle_go_test.go` (`TestGoAdapterSecureInputCancelsInFlightWorkers`) |
| Cache-hit enrichment drift | `enrichEvent` cache-hit fast path returned before `enrichGoSoundGeometry` on `AccessibleNameEvent` | Verify cache-hit enrichment parity, not only cache-miss paths | `internal/atspi/lifecycle_go_test.go` (`TestGoAdapterEnrichSoundGeometry` step 3) |
| Blur `SoundGeometry` & `"Version"` casing | Red-Team catch: `enrichGoSoundGeometry` ran on blur and `GoAdapter.ProtocolVersion` still queried uppercase `"Version"` | Gate `SoundGeometry` off blur / already-known geometry and reuse `queryRegistryVersion` (lowercase `uint32` `"version"`) | `internal/atspi/lifecycle_go_test.go`, `internal/atspi/version_go_test.go` |

---

## 1. Branch & Commit Timeline (`64c9dce2` → `09e2ff55`)

| Commit | Date | Milestone / Focus | Key Artifacts |
| --- | --- | --- | --- |
| `64c9dce2` | 2026-12-28 | Checkpoint toward pure-Go AT-SPI backend | Baseline pure-Go D-Bus/tree/mirror foundation + M0 design ([go-atspi-backend.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-backend.md)) |
| `6aff511d` | 2026-12-28 | M1 — Pure-Go AT-SPI D-Bus layer | `dbus_wire.go`, `dbus_registry.go`, `dbus_cache.go`, `dbus_provider.go` |
| `cc48ddc3` | 2026-12-28 | M2 — Snapshot, capture, and invariants | `snapshot_go.go`, `capture_go.go`, `document_go.go`, `references_go.go` |
| `2cc18748` | 2026-12-28 | M3 — Events, filtering, lifecycle, build tag | `event_decode_go.go`, `event_dispatch_go.go`, `event_filter_go.go`, `lifecycle_go.go` |
| `d9b2000c` | 2026-12-28 | M4 — Pure-Go ops, provider quirks, `AppName` | `actions_go.go`, `document_ops_go.go`, `text_go.go`, `geometry_go.go`, `provider_quirks_go.go` |
| `ec576d9a` | 2026-12-28 | M5 prep — P2P routing, benchmarks, cutover audits | [go-atspi-m5-audit.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-m5-audit.md), [go-atspi-cgo-inventory.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-cgo-inventory.md) |
| `1a88924e` | 2026-12-28 | Remove M5 blockers | Shared types/constants extraction, pure-Go `Version()`/prefs/ops, capture perf |
| `e97c6082` | 2026-12-28 | Cut over `cmd/cthulhu` under `-tags atspi_purego` | Pure-Go default selection under `atspi_purego` build tag |
| `c2dda2b0` | 2026-12-28 | Gate legacy tests & foreground monitor loop | `foreground_loop_go.go`, `!atspi_purego` legacy test gating |
| `7831b24e` | 2026-12-28 | Enable pure-Go native tests & session cleanup | `version_go.go` no bus-activation, `ECONNABORTED` retry in `tests/native_test_session.py` |
| `3b175273` | 2026-12-29 | Live MATE wire, lifetime, `VisibleText`, event parity | 30 files changed (`+2,882 / -205`): `au` bitmask, `Properties.Get`, `DialP2P` ctx, 9-field cache tuple, `VisibleText`, `active-descendant-changed` |
| `d21f9c2f` | 2026-12-29 | Cache prefetch, event flood drop, Firefox chrome | `Cache.GetItems` prefetch, drop `object:property-change:*` flood, `isFirefoxChromeAutocomplete` |
| `35c731f8` | 2026-12-29 | Earlier narrow live MATE + cold Firefox smoke check (`origin/go-atspi-backend`, `"6/6"` shorthand; not full desktop parity) | `TextChildren` + `\ufffc` expansion, `CaretEvent` enrichment, `owner.Document`/`owner.TopLevel` fallback, cold-session `IsEnabled=true` |
| `09e2ff55` | 2026-12-29 | Frontier-pipelined capture, wire alloc cuts, audits (HEAD) | `capture_go.go` pipeline, `sync.Pool`, [go-atspi-concurrency-audit.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-concurrency-audit.md), [go-atspi-upstream-parity.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-upstream-parity.md) |

---

## 2. Live AT-SPI2 / GTK3 / VTE / Firefox / Qt Wire & Runtime Bugs Missed by Fake Unit Tests

Every bug below passed unit tests written against fake `DBusCaller` stubs and only surfaced on real MATE, GTK3, VTE, Firefox, or Qt sessions.

| # | Bug / Symptom | Root Cause | Fix Commit | Regression Test(s) |
| --- | --- | --- | --- | --- |
| 1 | `GetState` decoded wrong state flags (e.g., focused/showing/editable mismatched) | AT-SPI2 wire format encodes state set as `au` containing two 32-bit bitmask words `[low32, high32]`, not an array of state enum indices; `dbus_wire.go` decoded elements as indices. | `3b175273` | `internal/atspi/dbus_wire_test.go` (`TestWireAttributesStatesAndGeometry`) |
| 2 | `Text.GetCharacterCount` and `Text.GetCaretOffset` failed with `UnknownMethod` on live peers | Those methods do not exist on `org.a11y.atspi.Text`; the real AT-SPI2 API is `org.freedesktop.DBus.Properties.Get("org.a11y.atspi.Text", "CharacterCount" \| "CaretOffset")`. | `3b175273` | `internal/atspi/text_go_test.go` (`TestGoTextCoreMethods`) |
| 3 | Live P2P and accessibility-bus connections died immediately after `Start`/`Dial` returned | `DialP2P` and `dialAccessibilityBus` used `dbus.WithContext(ctx)`, which binds the connection lifetime to the dial/start context and closes the live socket as soon as that context cancels. | `3b175273` | `TestDialP2PConnectionSurvivesContextCancel` (`dbus_fetch_test.go`), `TestProviderDialAccessibilityBusSurvivesContextCancel` (`dbus_provider_test.go`) |
| 4 | `GetApplicationBusAddress` aborted route resolution on apps without a root object (`kdeconnect.daemon`, `dnfdragora-updater`) | Peers missing `/org/a11y/atspi/accessible/root` return `org.freedesktop.DBus.Error.UnknownObject`; route discovery treated it as a fatal error instead of falling back cleanly to the shared bus. | `3b175273` | `TestProviderResolveRouteFallbacksAndDiscovery` (`dbus_provider_test.go`) |
| 5 | Qt / legacy `Cache.GetItems` failed decoding | Legacy/Qt peers emit a 9-field cache tuple containing `a(so)` child references instead of the modern `(childIndex, childCount)` `ii` fields. | `3b175273` | `TestDecodeCacheItemsLegacyNineField` (`dbus_fetch_test.go`) |
| 6 | `Registry` version query failed & `cthulhu --version` auto-activated `org.a11y.Bus` | Registry exposes `readonly u version` (lowercase property name), not `Properties.Get(..., "Version")`. Calling `org.a11y.Bus.GetAddress` when `AT_SPI_BUS_ADDRESS` is unset also triggered D-Bus auto-activation on `--version`. | `7831b24e`, `3b175273` | `TestVersionEmptyBusAddressZeroDBusActivation`, `TestVersionQueryRegistryVersion` (`version_go_test.go`) |
| 7 | `Application.GetLocale` timed out on `caja`/`mate-terminal`; `Registry` root `Properties.GetAll` returned empty body | Real desktop daemons leave `Application.GetLocale` unanswered or return empty bodies for `Properties.GetAll` on the registry root; callers must tolerate unanswered/empty responses without aborting capture. | `3b175273` | `TestGoAdapterProtocolVersion` (`lifecycle_go_test.go`), `TestGoAdapterEnrichCacheMissLiveEvents` (`lifecycle_go_test.go`) |
| 8 | `CaptureReviewWindow`, `CaptureDocument`, and `CaptureDocumentText` captured only a tiny subtree rooted at the focused child | Capture entry points passed the focused child object directly as the traversal root instead of resolving the enclosing top-level window / document root first. | `3b175273`, `35c731f8` | `TestGoAdapterCaptureReviewWindow`, `TestGoAdapterCaptureDocumentResolvesRoot` (`lifecycle_go_test.go`) |
| 9 | `object:property-change:*` flood (16–19× event volume) dropped `Focus` / `StateChanged("focused")` on `ctrl+l` & invalidated desktop tree | Non-semantic `object:property-change:*` signals flooded the bounded queue (`eventQueueCapacity = 64`), evicting focus events; `MirrorEventFromATSPI` / `invalidateFromEvent` also over-invalidated the desktop tree instead of scoping invalidation to the document tree. | `d21f9c2f`, `3b175273` | `TestGoEventFilterDropsNonSemanticPropertyChanges` (`event_filter_go_test.go`), `TestGoEventDispatcherDropsPropertyChangeFloodAndDeliversFocus`, `TestGoEventMirrorEventFromATSPI` (`event_go_test.go`), `TestGoAdapterSemanticInvalidationOnlyAffectsDocumentTree` (`lifecycle_go_test.go`) |
| 10 | Firefox URL bar `ctrl+l` autocomplete context misclassified | `isFirefoxChromeAutocomplete` check was missing for the URL-bar `combo box` role/hierarchy in Firefox chrome. | `d21f9c2f` | `TestGoEventDispatcherFirefoxChromeAutocomplete` (`event_go_test.go`) |
| 11 | `VisibleText.Ranges` missing in pure-Go `FetchNode` (breaking GTK labels & VTE terminals) | Pure-Go `FetchNode` did not call `captureVisibleText` or handle VTE terminal line/text extraction quirks. | `3b175273` | `TestGoCaptureVisibleTextGTKLabelAndVTETerminal`, `TestGoCaptureVisibleTextSkipsPasswordAndIncludeTextFalseAndEmpty`, `TestGoCaptureVisibleTextLargeTerminalAndProviderErrorAndCancel` (`capture_go_test.go`) |
| 12 | `ApplicationPID` / `ApplicationProcess` missing & `active-descendant-changed` dropped target child | Pure-Go snapshot enrichment omitted process identity resolution, and `active-descendant-changed` carries the active child as an `(so)` object ref inside `any_data` rather than relying solely on the signal source. | `3b175273` | `TestGoEventDecodeBasicAndFields`, `TestGoEventDecodeTextWhitespaceAndNonStringVariants` (`event_go_test.go`) |
| 13 | Cold-session Firefox/apps exposed no accessibility tree | Fresh test sessions start with `org.a11y.Status.IsEnabled = false`; pure-Go startup did not set `org.a11y.Status.IsEnabled = true` on the session bus. | `35c731f8` | Live cold Firefox parity suite (`internal/atspi/firefox_native_test.go`) |
| 14 | Document links/embedded objects lost `\ufffc` text and `CaretEvent` lacked context | `Snapshot.TextChildren` hypertext metadata and `\ufffc` embedded-object expansion (`expandGoDocumentText`) were missing in pure-Go capture, and `CaretEvent` was not enriched with live caret text/offset context. | `35c731f8` | `TestGoTextHypertextAndTextChildren` (`text_go_test.go`), `TestGoAdapterEnrichCacheMissLiveEvents` (`lifecycle_go_test.go`) |
| 15 | `owner.Document`/`owner.TopLevel` stale generation & wrong sentinel error on non-document objects | Missing `generation: 1` fallback for `owner.Document`/`owner.TopLevel` and returning `ErrObjectNotFound` where callers expected `ErrNotInDocument` broke document-mode gating. | `35c731f8` | `TestGoAdapterOpsDocumentTextActionsAndBraille` (`adapter_go_ops_test.go`) |

> [!NOTE]
> Additional cache/provider hardening caught during audit & live testing: `TestProviderCrossGenerationPoisoning` (`dbus_provider_test.go`), `InvalidArgs` must not disable an entire interface, `CacheBarrier` poison-pill safety, `Properties.Get` target-interface error isolation, and ensuring `canHaveChildren` does not bypass the cache fast path.

---

## 3. Hard-Verified Benchmark & Binary Proof Tables

> [!IMPORTANT]
> All numbers below are recorded measurements from the `go-atspi-backend` campaign (`35c731f8` / `09e2ff55`). Per [go-atspi-backend.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-backend.md), benchmarks are measurements and parity records, not automated CI pass/fail gates.

### 3.1 Apples-to-Apples Latin-Square Live Firefox `CaptureDocument` (4,502 nodes)

| Backend | Median Wall Time | Steady-State Note | Go Allocs (Bytes) | Go Allocs (Count) | Caveat |
| --- | ---: | --- | ---: | ---: | --- |
| `purego_pipe` (frontier-pipelined) | **952.67 ms** | — | 510.26 MB | 16.30M | Total process memory accounted in Go heap |
| `libatspi` (legacy CGO) | **1,346.18 ms** | 1,194.64 ms steady | 37.53 MB | — | **Unmeasured C/GLib heap** — Go alloc stats exclude `libatspi`/GObject allocations |
| `purego_seq` (sequential) | **1,405.80 ms** | — | — | — | Pre-pipeline baseline |

### 3.2 Build Time & Binary Size

| Metric | Pure-Go (`-tags atspi_purego`) | Legacy CGO (`libatspi`) | Delta |
| --- | ---: | ---: | --- |
| Build time | **2.74 s** | 10.43 s | **3.8× faster** |
| Binary size | **15 MB** | 24 MB | **−9 MB (−37.5%)** |

### 3.3 D-Bus Call Reduction (`Cache.GetItems` & 4,502-Node Breakdown)

| Workload | Before | After | Notes |
| --- | ---: | ---: | --- |
| 100-node tree capture | **1,003** D-Bus calls | **104** D-Bus calls | **~9.6× fewer** RPCs via `Cache.GetItems` prefetch (`d21f9c2f`) |
| 4,502-node live Firefox `CaptureDocument` | — | **16,513** total D-Bus calls | Exact measured breakdown across the 4,502-node document |

### 3.4 `GoCaptureTree/10000` Optimization (`09e2ff55`)

| Scenario | Before | After | Improvement |
| --- | --- | --- | --- |
| `cold` | 46.0 ms | **20.2 ms** | **2.28× faster** |
| `incremental_reuse` | 40.5 ms / 73.7 MB / 177,690 allocs | **9.17 ms / 25.5 MB / 10,074 allocs** | **4.42× faster**, **2.89× less bytes**, **17.6× fewer allocs** |

### 3.5 Separate Credit: M0 Projection / Index Work

- Sparse moves in the M0 projection/index layer improved from **10,057 µs → 44.3 µs** (separate from the pure-Go AT-SPI transport and pipeline work above).

### 3.6 Earlier Live Parity Shorthand (`35c731f8`)

| Suite | Result | Notes |
| --- | --- | --- |
| Live MATE + cold Firefox baseline smoke check | 6/6 targeted tests pass | Earlier `"6/6"` shorthand referred only to that narrow subset under `-tags atspi_purego` with cold-session `org.a11y.Status.IsEnabled = true` — **not** full desktop parity. See Section 6 for the 8-test private-Xvfb verification and remaining open items. |

---

## 4. Workflow Shortcomings & Recurring Subagent Failure Modes (Post-Mortem)

1. **Fake-caller unit tests encoded wrong wire assumptions:** More than 8 real AT-SPI2 wire/protocol bugs (`au` bitmask, `Properties.Get` vs nonexistent `Text.GetCharacterCount`, 9-field cache tuple, `readonly u version`, `active-descendant-changed` `(so)` ref, `DialP2P` ctx lifetime, `UnknownObject` on `GetApplicationBusAddress`, `GetLocale` timeouts) passed green against fake `DBusCaller` stubs until hit by a real MATE/Firefox session.
2. **Silent `[no tests to run]` under `!atspi_purego`:** Gating legacy tests behind `//go:build !atspi_purego` caused `go test -tags atspi_purego` to report green with `[no tests to run]` for files not explicitly mirrored/enabled, masking missing coverage until native tests were explicitly audited and re-enabled in `7831b24e`.
3. **Quota exhaustion mid-wave:** Shared OpenCode free-tier limits and API `429` responses interrupted subagents mid-edit, leaving partially edited files on disk that had to be manually inspected and completed before continuing.
4. **SELinux `Enforcing` blocking `dbus-run-session` activation:** Under SELinux `Enforcing`, `unconfined_dbusd_t` transitioning to `gnome_atspi_exec_t` blocked `dbus-run-session` auto-activation of the accessibility bus. Direct invocation of `at-spi-bus-launcher --launch-immediately` bypassed the blocked activation path inside disposable test sessions.
5. **`gvfs` `ECONNABORTED` (errno 103) FUSE teardown:** Disposable session teardown hit transient `ECONNABORTED` errors and left stale `/tmp/cth-run-*/gvfs` mounts, masking real test exit codes until `7831b24e` added the `errno.ECONNABORTED` retry in `tests/native_test_session.py` (ported from `upstream/testing` commit `a6a55ec7`).
6. **Parallel subagent symbol collisions & stray artifacts:** Concurrent agents independently introduced duplicate helper names (`dbusPropertiesGetMethod`, `isTopLevelWindowRole`, `isGoWindowRole`) and left stray `*.test` binaries behind in the working tree.
7. **Missing local git author identity:** Repo lacked local `user.name`/`user.email`, requiring explicit identity handling when creating commits.
8. **Subtle edge cases skipped without strict `git diff` + live verification:** Subagents repeatedly missed narrow but critical details unless explicitly audited against diffs and live tests:
   - cross-generation poisoning (`TestProviderCrossGenerationPoisoning`),
   - `InvalidArgs` disabling an entire interface instead of failing only the bad call,
   - `CacheBarrier` poison-pill behavior on failed/canceled warm,
   - `Properties.Get` error responses poisoning the target interface capability flag,
   - `canHaveChildren` checks bypassing the cache fast path.

---

## 5. Engineering Playbook & Rust + Tokio (`zbus`) Transfer Notes

Use this checklist before shipping any future AT-SPI2 client (Go/`godbus` or Rust/Tokio/`zbus`) so none of these bugs are paid for twice:

### Wire & Protocol Checklist
- [ ] Decode `Accessible.GetState()` as a two-word bitmask `[low32, high32]` (`au`), never as state indices.
- [ ] Read `CharacterCount` and `CaretOffset` via `org.freedesktop.DBus.Properties.Get("org.a11y.atspi.Text", ...)` — never call nonexistent `Text.GetCharacterCount` / `Text.GetCaretOffset`.
- [ ] Read registry version via `org.freedesktop.DBus.Properties.Get("org.a11y.atspi.Registry", "version")` (lowercase `u`), never `"Version"`.
- [ ] Support **both** modern `(childIndex, childCount)` `ii` and legacy/Qt `a(so)` 9-field `Cache.GetItems` tuples.
- [ ] Treat `UnknownObject` on `GetApplicationBusAddress` as "no private P2P bus; fall back to shared bus."
- [ ] Treat `Application.GetLocale` timeouts and empty `Registry` root `Properties.GetAll` bodies as non-fatal.
- [ ] Extract `active-descendant-changed` child `(so)` reference from `any_data`.
- [ ] On cold sessions, explicitly set `org.a11y.Status.IsEnabled = true` on the session bus (never during `--version` / CLI flag handling where bus activation must be avoided).
- [ ] On `InvalidArgs`, fail only that call — never cache the entire D-Bus interface as unsupported.
- [ ] Never poison a capability cache entry across provider name-owner generations.

### Lifetime, Cancellation & Concurrency (Go → Rust/Tokio/`zbus`)
- [ ] **Decouple dial context from connection lifetime:** In Go, never pass a short-lived `ctx` to `dbus.WithContext(ctx)` for a long-lived socket; use `net.Dialer.DialContext` (or explicit close on shutdown). In Rust/`zbus`, drop the startup timeout future after `Builder::build().await` completes so the `Connection` task outlives setup.
- [ ] **Never hold a mutex across D-Bus I/O:** Use singleflight/cancellable waiters for route discovery and registry ops (see [go-atspi-concurrency-audit.md](file:///home/amitkumar/Projects/cthulhu/docs/go-atspi-concurrency-audit.md) M1/M2). In Tokio, never hold `std::sync::Mutex` across `.await`; avoid holding `tokio::sync::Mutex` across RPCs when a follower has a shorter `tokio::time::timeout`.
- [ ] **Fast-path single RPCs & pipeline tree walks:** Avoid spawning a worker/task per single property fetch; use a bounded frontier pipeline for DFS tree capture (`purego_seq` `1,405.80 ms` → `purego_pipe` `952.67 ms` on 4,502 nodes).
- [ ] **Backpressure & flood control:** Drop non-semantic `object:property-change:*` signals *before* entering the bounded event queue (16–19× volume reduction); keep queue sends non-blocking with an explicit overflow counter; scope event invalidations to document trees rather than wiping the desktop tree.
- [ ] **Root resolution before traversal:** Always resolve enclosing top-level window / document roots before `CaptureReviewWindow`, `CaptureDocument`, or `CaptureDocumentText`.

### Testing & Verification Discipline
- [ ] Keep fake-caller unit tests for fast logic coverage, **but treat at least one live desktop + cold browser session as mandatory** before claiming wire parity.
- [ ] Check for `[no tests to run]` whenever build tags (`atspi_purego` / Cargo features) gate test files.
- [ ] Run disposable sessions with `at-spi-bus-launcher --launch-immediately` if SELinux `Enforcing` blocks `dbus-run-session` activation, and retry transient `ECONNABORTED` (103) during `gvfs` FUSE teardown.
- [ ] Enforce single-file ownership across parallel agents to prevent duplicate helper collisions, stray `*.test` binaries, and partial edits.

---

## 6. `feedback.txt` Audit, P0/P1 Fixes & Remaining Open Items

The earlier `"6/6"` shorthand at `35c731f8` overstated scope: it covered only a narrow subset of live smoke tests, not full desktop parity. Following the `~/feedback.txt` audit, the P0/P1 fixes below were landed and verified with an 8-test private-Xvfb live regression run.

### 6.1 Fixed Items in This Wave

- **P0 — Password leak on cache-miss `CaretEvent`:** Fail closed when `Role == ""`; `FetchNode` metadata is resolved first before exposing caret text/context.
- **P0 — Production `AddMatch` rules:** Added match rules for `org.a11y.atspi.Cache` and `org.freedesktop.DBus.NameOwnerChanged`, tracked via `RegistryClient.RegisterMatchRule` and removed on `Stop`.
- **P0 — `prepareBusCache` decoupled from 250 ms `enrichCtx`:** Added `AbandonWait` / `ResetExpired` in `dbus_cache.go` so short enrichment timeouts do not poison or strand cache warm waits.
- **P0 — Live cache invalidation:** `Cache.RemoveAccessible` and `DefunctStateEvent` trigger `InvalidateObject`; mutable state/name/description/children events trigger `ClearFields(CacheFieldsMutable)`.
- **P0 — Event foreground stamping:** Passed `Foreground: adapter.Foreground` in `GoEventDispatcherConfig`, added `maybeBindForegroundWindow` + `SetForegroundWindow(epoch, winID)`, and added `Mismatch` / `Check` fields on `GoEventFilterDecision`.
- **P1 — `GoSnapshotFetcher.batch()` 1-call error propagation:** Removed the `CallProvider` special case so single-call batch errors propagate cleanly.
- **P1 — Capture roots:** `resolveGoDocumentRoot` now returns the outermost `TopLevel` (and stops at the registry root without an extra `Name` query); `CaptureReviewWindow` scopes to the owning top-level window via `resolveGoWindowRoot`.
- **Hygiene:** `dialAccessibilityBusWithEnv` honors `AT_SPI_BUS_ADDRESS` directly.

### 6.2 Verified 8/8 Live Test Scoreboard (Private Xvfb)

Run environment: private `Xvfb` + `dbus-run-session` + `at-spi-bus-launcher --launch-immediately`, `-tags atspi_purego`, **14s** wall time, **0** stray processes. This is an **8-test private-Xvfb verification**, not full desktop parity.
Reproducible runner: `python3 tests/run_purego_live.py` (default 11-test matrix; supports `--list`, `--only <name>`, `--tags`, and `--json <path>`).

| Test | Duration | Result |
| --- | ---: | --- |
| `TestNativeFlatReview` | 0.05s | PASS |
| `TestNativeTerminalFlatReview` | 0.02s | PASS |
| `TestNativeGUIListTableSpeech` | 0.07s | PASS |
| `TestNativeFirefoxBaseline` | 0.88s | PASS |
| `TestNativeGUITablePresentation` | 0.05s | PASS |
| `TestNativeGUITableScreenLockRecovery` | 0.15s | PASS |
| `TestNativeGUIListTableFocus` | 0.05s | PASS |
| `TestNativeGUITableMultiselectionFocus` | 0.04s | PASS |

### 6.3 Remaining Open Items

- `TestNativeTreeCaptureDefunctAndShutdownInvalidation` passes list-item position, clipped text, and all of `assertNativeBrailleRouting`, currently stops at `waitForSoundGeometry` (live event `SoundGeometry` not yet wired).
- `TestNativeGUITableMultiselectionFocus` `multi=True, list_role=True` variant is not yet passing.
- Owner-loop decoupling (async capture / prefetch / `enrichEvent` workers).
- Full `replacesForegroundWindow` + wiring `Classify` in `NewGoAdapter`.
- Remaining missing event subsystems (chat/notifications, live regions, window title watcher, `PopupFor`, `captureTextAttributes`, `DocumentPage`/selected tabs, 19 provider quirks).
- `version_go.go` hardcoded `2.62.0` fallback.
- 49 `internal/atspi/*_test.go` files still gated behind `//go:build !atspi_purego`.
- Author-header attribution audit for AI/OpenCode-authored files.
- Upstream `testing` sync (`35` commits beyond `ce3e4c7a`).

### 6.4 Wave 3 Results

#### Verified
- `go test -tags atspi_purego -race -count=1 ./internal/atspi` → **PASS** (`3.53s`)
- `go test -tags atspi_purego -count=1 ./...` → **PASS** (all packages)
- `go build -tags atspi_purego -o /dev/null ./cmd/cthulhu` → **PASS**
- `bash tests/check_purego_gates.sh` → **PASS** (`0` `CgoFiles`, `0` stray `*.test`, `gated_tests=50` — `+1` from gating legacy `version_test.go`'s `libatspi` numeric-triple test; pure-Go contract tested by `version_go_test.go`)
- Live private-`Xvfb` (`-tags atspi_purego`): **9/11 PASS**: `TestNativeFlatReview` (`0.05s`), `TestNativeTerminalFlatReview` (`0.02s`), `TestNativeGUIListTableSpeech` (`0.07s`), `TestNativeFirefoxBaseline` (`0.98s`), `TestNativeGUITablePresentation` (`0.05s`), `TestNativeGUITableScreenLockRecovery` (`0.15s`), `TestNativeGUIListTableFocus` (`0.05s`), `TestNativeGUITableMultiselectionFocus` default (`0.03s`) & `list_role` (`0.03s`).

#### Failing (advanced from line 506 / 15s timeout → line 526 / 0.12s)
- `TestNativeTreeCaptureDefunctAndShutdownInvalidation` (`container=list` & `container=box`): now passes `waitForSoundGeometry`, `waitForWindowName`, and `ErrStaleText` invalidation, failing at `adapter_native_test.go:526` because `CaptureDesktop` recapture returns a new `*AccessibleTree` / invalidates `textRef` instead of reusing the owned tree instance (`treeAfterRemoval != tree`).

#### Not tested / gated / unwired
- `50` `internal/atspi/*_test.go` files still gated behind `//go:build !atspi_purego`
- `upstream/testing` (`b23c7565`) not yet merged
- Full `replacesForegroundWindow` + wiring `Classify` in `NewGoAdapter`
- Remaining event subsystems (chat/notifications, live regions, window title watcher, `PopupFor`, `captureTextAttributes`, `DocumentPage`/selected tabs, 19 provider quirks)
- Author-header attribution audit on older `*_go.go` files
