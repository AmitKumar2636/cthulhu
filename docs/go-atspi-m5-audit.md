# Pure-Go AT-SPI Backend — M5 Cutover Surface Audit

- **Branch / HEAD audited:** `go-atspi-backend` @ `d9b2000c`
- **Scope:** Every exported `internal/atspi` symbol and `*Adapter` method consumed outside `internal/atspi` (including optional interface type assertions in `internal/app` and `internal/review`), plus reverse dependencies from pure-Go files back into CGO-bearing files.
- **Status taxonomy:**
  - **Pure-Go ready** — No CGO; already defined in a pure-Go file or implemented directly on `*GoAdapter`.
  - **Gap / wrapper needed on `GoAdapter`** — Pure-Go logic or backing client already exists in `internal/atspi`, but the symbol must be relocated out of a CGO-bearing file, moved from `*Adapter` to `*GoAdapter`, or wrapped on `*GoAdapter`.
  - **Still CGO-only** — No complete pure-Go implementation exists yet; exact `*_native.go` / `*.c` source file is named.

## Executive Summary

| Surface category | Total | Pure-Go ready | Gap / wrapper needed on `GoAdapter` | Still CGO-only |
| --- | ---: | ---: | ---: | ---: |
| Top-level `atspi.*` symbols (production) | 86 | 51 | 34 | 1 |
| Top-level `atspi.*` symbols (test-only) | 11 | 10 | 0 | 1 |
| External `*Adapter` methods (interfaces + assertions) | 39 | 9 | 24 | 6 |
| **Combined external surface** | **136** | **70** | **58** | **8** |

**External packages importing `internal/atspi` (6):**
`cmd/cthulhu`, `internal/app`, `internal/presentation`, `internal/remote`, `internal/review`, `internal/wine`.

**Packages checked with zero `internal/atspi` imports:**
`internal/braille`, `internal/ocr`, `internal/ocrcapture`, `internal/preferences`.
*(Note: `internal/preferences/applications.go:8` independently carries `#cgo pkg-config: atspi-2`; handle separately from `internal/atspi` M5 removal.)*

**Build-tag snapshot:**
`internal/atspi` currently has **56** pure-Go non-test `.go` files, **37** `import "C"` non-test `.go` files, and **7** `.c`/`.h` files (`adapter_capture.c`, `adapter_events.c`, `adapter_event_queue.c`, `adapter_menu_states.c`, `adapter_native.h`, `adapter_position.c`, `adapter_text_boundary.c`). None of the 37 CGO files carry `//go:build !atspi_purego` yet, so `go list -tags atspi_purego -f '{{join .CgoFiles "\n"}}' ./internal/atspi` still reports **37** CgoFiles.

**Unused `*Adapter` methods (10 of 49 have zero external callers):**
`BatchFetchDBus`, `ClearMirrorRepairFailure`, `DBusCacheItem`, `DialAppP2P`, `FetchBusCache`, `PendingMirrorRepairs`, `PrefetchChildrenBatch`, `RecordMirrorRepairFailure`, `SeedMirrorFromTree`, `WarmMirrorFromBus`.

---

## 1. External Top-Level `atspi.*` Usage by Caller Package

### `cmd/cthulhu`

| Symbol | Kind | Usage | Current definition | Status | Notes |
| --- | --- | --- | --- | --- | --- |
| `atspi.Version` | func | prod (`main.go:101,142,233`), test (`main_test.go:38`) | `version.go:28` (CGO) | Gap / wrapper needed on `GoAdapter` | Calls `C.atspi_get_version`. Pure-Go `GoAdapter.ProtocolVersion(ctx)` exists (`lifecycle_go.go:1091`), falling back to `GoBackendVersionFallback` (`"go-atspi/2.0"`). Needs a pure-Go package-level `Version()` contract for CLI/version flags before a live adapter starts. |

### `internal/app` (66 prod files, 122 test files)

#### Production symbols (62)

