# Go AT-SPI Backend: CGO & Version Inventory (M5 Prep)

Baseline: branch `go-atspi-backend`, HEAD `d9b2000c` (read-only audit; existing pure-Go layer is 14 `*_go.go` files, 8,240 lines).

## 1. Summary Counts

`go list -f '{{join .CgoFiles "\n"}}' ./internal/atspi` returns **37** CGO Go files (**8,023 lines**). Every one of those 37 files contains `import "C"`. There are also **8** `.c`/`.h` files (**2,741 lines**; 7 production files / 2,587 lines + 1 test fixture `testdata/text_boundary.c` / 154 lines).

| Category | CgoFiles | CgoFile lines | `.c`/`.h` files | `.c`/`.h` lines | Total files | Total lines |
|---|---:|---:|---:|---:|---:|---:|
| Retire directly | 3 | 495 | 3 | 411 | 6 | 906 |
| Partial overlap / extract pure logic first | 16 | 5,145 | 5 | 2,330 | 21 | 7,475 |
| Still unported provider-specific native code | 18 | 2,383 | 0 | 0 | 18 | 2,383 |
| **Total** | **37** | **8,023** | **8** | **2,741** | **45** | **10,764** |

## 2. File-by-File Classification

### A. Retire directly (6 files, 906 lines)

Fully superseded by existing `*_go.go` files (or C-only headers/fixtures supporting retired C files).

| File | Lines | Superseded by / Notes |
|---|---:|---|
| `adapter_lifecycle_native.go` | 253 | `lifecycle_go.go` (`GoAdapter.Start`/`Stop`, signal reader, owner loop) |
| `adapter_snapshot_native.go` | 210 | `snapshot_go.go` (`GoSnapshotFetcher`); `nativeError` only wraps `*C.GError` |
| `version.go` | 32 | `lifecycle_go.go` (`GoAdapter.ProtocolVersion`); see Section 4 for compatibility caveats |
| `adapter_event_queue.c` | 90 | `event_dispatch_go.go`, `dbus_cache.go`, `provider_quirks_go.go` (`GTKUsesTableRowSelection`, `QtUsesTablePolicy`) |
| `adapter_native.h` | 167 | C ABI header for the retired libatspi `.c` sources |
| `testdata/text_boundary.c` | 154 | C test fixture for `adapter_text_boundary.c`; keep only until Qt word-at-0 fallback is ported to `text_go.go` / `text_go_test.go` |

### B. Partial overlap / extract pure logic first (21 files, 7,475 lines)

Mixes libatspi C calls with pure-Go constants/types/helpers still referenced by `*_go.go`, pure tests, or `internal/app` / `internal/review`, or has only a subset of its logic ported.

