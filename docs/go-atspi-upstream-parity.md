# `upstream/testing` Parity Matrix for `go-atspi-backend`

- **Branch / HEAD:** `go-atspi-backend` @ `35c731f8`
- **Merge base:** `ce3e4c7a` (`upstream/master`)
- **Comparison range:** `git log --oneline --format="%h %ad %an | %s" --date=short upstream/master..upstream/testing` (**35 commits**, none merged via git merge; matches below reflect independent pure-Go / test parity on `go-atspi-backend`)

## Summary

| Status | Count |
| --- | ---: |
| **Ported & verified** | 3 |
| **Partially ported** | 4 |
| **Pending / out of `internal/atspi` scope** | 28 |
| **Total** | **35** |

## 1. AT-SPI, Browse & Caching (11 commits)

| Commit | Date | Author | Subject | Status | Evidence / Gap |
| --- | --- | --- | --- | --- | --- |
| `b7b23c6a` | 2026-12-22 | Michael Taboada | Fix for slightly older atspi | **Ported & verified** | Pure-Go models both `CacheLayoutLegacy` and `CacheLayoutGetItemsStatus` in `internal/atspi/dbus_cache.go` + `internal/atspi/dbus_cache_test.go` without requiring libatspi 2.62 headers under `-tags atspi_purego`. |
| `b93e25b3` | 2026-12-22 | Michael Taboada | Fix for a website whose disabled fields jumped cthulhu | **Ported & verified** | `DocumentTargetSetsCaretGo` (`internal/atspi/document_go.go:170`) enforced by `GoDocumentOps.PlaceDocumentCaret` (`internal/atspi/document_ops_go.go:534`), verified by `internal/atspi/document_go_test.go` and `internal/atspi/document_ops_go_test.go`. Legacy cgo `adapter_document_native.go` is unchanged. |
| `006b775e` | 2026-12-16 | Storm Dragon | Improved caching for large pages so that pages with lots of content should behave better. | **Partially ported** | Done: pure-Go `Cache.GetItems` prefetch, bounded wait, and one-shot failure tracking in `internal/atspi/dbus_cache.go`, `internal/atspi/lifecycle_go.go`, `internal/atspi/snapshot_go.go` (`d21f9c2f`, `35c731f8`), tested in `internal/atspi/lifecycle_go_test.go`. Missing: `internal/app/browser_mode.go` cache hints, legacy cgo `adapter_cache.c` / `adapter_cache_native.go`, and `tests/native_browser_navigation.py` updates. |
| `bbfaa51a` | 2026-12-15 | Storm Dragon | Restore browse position when returning to a webpage | **Partially ported** | Done: `rotateDocumentSlots` in `internal/atspi/adapter.go` + `internal/atspi/adapter_tree_test.go`. Missing: `internal/review/document_bookmark.go`, `internal/atspi/document.go` bookmark key, `internal/app/event_lifecycle.go` / `browser_resume_native_test.go`, and `tests/browser-resume.html`. |
| `20919d75` | 2026-12-22 | Michael Taboada | Fix for long lists of channels in discord not scrolling properly | **Partially ported** | Done: `ValidateDocumentBranchOrder` / `ValidateDocumentBranchOrderAt` (`internal/atspi/document_go.go:52,78`) and `GoDocumentOps.CheckBranchOrder` (`internal/atspi/document_ops_go.go:786`), tested in `internal/atspi/document_go_test.go` and `internal/atspi/document_ops_go_test.go`. Missing: `internal/review/document_navigation_reader.go` scroll retry, `internal/review/channel_scroll_native_test.go`, and `tests/browser-channel-scroll.html`. |
| `be6d5458` | 2026-12-22 | Storm Dragon | Check scroll-loaded lists at document boundaries | **Pending / out of `internal/atspi` scope** | Lives in `internal/review/document_caret.go`, `document_navigation_reader.go`, `channel_scroll_native_test.go`, and `tests/browser-channel-scroll.html`. |
| `9b46522a` | 2026-12-16 | Storm Dragon | Keep browse navigation working on pages that rebuild content | **Pending / out of `internal/atspi` scope** | Primarily `internal/review/document_replacement.go`, `internal/app/`, `internal/input/intent.go`, `internal/presentation/typing_echo.go`, plus legacy cgo `adapter_tree_native.go`, `document_view.go`, and `tree.go`. |
| `fe7d9264` | 2026-12-19 | Storm Dragon | Keep browser navigation tied to its document and input | **Pending / out of `internal/atspi` scope** | Adds `internal/review/document_ownership.go`, `internal/app/browser_mode.go`, `internal/input/intent.go`, and legacy cgo `adapter_references_native.go` / `adapter_tree_native.go` updates. |
| `56d97fe5` | 2026-12-19 | Storm Dragon | Keep browse navigation stable across changing discussion pages | **Pending / out of `internal/atspi` scope** | Adds `internal/app/browser_event_decision.go`, `internal/review/document_replacement.go` updates, `tests/browser-discussion.html`, and legacy cgo `adapter_document_native.go` / `document_hypertext_native.go`. |
| `55150a2f` | 2026-12-21 | Storm Dragon | Improve browse reading inside named clickable containers and page transitions | **Pending / out of `internal/atspi` scope** | Lives in `internal/review/document_caret_nodes.go`, `document_ownership.go`, `document_visual_line.go`, and `tests/browser-fragments.html`. |
| `7d350233` | 2026-12-26 | Storm Dragon | Preserve browse position in embedded chat | **Pending / out of `internal/atspi` scope** | Lives in `internal/app/browser_event_decision.go`, `browser_embedded_chat_native_test.go`, and `tests/browser-embedded-chat.html`. |