| Symbol | Kind | Current definition | Status | Notes |
| --- | --- | --- | --- | --- |
| `AccessibleTree` | type | `tree.go` | Pure-Go ready | |
| `DocumentContent` | type | `document_line.go` | Pure-Go ready | |
| `DocumentContext` | type | `document.go` | Pure-Go ready | |
| `DocumentLine` | type | `document_line.go` | Pure-Go ready | |
| `ErrNotInDocument` | var | `document.go` | Pure-Go ready | |
| `ErrOCRGeometry` | var | `ocr_geometry.go` | Pure-Go ready | |
| `ErrObjectNotFound` | var | `tree.go` | Pure-Go ready | |
| `ErrProviderHung` | var | `document.go` | Pure-Go ready | |
| `ErrStaleObject` | var | `tree.go` | Pure-Go ready | |
| `Event` | type | `model.go` | Pure-Go ready | |
| `ForegroundState` | type | `foreground.go` | Pure-Go ready | |
| `ForegroundTitle` | type | `adapter_window_title.go` | Pure-Go ready | |
| `IsEchoEditField` | func | `echo_focus.go` | Pure-Go ready | Pure-Go helper; only method `EditFieldFocused` is on `*Adapter`. |
| `IsLibreOfficeProcess` | func | `libreoffice.go` | Pure-Go ready | |
| `IsWebDocumentRole` | func | `document.go` | Pure-Go ready | |
| `IsWindowSwitcherSelection` | func | `window_switcher.go` | Pure-Go ready | |
| `LibreOfficeCell` | type | `libreoffice.go` | Pure-Go ready | |
| `LibreOfficeSelection` | type | `libreoffice.go` | Pure-Go ready | |
| `NewObjectID` | func | `model.go` | Pure-Go ready | |
| `OCRGeometry` | type | `ocr_geometry.go` | Pure-Go ready | |
| `ObjectID` | type | `model.go` | Pure-Go ready | |
| `Rectangle` | type | `geometry.go` | Pure-Go ready | |
| `Snapshot` | type | `model.go` | Pure-Go ready | |
| `TextAttributeRun` | type | `model.go` | Pure-Go ready | |
| `TextAttributesGrammarError` | func | `text_attributes.go` | Pure-Go ready | |
| `TextAttributesMisspelled` | func | `text_attributes.go` | Pure-Go ready | |
| `TextErrorsInRange` | func | `text_attributes.go` | Pure-Go ready | |
| `AccessibleAction` | type | `adapter_actions_native.go:17` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `ActionSet` | type | `adapter_actions_native.go:23` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `ActionTarget` | type | `adapter_actions_native.go:18` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `BrailleRoute` | type | `braille_native.go:21` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `CharacterAttributes` | type | `character_attributes_native.go:19` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `PointReview` | type | `adapter.go:265` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `TransferItem` | type | `tentacle_item_native.go:19` | Gap / wrapper needed on `GoAdapter` | Plain Go struct living in CGO file; move to pure-Go file. |
| `Version` | func | `version.go:28` | Gap / wrapper needed on `GoAdapter` | Used in `runtime_commands.go:282`; see `cmd/cthulhu` note. |
| `AccessibleNameEvent` | const | `adapter.go:56` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `AccessibleValueEvent` | const | `adapter.go:55` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `ActiveDescendantEvent` | const | `adapter.go:57` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `AnnouncementEvent` | const | `adapter.go:73` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `BusyStateEvent` | const | `adapter.go:72` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `CaretEvent` | const | `adapter.go:49` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `ChildrenAddedEvent` | const | `adapter.go:61` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `DefunctStateEvent` | const | `adapter.go:63` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `DocumentLoadCompleteEvent` | const | `adapter.go:70` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `DocumentLoadStoppedEvent` | const | `adapter.go:71` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `DocumentReloadEvent` | const | `adapter.go:69` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `FocusEvent` | const | `adapter.go:43` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `FocusedStateEvent` | const | `adapter.go:44` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `MouseButtonEvent` | const | `adapter.go:50` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `SelectedStateEvent` | const | `adapter.go:59` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `SelectionChangedEvent` | const | `adapter.go:58` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `ShowingStateEvent` | const | `adapter.go:66` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `TextAttributesChangedEvent` | const | `adapter.go:68` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `TextDeletedEvent` | const | `adapter.go:53` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `TextInsertedEvent` | const | `adapter.go:52` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `TextSelectionChangedEvent` | const | `adapter.go:51` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `ValueChangedEvent` | const | `adapter.go:54` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `WindowActivatedEvent` | const | `adapter.go:45` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `WindowCreateEvent` | const | `adapter.go:48` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `WindowDeactivatedEvent` | const | `adapter.go:46` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `WindowDestroyedEvent` | const | `adapter.go:47` | Gap / wrapper needed on `GoAdapter` | Plain string const in CGO file; extract to `event_types.go`. |
| `New` | func | `adapter.go:302` (CGO) | Still CGO-only | Single prod call site at `internal/app/app.go:183` (also calls `SetCaptureLogger`). Switch to `NewBackend(DefaultBackendSelection())` / `NewGoAdapter`. |