| File | Lines | Extract / retain | Remaining gap vs `*_go.go` |
|---|---:|---|---|
| `adapter.go` | 665 | `eventQueueCapacity`, 31 event-type constants (`FocusEvent`, `FocusedStateEvent`, `WindowActivatedEvent`, etc.), `eventTypes` (used by `event_dispatch_go.go`, `event_filter_go.go`, `internal/app`, `internal/review`) | `Adapter` struct and `ReviewAtPoint` / capture / slot wrappers |
| `adapter_actions_native.go` | 171 | `AccessibleAction`, `ActionTarget`, `ActionSet` types (used by `internal/app/internal_ui.go`, `object_activate.go`) | RPCs covered by `actions_go.go` (`GoActionClient`); `AccessibleActions`/`PerformAccessibleAction` methods + `nativeActionSource` ownership checks not yet exposed on `GoAdapter` |
| `adapter_document_native.go` | 713 | `documentPositionMatchesRetainedFocus`, `documentTargetGrabsFocus`, `documentPositionMatchesFocus` (tested by `adapter_tree_test.go`, `document_test.go`) | `GoDocumentOps` covers context/caret/scroll/activate/sound geometry/branch order; `ReadDocumentCaret`, `ReadDocumentCharacters`, `CaptureDocumentSoundGeometry` adapter methods not yet on `GoAdapter` |
| `adapter_event_callback_native.go` | 693 | `shouldSpeakEvent` (`model_test.go`), `shouldRetainNativeFocus` (`adapter_tree_test.go`) | Event dispatch covered by `event_dispatch_go.go`; `selectNativeEventTarget`, `captureNativeEventSnapshot`, `nativeWindowDescription`, `enrichNativeWindowEvent` live queries remain legacy-only |
| `adapter_event_filter_native.go` | 114 | Mostly covered by `event_filter_go.go` (incl. `steamOverlayFocusMatches`) | `cthulhu_autocomplete_popup_target` relation check and `mate-panel` socket exemption need final wiring in `event_filter_go.go` |
| `adapter_event_target_native.go` | 169 | Partially covered by `event_filter_go.go` and `references_go.go` (`FindSelectedBrowserTab`) | `addedSelectedBrowserTab`, `refreshNativeEventTarget`, `normalizeNativeMenuFocus`, `staleEditableCandidate` unported |
| `adapter_foreground_native.go` | 416 | `GoEventFilter.Foreground()` (`event_filter_go.go`) and `CorrelateForegroundWindow` (`geometry_go.go`) exist | `Foreground()`, `ForegroundChanges()`, `refreshForeground()`, `isPanelMenu()`, `replacesForegroundWindow()`, `recoverForeground()`, and 50 ms foreground timer loop not wired on `GoAdapter` |
| `adapter_ocr_native.go` | 147 | `GoGeometryClient.ResolveOCRGeometry` (`geometry_go.go`) exists | `CaptureOCRGeometry(ctx, object, zone)` method, defunct-ancestor walk, zone clipping/validation, and before/after foreground stability check not wired on `GoAdapter` |
| `adapter_references_native.go` | 414 | `restoredDocumentWindowAllowed` (tested by `adapter_tree_test.go`) | `GoReferenceTable`, `GoDocumentSlots`, `GoSelectedBrowserTabs` exist in `references_go.go`; `detachedDocumentWindow` / `focusedChrome` not yet integrated into `GoAdapter` |
| `adapter_secure_native.go` | 102 | `SecureEpoch` / `AdvanceSecureEpoch` / `SetOnSecureReset` (`event_dispatch_go.go`), `ResetSecureState()` (`lifecycle_go.go`) | `SetSecureInputActive(bool)`, `secureRequestContext(ctx)`, `enqueueSecureEvent` lock-serialization wrapper not exposed on `GoAdapter` |
| `adapter_tree_native.go` | 714 | `admitNativeChild` (`adapter_tree_test.go`), `semanticSnapshotChanged` & `isDocumentLifecycleEvent` (`adapter_mirror.go`) | Tree capture/invalidation covered by `capture_go.go`, `event_decode_go.go`, `lifecycle_go.go`; `invalidateReplacedDocument` and `navigationDefunct` policy need wiring check |
| `braille_native.go` | 142 | `BrailleRoute` type and `validBrailleRoute` (used by `braille_test.go`, `internal/app/braille_routing.go`, `internal/review/document_braille_routing.go`) | `RouteBraille`, `routeNativeBraille`, `routeDocumentBraille` unported |
| `character_attributes_native.go` | 102 | `CharacterAttributes` type and `spokenCharacterAttributeKeys` (used by `internal/app/character_attributes.go`) | `GoTextClient.GetAttributeRun` exists in `text_go.go`; `ReadCharacterAttributes` adapter method + password redaction + spoken-key filter unported |
| `document_hypertext_native.go` | 131 | `GoTextClient.FetchHypertextLinks` and `BuildTextChildren` exist in `text_go.go` | Chromium static-text-leaf filtering via `EmbeddedChildren` in `nativeTextChildren` not yet wired |
| `tentacle_item_native.go` | 82 | `TransferItem` type (used by `internal/app/tentacle_interaction.go`) | `ReadTransferItem`, `nativeTransferItem` unported |
| `text_native.go` | 370 | `GoTextClient` covers counts, `GetText`, `ReadLineAtCaret`, extents, `GetStringAtOffset` | `expandNativeDocumentText`, `expandNativeEmbeddedText`, `expandNativeEmbeddedChild`, `viewport`, `offsetAtPoint`, `textFromNative` unported |
| `adapter_capture.c` | 1,070 | Snapshot, value, `cthulhu_anchor_has_click_label`, `cthulhu_document_action_priority`, sound geometry, document metrics, caret unit ported in `snapshot_go.go`, `actions_go.go`, `document_ops_go.go`, `text_go.go` | Unported: `cthulhu_table_context`, `cthulhu_text_control_label`, `cthulhu_table_cell_label`, `cthulhu_document_cell_label`, `cthulhu_table_headers`, `cthulhu_label_text`, `cthulhu_collect_notification_text`, `cthulhu_collect_simple_prompt_text`, `cthulhu_radio_group_name`, `cthulhu_live_content`, `cthulhu_append_live_text` |
| `adapter_events.c` | 961 | Event type/detail/payload/doc-URI/active-descendant partially in `event_decode_go.go` and `document_ops_go.go`; GLib callbacks/timers superseded by `lifecycle_go.go` | Unported: `cthulhu_live_attribute`, `cthulhu_capture_live_properties`, `cthulhu_atomic_live_content`, `cthulhu_busy_live_container`, `cthulhu_selected_child`, `cthulhu_is_gtk_list_table`, `cthulhu_is_table_container`, `cthulhu_table_selected_child`, `cthulhu_table_focus_child`, `cthulhu_refresh_frame_children`, `cthulhu_focused_descendant`, `cthulhu_showing_web_document`, `cthulhu_autocomplete_popup_target`, `cthulhu_combo_ancestor`, `cthulhu_active_document`, `cthulhu_in_active_document`, `cthulhu_in_inactive_window`, `cthulhu_active_menu_window`, `cthulhu_showing_attached_menu`, `cthulhu_popup_menu_target`, `cthulhu_inline_menu_container`, `cthulhu_may_be_background_notification`, `cthulhu_window_ancestor`, `cthulhu_editable_root`, `cthulhu_read_only_combo` |
| `adapter_menu_states.c` | 75 | `cthulhu_capture_menu_checkability`, `cthulhu_note_menu_checkability`, `cthulhu_forget_menu_checkability` superseded by `NormalizeMenuRadioState` (`actions_go.go`) | Unported: `cthulhu_returned_menu_item` (Qt hidden-submenu focus return) |
| `adapter_position.c` | 127 | `cthulhu_has_set_position` and `posinset`/`setsize` attribute parsing ported in `snapshot_go.go` | Unported: sibling-walk and `ATSPI_RELATION_MEMBER_OF` relation-set fallback in `cthulhu_capture_set_position` (`DecodeRelationSet` already exists in `dbus_wire.go`) |
| `adapter_text_boundary.c` | 97 | Trailing U+2026 line-boundary crash guard ported in `text_go.go` (`readTrailingEllipsisLine`) | Unported: Qt `ATSPI_TEXT_GRANULARITY_WORD` at offset `0` non-alphanumeric → `CHAR` fallback |

