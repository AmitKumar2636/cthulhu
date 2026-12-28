# Pure-Go AT-SPI backend

> Status: Milestone 0 architecture proposal for review.
>
> Branch: `go-atspi-backend`  
> Checkpoint: `64c9dce2` (`Checkpoint work toward pure-Go AT-SPI backend`)  
> This document is intentionally uncommitted. No `.go` files were changed for
> Milestone 0.

## 1. Goal and non-goals

### Goal

Replace the `libatspi`/GLib AT-SPI implementation inside `internal/atspi` with
a pure-Go AT-SPI2 D-Bus backend that preserves the observable behavior,
in-flight safety rules, provider workarounds, and performance characteristics
specified by `origin/testing`.

The pure-Go backend must:

- talk AT-SPI2 directly over D-Bus using `github.com/godbus/dbus/v5`;
- own its connections, event subscription, cache preparation, object/provider
  lifetimes, capture, and event dispatch in Go;
- produce the same `Snapshot`, `Event`, `AccessibleTree`, document, repair,
  action, text, and geometry data consumed by the existing reader layers;
- retain all existing bounds and ordering guards: node budget, capture
  deadlines, batch in-flight limits, event queue capacity/overflow accounting,
  secure/foreground epochs, event coalescing, incremental tree reuse, document
  retention, and partial-prefix honesty;
- eventually let `internal/atspi` build and test without `atspi-2`, GLib,
  GObject, or `import "C"` in that package.

### Non-goals

- Reimplementing reader behavior, speech/Braille policy, review cursors, or
  Tentacle protocols. `Snapshot`, `AccessibleTree`, `DocumentView`, and
  `Event` remain the boundary.
- Changing accepted user-facing behavior. `origin/testing` is the behavioral
  spec; parity is the default and any intentional difference needs a spec
  decision before implementation.
- Replacing AT-SPI registries or provider daemons. We are a client of the
  installed accessibility bus and applications.
- Adding a systemd or other init-system dependency. Linux D-Bus sockets,
  session environment, and Xorg/Wayland capability detection remain the only
  environment assumptions.
- Removing cgo elsewhere in Cthulhu (`internal/platform/xorg`,
  `internal/sound`, Braille, DuckDB, etc.).
- User-visible backend configuration or a permanently supported dual-backend
  runtime. Backend selection is an internal migration and test mechanism.
- Introducing automatic performance thresholds. Benchmarks are measurements
  and parity checks, not pass/fail gates.
- Editing `origin/testing` or implementing code in this milestone.

## 2. Single source of truth

### Behavioral source of truth: `origin/testing`

`origin/testing` is the living specification, not just a reference branch. It
includes implementation details that encode real provider behavior:

- `internal/atspi/adapter_cache.c` and `adapter_cache_native.go` for provider
  cache readiness and expiry;
- `internal/atspi/adapter_events.c` and `adapter_event_callback_native.go` for
  event normalization, selection deferral, foreground/window ownership, and
  provider-specific event handling;
- `internal/atspi/adapter_capture.c` for snapshot metadata, labels, tables,
  actions, text, and provider quirks;
- `internal/atspi/adapter_tree_native.go` and `adapter_references_native.go`
  for incremental capture, stale-parent retry, document root/page tracking,
  and retirement;
- `internal/atspi/tree.go`, `document_view.go`, `document.go`, `model.go` for
  tree/document invariants and ownership;
- its unit tests, native tests, Python harnesses, and benchmark procedures.

Rules for working against it:

1. Treat `origin/testing` as read-only in this branch. Inspect it with
   `git show`/`git diff` or a scratch extraction under `/tmp/opencode`.
2. When `origin/testing` moves, fetch it and re-run the parity audit before
   changing the backend contract.
3. If local implementation and `origin/testing` disagree, `origin/testing`
   wins for behavior unless the disagreement is an explicit reviewed spec
   change recorded in `origin/testing` first.
4. Provider workarounds are not optional cleanup. Each workaround in the quirks
   register below must either have a direct pure-Go equivalent and an automated
   test, or be explicitly restated with its acceptance evidence.

Local non-spec decision records remain relevant where they define local
contracts, for example `docs/testing/document-projection.md`, but they are
subordinate to `origin/testing` behavior.

### Runtime source of truth: one owned snapshot tree

At runtime, `AccessibleTree` and the immutable `Snapshot` values copied into it
are the single authority for reader navigation. The backend may hold provider
caches and owned object references while capturing or servicing commands, but
it must never let a stale provider cache entry override an invalidated tree
entry.

- Events invalidate the same `AccessibleTree` that navigation reads.
- `MirrorState` is a bounded, side-effect-free event/cache mirror used to
  produce repair requests; it is not a second navigation tree and must not end
  up as a second 50k-node shadow tree. In the M2 end state its node storage
  collapses into `AccessibleTree`; only a thin bounded repair-intent queue/
  dedup helper may remain if the event path still needs one.
- Document views are immutable derived data cached by `AccessibleTree`; they
  are retained only under the verified equality contract in
  `docs/testing/document-projection.md`.
- Only one backend is active for an `Adapter` in production. Parity tests may
  run legacy and pure-Go backends side by side only in isolated processes or
  isolated connections/fixtures, never sharing state or presenting duplicate
  speech/events.

## 3. Current baseline and gap analysis

### Existing pure-Go foundation

The repository already contains substantial non-C infrastructure that the new
backend should reuse rather than replace:

| Area | Files / symbols | Existing capability |
| --- | --- | --- |
| D-Bus call abstraction | `internal/atspi/dbus_fetch.go`: `DBusCaller`, `GodbusCaller`, `DBusCall`, `BatchCall`, `NormalizeBatchInFlight`, `DecodeCacheItems`, `FetchCacheItems`, `DialP2P` | context-aware calls, ordered results, bounded in-flight concurrency, cache tuple decoding, P2P dialing/authentication |
| Accessibility bus access | `internal/atspi/adapter_dbus.go`: `dialAccessibilityBus`, `getDBusConn`, `FetchBusCache`, `WarmMirrorFromBus`, `BuildDBusCacheIndex`, `PrefetchChildrenBatch`, `BatchFetchDBus`, `DialAppP2P` | session-bus address lookup, persistent connection, cache prefetch, child batch fetch, bounded warm cooldown |
| Event mirror/repair | `internal/atspi/repair.go`, `adapter_mirror.go` | bounded `MirrorState`, cache seeding, event application, repair requests and failure tracking |
| Owned tree model | `internal/atspi/tree.go` | validated tree ownership, generation-checked references, invalidation, child/text/geometry dirty flags, partial-capture prefixes, node budget |
| Document model | `document.go`, `document_view.go`, `document_projection.go`, `document_*.go` | immutable document views, range/caret validation, indexed structural navigation, projection, retention |
| Snapshot model | `model.go`, `text.go`, `geometry.go` | immutable `Snapshot`/`Event` fields, normalization, field bounds, state-derived capability helpers |
| Capture/event values | `adapter.go`, `capture_diagnostics.go`, `adapter_document_native.go` request/result plumbing | bounded capture request queue, document slots, provider-hung cooldown, diagnostics, secure request context |

### Remaining C/libatspi surface

`import "C"` is still present in 38 files under `internal/atspi`. The
important functional groups are:

