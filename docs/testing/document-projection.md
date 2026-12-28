# Document projection and indexed structural navigation

Phase 1 of adopting the useful part of Linda/NVDA's browse-mode design:
a flat, read-oriented projection of a document snapshot, plus cached
structural-match indexes — without replacing Cthulhu's snapshot/cursor
model, its recovery machinery, or its validation-against-the-live-tree
discipline.

## Design

- `DocumentSnapshot.Projection()` (`internal/atspi/document_projection.go`)
  builds, once per shared immutable snapshot, a flat text of the
  text-bearing nodes in tree order joined by newline separators, with
  rune offsets mapping back to node indices/references. Hidden nodes and
  password text contribute no field. Field text is `Snapshot.Text`
  (speech-normalized). The projection is a cache over the snapshot, never
  an authority: activation, native caret placement, and Braille routing
  still resolve and validate through the live tree.
- `DocumentCursor.documentTargetIndices` caches, per shared snapshot
  identity (`SameContent`), the non-hidden node indices matching each
  structural target/level. `DocumentCursor.Move` binary-searches that
  index instead of scanning node by node.
- Freshness is preserved exactly. The former scan validated every
  traversed node before skipping it, and the indexed search still does:
  crossed ranges validate in bulk (child order required, as the former
  per-step pairs did), wrapped portions validate node-by-node without
  that requirement, and a no-match search still validates the whole
  document before reporting no movement. A dirty traversed node still
  returns the stale error the worker recaptures on.
- Range validation gained a revision fast path: when the snapshot's
  shared data was validated (by `DocumentView`) or built from entirely
  clean entries at the current tree revision, validation is O(1). Every
  entry write/invalidation site advances `tree.revision` (audited), and
  `DocumentView`'s cache already relied on the same invariant. Snapshots
  built by `navigationDocumentLocked` now record that fact when every
  entry they copied was clean.

Not in this phase: serving Read All from the projection (Read All
intentionally walks live lines with ancestor enrichment).

## Phase 4: partial capture prefixes for huge documents

A whole-document capture that timed out used to discard everything, so
the first keypress on a huge page paid (or failed) the full walk. Now
`captureNativeTree`, on context expiry during a document-semantics
capture, publishes the accumulated prefix instead of an error:
`partialTreeNodes` drops child edges to nodes never reached and marks
their parents `ChildrenUnavailable`, yielding a valid rooted tree.
Retained native sources cover exactly the captured prefix, and the
next capture's existing dirty-node cache (`nativeRefresh`) reuses it,
so repeated background warms extend the prefix until the document
completes. Flat-review and document-text captures stay atomic.

Honesty plumbing:

- `DocumentSnapshot.Complete` is false when any subtree node arrived
  with an unavailable child list; it is stored on the shared document
  data and preserved by retention and by `Document()` copies.