### C. Still unported provider-specific native code (18 files, 2,383 lines)

No pure-Go equivalent exists yet. Methods actively called via interfaces from `internal/app` or `internal/review` are marked with **[caller]**.

| File | Lines | Exact unported functions |
|---|---:|---|
| `mouse_review_native.go` | 326 | `clearMouseApplication`, `mouseApplicationForPID`, `nativeContainsPoint`, `nativePointArea`, `nativeAccessibleAtPoint`, `nativeChildContainingPoint`, `nativeDescendantContainingPoint`, `nativePointText`, `nativeReviewAtPoint` — **[caller]** `ReviewAtPoint` in `internal/app/mouse_review.go`, `internal/app/touch.go` |
| `speech_metadata_native.go` | 243 | `nativeMnemonic`, `nativeTextErrors`, `nativeTextAttributeRun`, `nativeTextAttributeRuns`, `nativeSpeechContext`, `captureNativeProofingWord`, `nativeEmbeddedProofingRuns` |
| `review_table_native.go` | 237 | `nativeReviewTableChildren` (GTK selectable-table viewport hit-test and visible cell/header enumeration) |
| `webscripts_native.go` | 224 | `applicationProcess`, `webNotification`, `webReadableText`, `webNotificationText`, C helpers `web_ref`, `web_event_child`, `web_event_text`, `web_live_attributes` (Steam toast/notification script) |
| `libreoffice_native.go` | 211 | `libreOfficeFocusTarget`, `libreOfficeFrameTarget`, `captureLibreOfficeContext` |
| `current_line_native.go` | 167 | `ReadFocusedLine`, `ReadFocusedSnapshot`, `readNativeFocusedSnapshot`, `readNativeFocusedLine`, `nativeFocusedLineContext` — **[caller]** `internal/review/current_line.go`, `internal/review/where_am_i.go` |
| `libreoffice_selection_native.go` | 135 | `captureLibreOfficeSelection` |
| `read_all_native.go` | 130 | `ReadFocusedText`, `SetFocusedTextCaret`, `setNativeFocusedTextCaret`, `readNativeFocusedText` — **[caller]** `internal/review/read_all.go` |
| `document_lines_native.go` | 123 | `readNativeDocumentLine`, `repairNativeCaretLine` |
| `pidgin_native.go` | 115 | `pidginMessage`, C helper `pidgin_typing_attributes` |
| `libreoffice_headers_native.go` | 103 | `retireLibreOfficeHeaders`, `captureLibreOfficeHeaders`, `libreOfficeHeaderText` |
| `mumble_native.go` | 72 | `mumbleMessage` |
| `text_input_native.go` | 72 | `TypeText`, `nativeTypeText` (uses `atspi_generate_keyboard_event`; requires non-libatspi replacement such as XTest or D-Bus registry call) — **[caller]** `internal/app/emoji_menu.go` |
| `live_regions_native.go` | 66 | `captureLiveProperties`, `prepareLiveRegion` |
| `entry_name_native.go` | 50 | `refreshEntryName` (delayed Gecko entry localization timer) |
| `adapter_window_switcher_native.go` | 41 | `windowSwitcherEvent` (Marco `status bar` Alt+Tab switcher; distinct from `GoWindowSwitcher.ListTopLevelWindows` in `geometry_go.go`) |
| `adapter_menu_states_native.go` | 39 | `returnedMenuItem` (Qt hidden-submenu focus return via `cthulhu_returned_menu_item`) |
| `wine_process_native.go` | 29 | `foregroundWindowProcessID` (`wine-access-x11-window` attribute lookup) |