| Group | Current files | Why it exists |
| --- | --- | --- |
| Lifecycle/version | `adapter_lifecycle_native.go`, `version.go` | `atspi_init`, GLib owned main loop, event listener registration, `atspi_get_version` |
| Native event transport | `adapter_events.c`, `adapter_event_queue.c`, `adapter_event_callback_native.go`, `adapter_event_filter_native.go`, `adapter_event_target_native.go` | `AtspiEvent` decoding, provider/foreground filtering, selection deferral, secure-event enqueue, window enrichment, background/notification classification |
| Snapshot capture | `adapter_capture.c`, `adapter_snapshot_native.go` | accessible properties, roles, states, attributes, relations, value/table/text metadata, label heuristics, sound geometry |
| Tree capture | `adapter_tree_native.go`, `adapter_references_native.go`, `adapter_document_native.go` | retained `*C.AtspiAccessible` handles, incremental dirty reuse, child enumeration, document root discovery, retained document slots, branch-order validation |
| Cache preparation | `adapter_cache.c` (in `origin/testing`; not yet in local baseline) | libatspi internal request-status probing and bounded dispatch of cache replies and events |
| Text/document/hypertext | `text_native.go`, `document_hypertext_native.go`, `document_lines_native.go`, `adapter_text_*`, `current_line_native.go`, `read_all_native.go` | Text/Hypertext/Document method calls, caret/line reads, embedded text expansion |
| Actions/controls | `adapter_actions_native.go`, `character_attributes_native.go`, `review_table_native.go`, `adapter_menu_states_native.go` | Action/Component/Table/Selection calls, menu/radio state normalization |
| Special providers | `libreoffice*.go` (native files), `adapter_ocr_native.go`, `adapter_pointer_native.go` (spec), `wine_process_native.go`, `webscripts_native.go`, `mumble_native.go`, `pidgin_native.go`, `braille_native.go`, `mouse_review_native.go`, `window_switcher_native.go` | provider-specific metadata, relations, geometry, OCR/pointer coordinates, wine process identity, notifications/messaging |
| Geometry/foreground helpers | `adapter_foreground_native.go`, `adapter_position.c`, `adapter_window_title.go` | Xorg/AT-SPI foreground correlation, bounds conversion, position/title lookup |

### Living-spec deltas not yet reflected locally

`origin/testing` currently adds or changes the following invariants that the
pure-Go backend must implement even where the local baseline predates them:

| Spec area | `origin/testing` requirement | Local gap |
| --- | --- | --- |
| Cache preparation | On AT-SPI 2.62+, wait only while `get_items_finished` is false, `ATSPI_NO_CACHE` is unset, and `get_items_pending` exists; older layouts use a per-application one-time bounded budget marker (`cthulhu-document-cache-wait-expired`). Dispatch shared-bus events and provider-bus messages in bounded slices, then force a fresh role query so deferred native events flush before copying cache. Total preparation budget ~100 ms, cancellable, then ordinary capture fallback. | Local baseline has no `adapter_cache.c`/`adapter_cache_native.go`; `adapter_dbus.go` starts a warmer but does not implement the same readiness/flush contract. |
| Document retirement | `ErrDocumentRetired` wraps `ErrStaleObject`; defunct/missing document roots and root query failures report retirement instead of generic staleness. | Local `tree.go` lacks `ErrDocumentRetired`; `document_error.go` only checks missing-object message suffix. |
| Trimmed children | `treeEntry.childrenTrimmed`; removing/invalidating a child marks the parent for re-enumeration. `AccessibleTree.ChildrenSettled(ref)` reports clean structure. Removed children detach and set trimmed. | Local `tree.go` has invalidation but no trimmed/re-enumeration marker. |
| Stale-parent retry | `captureNativeTreeFresh` retries once for parents whose reused child list referenced a dead child; marks parent hypertext/snapshot invalid before the second pass. Reused children never reused after trim. | Local `captureNativeTree` has no stale-parent map or `captureNativeTreeFresh`. |
| Document view safeguards | `ValidateDocumentCaretRangeLive`; unknown-children guard rejects crossing containers with invalidated/lost children; hypertext ancestor guard rejects crossing stale text containers with `TextChildren`; error messages identify role/path. | Local `document_view.go` lacks the live fallback and lost-children guard. |
| Document page identity | `DocumentPage{Tab, URI [32]byte}` on `AccessibleTree`, cleared on root change/retire; `nativeDocumentPage` + `findSelectedBrowserTab` (≤256 chrome nodes, 250 ms, selected page tab) and bounded `selectedBrowserTabs` map (max 32; cleared on secure reset). | Local baseline lacks `DocumentPage` and selected-tab tracking. |
| Gecko unnamed text digest | `Snapshot.DocumentTextDigest [32]byte` for bounded unnamed non-editable paragraph/static/text/heading leaves; heading visible text captured when name/children absent; bounded by `maxSnapshotFieldLength`. | Local `Snapshot` lacks `DocumentTextDigest`; no `captureUnnamedDocumentText`. |
| Event timing diagnostics | `Event.Captured time.Time` recorded at secure/event enqueue for queue-wait diagnostics. | Local `Event` lacks `Captured`; `enqueueSecureEvent` does not stamp it. |
| Branch order validation | `ValidateDocumentBranchOrder` clears cached children, checks child count and adjacent sibling slots against provider, marks tree children changed on mismatch (`ErrIncompleteTree`). | Local baseline has no live order probe. |
| Disabled control caret | `documentTargetSetsCaret`: disabled (`SensitiveKnown && !Sensitive`) browse stops do not set native caret or grab focus; scroll as whole objects. | Local baseline predicates on focusable/editable/role only. |
| Event filter quirks | Wine publisher exemption before cross-bus rejection; event callback records `rememberSelectedBrowserTab` on selected tab events; event cache-only background classification. | Local baseline has partial foreground/filter logic but not these latest details. |
| Pointer/OCR/other spec work | New pointer target capture (`treeCaptureRequest.pointerTarget`, `adapter_pointer_native.go`, `tests/native_pointer.py`) is outside the core AT-SPI transport but must not be lost when the C adapter is removed. | Not part of this backend unless currently present locally; audit before M5 removal. |

### Gap summary

The pure-Go backend needs five major additions:

1. **Wire protocol codecs**: `ObjectReference`, cache item tuple, event struct,
   state bit sets, roles, attributes, rectangles/extents, relation sets, text
   selection/range structs, and registry/cache signatures. Existing
   `dbus_fetch.go` covers cache tuples and generic calls only.
2. **Provider connection and cache manager**: per-application private/shared
   bus connections, provider generations, `GetItems`/cache signals, interface
   presence, timeout/error classification, and owned object references with
   bounded lifetimes.
3. **Event subscription and dispatch**: Registry registration, D-Bus match
   rules/signal parsing, event normalization/filtering, deferred selection,
   event epochs, queue pressure policy, and no blocking inside the dispatch
   pump.
4. **Capture implementation**: Accessible/Component/Text/Table/Action/Value/
   Document/Hypertext/Relation queries, snapshot construction, bounded
   iterative tree walk, incremental dirty reuse, partial prefixes, document
   roots/slots, and capture diagnostics.
5. **Provider quirks and native-test parity**: all quirks currently encoded in
   `adapter_capture.c`, `adapter_events.c`, the Go native files, and
   `origin/testing` tests/harness.

## 4. Architecture

### 4.1 Layers and ownership

Keep the existing public package API and split the internals into four layers.
Names below are proposed implementation files for M1–M5.

1. **Wire layer** — D-Bus signatures, constants, and transports.
   - `dbus_fetch.go` (existing; generalize carefully without breaking tests)
   - `dbus_wire.go`: interface/path constants, codecs/decoders, state/role
     tables, error classification.
   - `dbus_registry.go`: event subscription via `org.a11y.atspi.Registry`.
   - `dbus_cache.go`: `org.a11y.atspi.Cache` state machine and signals.
   - `dbus_provider.go`: provider connections, `GetApplicationBusAddress`,
     P2P fallback, name-owner tracking, generation, interface calls.
2. **Backend interface layer** — what the existing adapter/reader code needs.
   - `backend.go`: internal backend interface, backend selection, common
     `ObjectID`/snapshot model hand-off, event/capture operations.
   - `backend_libatspi_*`: current C implementation isolated behind its build
     tag during migration.
   - `backend_go_*`: pure-Go implementation and event pump.
3. **Capture layer** — pure Go tree/snapshot/object operations.
   - `snapshot_go.go`, `capture_go.go`, `document_go.go`, `references_go.go`,
     `event_go.go`, `event_filter_go.go`, `lifecycle_go.go`.
   - Reuse all semantic files (`tree.go`, `document_view.go`,
     `document_projection.go`, `model.go`, `text.go`, `geometry.go`,
     `document_*.go`, `review*.go`) unchanged unless a spec delta requires an
     explicit change.
4. **Reader layers** — unchanged consumers: `internal/app`, `internal/review`,
   `internal/presentation`, `internal/speech`, `internal/braille`, etc.

All `*C.AtspiAccessible` and `*C.AtspiText` parameters disappear from the
semantic layer. A pure-Go `objectRef` is `ObjectID` plus a provider connection
generation; caches own copied data, never implicit libatspi references.