## 2. Pointer & Wine (2 commits)

| Commit | Date | Author | Subject | Status | Evidence / Gap |
| --- | --- | --- | --- | --- | --- |
| `8a5269b7` | 2026-12-23 | Storm Dragon | Correlate foreground frames inside Wine virtual desktops | **Partially ported** | Done: pure-Go positive-overlap frame correlation `goNestedWindowMatches` (`internal/atspi/event_filter_go.go:591`) and role normalization `NormalizeWineVirtualDesktopRole` (`internal/atspi/provider_quirks_go.go:215`), tested in `internal/atspi/event_filter_go_test.go`. Missing: `internal/atspi/wine_process.go` / `wine_process_native.go` updates, `adapter_foreground_native.go`, `wine_desktop_native_test.go`, and `tests/wine_desktop_fixture.py`. |
| `b23c7565` | 2026-12-27 | Storm Dragon | Route keyboard mouse commands to the reviewed item | **Pending / out of `internal/atspi` scope** | Spans `internal/app/pointer_commands.go`, `pointer_intent.go`, `wine_pointer.go`, `internal/atspi/adapter_pointer_native.go`, `internal/platform/xorg/pointer_click.{c,go}`, `internal/input/bindings.go`, and `tests/native_pointer.py`. |

## 3. Read All, Notifications, Echo & Latency (6 commits)

| Commit | Date | Author | Subject | Status | Evidence / Gap |
| --- | --- | --- | --- | --- | --- |
| `9388ed59` | 2026-12-17 | Storm Dragon | Speak Read All while it reads | **Pending / out of `internal/atspi` scope** | Streaming Read All in `internal/review/read_all.go`, `internal/review/worker.go`, and `internal/app/read_all.go`. |
| `d6174cb2` | 2026-12-09 | Storm Dragon | Add accurate input and speech latency diagnostics | **Pending / out of `internal/atspi` scope** | Adds `internal/app/latency_log.go`, wires `speech_delivery.go` / `focus_gate.go` / `input_events.go`, and adds timestamp fields to `internal/atspi/model.go`. |
| `a3cb5970` | 2026-12-21 | Storm Dragon | Keep notification history responsive without daemon activation | **Pending / out of `internal/atspi` scope** | Lives in `internal/notification/mako.go` and `internal/notificationui/{ui.go,native.c}`. |
| `ad637bcf` | 2026-12-20 | Storm Dragon | Capture I38 tray notifications in history | **Pending / out of `internal/atspi` scope** | Lives in `internal/app/event_notification.go` and `internal/app/notification_test.go`. |
| `7236dfa2` | 2026-12-20 | Storm Dragon | Honor verbosity and speech order for popup hints | **Pending / out of `internal/atspi` scope** | Lives in `internal/presentation/{control_values,document_line,document_visual_line}.go`. |
| `a058f48e` | 2026-12-21 | Storm Dragon | Honor form typing echo and preserve nested dialog capture | **Pending / out of `internal/atspi` scope** | Lives in `internal/app/internal_ui.go`, `internal/platform/wayland/`, `internal/platform/xorg/commands_ui.go`, and `internal/presentation/typing_echo.go`. |

## 4. Tentacles, CI, Tests & Housekeeping (16 commits)