## 3. External `Adapter`-Only Interface Callers Outside `internal/atspi/`

Before removing `*Adapter`, `*GoAdapter` (or a replacement pure-Go wrapper) must satisfy the optional/required interfaces used by:

- `internal/app/app.go`, `event_loop.go`, `event_presentation.go`, `event_state.go`, `ocr_session.go`, `tentacle*.go`, `window_titles.go`, `wine_*.go`: `Foreground()`, `ForegroundChanges()`
- `internal/app/screen_lock.go`: `SetSecureInputActive(bool)`
- `internal/app/braille_routing.go`, `internal/review/document_braille_routing.go`: `RouteBraille(context.Context, atspi.BrailleRoute) error`
- `internal/app/character_attributes.go`: `ReadCharacterAttributes(context.Context, atspi.ObjectID) (atspi.CharacterAttributes, error)`
- `internal/app/internal_ui.go`, `object_activate.go`: `AccessibleActions`, `PerformAccessibleAction`
- `internal/app/mouse_review.go`, `touch.go`: `ReviewAtPoint(context.Context, int, int, int) (atspi.PointReview, error)`
- `internal/app/ocr_activate.go`, `ocr_session.go`: `CaptureOCRGeometry(context.Context, atspi.ObjectID, *atspi.Rectangle) (atspi.OCRGeometry, error)`
- `internal/app/emoji_menu.go`: `TypeText(context.Context, string) error`
- `internal/app/tentacle_interaction.go`: `ReadTransferItem(context.Context, atspi.ObjectID, int) (atspi.TransferItem, error)`
- `internal/review/current_line.go`: `ReadFocusedLine`
- `internal/review/where_am_i.go`: `ReadFocusedSnapshot`
- `internal/review/read_all.go`: `ReadFocusedText`, `SetFocusedTextCaret`