### 4.2 Threading and lifecycle

- `Adapter.Start` creates one Go owner goroutine. It owns all backend state:
  connection map, cache/mirror writes, event dispatch ordering, tree
  installation/invalidation, capture request queue, and retained references.
- The owner goroutine only performs bounded state transitions; potentially
  blocking provider calls and large tree walks run in bounded worker
  execution with context timeouts. Results return to the owner with a
  start-time tree revision/epoch for revalidation.
- One event-dispatch reader is always draining D-Bus signals into a bounded
  internal queue; slow snapshot enrichment never blocks the godbus connection
  from reading replies/signals. The consumer side is the owner goroutine.
- Preserve `eventQueueCapacity = 64`: producer uses non-blocking send to the
  public event channel and increments `Overflow` on drops, never blocking
  event loop progress. Add a bounded internal pending queue only if required,
  with explicit drop accounting matching current behavior; do not silently
  grow unbounded memory.
- Preserve `Start`/`Stop` semantics:
  - only one active backend/adapter owner per process where required by
    shared provider/cache state; sequential adapters must clean up fully and
    can start again;
  - `Stop` is idempotent, cancels pending captures and timers, deregisters
    events before releasing state, closes connections, drains the owner
    goroutine, and releases owned trees/retained documents;
  - canceled `Start` must not leave listeners/goroutines behind;
  - shutdown must be safe under `-race` and not hold locks while performing
    D-Bus I/O or callbacks.
- Preserve locks' narrow scopes: never hold `treeMutex`/`mirrorMutex` during
  D-Bus calls, and publish immutable values to other goroutines.

### 4.3 Connections, providers, and cache

- Resolve the accessibility bus from the session bus via
  `org.a11y.Bus.GetAddress` (already in `adapter_dbus.go`), with context-aware
  dialing and cancellation.
- Maintain one shared accessibility-bus connection for registry, desktop
  enumeration, cache signals, and providers that answer there. Support a
  provider's private application bus:
  - discover via the Application interface (for example
    `GetApplicationBusAddress`) as at-spi2-core does;
  - open with `DialP2P` (authentication without bus hello) when the provider
    supplies a private address;
  - route that provider's calls and cache events on its bus;
  - fall back to the shared bus when no private bus is advertised.
- Track provider ownership and lifetime by bus name:
  - watch name-owner changes / disconnects; bump provider generation and
    invalidate all cached nodes and trees for the old owner;
  - treat a dead provider as unavailable rather than reusing stale snapshots;
  - keep the existing provider-hung cooldown (`markProviderHung`,
    2 s cooldown) to fail document capture fast without repeatedly blocking.
- Cache transport: `Cache.GetItems` is called on each application's bus
  name/P2P socket (the provider's route, private application bus when
  advertised, otherwise the shared accessibility bus), while the
  `AddAccessible`/`RemoveAccessible` signals for that cache arrive on that same
  provider bus. Signal subscriptions, cache decoding, and invalidation must be
  attached to the same per-provider connection/route rather than assuming the
  shared accessibility bus is always authoritative.
- Cache state machine per application/provider:
  - states: `unknown`, `pending`, `ready`, `disabled`, `unsupported`,
    `expired`;
  - `ATSPI_NO_CACHE` (non-empty and not `"0"`) disables cache waiting and
    requires direct calls;
  - on first capture, issue/bound cache preparation within ~100 ms, in short
    dispatch slices (for example 5 ms) while honoring cancellation;
  - if a provider has no cache support or never replies, expire its budget
    once and do not charge every later capture; later captures wait only while
    a real request is outstanding (modern status equivalent);
  - cache messages that can invalidate state (`AddAccessible`,
    `RemoveAccessible`, child/text/bounds/state/property/defunct/document
    events) must be applied before using a cache snapshot; implement an
    explicit event/cache flush barrier rather than relying on GLib dispatch
    side effects;
  - after cache preparation/flush, force fresh metadata (role query equivalent)
    before copying snapshot cache state so deferred provider events are
    consumed;
  - never make capture correctness depend on cache availability: direct
    interface calls are the fallback;
  - decode malformed or mismatched cache items without panicking and without
    seeding a corrupt tree.
- Cache item compatibility:
  - retain `DecodeCacheItems` tuple field order and type checks;
  - cover old/new libatspi/application layouts in Go unit tests (the Python
    `tests/test_atspi_cache_compat.py` stays as an acceptance check until the C
    file is removed; its cases must exist in `dbus_cache_test.go`);
  - distinguish "no cached value" from "cached empty string/zero", matching
    `cached_properties` semantics using explicit presence flags.

### 4.4 Protocol codecs and ordering guards

Protocol support is defined by the AT-SPI2 D-Bus interfaces and the signatures
in the installed at-spi2-core headers/GIR. Core interfaces:

| Interface | Required methods / signals |
| --- | --- |
| `org.a11y.atspi.Accessible` | properties `Name`, `Description`, `ChildCount`, `Locale`, `AccessibleId`, `HelpText`, `Parent`; `GetChildren`, `GetChildAtIndex`, `GetIndexInParent`, `GetRole`, `GetRoleName`, `GetLocalizedRoleName`, `GetState`, `GetAttributes`, `GetInterfaces`, `GetRelationSet`, `GetApplication` |
| `org.a11y.atspi.Application` | toolkit/version/locale/ID and private-bus discovery |
| `org.a11y.atspi.Component` | `GetExtents`, `GetPosition`, `GetSize`, `Contains`, `GetAccessibleAtPoint`, `GrabFocus`, `ScrollTo`, `ScrollToPoint`, `GetLayer`, `GetAlpha` |
| `org.a11y.atspi.Action` | action count/name/description/keybinding, `DoAction` |
| `org.a11y.atspi.Text` | `GetText`, `GetCharacterCount`, `GetCaretOffset`, `SetCaretOffset`, `GetStringAtOffset`, `GetTextAtOffset`, `GetTextBeforeOffset`, `GetTextAfterOffset`, `GetCharacterAtOffset`, `GetCharacterExtents`, `GetRangeExtents`, `GetOffsetAtPoint`, `GetSelection`, `GetNSelections`, `AddSelection`, `RemoveSelection`, `SetSelection`, attributes/default attributes/attribute run/value, scroll-substring methods |
| `org.a11y.atspi.EditableText` | insert/delete/copy/cut/paste/set-text where an operation needs them |
| `org.a11y.atspi.Value` | current/min/max/min-increment |
| `org.a11y.atspi.Table` and `TableCell` | row/column counts, cell access, row/column headers, selected rows/columns, cell position/span, table/cell relationships |
| `org.a11y.atspi.Selection` | selected child count/get/is-selected/select/deselect/select-all |
| `org.a11y.atspi.Hypertext` / `Hyperlink` | link count/index/object/start/end/URI/anchors |
| `org.a11y.atspi.Document` | attributes, locale, page count/current page, text selections, attribute values |
| `org.a11y.atspi.Relation` | relation target sets for `GetRelationSet` |
| `org.a11y.atspi.Image` | image description/extents/position/size/locale if exposed |
| `org.a11y.atspi.Cache` | `GetItems`, `AddAccessible`/`RemoveAccessible` signals; version-dependent behavior |
| `org.a11y.atspi.Registry` | `RegisterEvent(event, properties, app_bus_name)`, `DeregisterEvent(event, app_bus_name)`, `GetRegisteredEvents`, listener registration/deregistration signals |

Registry registration details were verified against the installed
at-spi2-core 2.62.2 on `/org/a11y/atspi/registry`:

- `RegisterEvent(event s, properties as, app_bus_name s)` — input signature
  `sass`, no return values;
- `DeregisterEvent(event s, app_bus_name s)` — input signature `ss`, no return
  values;
- `GetRegisteredEvents() -> a(ss)`;
- signals `EventListenerRegistered(bus s, event s, properties as)` and
  `EventListenerDeregistered(bus s, event s)`, property `version u`.