#### Additional test-only symbols in `internal/app`

Pure-Go ready: `DocumentCaretCharacter`, `DocumentCaretLine`, `DocumentCaretText`, `DocumentCaretUnit`, `DocumentCaretWord`, `ErrStaleSnapshot`, `Geometry`, `LibreOfficeContext`, `NewAccessibleTree`, `NewEvent`, `NewEventWithPayload`, `NewManagedDescendantEvent`, `NewSnapshot`, `NewSnapshotWithCaretCharacter`, `ObjectReference`, `SoundGeometry`, `TextRange`, `TreeNode`, `VisibleText`.
Still CGO-only: `Adapter` (4 test refs in `internal/app`), `New` (39 call sites across 36 `internal/app/*_test.go` files).

*(Note: In `internal/app`, 36 `*_test.go` files call `atspi.New()`. Also, 5 additional event constants in `adapter.go` — `BoundsChangedEvent`, `ChildrenChangedEvent`, `ChildrenRemovedEvent`, `TextBoundsChangedEvent`, `VisibleStateEvent` — are unreferenced externally but should move with the other 26 into `event_types.go`, for 31 total.)*

### `internal/presentation` (10 prod files, 15 test files)

| Symbol | Kind | Current definition | Status |
| --- | --- | --- | --- |
| `DocumentContent` | type | `document_line.go` | Pure-Go ready |
| `DocumentLine` | type | `document_line.go` | Pure-Go ready |
| `Event` | type | `model.go` | Pure-Go ready |
| `IsEchoEditField` | func | `echo_focus.go` | Pure-Go ready |
| `IsLibreOfficeProcess` | func | `libreoffice.go` | Pure-Go ready |
| `IsWebDocumentRole` | func | `document.go` | Pure-Go ready |
| `LibreOfficeCell` | type | `libreoffice.go` | Pure-Go ready |
| `LibreOfficeSelection` | type | `libreoffice.go` | Pure-Go ready |
| `ObjectID` | type | `model.go` | Pure-Go ready |
| `Snapshot` | type | `model.go` | Pure-Go ready |
| `AccessibleValueEvent` | const | `adapter.go:55` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `CaretEvent` | const | `adapter.go:49` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `DocumentLoadCompleteEvent` | const | `adapter.go:70` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `TextAttributesChangedEvent` | const | `adapter.go:68` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `TextDeletedEvent` | const | `adapter.go:53` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `TextInsertedEvent` | const | `adapter.go:52` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `ValueChangedEvent` | const | `adapter.go:54` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |
| `WindowActivatedEvent` | const | `adapter.go:45` | Gap / wrapper needed on `GoAdapter` (move to `event_types.go`) |

Test-only additions: `ActiveDescendantEvent`, `FocusEvent`, `FocusedStateEvent`, `SelectionChangedEvent` (event consts in `adapter.go`), `New` (`text_label_native_test.go:26`), plus pure-Go types/helpers (`LibreOfficeContext`, `NewEvent`, `NewEventWithPayload`, `NewSnapshot`, `NewSnapshotWithCaretCharacter`, `Rectangle`, `SoundGeometry`).

### `internal/remote` (1 prod file, 1 test file)

| Symbol | Kind | Current definition | Status |
| --- | --- | --- | --- |
| `Rectangle` | type | `geometry.go` | Pure-Go ready |

### `internal/review` (31 prod files, 41 test files)