## 4. `atspi.Version()` Callers & Post-libatspi Compatibility Contract

### Current implementation
- `internal/atspi/version.go:28-32`: calls `C.atspi_get_version(&major, &minor, &micro)` via `#cgo pkg-config: atspi-2` and returns `"%d.%d.%d"`.
- `internal/atspi/lifecycle_go.go:22,1091-1126`: `GoAdapter.ProtocolVersion(ctx)` queries `org.a11y.atspi.Registry.Version` via `org.freedesktop.DBus.Properties.Get` on `/org/a11y/atspi/registry` and returns `GoBackendVersionFallback = "go-atspi/2.0"` when stopped, canceled, or unexposed.

### All callers of `atspi.Version()`
| Caller | Context | Expects |
|---|---|---|
| `cmd/cthulhu/main.go:101` | `options.Usage` (`-h` / `--help`) | `version.Details(...)` string; called **before** any adapter starts |
| `cmd/cthulhu/main.go:142` | `--version` / `-v` | `version.Details(...)` string; called **before** any adapter starts |
| `cmd/cthulhu/main.go:233` | Startup slog `"starting Cthulhu"` (`"atspi_version"`) | Logged string; called **before** any adapter starts |
| `cmd/cthulhu/main_test.go:38` | `TestVersion` | Exact match against `version.Details(atspi.Version(), "x11", "GNOME", wine.InstalledVersion())` |
| `internal/app/runtime_commands.go:282` | `input.PresentVersion` | Spoken/presented via `presentVersion(...)` → `version.Details(...)` |
| `internal/atspi/version_test.go:27-35` | `TestVersionIsNumericTriple` | Splits on `"."` and requires **exactly 3 numeric components** (`major.minor.micro`) |