Compatibility fallback for older peers: attempt the verified multi-argument
`RegisterEvent(event, properties, app_bus_name)` / `DeregisterEvent(event,
app_bus_name)` calls first, and on an unsupported/unknown-method or
invalid-signature error retry the legacy single-argument
`RegisterEvent(event)` / `DeregisterEvent(event)` forms. Do not guess arity at
compile time; classification must keep the exact error visible when both
forms fail. Libatspi uses event-interface match rules of the form
`type='signal',interface='org.a11y.atspi.Event.<category>'` after registering
with the registry. The pure-Go implementation must own the equivalent match
rule/add-match lifecycle and deregistration on `Stop`.

Codec rules:

- Use strongly typed internal structs and explicit decoders for every wire
  payload; reject wrong arity/types with descriptive errors. D-Bus variants
  decode as `[]any` in godbus.
- Do not trust provider UTF-8/field bounds; apply existing
  `maxSnapshotFieldLength` (4096) truncation/normalization only where the
  current snapshot path does, preserving text semantics (`sanitizeSnapshotField`,
  speech normalization, Braille raw line, password redaction).
- Keep role names and state bits in explicit tables generated/checked against
  the installed AT-SPI constants. Unknown enum values degrade safely (unknown
  role/state false), never index out of range. Test the full role/state table.
- Attribute decoding (`a{ss}`) must feed the existing attribute consumers:
  `tag`, `id`, `explicit-name`, `xml-roles`, `display`, `container-live`,
  `layout-guess`, `level`, `posinset`, `setsize`, `child-item-count`,
  `table-cell-index`, `class`, LibreOffice/Chromium/Gecko/Qt keys, etc.
- Error classification must distinguish:
  - unsupported interface/unknown method (fallback or absent capability);
  - timed-out/unanswered call (`ErrDBusUnanswered`, capture deadline, provider
    hung handling);
  - defunct/missing object (used for `ErrDocumentRetired` mapping);
  - service unavailable/name owner gone (provider dead, invalidate);
  - malformed wire data (`ErrInvalidCacheItem`, codec errors).
  Avoid relying solely on locale-sensitive free-text errors where D-Bus error
  names exist, but preserve the known Chromium missing-object behavior covered
  by `documentObjectMissing`.

Ordering guards:

1. **Event flush before snapshot install.** Signals already queued on the
   connection must be processed before a capture is installed or cache data is
   trusted. If a signal arrives after the capture's start sequence, invalidate
   or retry per node instead of clearing its dirty flag.
2. **Monotonic tree invalidation.** Every tree mutation/invalidation advances
   `tree.revision`; a capture/refresh records the revision/event epoch at start
   and cannot install clean state over a newer invalidation. Preserve
   `nativeRefresh` dirty-copy semantics in `tree.go`.
3. **Provider call/signal ordering.** Per-provider method calls and event
   delivery must not race state backwards. Either serialize state-changing
   work per provider or attach sequence checks; a reply older than an applied
   invalidation is stale for the affected property/children/text/geometry.
4. **Deferred selection ordering.** Preserve the C contract: only one pending
   selection event per adapter; a different source or any other live event
   flushes it first; an idle turn flushes the last selection. Implement on the
   owner goroutine with deterministic timers/queued commands, and test
   ordering across focus/lifecycle boundaries.
5. **Epoch guards.** Secure input and foreground transitions advance epochs.
   Captures/events tagged with an old epoch are canceled/dropped; secure reset
   clears retained document windows, selected browser tabs, navigation echo,
   prompt scans, and queued per-epoch state exactly as the C path does.
6. **Batch limits and timeouts.** Keep `DefaultBatchInFlight = 64`,
   `MaxBatchInFlight = 128`, per-call timeout default 1 s (or existing caller
   timeout), and context cancellation. Unanswered calls are reported as
   unanswered rather than silently treated as empty values.
7. **No reentrant dispatch.** Never synchronously invoke user/event callbacks
   while holding backend/tree locks or inside a D-Bus signal handler; queue to
   the owner goroutine instead.

### 4.5 Capture and retention

The pure-Go capture pipeline mirrors `origin/testing`'s behavior:

- Bounded iterative DFS (not recursive unbounded calls) from the capture root,
  preserving child order and deduplicating scheduled nodes/cycles
  (`admitNativeChild` semantics: first tree edge wins).
- Per-capture budgets: `maxTreeNodes = 30000`, context deadline, bounded text
  bytes/field sizes, bounded label recursion/hash traversals, bounded embedded
  text expansion, and provider-hung cooldown. Document captures publish a
  valid partial prefix on timeout (`partialTreeNodes` sets
  `ChildrenUnavailable`), while flat-review/document-text captures remain
  atomic. `DocumentSnapshot.Complete` honesty and background warm behavior from
  `docs/testing/document-projection.md` must continue.
- Incremental reuse: cache retained per-node state keyed by `ObjectID` plus
  provider generation, reusing clean snapshots and children across captures;
  dirty nodes refresh only needed fields. Reuse must respect:
  - `childrenTrimmed` (parent re-enumerates);
  - dead child detection in reused child lists via a second pass over the
    affected parents (`captureNativeTreeFresh`), invalidating parent snapshot
    and hypertext offsets;
  - `reviewOnly` showing/geometry refresh for review captures and document
    special cases (`internal frame` Chromium boundary refresh);
  - document vs review vs object capture modes: sound geometry only for the
    requested target where the current code restricts it; document metadata
    flags; text/attribute capture switches.
- Retained references are explicitly owned:
  - replace `map[ObjectID]*C.AtspiAccessible` with pure-Go references carrying
    bus/path/provider generation plus copied node data; release on
    invalidation, slot eviction, secure reset, and stop;
  - retain at most `maxStashedDocuments = 3` document slots (active plus
    LRU-stashed trees/text trees/sources), with reentrant safe release;
  - document line cache remains bounded (64 objects currently) and owned by
    the owner goroutine;
  - document page identity (`DocumentPage{Tab, URI digest}`) is stored on
    document trees, cleared when root changes/invalidates/retires, and
    recovered through selected-tab tracking bounded to 32 window entries and
    256 chrome nodes/250 ms search.
- Capture diagnostics (`capture_diagnostics.go`): preserve stage timings
  (`tree-setup`, `queue-wait`, `snapshot`, `cache-preparation`,
  `apply-properties`, `apply-children`, etc.) and opaque abort reasons without
  exposing private text. Add pure-Go stage hooks equivalent to C trace calls.

### 4.6 Event path and provider quirks

Event path structure:

1. **Subscription**: register event types from the existing `eventTypes` list
   exactly (including announcements and all state changes); keep
   registration/deregistration errors visible and shutdown-safe.
2. **Decode**: parse `AtspiEvent` struct (`type`, `detail1`, `detail2`,
   `any_data`, `source` `(so)` reference) and path/application context from
   signals; preserve protocol fields even when `any_data` is empty or a
   non-string variant.
3. **Filter/classification**:
   - foreground ownership and background filtering must stay cache-only where
     the C path is cache-only to avoid contacting unrelated providers; unknown
     metadata keeps the normal validation path;
   - preserve exceptions for global lifecycle events, announcements,
     notifications/notification daemons, GTK panel menus, attached menus,
     Steam overlay focus, embedded GTK applets, Wine virtual desktop
     publishers, autocomplete popups/tooltips, and focused menu items;
   - never infer ownership solely from `FOCUSED`/`SELECTED` state of a
     background control;
   - original provider bus name stays attached across embedded/plug
     hierarchies while window ownership resolves through the host.
4. **Target resolution and snapshot enrichment**: resolve selected descendants,
   normalizing window/menu/tab/table/combo/radio/editable/messaging events the
   same way; capture only bounded fields needed by the event; preserve live
   atomicity for text insertion/live regions and autocomplete handling.
5. **Tree invalidation and mirror updates**: apply invalidation before/as the
   event is delivered so subsequent review sees dirty state; update
   `MirrorState` via `recordMirrorEvent` and surface repair handling. In the
   M2 end state `MirrorState` is not a second 50k-node shadow tree: its node
   storage collapses into `AccessibleTree`, and only a thin bounded
   repair-intent queue/dedup helper remains if needed.
6. **Queueing**: stamp `Captured` time, enforce secure epoch, non-blocking
   public channel send with `overflow` increment, and retain existing event
   field/normalization behavior.

Provider quirks register (must be portable and tested):