| Symbol | Kind | Current definition | Status |
| --- | --- | --- | --- |
| `AccessibleTree` | type | `tree.go` | Pure-Go ready |
| `DocumentCaretBrailleLine` | const | `document_caret.go` | Pure-Go ready |
| `DocumentCaretCharacter` | const | `document_caret.go` | Pure-Go ready |
| `DocumentCaretLine` | const | `document_caret.go` | Pure-Go ready |
| `DocumentCaretLineRemainder` | const | `document_caret.go` | Pure-Go ready |
| `DocumentCaretText` | type | `document_caret.go` | Pure-Go ready |
| `DocumentCaretUnit` | type | `document_caret.go` | Pure-Go ready |
| `DocumentCaretWord` | const | `document_caret.go` | Pure-Go ready |
| `DocumentContent` | type | `document_line.go` | Pure-Go ready |
| `DocumentContext` | type | `document.go` | Pure-Go ready |
| `DocumentLine` | type | `document_line.go` | Pure-Go ready |
| `DocumentNode` | type | `document.go` | Pure-Go ready |
| `DocumentSnapshot` | type | `document.go` | Pure-Go ready |
| `EmbeddedChildInfo` | type | `chromium.go` | Pure-Go ready |
| `ErrDeadObject` | var | `tree.go` | Pure-Go ready |
| `ErrIncompleteTree` | var | `tree.go` | Pure-Go ready |
| `ErrNoDocumentCaret` | var | `document_line.go` | Pure-Go ready |
| `ErrNotInDocument` | var | `document.go` | Pure-Go ready |
| `ErrObjectNotFound` | var | `tree.go` | Pure-Go ready |
| `ErrProviderHung` | var | `document.go` | Pure-Go ready |
| `ErrStaleGeometry` | var | `tree.go` | Pure-Go ready |
| `ErrStaleObject` | var | `tree.go` | Pure-Go ready |
| `ErrStaleSnapshot` | var | `tree.go` | Pure-Go ready |
| `ErrStaleText` | var | `text.go` | Pure-Go ready |
| `IsChromiumTextLeaf` | func | `chromium.go` | Pure-Go ready |
| `IsWebDocumentRole` | func | `document.go` | Pure-Go ready |
| `ObjectID` | type | `model.go` | Pure-Go ready |
| `ObjectReference` | type | `tree.go` | Pure-Go ready |
| `Rectangle` | type | `geometry.go` | Pure-Go ready |
| `Snapshot` | type | `model.go` | Pure-Go ready |
| `SoundGeometry` | type | `model.go` | Pure-Go ready |
| `TreeNode` | type | `tree.go` | Pure-Go ready |
| `BrailleRoute` | type | `braille_native.go:21` | Gap / wrapper needed on `GoAdapter` (move struct to pure-Go file) |

Test-only additions: `FocusEvent`, `FocusedStateEvent`, `WindowActivatedEvent` (event consts in `adapter.go`), `New` (5 call sites across 4 native test files: `document_visual_line_native_test.go`, `flat_browser_native_test.go`, `flat_native_test.go` x2, `flat_pluma_native_test.go`), plus pure-Go types/helpers (`Event`, `Geometry`, `NewAccessibleTree`, `NewObjectID`, `NewSnapshot`, `ReviewSnapshot`, `TextAttributeRun`, `TextCharacterLimit`, `TextChild`, `TextProviderFailure`, `TextRange`, `VisibleText`).

### `internal/wine` (4 prod files, 2 test files)

All 10 production symbols (`AccessibleTree`, `Geometry`, `NewAccessibleTree`, `NewObjectID`, `ObjectID`, `Rectangle`, `Snapshot`, `TextRange`, `TreeNode`, `VisibleText`) and test-only `ErrStaleObject` are **Pure-Go ready**.

---

## 2. `*Adapter` Method Contracts Consumed Externally (39 of 49)

`internal/app` and `internal/review` consume the adapter exclusively through `app.Adapter`, `review.TreeCapturer`, and optional interface type assertions (never referencing `*atspi.Adapter` in production code).