### Approved contract & M5 gaps to resolve
Per `docs/go-atspi-backend.md` (Recorded Decision #4), after `libatspi` removal, `atspi.Version()` reports the queried AT-SPI registry/protocol version from the pure-Go backend, with a documented fallback when the registry/protocol version cannot be queried.

Two concrete mismatches exist today:
1. **Fallback format vs `TestVersionIsNumericTriple`:** `GoBackendVersionFallback` is `"go-atspi/2.0"`, which is **not** a numeric `major.minor.micro` triple. Either `TestVersionIsNumericTriple` must be updated to accept `GoBackendVersionFallback` when no registry is reachable, or `atspi.Version()`'s contract must distinguish registry-queried triples from the fallback identifier.
2. **Pre-adapter callers:** `cmd/cthulhu/main.go` calls `atspi.Version()` during `--help`, `--version`, and startup logging with no running `GoAdapter`. Pure-Go `atspi.Version()` needs a lightweight, short-timeout, best-effort D-Bus query (or cached value published by `GoAdapter` when running) returning `GoBackendVersionFallback` when the accessibility bus is absent/unresponsive.

## 5. `pkg-config` & Header References (`atspi-2`, `gobject-2.0`, `glib-2.0`)

### Inside `internal/atspi/`
| File | Line(s) | Directive / Include |
|---|---|---|
| `adapter.go` | 35 | `#cgo pkg-config: atspi-2 gobject-2.0` |
| `adapter_native.h` | 8 | `#include <atspi/atspi.h>` |
| `braille_native.go` | 8 | `#cgo pkg-config: atspi-2 glib-2.0 gobject-2.0` |
| `current_line_native.go` | 7–8 | `#cgo pkg-config: atspi-2 glib-2.0 gobject-2.0` / `#include <atspi/atspi.h>` |
| `document_hypertext_native.go` | 8 | `#include <atspi/atspi.h>` |
| `document_lines_native.go` | 8 | `#include <atspi/atspi.h>` |
| `read_all_native.go` | 8–9 | `#cgo pkg-config: atspi-2 glib-2.0 gobject-2.0` / `#include <atspi/atspi.h>` |
| `text_native.go` | 21 | `#cgo pkg-config: atspi-2` |
| `version.go` | 21–22 | `#cgo pkg-config: atspi-2` / `#include <atspi/atspi.h>` |
| `webscripts_native.go` | 8–9 | `#cgo pkg-config: atspi-2 gobject-2.0` / `#include <atspi/atspi.h>` |
| `table_refresh_native_test.go` | 30 | `exec.CommandContext(ctx, "pkg-config", "--cflags", "--libs", "atspi-2")` |
| `text_boundary_test.go` | 15 | `exec.Command("pkg-config", "--cflags", "--libs", "atspi-2", "gobject-2.0")` |

*(All other `CgoFiles` in `internal/atspi/` inherit `atspi-2` via `#include "adapter_native.h"`.)*

### Outside `internal/atspi/` (still require `atspi-2` or `glib-2.0` after `internal/atspi` goes pure-Go)
| File | Line(s) | Reference | Impact at M5 |
|---|---|---|---|
| `internal/preferences/applications.go` | 8 | `#cgo pkg-config: atspi-2` | **Blocks full `libatspi` removal** until `prefs_application_names` is ported to pure-Go D-Bus |
| `internal/preferences/native_applications.c` | 5 | `#include <atspi/atspi.h>` | Same — calls `atspi_init`, `atspi_get_desktop`, `atspi_accessible_get_name`, `atspi_accessible_get_process_id`, `atspi_exit` |
| `tests/atspi_refresh_signals.c` | 5 | `#include <atspi/atspi.h>` | Test fixture helper; uses `atspi_get_a11y_bus()` |
| `internal/glibwake/wake.go` | 11 | `#cgo pkg-config: glib-2.0` | Stays required (used by GTK3 helper UIs) |
| `build-cthulhu.sh` | 69 | `for library in gtk+-3.0 atspi-2 gio-2.0 ...` | Drop `atspi-2` only after both `internal/atspi/` and `internal/preferences/` remove `libatspi` |
| `distro-packages/Arch-Linux/cthulhu/PKGBUILD` | 15–16 | `at-spi2-core`, `glib2` | `glib2` stays (GTK3); `at-spi2-core` remains a runtime dependency for the AT-SPI D-Bus registry daemon unless split into build/runtime deps |
| `distro-packages/Arch-Linux/cthulhu-git/PKGBUILD` | 18–19 | `at-spi2-core`, `glib2` | Same |
| `distro-packages/Arch-Linux/cthulhu/.SRCINFO` | 14–15 | `depends = at-spi2-core`, `depends = glib2` | Generated from `PKGBUILD` |
| `distro-packages/Arch-Linux/cthulhu-git/.SRCINFO` | 14–15 | `depends = at-spi2-core`, `depends = glib2` | Generated from `PKGBUILD` |
| `CONTRIBUTING.md` | 36 | "development libraries for GTK3, AT-SPI, GStreamer, and X11" | Update when `atspi-2` dev headers are no longer required |
| `README.md` | 38–40 | Build prerequisite note for `pkg-config` dependencies | Update if `atspi-2` dev headers are dropped |