- **Chromium**: `doDefault` only on labelled anchors (inert text
  otherwise); publishes `atomic=false` on ordinary descendants, so only
  `atomic=true` marks a live container; can detach a retained document from
  its frame parent chain while returning to a tab; can replace a sibling
  iframe document without invalidation of retained frame (refresh
  `internal frame` boundary); missing-object error text used for document
  retirement; AXText line-at-offset retries for invalid end-of-text; hidden
  fields/disabled-control caret behavior.
- **Gecko/Firefox**: paragraphs/named content can expose text with no
  accessible name/static children (bounded `DocumentTextDigest`, heading
  visible text); heading/link direct text; Gecko entry localization delay; tab
  selection events use `SelectionChanged`; large unnamed text leaves.
- **GTK**: TreeView may report LIST while retaining table cells/selection;
  list selection counts cells so row selection must use table selected rows;
  stdin-populated lists may have no selected row at focus (present row zero
  without changing actual selection); tree rows can be unnamed with label
  renderer cells (bounded recursive label lookup); menu windows can be separate
  from the X11 foreground app; panel menus attach through menu-bar ancestry;
  GTK sockets/plugs cross provider buses; GTK4 popover menu items point via
  relation; radio group labels; panel applet background exceptions.
- **Qt**: item views use TREE even for flat playlists and require Table
  interface for table policy; hidden columns remain in Table interface (use
  visibility/showing rules like Orca); editable combo's read-only line edit is
  TEXT with EDITABLE set but needs READ_ONLY direct-combo handling; Qt frame
  relationships; Qt control states.
- **Wine**: Wine provider can publish active frames under a different
  bus/publisher with the same X11 client; correlate by publisher/window
  identity and process environment; virtual desktop frames; avoid cross-bus
  rejection before publisher check.
- **LibreOffice**: document headers/labels/tables/sheet names/cell text bounds,
  formula truncation at `maxSnapshotFieldLength`, selection semantics,
  Writer/Calc metadata from `libreoffice*.go` and tests.
- **Audacious/GTK & Qt**: table container handling with selected row
  show state; Qt submenu without focus event accepts parent action.
- **Terminals/editors/browsers**: terminal role/caret text, editors retain
  native focus while paragraphs emit typing/caret/selection events; nearest
  focusable writable ancestor or editable document, never crossing
  document/password/read-only boundary; secure input suppresses text capture.
- **Notification/messaging/OCR/pointer**: web notifications, mumble/pidgin
  messaging, OCR geometry and pointer target capture contracts; preserve or
  explicitly scope them before C removal.

## 5. Living-spec invariant checklist

Use this as the gate for every milestone. Each item needs an automated test or
an explicitly recorded native acceptance check.

### Tree and identity

- [ ] `ObjectID` includes bus name + object path; same path on different buses
      never aliases (`TestAccessibleTreeSeparatesSamePathOnDifferentBuses`).
- [ ] Owned tree copies children; invalid/malformed/oversized trees rejected;
      `maxTreeNodes` and large browser document accepted
      (`TestAccessibleTree*` family).
- [ ] Generations: invalidation/reappearance creates a new generation; removed
     /invalidated references reject; references check ancestors.
- [ ] `Invalidate` detaches child and marks parent `childrenTrimmed`;
      `InvalidateChildren` sets invalid + trimmed; `nativeRefresh` clones dirty
      state; `MarkChildrenChanged` marks ancestors; `ChildrenSettled` reports
      structure clean.
- [ ] `Replace` preserves generations of surviving IDs, retains verified equal
      document views, clears `DocumentPage` on root change; atomic failure.
- [ ] Partial captures drop edges to missing nodes, set
      `ChildrenUnavailable`, expose `Complete=false` on document snapshot,
      and reject structural no-match on incomplete snapshots.
- [ ] `ErrDocumentRetired` wraps `ErrStaleObject` and is reported for defunct
      or conclusively missing document roots during capture/reference paths.
- [ ] Provider name-owner changes invalidate provider objects/trees; no stale
      node is reused across a provider generation.

### Document, projection, and caret

- [ ] Document views are immutable under concurrent replacement; only
      verified-identical documents retain cached views at the new revision;
      any field difference drops only the changed document view.
- [ ] Projection fields exclude hidden/password text, map offsets back to
      nodes, and never act as authority for live activation/caret/Braille.
- [ ] `ValidateDocumentRange` strict; `ValidateDocumentCaretRange` tolerates
      text/geometry/order only on endpoints and starting containers under the
      existing rules; `ValidateDocumentCaretRangeLive` is last-resort after a
      fresh capture is already dirty.
- [ ] Never cross an object with unknown/lost children (`childrenTrimmed &&
      len(children)==0`, crossed invalid children) during caret movement.
- [ ] Never cross a stale hypertext ancestor whose `TextChildren` are
      non-empty; report role/path in stale errors.
- [ ] `ValidateDocumentBranchOrder` checks count and adjacent sibling slots
      against provider, clears cache first, marks children changed on mismatch.
- [ ] Document page identity tracks selected browser tab + URI digest, bounded
      search (256 nodes/250 ms), max 32 remembered windows, cleared on secure
      reset/root retire; detached documents require selected owned tab.
- [ ] Disabled controls remain browse stops but do not set native caret or
      grab native focus; scroll whole object.
- [ ] Document capture retirement and page slots (`maxStashedDocuments=3`,
      LRU restore/evict, reentrant release) pass tests.
- [ ] Background warm/cooldown/retention contract in
      `docs/testing/document-projection.md` remains intact: one attempt per
      cooldown, 750 ms warm budget vs foreground budget, 15 s failure
      suppression, invalidation-counter gating, queued foreground wins.

### Capture and cache

- [ ] Cache preparation bounded ~100 ms with cancellable slices; handles
      `ATSPI_NO_CACHE` and older/newer AT-SPI layouts; never waits repeatedly
      for unsupported cache; dispatches shared + provider events and flushes
      deferred events before copying cache state.
- [ ] `GetItems` decoder accepts tuple/array wrappers and rejects malformed
      data without panicking; cache item field presence flags distinguish
      missing vs empty.
- [ ] Incremental capture reuses clean nodes, re-enumerates trimmed parents,
      retries stale parents once, refreshes Chromium `internal frame`, and
      respects review-only visibility refresh.
- [ ] Capture node/time/field budgets; partial prefix honesty; all-or-nothing
      review/document-text captures; document providers never leak references.
- [ ] Provider private bus/P2P routing and shared-bus fallback work; provider
      timeouts map to unanswered/dead-provider behavior; hung cooldown works.
- [ ] Sound geometry only captured where enabled; OCR/pointer coordinate
      transforms preserve existing geometry tests.

### Events and ordering

- [ ] All `eventTypes` register and deregister; sequential adapter restart and
      canceled start are leak-free and race-free.
- [ ] Event decode preserves type/detail/payload/source and non-string
      variants; canonicalization/sanitization preserves inserted/deleted text
      whitespace and payload rules.
- [ ] Background filter precedence and cache-only classification preserve
      global lifecycle, announcements, notifications, panels, Steam, embedded
      applets, Wine, popups, tooltips, menuitems; no foreground queries for
      unrelated providers.
- [ ] Deferred selection is single-pending, source-boundary flushed, idle
      flushed; ordering across focus/lifecycle events preserved.
- [ ] Secure epoch cancels queued captures/events, clears retained windows/tab
      maps/echo/prompt state, and blocks secure text capture.
- [ ] Event queue capacity 64 and overflow counter preserved; `Captured` time
      stamped; events never block D-Bus pump or hold locks during delivery.
- [ ] Concurrent captures/events/replacements/invalidations pass `-race` and
      do not install stale snapshots over newer invalidations.

### Snapshot fields and presentation

- [ ] All `Snapshot`/`TreeNode` fields copied, normalized, truncated, and
      redacted per existing tests; adding fields updates equality/retention
      tests (`TestSnapshotEqualCoversAllFields`).
- [ ] Roles/states/attributes/relations/value/table/text/document/geometry/
      action metadata match current snapshots for each fixture.
- [ ] Provider quirks in section 4.6 covered by unit and/or native tests.
- [ ] `Event.Captured` and existing diagnostics do not leak private text.

### Build and compatibility

- [ ] `internal/atspi` eventually has zero CgoFiles and no `atspi-2`,
      `gobject-2.0`, or GLib linkage; package tests pass without those
      packages installed.