| Method | Caller interface / assertion | Status | Pure-Go counterpart / CGO source |
| --- | --- | --- | --- |
| `Start(ctx)` | `app.Adapter`, `atspi.Backend` | Pure-Go ready | `GoAdapter.Start` (`lifecycle_go.go:444`) |
| `Stop(ctx)` | `app.Adapter`, `atspi.Backend` | Pure-Go ready | `GoAdapter.Stop` (`lifecycle_go.go:603`) |
| `Events()` | `app.Adapter`, `atspi.Backend` | Pure-Go ready | `GoAdapter.Events` (`lifecycle_go.go:1024`) |
| `Overflow()` | `app.Adapter`, `atspi.Backend` | Pure-Go ready | `GoAdapter.Overflow` (`lifecycle_go.go:1038`) |
| `TreeInvalidations()` | `review.invalidationCounter`, `atspi.Backend` | Pure-Go ready | `GoAdapter.TreeInvalidations` (`lifecycle_go.go:1052`) |
| `CaptureDesktop(ctx)` | `app.Adapter`, `review.TreeCapturer` | Pure-Go ready | `GoAdapter.CaptureDesktop` (`lifecycle_go.go:1060`) |
| `CaptureReviewWindow(ctx, focus)` | `app.Adapter`, `review.TreeCapturer` | Pure-Go ready | `GoAdapter.CaptureReviewWindow` (`lifecycle_go.go:1066`) |
| `CaptureDocument(ctx, focus)` | `app.Adapter`, `review.TreeCapturer` | Pure-Go ready | `GoAdapter.CaptureDocument` (`lifecycle_go.go:1074`) |
| `CaptureDocumentText(ctx, focus)` | `app.Adapter`, `review.TreeCapturer` | Pure-Go ready | `GoAdapter.CaptureDocumentText` (`lifecycle_go.go:1082`) |
| `AccessibleActions(ctx, obj)` | `app.accessibleActionSource` (`internal_ui.go:31`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Actions().ListActions` (`actions_go.go:103`); add defunct/foreground/window ownership checks matching `adapter_actions_native.go`. |
| `PerformAccessibleAction(ctx, target, name)` | `app.accessibleActionSource` (`internal_ui.go:31`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Actions().DoAction` (`actions_go.go:186`); add target revalidation, secure check, and document tree invalidation. |
| `CaptureDocumentContext(ctx, focus)` | `app.documentContextCapturer` (`browser_mode.go:21`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.DocumentOps().ResolveDocumentContext` (`document_ops_go.go:248`); map to `DocumentContext`. |
| `CaptureDocumentSoundGeometry(ctx, obj, link)` | `review/document_worker.go:861` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.DocumentOps().GetSoundGeometry` (`document_ops_go.go:756`); wrap for `[2]ObjectReference` + foreground/bounds checks. |
| `SetDocumentPosition(ctx, pos, focus)` | `review/document_worker.go:815` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.DocumentOps().ScrollDocumentTarget` / `PlaceDocumentCaret` (`document_ops_go.go:538,643`). |
| `SetDocumentCaretPosition(ctx, pos, focus, off)` | `review/document_worker.go:603` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.DocumentOps().PlaceDocumentCaret` (`document_ops_go.go:538`). |
| `ActivateDocumentObject(ctx, pos, focus)` | `review/document_worker.go:655` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.DocumentOps().ActivateDocumentTarget` (`document_ops_go.go:663`). |
| `ReadDocumentCaret(ctx, pos, off, unit)` | `review.DocumentCaretReader` (`document_caret.go:52`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().GetStringAtOffset` / `ReadLineAtCaret` / `GetText` (`text_go.go`); add unit dispatch and context assembly. |
| `ReadDocumentCharacters(ctx, pos, off)` | `review.DocumentCharacterReader` (`document_caret.go:56`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().GetText` / `GetCharacterExtents` (`text_go.go`). |
| `ReadFocusedLine(ctx, focus)` | `review/current_line.go:36` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().ReadLineAtCaret` (`text_go.go:534`); add focus guard, password redaction, and `SourceContext` walk. |
| `ReadFocusedText(ctx, focus)` | `review/read_all.go:46` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().GetText` / `GetCaretOffset` / `ReadLineAtCaret` (`text_go.go`); add terminal-line start handling, password redaction, and 1 MiB limit. |
| `SetFocusedTextCaret(ctx, focus, off)` | `review/read_all.go:180` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().SetCaretOffset` (`text_go.go:189`); add focus/password guard + navigation echo suppression. |
| `ReadCharacterAttributes(ctx, obj)` | `app.characterAttributeSource` (`character_attributes.go:20`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().GetAttributeRun` (`text_go.go:406`); add caret clamping + `spokenCharacterAttributeKeys` filter. |
| `RouteBraille(ctx, route)` | `app.brailleRouter` (`braille_routing.go:12`), `review/document_braille_routing.go:63` | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Text().GetText` + `SetCaretOffset` + `DocumentOps().PlaceDocumentCaret`; port `validBrailleRoute` / foreground / unchanged-text checks from `braille_native.go`. |
| `CaptureOCRGeometry(ctx, obj, zone)` | `app.ocrGeometrySource` (`ocr_session.go:35`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Geometry().ResolveOCRGeometry` (`geometry_go.go:232`); add ancestor walk, active/defunct check, zone clipping, and foreground epoch check. |
| `ReviewAtPoint(ctx, x, y, pid)` | `app.pointReviewAdapter` (`mouse_review.go:19`) | Gap / wrapper needed on `GoAdapter` | `GoAdapter.Geometry().HitTestDeepest` (`geometry_go.go:186`) + `GoAdapter.Text().GetStringAtOffset`. |
| `EditFieldFocused()` | `app.go:251` | Gap / wrapper needed on `GoAdapter` | Logic already pure-Go in `echo_focus.go`; port from `*Adapter` to `*GoAdapter` and wire into `GoEventDispatcher`. |
| `ConfigureLibreOfficeHeader(...)` | `app.libreOfficeHeaderConfigurer` (`libreoffice_headers.go:15`) | Gap / wrapper needed on `GoAdapter` | Store already pure-Go in `libreoffice_headers.go`; move onto `*GoAdapter` and wire forget/reset hooks. |
| `SetPreferencesProcess(pid)` | `app.go:336` (`preferences_session.go:73-74`) | Gap / wrapper needed on `GoAdapter` | Atomic field already pure-Go in `foreground.go`; move onto `*GoAdapter` and wire into foreground matching. |
| `ForegroundTitle()` | `app.windowTitleSource` (`window_titles.go:18`) | Gap / wrapper needed on `GoAdapter` | Atomic snapshot already pure-Go in `adapter_window_title.go`; move onto `*GoAdapter`. |
| `TitleChanges()` | `app.windowTitleSource` (`window_titles.go:18`) | Gap / wrapper needed on `GoAdapter` | Channel already pure-Go in `adapter_window_title.go`; move onto `*GoAdapter` + trigger on foreground change. |
| `SetCaptureSoundGeometry(bool)` | `app.soundGeometryCaptureConfigurer` (`app.go:76`) | Gap / wrapper needed on `GoAdapter` | `atomic.Bool` currently on `*Adapter` (`adapter.go:318`); wire onto `*GoAdapter` / `GoSnapshotFetcher`. |
| `SetCaptureTextAttributes(bool)` | `app.textAttributeCaptureConfigurer` (`app.go:80`) | Gap / wrapper needed on `GoAdapter` | `atomic.Bool` currently on `*Adapter` (`adapter.go:324`); wire onto `*GoAdapter` / `GoSnapshotFetcher`. |
| `SetCaptureLogger(*slog.Logger)` | `app.go:184` | Gap / wrapper needed on `GoAdapter` | `atomic.Pointer[slog.Logger]` currently on `*Adapter` (`adapter.go:377`); add setter on `*GoAdapter`. |
| `TypeText(ctx, text)` | `app.emojiTextSource` (`emoji_menu.go:12`) | Still CGO-only | `text_input_native.go:25` (`C.atspi_generate_keyboard_event`). Needs pure-Go D-Bus `DeviceEventController.GenerateKeyboardEvent` client (or platform input backend). |
| `ReadTransferItem(ctx, obj, off)` | `tentacle_interaction.go:314` | Still CGO-only | `tentacle_item_native.go:23`. Needs object attribute read (`file-uri`/`uri`/`file-path`), password/role guard, and line read wired on `*GoAdapter`. |
| `ReadFocusedSnapshot(ctx, focus)` | `review.focusedSnapshotReader` (`where_am_i.go:14`) | Still CGO-only | `current_line_native.go:27`. Needs live focused-object tracking + bounded 64-ancestor privacy walk (`nativeFocusedLineContext`). Partial building block: `GoSnapshotFetcher`. |
| `Foreground()` | `app.foregroundMonitor` (`app.go:99`) | Still CGO-only | `adapter_foreground_native.go:17` (+ X11 `foregroundReader` polling/epoch updates). `GoEventFilter` holds a snapshot only, not live X11 ownership state. |
| `ForegroundChanges()` | `app.foregroundMonitor` (`app.go:99`) | Still CGO-only | `adapter_foreground_native.go:24`. No live X11 foreground monitor loop or notification channel on `*GoAdapter`. |
| `SetSecureInputActive(bool)` | `app.secureInputController` (`screen_lock.go:23`) | Still CGO-only | `adapter_secure_native.go:16`. `*GoAdapter` only exposes `ResetSecureState()`, with no persistent `secure` flag or setter. |

---

## 3. Exact Gap List for Zero `libatspi` / `import "C"` in `internal/atspi`

Before `internal/app` can build and run with zero CGO inside `internal/atspi`, every item below must be closed:

1. **Decouple pure-Go files from `adapter.go` (reverse dependencies):**
   - Extract the 31 event string constants, `eventTypes`, and `eventQueueCapacity` out of `adapter.go` into a pure-Go file (e.g. `event_types.go`). Currently referenced by `adapter_mirror.go`, `document_caret_echo.go`, `echo_focus.go`, `entry_name.go`, `event_decode_go.go`, `event_dispatch_go.go`, and `event_filter_go.go`.
   - Extract the 7 plain Go types out of CGO files: `AccessibleAction`, `ActionTarget`, `ActionSet` (`adapter_actions_native.go`), `BrailleRoute` (`braille_native.go`), `CharacterAttributes` (`character_attributes_native.go`), `PointReview` (`adapter.go`), `TransferItem` (`tentacle_item_native.go`).
2. **Pure-Go `Version()` contract (`version.go`):**
   - Replace `C.atspi_get_version` with a pure-Go implementation (e.g. returning `GoBackendVersionFallback` or a cached D-Bus registry version). Update `cmd/cthulhu/main_test.go` and `internal/app/runtime_commands.go`.
3. **Implement the 6 CGO-only runtime capabilities on `*GoAdapter`:**
   - Live X11 foreground monitor: `Foreground()`, `ForegroundChanges()`, `ForegroundTitle()`, `TitleChanges()`, `SetPreferencesProcess(int)`.
   - Secure input state gate: `SetSecureInputActive(bool)` wired to `ResetSecureState()`, `GoEventDispatcher`, and all side-effecting ops (`DoAction`, `TypeText`, `RouteBraille`, etc.).
   - `TypeText(ctx, text)` via pure-Go D-Bus `DeviceEventController.GenerateKeyboardEvent` (respecting 32-rune/valid-UTF-8/NUL checks, secure gate, and per-rune pacing).
   - `ReadTransferItem(ctx, object, offset)` (object attributes `file-uri`/`uri`/`file-path`, password/icon/row guards, line read, 4096-byte cap).
   - `ReadFocusedSnapshot(ctx, focus)` (live focused object lookup + bounded 64-ancestor privacy walk returning `DocumentContent`).
4. **Add the remaining `*GoAdapter` wrappers over existing M4 pure-Go clients (18 methods + 3 config setters):**
   - Document ops: `CaptureDocumentContext`, `CaptureDocumentSoundGeometry`, `SetDocumentPosition`, `SetDocumentCaretPosition`, `ActivateDocumentObject`.
   - Text / caret / attributes: `ReadDocumentCaret`, `ReadDocumentCharacters`, `ReadFocusedLine`, `ReadFocusedText`, `SetFocusedTextCaret`, `ReadCharacterAttributes`.
   - Actions / Braille / Geometry: `AccessibleActions`, `PerformAccessibleAction`, `RouteBraille`, `CaptureOCRGeometry`, `ReviewAtPoint`.
   - Pure-Go state relocated from `*Adapter`: `EditFieldFocused`, `ConfigureLibreOfficeHeader`.
   - Config setters: `SetCaptureLogger`, `SetCaptureSoundGeometry`, `SetCaptureTextAttributes`.
   - Shared invariant across wrappers: live object retention/lookup (`nativeFocus` / `nativeReview` / `nativeDocument` equivalent), foreground/epoch revalidation, password-role redaction, and `treeInvalidations` bumps.
5. **Switch `internal/app/app.go:183` and update 41 external test files:**
   - Replace `atspi.New()` in `internal/app/app.go:183` with `atspi.NewBackend(atspi.DefaultBackendSelection())` (or `atspi.NewGoAdapter(...)` once single-backend).
   - Migrate or gate the **45** `atspi.New()` call sites across **41** external `*_test.go` files (`internal/app`: 36 files, `internal/presentation`: 1 file [`text_label_native_test.go`], `internal/review`: 4 files [`document_visual_line_native_test.go`, `flat_browser_native_test.go`, `flat_native_test.go`, `flat_pluma_native_test.go`]) and the 4 `atspi.Adapter` test references in `internal/app`.
6. **Build-tag isolation & C removal:**
   - First add `//go:build !atspi_purego` to all 37 CGO `.go` files (and keep the 10 pure-Go `*Adapter` files cleanly gated too: `adapter_dbus.go`, `adapter_mirror.go`, `adapter_window_title.go`, `document_error.go`, `echo_focus.go`, `flatpak_process.go`, `foreground.go`, `libreoffice_headers.go`, `wine_process.go`, plus `backend_select_legacy.go`) so `-tags atspi_purego` actually proves zero `CgoFiles`.
   - After parity matrix + benchmarks pass, remove all 37 CGO `.go` files, 7 `.c`/`.h` files, and temporary `atspi_purego` build tags.
7. **Out-of-package follow-up (separate from `internal/atspi`):**
   - `internal/preferences/applications.go:8` still declares `#cgo pkg-config: atspi-2`; decide whether to migrate it separately if full repo removal of `libatspi` is desired.

---

## 4. Recommended Ordered M5 Cutover PRs

Keep each PR small, independently testable, and green under both default and `-tags atspi_purego` builds:

1. **PR 1 — Pure-Go type & constant extraction (zero behavior change):**
   - Move event constants, `eventTypes`, `eventQueueCapacity` from `adapter.go` to `event_types.go`.
   - Move `AccessibleAction`, `ActionTarget`, `ActionSet`, `BrailleRoute`, `CharacterAttributes`, `PointReview`, `TransferItem` into pure-Go files.
   - Add pure-Go `Version()` fallback contract (behind `atspi_purego` initially, or unified once confirmed) and add `SetCaptureLogger`, `SetCaptureSoundGeometry`, `SetCaptureTextAttributes` on `*GoAdapter`.
   - Verify no pure-Go file references `adapter.go` symbols other than via `backend.go` / `backend_select_legacy.go`.
2. **PR 2 — `*GoAdapter` foreground, secure, title, echo, and LibreOffice parity:**
   - Implement `SetSecureInputActive(bool)` (wired to `ResetSecureState()`), `Foreground()`, `ForegroundChanges()`, `ForegroundTitle()`, `TitleChanges()`, `SetPreferencesProcess(int)`, `EditFieldFocused()`, and `ConfigureLibreOfficeHeader(...)` on `*GoAdapter`.
   - Wire unit tests covering epoch changes, lock/unlock resets, echo retirement, and Calc header limits.
3. **PR 3 — `*GoAdapter` document, text, action, braille, OCR, and pointer wrappers:**
   - Wrap the 5 document ops, 5 text/caret ops, `ReadCharacterAttributes`, 2 action ops, `RouteBraille`, `CaptureOCRGeometry`, and `ReviewAtPoint` over `GoDocumentOps`, `GoTextClient`, `GoActionClient`, and `GoGeometryClient`.
   - Enforce defunct/foreground/epoch revalidation, password redaction, and `treeInvalidations` parity against the legacy tests.
4. **PR 4 — Missing CGO-only runtime ops (`TypeText`, `ReadTransferItem`, `ReadFocusedSnapshot`):**
   - Implement pure-Go D-Bus `GenerateKeyboardEvent` for `TypeText`, attribute+line read for `ReadTransferItem`, and focused snapshot + 64-ancestor privacy walk for `ReadFocusedSnapshot`.
5. **PR 5 — Build-tag proof & `app.go` cutover:**
   - Gate the 37 CGO files (+ legacy `*Adapter` pure-Go method files) under `//go:build !atspi_purego` so `go list -tags atspi_purego -f '{{join .CgoFiles "\n"}}' ./internal/atspi` outputs nothing.
   - Switch `internal/app/app.go:183` to `atspi.NewBackend(atspi.DefaultBackendSelection())` and verify full build/test under `-tags atspi_purego` (including hiding `atspi-2` pkg-config if testing `internal/atspi` standalone).
6. **PR 6 — Default switch, test migration, and C/libatspi removal:**
   - Flip default backend to `GoAdapter`, migrate the 41 external test files off `atspi.New()` / `atspi.Adapter`, run full native parity matrix & `benchstat` benchmarks per `docs/go-atspi-backend.md`, then delete all 37 CGO `.go` files, 7 `.c`/`.h` files, and temporary `atspi_purego` tags.