| Commit | Date | Author | Subject | Status | Evidence / Gap |
| --- | --- | --- | --- | --- | --- |
| `a6a55ec7` | 2026-12-21 | Storm Dragon | Retry transient portal teardown failures in private tests | **Ported & verified** | `errno.ECONNABORTED` retry in `tests/native_test_session.py` + unit test in `tests/test_native_test_session.py` (commit `7831b24e`). |
| `270051b0` | 2026-12-22 | Storm Dragon | Support multiline Tentacle forms and file attachments | **Pending / out of `internal/atspi` scope** | Tentacle wire/SDK/UI feature (`internal/tentaclewire/`, `sdk/`, `internal/app/internal_ui.go`). |
| `8b17a6ce` | 2026-12-21 | Storm Dragon | Redesign tentacle management and automate update checks | **Pending / out of `internal/atspi` scope** | Tentacle updater & preferences UI (`internal/tentacle/`, `internal/preferences/`, `internal/app/tentacle_updates.go`). |
| `3654c170` | 2026-12-21 | Storm Dragon | Retain assistant desktop consent between task continuations | **Pending / out of `internal/atspi` scope** | Tentacle assistant session consent (`internal/tentacle/assistant.go`, `internal/app/tentacle_assistant.go`). |
| `8e10a6a5` | 2026-12-18 | Storm Dragon | Support conflicting Tentacles and improve assistant cleanup | **Pending / out of `internal/atspi` scope** | Tentacle conflict registry + minor `internal/review/read_all.go` cleanup. |
| `5813c7d1` | 2026-12-17 | Storm Dragon | Add the assistant desktop role for Tentacles | **Pending / out of `internal/atspi` scope** | Tentacle assistant role (`internal/tentacle/`, `internal/tentaclewire/`, `internal/platform/xorg/assistant.go`). |
| `65786075` | 2026-12-17 | Storm Dragon | Install Tentacles from a local package file | **Pending / out of `internal/atspi` scope** | Tentacle local installer (`internal/tentacle/install_file.go`, `internal/preferences/`). |
| `375ca588` | 2026-12-17 | Storm Dragon | Restore the clipboard-exchange Remote grant | **Pending / out of `internal/atspi` scope** | Tentacle Remote consent grant (`internal/tentaclewire/session.go`, `internal/app/tentacle_remote_consent.go`). |
| `744768b1` | 2026-12-21 | Storm Dragon | Wait for GTK file chooser location focus in native test | **Pending / out of `internal/atspi` scope** | Test fix in `tests/native_tentacles.py`. |
| `9d07e0fd` | 2026-12-21 | Storm Dragon | Keep tests and translation catalogs current with code changes | **Pending / out of `internal/atspi` scope** | `AGENTS.md` and `internal/i18n/locale/cthulhu.pot`. |
| `efb0569a` | 2026-12-09 | Storm Dragon | Fix GTK sentinel warning and enforce native build checks | **Pending / out of `internal/atspi` scope** | `internal/preferences/native_profiles.c`, `tests/check_speech.py`, `CONTRIBUTING.md`. |
| `333af4a6` | 2026-12-10 | Storm Dragon | Add bounded Cthulhu CI trial workflow | **Pending / out of `internal/atspi` scope** | `.gitea/workflows/ci-trial.yml`. |
| `69abc13c` | 2026-12-10 | Storm Dragon | Keep CI Go test socket paths within Unix limits | **Pending / out of `internal/atspi` scope** | `.gitea/workflows/ci-trial.yml`. |
| `773e4ff8` | 2026-12-11 | Storm Dragon | Add emulated ARM64 CI coverage | **Pending / out of `internal/atspi` scope** | `.gitea/workflows/ci-arm64.yml`, `tests/check_speech.py`. |
| `d992d29e` | 2026-12-11 | Storm Dragon | Run emulated ARM64 CI on master pushes with a 120-minute limit | **Pending / out of `internal/atspi` scope** | `.gitea/workflows/ci-arm64.yml`. |
| `8596e489` | 2026-12-11 | Storm Dragon | Still playing with ci. My first attempt was way over engineered lol. Oh well, live and learn I guess. | **Pending / out of `internal/atspi` scope** | `.gitea/workflows/ci.yml` and `ci-arm64.yml`. |

## Top 5 High-Value Pending Items to Adopt Next

1. **`fe7d9264` + `56d97fe5` + `9b46522a` (Document ownership & dynamic rebuild resilience):** Keeps browse navigation bound to its document/input and resilient when pages rebuild DOM content (e.g., chat/discussion feeds) — high real-world browser impact and builds directly on pure-Go `internal/atspi`.
2. **`9388ed59` (Speak Read All while it reads):** Streams Read All speech incrementally instead of buffering the entire document; directly improves responsiveness on long pages alongside pure-Go `Cache.GetItems` prefetch.
3. **`d6174cb2` (Accurate input and speech latency diagnostics):** Small, self-contained observability addition (`internal/app/latency_log.go`) ideal for benchmarking pure-Go `-tags atspi_purego` vs legacy cgo on live workloads.
4. **`b23c7565` (Route keyboard mouse commands to the reviewed item):** Adds pointer target capture & click routing (will need a pure-Go counterpart to `adapter_pointer_native.go` when adopting).
5. **`bbfaa51a` + `20919d75` completion (Browse position bookmarking & scroll-loaded list retry):** Low-risk completion on top of already-ported `rotateDocumentSlots` and `ValidateDocumentBranchOrder` primitives.