- [ ] Existing `go test ./... -count=1`, `go test -tags brlapi ./... -count=1`,
      `go vet ./...`, and `golangci-lint run ./...` pass.
- [ ] Native test harnesses pass under the pure-Go backend with the same
      coverage as the legacy backend; recorded evidence distinguishes legacy
      vs pure-Go runs.
- [ ] `atspi.Version()`/runtime identity remains meaningful to
      `cmd/cthulhu` and version tests after libatspi removal (report backend
      protocol version or compatible AT-SPI version contract explicitly).

## 6. Backend selection and testing plan

### Selection

During migration the legacy backend stays available for differential testing,
but it is not a permanent user feature:

- **M1–M2:** new wire/cache/provider/capture files compile alongside legacy
  code where possible. Pure-Go operations are tested in isolation through
  `DBusCaller` fakes and a private provider fixture.
- **M3–M4:** duplicate implementations are selected at build time:
  - default build: existing libatspi backend (no user-visible change);
  - `-tags atspi_purego`: pure-Go backend, including all capture, document,
    and event paths;
  - tests and native harnesses run with `GOFLAGS=-tags=atspi_purego` (or an
    equivalent test-only constructor injection in `internal/app`) to prove
    parity without exposing a supported runtime switch.
- **M5:** make pure-Go the default and remove `internal/atspi` C/libatspi
  files and build tag. If a short-lived revert switch is needed for one
  release candidate, keep it internal/temporary and remove it before declaring
  the milestone complete.

No dual-backend live routing in a running adapter; no duplicate event
delivery or duplicate speech/Braille.

### Test tiers

1. **Pure unit tests (always run):**
   - Wire codecs against hand-built `[]any`/`dbus.Variant` payloads and error
     classification.
   - Cache state machine for `ATSPI_NO_CACHE`, old-layout expiry, modern
     pending/finished states, malformed items, cache signals.
   - Registry registration/deregistration and match-rule lifecycle with a
     fake registry `DBusCaller`.
   - Event selection/deferred-selection ordering under a fake clock/queue.
   - Tree/document invariant tests from local and `origin/testing`.
   - Foreground/background/secure filtering using fake snapshots/metadata.
2. **In-process/private-bus integration tests:**
   - Use a private `dbus-daemon` or godbus server fixture (pattern already in
     `internal/sessionbus/sessionbus_test.go`) to exercise real
     method/signal ordering, name-owner loss, cache signals, Registry calls,
     and private P2P application bus fallback. Keep these tests hermetic and
     skippable when `dbus-daemon` is unavailable, matching repository style.
   - Test concurrent capture + event invalidation + replacement with `-race`.
3. **Native AT-SPI harnesses (disposable session required):**
   - `tests/native_atspi.py` probes and full per-test cases.
   - `tests/native_browser.py` cases: `catalog`, `replaced-feed`, `tabs`,
     `document`, `tables`, `editing`, `selection`, `modes`, navigation/chat
     fixtures, plus any spec cases current in `origin/testing`.
   - `tests/native_firefox.py`, `tests/native_mozilla.py`,
     `tests/native_thunderbird.py`, `tests/native_libreoffice.py`,
     `tests/native_audacious.py`, `tests/native_qt_*`,
     `tests/native_gtk*`, `tests/native_ownership.py`,
     `tests/native_alert.py`, `tests/native_notifications.py`,
     `tests/native_messaging.py`, `tests/native_terminal.py`,
     `tests/native_pointer.py`, wine desktop fixture tests.
   - Lifecycle/race: `tests/native_test_session.py env
     CTHULHU_NATIVE_LIFECYCLE=1 go test -race ./internal/atspi -run
     '^TestNative(SequentialAdapterLifecycle|AdapterPendingCaptureShutdown|CanceledAdapterStart)'`.
   - Run the same suite against legacy and pure-Go tags; record both results
     and separately report automated, installed-binary, physical-input,
     audible-speech, and Braille checks.
4. **Benchmarks/performance:**
   - In-memory review benchmarks remain backend-independent; run before/after
     relevant changes using `docs/testing/benchmarks.md`
     (`BenchmarkDocumentSnapshot`, `BenchmarkDocumentHeadingNavigation`,
     `BenchmarkDocumentLineAssembly`, `BenchmarkDocumentCaretNavigation`,
     `BenchmarkDocumentWorkerHeadingNavigation`, `BenchmarkReadAllFirstBatch`,
     `BenchmarkNativeBrowserCatalogCapture`) and compare repeated samples with
     `benchstat`.
   - Cold native document capture: `CTHULHU_NATIVE_BROWSER_TESTS=catalog-benchmark
     python3 tests/native_browser.py`, repeated in fresh processes; compare
     parity, allocations, and timing; no automatic timing threshold.
   - Add representative pure-Go protocol/cache/capture benchmarks if the
     backend introduces a new bottleneck; construct fixtures outside timed
     loops and verify work actually happens.
5. **Build hygiene:**
   - `go vet ./...`, `golangci-lint run ./...`, and default/brlapi tests.
   - Before M5 completion: prove `go list -f '{{join .CgoFiles "\n"}}'
     ./internal/atspi` is empty and package tests run without AT-SPI/GLib
     development libraries.

## 7. Milestones

### M0 — Checkpoint and architecture spec (complete)

- Branch `go-atspi-backend` from `ce3e4c7a`.
- Checkpoint commit `64c9dce2` containing prior working-tree changes; no
  stray binaries/temp files.
- This document, left uncommitted for review.
- No `.go` files changed for M0 beyond the pre-existing checkpoint content.

**Exit gate:** reviewed/approved architecture; scope and quirks register
confirmed; no code work starts until review decisions are applied.

### M1 — Wire protocol, cache state machine, registry, and provider transport

**Files (new unless noted):**

- `internal/atspi/dbus_fetch.go` (extend only where compatible; keep existing
  exported behavior/tests)
- `internal/atspi/dbus_wire.go` — constants, D-Bus object/interface names,
  codecs for `ObjectReference`, cache tuples, states, roles, attributes,
  relations, extents, events, text selections/ranges, errors.
- `internal/atspi/dbus_cache.go` — `GetItems`, cache signals, cache state
  machine, `ATSPI_NO_CACHE`, old/new layout compatibility helpers.
- `internal/atspi/dbus_registry.go` — event registration/deregistration,
  match-rule management, signal subscription.
- `internal/atspi/dbus_provider.go` — provider map, private bus discovery/P2P,
  shared fallback, name-owner/generation tracking, bounded method helpers,
  interface capability cache.
- `internal/atspi/backend.go` — internal backend interface and selection seam
  (no behavior change to legacy default yet).
- Tests: `dbus_wire_test.go`, `dbus_cache_test.go`,
  `dbus_registry_test.go`, `dbus_provider_test.go`; keep
  `dbus_fetch_test.go`, `adapter_dbus_test.go`, `repair_test.go`, and
  `tests/test_atspi_cache_compat.py`.

**Acceptance tests/checks:**

- All existing tests unchanged:
  `go test ./internal/atspi -run '^(TestNormalizeBatchInFlight|TestBatchCall|TestDecodeCacheItems|TestDialP2P|TestBuildDBusCacheIndex|TestDBusCacheItem|TestPrefetchChildrenBatch|TestMirror)' -count=1`.
- New tests: `TestWire*` round trips/rejections; `TestCacheState*`
  covering `ATSPI_NO_CACHE`, old-layout expiry marker, modern pending/finished
  behavior, malformed/empty wrapper items, AddAccessible/RemoveAccessible
  application; `TestRegistry*` register/deregister and match rules;
  `TestProvider*` private bus fallback, owner change generation bump, timeout
  classification; hermetic private-bus integration with real D-Bus transport.
- `go test -race ./internal/atspi -run '^(TestWire|TestCache|TestRegistry|TestProvider)' -count=1`.
- No new dependency outside godbus/stdlib; no change to existing behavior.
- M1 lands directly without a build tag, with unit and hermetic D-Bus tests.
  The existing `scheduleBusCacheWarm` background warmer must be explicitly
  gated/retired once M2 wires cache preparation to the per-provider cache state
  machine, so the two paths never double-warm the same provider.