- Structural `Move` still navigates matches inside the prefix, but a
  miss on an incomplete snapshot returns `ErrIncompleteTree` (the
  worker's recapture signal) instead of a genuine no-move — absence in
  a prefix proves nothing.
- Element lists refuse incomplete snapshots outright rather than
  presenting a prefix as the document.
- `SyncFocus` beyond the prefix fails with the existing
  not-found/stale errors, which already route to recapture.

Known limit: the walk is depth-first from the document root, so on a
huge page the useful prefix is the beginning of the document; a focus
near the end may need a few warm cycles (each reuses the cached prefix)
before its neighborhood is captured.

## Phase 3: background refresh of the active document

Focus/tab/load events already warmed the focused document
(`WarmDocument`), but nothing refreshed it while focus stayed put and
the page churned — the next keypress paid the recapture. The review
worker's run loop now ticks (250 ms) and, only when idle, re-warms the
active document if the capturer's invalidation counter
(`Adapter.TreeInvalidations`, via the optional `invalidationCounter`
interface) moved since the last successful warm. Guards, all on the run
goroutine so background work can never race foreground requests:

- only the focus a successful warm already synced is eligible;
- at most one attempt per 2 s cooldown, with a 750 ms capture budget
  (vs the focus warm's 3 s) and a forced capture, not just a trial sync;
- a failed warm suppresses attempts for 15 s;
- epoch resets retire eligibility, and queued foreground requests
  always win (the tick does nothing while requests are pending).

With Phase 2 retention, a background recapture that finds the document
unchanged costs no downstream rebuild; when it did change, the next
keypress reuses the fresh view instead of paying capture latency.
Tuning lives in `backgroundRefreshInterval`/`backgroundWarmCooldown`/
`backgroundWarmBudget` (set before `Start`).

## Phase 2: retention across recapture, label cache

Provider-level recapture was already incremental (`captureNativeTree`
reuses clean cached nodes); the waste was Go-side: `Replace` discarded
*every* cached document view unconditionally, so a recapture triggered
by churn elsewhere (chrome, another document, a notification) forced
rebuilding indices, rows, the projection, and cursor target indexes for
documents that had not changed.

- `Replace` now retains a document view whose subtree is verified
  node-for-node identical in the new tree (identity, generation,
  snapshot, geometry, text, children, hidden and parent-editable
  derivation). Retention is per document: an unchanged document keeps
  its identity (`SameContent`) and its validated fast path at the new
  revision, so Phase 1 caches survive; any difference drops only that
  view. This changes the documented contract ("shares data until
  Replace") and the test that asserted universal retirement; the only
  `SameContent` consumers (caret ranges, target indexes) are correct
  under retention because the data is verified identical.
- The equality check is hand-written (`snapshotEqual`,
  `visibleTextEqual`) because `reflect.DeepEqual` measured slower than
  the rebuild it avoided. `TestSnapshotEqualCoversAllFields` fails if a
  `Snapshot`/`VisibleText` field is added without updating the equality
  — retention fails safe (drop the view), never stale. Pointer/map
  fields fall back to `DeepEqual` for just that field.
- Element-list labels (a pure function of one snapshot, previously
  rebuilt in reverse order on every list open) are cached on the worker
  against snapshot identity in `documentLabels`. Retention means the
  cache also survives identical recaptures.

Measured recapture cycles (`BenchmarkReplaceDocumentRecapture`,
`BenchmarkDocumentReplaceThenMove`; changed = one node differs, which
approximates pre-retention cost plus the equality walk), 10,000
children: unchanged 21.0 ms / 20.8 MB allocs vs changed 25.0 ms /
33.7 MB. The cycle remains dominated by `validateTree` and, live, by
the native provider walk; retention's larger effect is downstream —
projection, target indexes, labels, and range validation stay warm
across no-op recaptures instead of rebuilding on the next keypress.

## Automated checks

- `go test ./internal/atspi/ -run TestDocumentProjection` — field
  offsets, separator and end-of-text attribution, hidden/password
  exclusion, shared vs copied snapshots, empty projection.
- `go test ./internal/review/ -run TestDocumentMoveSparseTargetAndWrap|TestDocumentMoveDirtyTraversedNodeErrors|TestDocumentMoveIgnoresDirtyNodeOutsideRange|TestDocumentTargetIndicesRebuiltForNewSnapshot|TestDocumentListLabelsCachedPerSnapshot`
  — sparse forward/backward/wrap/no-match moves, dirty traversed node
  errors, dirty node beyond the match does not block, index rebuild
  after `Replace` supersedes the snapshot identity, and label-cache
  survival/invalidation.
- `go test ./internal/review/ -run TestBackgroundWarm` — refresh only
  after the invalidation counter moves, never without a counter
  capturer, never after focus leaves the document, and failure backoff.
  Deterministic repetition: `-count=5` passes.
- `go test ./internal/atspi/ -run TestPartialTreeNodes|TestDocumentSnapshotCompleteFlag`
  and `go test ./internal/review/ -run TestDocumentMoveOnIncompleteSnapshot|TestDocumentListRejectsIncompleteSnapshot`
  — prefix truncation/validation, the `Complete` flag on build and
  cached paths, in-prefix moves, recapture-on-miss, and list refusal.
  The native partial-return paths in `captureNativeTree` themselves
  need the native rig (below).
- `go test ./internal/atspi/ -run TestReplaceRetainsOnlyUnchangedDocumentViews|TestSnapshotEqual`
  — retention across unrelated/identical changes, retirement on changed,
  added, or removed nodes; equality field-coverage guard and mutation
  spot-checks. `TestNavigationDocumentRejectsRetiredViewsAndCanceledMoves`
  now asserts the new contract (identical retains, changed retires).
- `go test ./...`, `go vet ./...`, race runs for `internal/atspi` and
  `internal/review`, and the parity-ledger validation all pass.

Benchmarks (`BenchmarkDocumentSparseNavigation`, two moves crossing the
filler range; `BenchmarkDocumentHeadingNavigation` unchanged in
character because headings are dense):

| Fillers | Before | After |
| --- | --- | --- |
| 100 | 84.7 µs | 8.3 µs |
| 1,000 | 820.9 µs | 9.2 µs |
| 10,000 | 10,057 µs | 44.3 µs |

Run with:
`go test ./internal/review/ -run '^$' -bench BenchmarkDocumentSparseNavigation -benchtime 30x`.

## Live acceptance pending

The native browser rig (`tests/native_browser.py`) was run against
Brave under Xvfb for Phases 1–4. Passing: dynamic, document, ticking,
replacement, generatedlinks, tooltips, menu, lists, modes, editing,
selection, tabs, tables, pointer, fragments, linkedheadings,
namedlinks, text-errors, find, disclosure, actions, article, emoji,
structural-focus, disabled-fields, live-atomic, nested-document,
reveal, flat-chrome, progress, live, editor, web-widgets, and
late-editable. Failing identically on a clean checkout of the base
commit (pre-existing environment/fixture issues, not this change):
positions, link-sounds, replaced-feed, and browser. focus-routing and
keys need python3-Xlib, which was not installed.

One real regression was found and fixed by the rig: with the fast
validation path, the Braille-route visual-line assembly read fragment
bounds immediately after native caret placement and could see
transient invalid bounds, dropping the assembled line. The assembly in
`routeDocumentBraille` now retries its read-only collection within the
same 100 ms budget (never repeating caret placement).

Still pending before release: the listening checks in
[browser navigation](browser-release-review.md) with a physical
keyboard and Braille display, plus for Phase 4 a page large enough
that capture exceeds the warm budget (tens of thousands of accessible
nodes): early headings should navigate before the capture completes, a
target beyond the prefix should recapture rather than report absence,
and element lists should refuse until the document is complete.