### M2 — Pure-Go snapshot, capture, tree, and document core

**Files:**

- `internal/atspi/snapshot_go.go` — pure-Go snapshot construction and provider
  metadata (Accessible/Component/Text/Table/Action/Value/Relation/Image/
  Application calls), label/state/attribute/geometry rules ported from
  `adapter_capture.c` and `adapter_snapshot_native.go`.
- `internal/atspi/capture_go.go` — iterative bounded tree walk,
  incremental cache reuse (`nativeTreeCache` equivalent), `childrenTrimmed`
  re-enumeration, stale-parent retry, partial prefix, review/document modes,
  capture diagnostics hooks.
- `internal/atspi/references_go.go` — document root discovery, retained
  provider references/lifetime, document slots, page identity, selected tab
  tracking.
- `internal/atspi/tree.go` — adopt `origin/testing` changes:
  `ErrDocumentRetired`, `childrenTrimmed`, `ChildrenSettled`,
  `DocumentPage` handling, invalidation/replace updates.
- `internal/atspi/document.go`, `document_error.go`, `document_view.go` —
  adopt `DocumentPage`, `ErrDocumentRetired` mapping,
  `ValidateDocumentCaretRangeLive`, unknown-children/hypertext guards.
- `internal/atspi/model.go` — add `DocumentTextDigest` (and any other spec
  snapshot fields required by M2 capture), update sanitization/equality tests.
- `internal/atspi/adapter.go` — integrate backend capture operations without
  changing legacy behavior; add pure-Go capture files behind `atspi_purego`
  where implementations collide.
- Tests: `capture_go_test.go`, `snapshot_go_test.go`,
  `document_go_test.go`, `references_go_test.go`, plus updates to
  `tree_test.go`, `document_view_test.go`, `document_test.go`,
  `model_test.go`.

**Acceptance tests/checks:**

- Local unit suite: `go test ./internal/atspi -count=1` and
  `go test -race ./internal/atspi -run '^(TestAccessibleTree|TestDocument|TestSnapshot|TestNavigation|TestValidate|TestCapture|TestReference)' -count=1`.
- Ported/required tests: tree removal re-enumeration
  (`TestAccessibleTreeRemovalMarksParentForReenumeration`), `ErrDocumentRetired`
  paths, `DocumentPage` retire/restore, `ValidateDocumentCaretRangeLive`,
  unknown-children/hypertext guards, stale-parent retry, partial prefix
  honesty, document slot eviction/reentrant release, disabled-control caret
  policy, Gecko digest capture, provider cache prep/flush.
- `go test -tags atspi_purego ./internal/atspi -count=1`.
- First native capture proof with pure-Go backend:
  `GOFLAGS=-tags=atspi_purego CTHULHU_NATIVE_BROWSER_TESTS=catalog python3 tests/native_browser.py`
  and `GOFLAGS=-tags=atspi_purego python3 tests/native_atspi.py` capture-only
  cases as applicable (full event cases land in M3).
- `go test ./internal/review -count=1` unchanged.

### M3 — Pure-Go events, event loop, foreground/secure lifecycle

**Files:**

- `internal/atspi/event_go.go` / `event_decode_go.go` / `event_dispatch_go.go`
  — pure signal decode, subscription lifecycle, normalization, target
  resolution, queueing, overflow, diagnostics, deferred selection.
- `internal/atspi/event_filter_go.go` — port
  `adapter_event_filter_native.go` plus `origin/testing` Wine/background/
  cache-only changes.
- `internal/atspi/lifecycle_go.go` — pure-Go adapter owner loop, timers,
  start/stop/cancel, connection/pump cleanup; replaces GLib main loop.
- `internal/atspi/adapter_event_callback_native.go`,
  `adapter_event_target_native.go`, `adapter_events.c`,
  `adapter_event_queue.c`, `adapter_lifecycle_native.go` — legacy paths
  isolated behind legacy build tag; shared semantics called from pure Go
  equivalents.
- `internal/atspi/adapter_secure_native.go`, `adapter_foreground_native.go`,
  `foreground.go`, `echo_focus.go`, `entry_name.go`, `live_regions*.go`,
  `webscripts_native.go` — split C access from semantic logic where needed;
  preserve Event.Captured and selected-tab bookkeeping.
- `internal/atspi/model.go` — add `Event.Captured` effective in pure and
  legacy paths; update tests.
- Tests: `event_go_test.go`, `event_filter_go_test.go`,
  `event_dispatch_go_test.go`, `lifecycle_go_test.go`; update
  `background_events_native_test.go`, `announcement*`,
  `adapter_tree_test.go` event/invalidation cases.

**Acceptance tests/checks:**

- `go test -tags atspi_purego ./internal/atspi -count=1` and
  `go test -race -tags atspi_purego ./internal/atspi -run '^(TestEvent|TestBackground|TestLifecycle|TestSecure|TestForeground|TestNativeSequential|TestNativeAdapterPending|TestNativeCanceled)' -count=1`.
- Lifecycle race proof (pure-Go tag):
  `GOFLAGS=-tags=atspi_purego python3 tests/native_test_session.py env CTHULHU_NATIVE_LIFECYCLE=1 go test -race ./internal/atspi -run '^TestNative(SequentialAdapterLifecycle|AdapterPendingCaptureShutdown|CanceledAdapterStart)' -count=1`.
- Native event proofs under private session: `tests/native_atspi.py`,
  `tests/native_alert.py`, `tests/native_notifications.py`,
  `tests/native_messaging.py`, `tests/native_browser.py` cases
  `catalog`, `replaced-feed`, `tabs`, `document`, `tables`, `editing`,
  `selection`, `modes`, plus `docs/testing/document-projection.md` warm tests.
- `go test ./internal/app ./internal/review -count=1` no behavioral
  regressions; `Overflow()` remains zero in deterministic tests.

### M4 — Provider quirks, document operations, actions/text/UI parity

**Files:**

- `internal/atspi/adapter_document_native.go` → pure-Go document operations
  (`document_ops_go.go`): context, position, activation, caret/unit reads,
  sound geometry, branch-order validation, disabled-control caret policy,
  page tracking.
- `internal/atspi/text_native.go`, `document_lines_native.go`,
  `document_hypertext_native.go`, `current_line_native.go`,
  `read_all_native.go` — replace C text/hypertext calls with provider methods;
  keep bounded expansions and error behavior.
- `internal/atspi/adapter_actions_native.go`,
  `character_attributes_native.go`, `review_table_native.go`,
  `adapter_menu_states_native.go`, `braille_native.go`,
  `mouse_review_native.go`, `adapter_window_switcher_native.go`,
  `speech_metadata_native.go`, `tentacle_item_native.go`,
  `text_input_native.go` — pure-Go interface calls; port action priority,
  component/table/selection/value/text attribute semantics.
- `internal/atspi/libreoffice*.go` native files, `adapter_ocr_native.go`,
  `adapter_pointer_native.go` (as present in spec),
  `wine_process_native.go`, `adapter_position.c` equivalents,
  `adapter_window_title.go` — provider quirk parity and coordinate transforms.
- Provider-specific fixture updates under `tests/` and new tests:
  `provider_quirks_go_test.go`, `document_ops_go_test.go`,
  `actions_go_test.go`, `text_go_test.go`, `table_go_test.go`;
  update existing `*_test.go` for spec cases.

**Acceptance tests/checks:**

- `go test -tags atspi_purego ./internal/atspi ./internal/review ./internal/app ./internal/presentation -count=1`.
- Full native provider matrix under pure-Go tag with disposable session:
  `tests/native_atspi.py`, `tests/native_browser.py` all spec cases,
  `tests/native_firefox.py`, `tests/native_mozilla.py`,
  `tests/native_thunderbird.py`, `tests/native_libreoffice.py`,
  `tests/native_audacious.py`, `tests/native_qt_controls.py`,
  `tests/native_qt_dialogs.py`, `tests/native_gtk*` probes/fixtures,
  `tests/native_ownership.py`, `tests/native_terminal.py`,
  `tests/native_pointer.py`, Wine desktop fixture tests.
- Specifically re-run `origin/testing` cases:
  `catalog` (all 4,805 objects + final heading + rename/insert/remove),
  `replaced-feed`, `tabs`, `document`, `tables`, `editing`, `selection`,
  `modes`; plus unit tests for disabled fields, detached document tabs,
  Wine publisher foreground, GTK table/row selection, Qt hidden columns,
  Chromium detached document/frame refresh, Gecko digest/heading labels,
  LibreOffice truncation.
- Record separate results for automated, installed-binary, physical-input,
  audible-speech, and Braille checks. Do not claim live acceptance from
  private fixture timing alone.

### M5 — Default switch, parity audit, benchmark sign-off, C removal

**Files:**

- Remove/retire C and libatspi files in `internal/atspi`: all `.c`/`.h` and
  `import "C"` Go files (including `adapter_capture.c`, `adapter_events.c`,
  `adapter_event_queue.c`, `adapter_*_native.go`, `version.go` libatspi
  binding) once pure-Go replacements cover them.
- `internal/atspi/version.go` — report backend/protocol version via a
  documented compatibility contract; update `cmd/cthulhu/main_test.go` and
  version/runtime identity tests as required.
- Build/package metadata and docs that reference `atspi-2`/libatspi for
  `internal/atspi` (e.g. README, packaging docs, `AGENTS.md` commands if they
  state the dependency) updated only where actually stale; preserve
  `brlapi`/`duckdb` cgo contracts and other package dependencies.
- Remove temporary `atspi_purego` duplication/tags; leave one backend.
- Clean up dead C helpers/constants/files and ensure license headers remain.

**Acceptance tests/checks:**

- Pure-Go build proof:
  - `go list -f '{{join .CgoFiles "\n"}}' ./internal/atspi` prints nothing;
  - no AT-SPI/GLib `pkg-config`/headers/includes in `internal/atspi`; package
    tests pass with those development libraries hidden/unavailable;
  - `go test ./internal/atspi -count=1`, `go test -race ./internal/atspi
    -count=1`, `go vet ./...`, `golangci-lint run ./...`, and
    `go test -tags brlapi ./... -count=1` pass.
- Full native matrix from M4 passes on the default pure-Go build with zero
  legacy-only skips; `tests/test_atspi_cache_compat.py` is replaced/removed
  along with C and its Go equivalents remain green.
- Benchmark record in the milestone/report:
  - run relevant benchmarks before/after using repeated runs and `benchstat`:
    `BenchmarkDocumentSnapshot`, `BenchmarkDocumentHeadingNavigation`,
    `BenchmarkDocumentLineAssembly`, `BenchmarkDocumentCaretNavigation`,
    `BenchmarkDocumentWorkerHeadingNavigation`, `BenchmarkReadAllFirstBatch`,
    `BenchmarkNativeBrowserCatalogCapture`;
  - `CTHULHU_NATIVE_BROWSER_TESTS=catalog-benchmark python3 tests/native_browser.py`
    in fresh processes, repeated; compare cold capture time/allocation
    workload with legacy and investigate regressions;
  - no automatic timing gate; record environment, revisions, Go version,
    commands, and caveats (including that Go allocation numbers exclude native
    C allocations).
- Manual acceptance plan documented for human reviewer: installed binary on
  real large page, line/heading navigation both directions, content updates,
  tab switching, address bar return, foreground/background events, secure
  input, speech and physical Braille; active diagnostic logs preserved until
  replacement authorized.

## 8. Review decisions requested

Before M1 implementation, a senior reviewer should confirm:

1. The four-layer file split and build-tag migration path (`atspi_purego`
   opt-in, pure-Go default at M5, no permanent dual backend).
2. Scope of local adoption of `origin/testing` deltas in M2–M4 (especially
   document page identity, branch-order validation, pointer/OCR spec features
   that may be out of scope if not present on this branch).
3. Acceptance policy for provider-quirk tests that can only run with installed
   browsers/desktops, and which native harnesses are mandatory for M5.
4. Version/identity reporting contract for `atspi.Version()` after libatspi is
   removed.
5. Whether M1 should land behind a disabled build tag initially or merge
   wire/cache/provider layers immediately with tests.

### Recorded decisions

1. **Approved:** the four-layer split and build-tag migration path
   (`atspi_purego` opt-in during M3–M4, pure-Go default at M5, no permanent
   dual backend). `MirrorState` must not become a second 50k-node shadow tree;
   M2 collapses its node storage into `AccessibleTree`, retaining only a thin
   bounded repair-intent queue/dedup helper if needed.
2. **Approved:** adopt the core `origin/testing` tree/document/event invariants
   (`ErrDocumentRetired`, `childrenTrimmed`/`ChildrenSettled`, `DocumentPage`,
   `ValidateDocumentCaretRangeLive`, unknown-children/hypertext guards,
   `DocumentTextDigest`, `Event.Captured`, `ValidateDocumentBranchOrder`,
   disabled-control caret policy, Wine publisher exemption, bounded selected-tab
   tracking, cache-only background classification) in M2–M4. Pointer target
   capture (`adapter_pointer_native.go`/`native_pointer.py`) is deferred
   post-M4 rather than removed with the C backend.
3. **Approved:** M5 mandatory automated gates are `tests/native_atspi.py`,
   all spec cases in `tests/native_browser.py`, `tests/native_firefox.py`,
   `tests/native_ownership.py`, the lifecycle `-race` tests
   (`TestNativeSequentialAdapterLifecycle`,
   `TestNativeAdapterPendingCaptureShutdown`,
   `TestNativeCanceledAdapterStart`), and the catalog-benchmark parity record
   (`CTHULHU_NATIVE_BROWSER_TESTS=catalog-benchmark
   python3 tests/native_browser.py`). Physical input, audible speech, and
   physical Braille remain manual acceptance checks documented for the reviewer.
4. **Approved:** after libatspi removal, `atspi.Version()` reports the queried
   AT-SPI registry/protocol version from the pure-Go backend, with a documented
   fallback when the registry/protocol version cannot be queried.
5. **Approved:** M1 lands directly without a build tag with pure unit tests and
   hermetic private D-Bus tests. `scheduleBusCacheWarm` must be explicitly
   gated/retired once M2 wires cache preparation to the provider cache state
   machine to avoid double-warming.

## 9. References

- Local baseline: `internal/atspi/dbus_fetch.go`, `adapter_dbus.go`,
  `adapter_mirror.go`, `repair.go`, `tree.go`, `document_view.go`,
  `document.go`, `model.go`, `adapter.go`,
  `docs/testing/document-projection.md`.
- `origin/testing` spec files: `internal/atspi/adapter_cache.c`,
  `adapter_cache_native.go`, `adapter_tree_native.go`,
  `adapter_references_native.go`, `adapter_document_native.go`,
  `document_view.go`, `document.go`, `tree.go`, `model.go`,
  `tests/test_atspi_cache_compat.py`, `docs/testing/benchmarks.md`,
  `docs/testing/atspi-lifecycle.md`, and native harness sources under
  `tests/`.
- Protocol references: AT-SPI D-Bus interfaces exposed by at-spi2-core and
  documented in `/usr/share/doc/libatspi/`, `Atspi-2.0.gir`, and
  `atspi-constants.h`; verified at-spi2-core 2.62.2 registry signatures on
  `/org/a11y/atspi/registry` are
  `RegisterEvent(event s, properties as, app_bus_name s)` (signature `sass`),
  `DeregisterEvent(event s, app_bus_name s)` (signature `ss`),
  `GetRegisteredEvents() -> a(ss)`, and
  `EventListenerRegistered(bus s, event s, properties as)` /
  `EventListenerDeregistered(bus s, event s)` signals with property `version u`.
  Legacy single-argument `RegisterEvent(event s)`/`DeregisterEvent(event s)`
  peers are handled by the documented fallback. Cache
  `GetItems() -> a((so)(so)(so)iiassusau)`, `AddAccessible(((so)(so)(so)iiassusau))`,
  `RemoveAccessible((so))`, `Ready`, and property `version u` live on
  `/org/a11y/atspi/cache`.
- Local testing docs: `docs/testing/benchmarks.md`,
  `docs/testing/background-events.md`, `docs/testing/wine-browser-foreground.md`,
  `docs/testing/qt-control-states.md`, `docs/testing/audacious.md`,
  `docs/testing/mozilla-reading.md`, `docs/testing/document-projection.md`.
