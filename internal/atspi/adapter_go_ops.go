// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

const (
	maxGoFocusedTextBytes      = 1 << 20
	maxGoOCRAncestorDepth      = 128
	maxGoPointReviewWindows    = 64
	maxGoPointReviewDepth      = 24
	maxGoLibreOfficeHeaderKeys = 64
	goOCRGeometryTimeout       = 500 * time.Millisecond
)

var goSpokenCharacterAttributeKeys = [...]string{
	"size", "family-name", "weight", "indent", "underline",
	"strikethrough", "justification", "style", "paragraph-style",
	"text-spelling", "fg-color", "bg-color", "invalid", "invalid-spelling", "spelling",
}

type goEchoFocus struct {
	object, origin, window ObjectID
	epoch                  uint64
	editable               bool
}

type goPreLockFocus struct {
	window            ObjectID
	windowDescription string
	object            ObjectID
	role              string
	foreground        ForegroundState
}

type goLibreOfficeHeaderKey struct {
	window, document ObjectID
	sheet            string
}

type goLibreOfficeHeaderChoice struct {
	row, column       int
	rowSet, columnSet bool
}

type goLibreOfficeHeaderStore struct {
	mu      sync.Mutex
	choices map[goLibreOfficeHeaderKey]goLibreOfficeHeaderChoice
}

func (s *goLibreOfficeHeaderStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.choices = nil
}

func (s *goLibreOfficeHeaderStore) forget(id ObjectID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key := range s.choices {
		if id == key.window || id == key.document {
			delete(s.choices, key)
		}
	}
}

func goLibreOfficeHeaderIdentity(snapshot Snapshot, window ObjectID) (goLibreOfficeHeaderKey, bool) {
	ctx := snapshot.LibreOffice
	key := goLibreOfficeHeaderKey{window: window}
	if ctx != nil {
		key.document = ctx.Document
		key.sheet = ctx.SheetName
	}
	valid := IsLibreOfficeProcess(snapshot.ApplicationProcess) && !snapshot.Defunct &&
		snapshot.Role == "table cell" && ctx != nil && ctx.InSpreadsheet && ctx.Cell &&
		snapshot.TablePositionKnown && snapshot.TableRowIndex >= 0 && snapshot.TableColumnIndex >= 0 &&
		key.window.Valid() && key.document.Valid() && key.sheet != "" && snapshot.TablePath != "" &&
		key.window.BusName == snapshot.BusName && key.document.BusName == snapshot.BusName
	return key, valid
}

// Keyboard returns the live registry-backed GoKeyboardClient, or nil when stopped.
func (a *GoAdapter) Keyboard() *GoKeyboardClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.keyboard
}

// Transfer returns the live registry-backed GoTransferReader, or nil when stopped.
func (a *GoAdapter) Transfer() *GoTransferReader {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.transfer
}

// FocusedSnapshot returns the live registry-backed GoFocusedSnapshotReader, or nil when stopped.
func (a *GoAdapter) FocusedSnapshot() *GoFocusedSnapshotReader {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.focusedSnapshot
}

// --- Live foreground, title, secure-input, echo, LibreOffice, and config state ---

// Foreground returns the most recently published foreground client and epoch.
func (a *GoAdapter) Foreground() ForegroundState {
	if a == nil {
		return ForegroundState{}
	}
	if state := a.foreground.Load(); state != nil {
		return *state
	}
	return ForegroundState{}
}

// ForegroundChanges returns a non-blocking notification channel signaled when
// foreground ownership or geometry changes.
func (a *GoAdapter) ForegroundChanges() <-chan struct{} {
	if a == nil {
		return nil
	}
	return a.foregroundChanges
}

// SetForeground publishes a new foreground client snapshot, advancing the
// epoch only when ownership or known state changes, and notifies
// ForegroundChanges without blocking.
func (a *GoAdapter) SetForeground(client xorg.Foreground) {
	if a == nil {
		return
	}
	_, _, _ = a.setForegroundState(client)
}

func (a *GoAdapter) setForegroundState(client xorg.Foreground) (bool, ForegroundState, ObjectID) {
	a.stateMu.Lock()
	var prev ForegroundState
	if cur := a.foreground.Load(); cur != nil {
		prev = *cur
	}
	if client == prev.Client {
		window := a.foregroundWindow
		a.stateMu.Unlock()
		return false, prev, window
	}
	next := ForegroundState{Client: client, Epoch: prev.Epoch}
	if client.Known != prev.Client.Known || client.Window != prev.Client.Window {
		next.Epoch++
		a.foregroundWindow = ObjectID{}
		a.selectedTabWindow = ObjectID{}
		a.activeDocument = ObjectID{}
	}
	window := a.foregroundWindow
	a.foreground.Store(&next)
	a.stateMu.Unlock()
	if a.foregroundChanges != nil {
		select {
		case a.foregroundChanges <- struct{}{}:
		default:
		}
	}
	return true, next, window
}

// ForegroundTitle returns the most recently published window title bound to its
// foreground ownership epoch.
func (a *GoAdapter) ForegroundTitle() ForegroundTitle {
	if a == nil {
		return ForegroundTitle{}
	}
	if title := a.foregroundTitle.Load(); title != nil {
		return *title
	}
	return ForegroundTitle{}
}

// TitleChanges returns a non-blocking notification channel signaled when the
// foreground window title changes.
func (a *GoAdapter) TitleChanges() <-chan struct{} {
	if a == nil {
		return nil
	}
	return a.titleChanges
}

// SetForegroundTitle publishes a window title bound to the current foreground
// ownership epoch and notifies TitleChanges without blocking.
func (a *GoAdapter) SetForegroundTitle(title xorg.WindowTitle) {
	if a == nil {
		return
	}
	a.stateMu.Lock()
	var epoch uint64
	if state := a.foreground.Load(); state != nil {
		epoch = state.Epoch
	}
	value := ForegroundTitle{Title: title, Epoch: epoch}
	if prev := a.foregroundTitle.Load(); prev != nil && *prev == value {
		a.stateMu.Unlock()
		return
	}
	a.foregroundTitle.Store(&value)
	a.stateMu.Unlock()
	if a.titleChanges != nil {
		select {
		case a.titleChanges <- struct{}{}:
		default:
		}
	}
}

// SetPreferencesProcess scopes geometry-independent foreground matching to the
// preferences UI child PID launched by this reader. Pass 0 when it exits.
func (a *GoAdapter) SetPreferencesProcess(pid int) {
	if a == nil {
		return
	}
	a.preferencesPID.Store(int64(pid))
}

// PreferencesProcess returns the currently registered preferences UI child PID.
func (a *GoAdapter) PreferencesProcess() int {
	if a == nil {
		return 0
	}
	return int(a.preferencesPID.Load())
}

func (a *GoAdapter) isSecureInputActive() bool {
	return a != nil && a.secure.Load()
}

// SetSecureInputActive updates the secure-input gate (for example, screen lock),
// cancels any in-flight secure request contexts, clears echo focus, advances the
// secure/reset epochs, drops retained trees/slots/refs/tabs via
// ResetSecureState, and drains buffered events. On unlock (active == false), it
// emits a non-blocking WindowActivatedEvent using non-sensitive pre-lock focus
// metadata so presentation can recover without leaking sensitive text.
func (a *GoAdapter) SetSecureInputActive(active bool) {
	if a == nil {
		return
	}
	a.secureMu.Lock()
	wasActive := a.secure.Load()
	if a.secureCancel != nil {
		a.secureCancel()
	}
	a.secureCtx, a.secureCancel = context.WithCancel(context.Background())
	if active {
		a.secureCancel()
	}
	a.secure.Store(active)
	a.secureMu.Unlock()

	if active && !wasActive {
		// Snapshot only non-sensitive metadata before ResetSecureState clears trees.
		var saved goPreLockFocus
		saved.foreground = a.Foreground()
		if focus := a.echoFocus.Load(); focus != nil && focus.epoch == saved.foreground.Epoch {
			saved.object = focus.object
			saved.window = focus.window
		}
		if !saved.window.Valid() {
			a.stateMu.Lock()
			saved.window = a.foregroundWindow
			a.stateMu.Unlock()
		}
		if saved.object.Valid() {
			if snap, ok := a.lookupCachedSnapshot(saved.object); ok {
				if !isPasswordRole(snap.Role) {
					saved.role = snap.Role
				}
				for _, anc := range snap.BrailleContext {
					if isGoWindowRole(anc.Role) && anc.Description != "" {
						saved.windowDescription = sanitizeSnapshotField(anc.Description)
						break
					}
				}
			}
		}
		if saved.windowDescription == "" && saved.window.Valid() {
			if winSnap, ok := a.lookupCachedSnapshot(saved.window); ok && winSnap.Description != "" {
				saved.windowDescription = sanitizeSnapshotField(winSnap.Description)
			}
		}
		if saved.window.Valid() || saved.object.Valid() {
			cp := saved
			a.stateMu.Lock()
			a.preLockFocus = &cp
			a.stateMu.Unlock()
		}
	}

	var preLock *goPreLockFocus
	if !active && wasActive {
		a.stateMu.Lock()
		preLock = a.preLockFocus
		a.preLockFocus = nil
		a.stateMu.Unlock()
	}

	a.ResetSecureState()

	if !active && wasActive && a.dispatcher != nil {
		if preLock != nil {
			sourceID := preLock.object
			if !sourceID.Valid() {
				sourceID = preLock.window
			}
			recovery := Event{
				Type:              WindowActivatedEvent,
				Window:            preLock.window,
				WindowDescription: preLock.windowDescription,
				Source: Snapshot{
					BusName: sourceID.BusName,
					Path:    sourceID.Path,
					Role:    preLock.role,
				},
				Foreground: a.Foreground(),
				Captured:   time.Now(),
			}
			select {
			case a.dispatcher.events <- recovery:
			default:
				a.overflow.Add(1)
			}
		} else if run := a.currentRun(); run != nil && run.recoverUnlock != nil {
			select {
			case run.recoverUnlock <- struct{}{}:
			default:
			}
		}
	}
}

// secureRequestContext derives a request context cancelled whenever secure
// input becomes active. It returns ErrSecureInputActive immediately if secure
// input is already active.
func (a *GoAdapter) secureRequestContext(ctx context.Context) (context.Context, context.CancelFunc, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if a == nil {
		return nil, func() {}, ErrGoAdapterStopped
	}
	a.secureMu.Lock()
	if a.secureCtx == nil {
		a.secureCtx, a.secureCancel = context.WithCancel(context.Background())
	}
	if a.secure.Load() {
		a.secureMu.Unlock()
		return nil, func() {}, ErrSecureInputActive
	}
	secureCtx := a.secureCtx
	a.secureMu.Unlock()

	reqCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(secureCtx, cancel)
	return reqCtx, func() {
		stop()
		cancel()
	}, nil
}

// SetCaptureLogger configures the diagnostic logger for capture operations.
func (a *GoAdapter) SetCaptureLogger(logger *slog.Logger) {
	if a == nil {
		return
	}
	a.captureLogger.Store(logger)
}

// CaptureLogger returns the configured diagnostic logger, or nil.
func (a *GoAdapter) CaptureLogger() *slog.Logger {
	if a == nil {
		return nil
	}
	return a.captureLogger.Load()
}

// SetCaptureSoundGeometry controls synchronous component and ancestor queries
// performed for object-sound spatialization.
func (a *GoAdapter) SetCaptureSoundGeometry(enabled bool) {
	if a == nil {
		return
	}
	a.captureSound.Store(enabled)
}

// CaptureSoundGeometryEnabled reports whether object-sound geometry capture is enabled.
func (a *GoAdapter) CaptureSoundGeometryEnabled() bool {
	return a != nil && a.captureSound.Load()
}

// SetCaptureTextAttributes enables bounded text attribute run capture for braille.
func (a *GoAdapter) SetCaptureTextAttributes(enabled bool) {
	if a == nil {
		return
	}
	a.captureTextAttributes.Store(enabled)
}

// CaptureTextAttributesEnabled reports whether text attribute capture is enabled.
func (a *GoAdapter) CaptureTextAttributesEnabled() bool {
	return a != nil && a.captureTextAttributes.Load()
}

// EditFieldFocused reports whether the currently focused object (in the current
// foreground epoch and outside secure input) is an editable non-password,
// non-terminal control.
func (a *GoAdapter) EditFieldFocused() bool {
	if a == nil || a.secure.Load() {
		return false
	}
	focus := a.echoFocus.Load()
	fg := a.Foreground()
	return focus != nil && focus.editable &&
		focus.epoch == fg.Epoch &&
		(!fg.Client.Known || fg.Client.Window != 0)
}

// ObserveEchoFocus updates cached edit-field focus metadata from a delivered event.
func (a *GoAdapter) ObserveEchoFocus(event Event) {
	if a == nil || a.secure.Load() {
		return
	}
	if event.ForegroundMismatch || event.Foreground.Epoch != a.Foreground().Epoch {
		return
	}
	current := a.echoFocus.Load()
	if event.Type == WindowActivatedEvent && !event.Source.Focused {
		if current != nil && event.Window != current.window {
			a.echoFocus.Store(nil)
		}
		return
	}
	gain := event.Type == FocusEvent ||
		(event.Type == FocusedStateEvent && event.Detail1 != 0) ||
		(event.Type == WindowActivatedEvent && event.Source.Focused)
	if !gain && (current == nil || current.object != event.Source.ID()) {
		return
	}
	if !event.Source.ID().Valid() {
		return
	}
	if gain {
		a.retainFocusObject(event.Source.ID())
	}
	origin := NewObjectID(event.Source.BusName, event.OriginPath)
	if !gain && current != nil {
		origin = current.origin
	}
	a.echoFocus.Store(&goEchoFocus{
		object:   event.Source.ID(),
		origin:   origin,
		window:   event.Window,
		epoch:    event.Foreground.Epoch,
		editable: IsEchoEditField(event.Source) && event.Source.Focused,
	})
}

// RetireEchoFocus clears cached edit-field focus metadata on focus loss,
// defunct state, window destruction/deactivation, or same-bus focus transfer.
func (a *GoAdapter) RetireEchoFocus(kind string, detail int, source ObjectID) {
	if a == nil {
		return
	}
	current := a.echoFocus.Load()
	if current == nil {
		return
	}
	matched := source == current.object || source == current.origin || source == current.window
	if (kind == FocusedStateEvent && detail == 0 ||
		kind == DefunctStateEvent && detail != 0 ||
		kind == WindowDestroyedEvent ||
		kind == WindowDeactivatedEvent) && matched ||
		(kind == FocusEvent || kind == FocusedStateEvent && detail != 0) && source.BusName == current.object.BusName {
		a.echoFocus.Store(nil)
	}
}

// ConfigureLibreOfficeHeader records or clears a Calc row/column header choice
// for the supplied owned cell snapshot without issuing D-Bus queries.
func (a *GoAdapter) ConfigureLibreOfficeHeader(snapshot Snapshot, window ObjectID, columnHeaders, clear bool) error {
	if a == nil {
		return errors.New("Not in a Calc cell.")
	}
	key, valid := goLibreOfficeHeaderIdentity(snapshot, window)
	if !valid || a.secure.Load() {
		return errors.New("Not in a Calc cell.")
	}
	store := &a.libreOfficeHeaders
	store.mu.Lock()
	defer store.mu.Unlock()
	choice, exists := store.choices[key]
	if !exists && !clear && len(store.choices) >= maxGoLibreOfficeHeaderKeys {
		return errors.New("Header choices are full. Clear a sheet's headers first.")
	}
	if columnHeaders {
		choice.row, choice.rowSet = snapshot.TableRowIndex, !clear
	} else {
		choice.column, choice.columnSet = snapshot.TableColumnIndex, !clear
	}
	if !choice.rowSet && !choice.columnSet {
		delete(store.choices, key)
		return nil
	}
	if store.choices == nil {
		store.choices = make(map[goLibreOfficeHeaderKey]goLibreOfficeHeaderChoice)
	}
	store.choices[key] = choice
	return nil
}

// --- Pure-Go runtime ops (TypeText, ReadTransferItem, ReadFocusedSnapshot) ---

// TypeText sends a validated UTF-8 string to the current input focus via
// GoKeyboardClient while enforcing the secure-input gate.
func (a *GoAdapter) TypeText(ctx context.Context, text string) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if a.isSecureInputActive() {
		return ErrScreenLockActive
	}
	run := a.currentRun()
	if run == nil || run.keyboard == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		if errors.Is(err, ErrSecureInputActive) {
			return ErrScreenLockActive
		}
		return err
	}
	defer cancel()
	return run.keyboard.TypeText(reqCtx, text)
}

// ReadTransferItem reads one bounded text snippet or explicit file path from
// object via GoTransferReader, refusing secure input and redacting password
// controls. The offset parameter is retained for parity with *Adapter.
func (a *GoAdapter) ReadTransferItem(ctx context.Context, object ObjectID, offset int) (TransferItem, error) {
	_ = offset
	if a == nil {
		return TransferItem{}, ErrGoAdapterStopped
	}
	if a.isSecureInputActive() {
		return TransferItem{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.transfer == nil {
		return TransferItem{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return TransferItem{}, err
	}
	defer cancel()
	item, err := run.transfer.ReadTransferItem(reqCtx, object, a.isSecureInputActive())
	if err != nil {
		return TransferItem{}, err
	}
	return TransferItem{Text: item.Text, Path: item.Path}, nil
}

// ReadFocusedSnapshot captures presentation and privacy metadata for focus via
// GoFocusedSnapshotReader, refusing secure input and redacting password fields.
func (a *GoAdapter) ReadFocusedSnapshot(ctx context.Context, focus ObjectID) (DocumentContent, error) {
	if a == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	if a.isSecureInputActive() {
		return DocumentContent{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.focusedSnapshot == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return DocumentContent{}, err
	}
	defer cancel()
	snapshot, err := run.focusedSnapshot.ReadFocusedSnapshot(reqCtx, focus, a.isSecureInputActive())
	if err != nil {
		return DocumentContent{}, err
	}
	content := DocumentContent{Snapshot: snapshot}
	if len(snapshot.BrailleContext) > 0 {
		ctxChain := make([]Snapshot, 0, len(snapshot.BrailleContext)+1)
		ctxChain = append(ctxChain, snapshot)
		ctxChain = append(ctxChain, snapshot.BrailleContext...)
		content.SourceContext = ctxChain
	}
	return content, nil
}

// --- Pure-Go geometry / review ops ---

// CaptureOCRGeometry runs a narrow target/ancestor validation and resolves OCR
// screen coordinates via GoGeometryClient.ResolveOCRGeometry. A non-nil zone
// must lie completely inside the object's fresh bounds.
func (a *GoAdapter) CaptureOCRGeometry(ctx context.Context, object ObjectID, zone *Rectangle) (OCRGeometry, error) {
	if a == nil {
		return OCRGeometry{}, ErrGoAdapterStopped
	}
	if !object.Valid() {
		return OCRGeometry{}, ErrObjectNotFound
	}
	if a.isSecureInputActive() {
		return OCRGeometry{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.geometry == nil {
		return OCRGeometry{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return OCRGeometry{}, err
	}
	defer cancel()
	opCtx, opCancel := context.WithTimeout(reqCtx, goOCRGeometryTimeout)
	defer opCancel()

	before := a.Foreground()
	if !before.Client.Known || before.Client.Window == 0 || before.Client.PID <= 0 {
		return OCRGeometry{}, ErrOCRGeometry
	}

	windowID, err := a.findOCRWindowAncestor(opCtx, run, object)
	if err != nil {
		return OCRGeometry{}, err
	}
	resolved, err := run.geometry.ResolveOCRGeometry(opCtx, object, windowID, before.Client)
	if err != nil {
		return OCRGeometry{}, err
	}
	if zone != nil {
		clipped, ok := zone.Intersection(resolved.ProviderBounds)
		if !ok || clipped != *zone {
			return OCRGeometry{}, ErrStaleGeometry
		}
		screen, err := ocrScreenBounds(clipped, resolved.WindowBounds, before.Client)
		if err != nil {
			return OCRGeometry{}, err
		}
		resolved.ProviderBounds = clipped
		resolved.ScreenBounds = screen
	}
	if err := opCtx.Err(); err != nil {
		return OCRGeometry{}, err
	}
	if a.Foreground() != before {
		return OCRGeometry{}, ErrStaleGeometry
	}
	resolved.Foreground = before
	return resolved, nil
}

func (a *GoAdapter) findOCRWindowAncestor(ctx context.Context, run *goAdapterRun, start ObjectID) (ObjectID, error) {
	seen := make(map[ObjectID]bool, 16)
	current := start
	for depth := 0; depth < maxGoOCRAncestorDepth && ctx.Err() == nil; depth++ {
		if !current.Valid() || current.Path == atspiNullObjectPath || seen[current] {
			return ObjectID{}, ErrOCRGeometry
		}
		seen[current] = true
		path := dbus.ObjectPath(current.Path)
		role, err := readAncestorRole(ctx, run.registry, nil, a.captureTimeout(), current.BusName, path)
		if err != nil || role == "" || role == "invalid" {
			return ObjectID{}, ErrOCRGeometry
		}
		defunct, err := readAncestorDefunct(ctx, run.registry, nil, a.captureTimeout(), current.BusName, path)
		if err != nil || defunct {
			return ObjectID{}, ErrOCRGeometry
		}
		if isGoWindowRole(role) {
			stateValues, _, sErr := run.registry.CallProvider(ctx, current.BusName, DBusCall{
				BusName: current.BusName,
				Path:    path,
				Method:  ATSPIAccessibleGetState,
			}, a.captureTimeout())
			if sErr != nil {
				return ObjectID{}, ErrOCRGeometry
			}
			states, dErr := DecodeStateSetValues(stateValues)
			if dErr != nil || !states.Has(ATSPIStateActive) || states.Has(ATSPIStateIconified) {
				return ObjectID{}, ErrOCRGeometry
			}
			return current, nil
		}
		parent, err := readAncestorParent(ctx, run.registry, nil, a.captureTimeout(), current.BusName, path)
		if err != nil || !parent.Valid() || parent.Path == atspiNullObjectPath {
			return ObjectID{}, ErrOCRGeometry
		}
		current = parent
	}
	if err := ctx.Err(); err != nil {
		return ObjectID{}, err
	}
	return ObjectID{}, ErrOCRGeometry
}

// ReviewAtPoint locates the deepest accessible object at screen point (x, y)
// belonging to pid via GoWindowSwitcher and GoGeometryClient.HitTestDeepest,
// returning its snapshot and (when non-password and non-defunct) word/line text.
func (a *GoAdapter) ReviewAtPoint(ctx context.Context, x, y, pid int) (PointReview, error) {
	if a == nil {
		return PointReview{}, ErrGoAdapterStopped
	}
	if ctx == nil {
		return PointReview{}, errors.New("review pointer: nil context")
	}
	if a.isSecureInputActive() {
		return PointReview{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.geometry == nil {
		return PointReview{}, errors.New("review pointer: adapter is not running")
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return PointReview{}, err
	}
	defer cancel()

	window, err := a.windowContainingPoint(reqCtx, run, int32(x), int32(y), pid)
	if err != nil || !window.Valid() {
		return PointReview{}, err
	}
	hit, err := run.geometry.HitTestDeepest(reqCtx, window, int32(x), int32(y), ATSPICoordScreen, maxGoPointReviewDepth)
	if err != nil {
		return PointReview{}, err
	}
	if !hit.Valid() {
		hit = window
	}
	result := PointReview{Window: window, Offset: -1}
	if run.snapshotFetcher != nil {
		captured, snapErr := run.snapshotFetcher.FetchNode(reqCtx, hit, GoSnapshotOptions{
			SkipChildren:  true,
			IgnoreCache:   true,
			IncludeBounds: true,
			IncludeText:   true,
		})
		if snapErr != nil {
			return PointReview{}, snapErr
		}
		result.Snapshot = captured.Snapshot
	} else {
		result.Snapshot = Snapshot{BusName: hit.BusName, Path: hit.Path}
	}
	if result.Snapshot.Defunct || isPasswordRole(result.Snapshot.Role) || run.textClient == nil {
		return result, nil
	}
	offset := -1
	offsetValues, _, oErr := run.registry.CallProvider(reqCtx, hit.BusName, DBusCall{
		BusName: hit.BusName,
		Path:    dbus.ObjectPath(hit.Path),
		Method:  ATSPITextIface + ".GetOffsetAtPoint",
		Args:    []any{int32(x), int32(y), ATSPICoordScreen},
	}, a.captureTimeout())
	if oErr == nil {
		if parsed, ok := decodeInt32Property(offsetValues); ok && parsed >= 0 {
			offset = int(parsed)
		}
	}
	if offset < 0 {
		return result, nil
	}
	result.Offset = offset
	if wordRange, wErr := run.textClient.GetStringAtOffset(reqCtx, hit, offset, ATSPITextGranularityWord); wErr == nil {
		result.Word = strings.TrimSpace(sanitizeSnapshotField(wordRange.Text))
	}
	if lineRange, lErr := run.textClient.GetStringAtOffset(reqCtx, hit, offset, ATSPITextGranularityLine); lErr == nil {
		result.Line = strings.TrimSpace(sanitizeSnapshotField(lineRange.Text))
		result.LineStart = int(lineRange.Start)
	}
	return result, nil
}

func (a *GoAdapter) windowContainingPoint(ctx context.Context, run *goAdapterRun, x, y int32, pid int) (ObjectID, error) {
	if run.windowSwitcher == nil {
		return ObjectID{}, ErrObjectNotFound
	}
	desktop := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	entries, err := run.windowSwitcher.ListTopLevelWindows(ctx, desktop, maxGoPointReviewWindows, maxGoPointReviewWindows)
	if err != nil {
		return ObjectID{}, err
	}
	pidCache := make(map[string]int)
	var best ObjectID
	bestArea := int64(1 << 62)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return ObjectID{}, ctx.Err()
		}
		if pid > 0 {
			entryPID, known := pidCache[entry.ID.BusName]
			if !known {
				if run.transport.Shared != nil {
					if values, pErr := run.transport.Shared.Call(ctx, DBusCall{
						BusName: DBusDaemonBusName,
						Path:    dbus.ObjectPath(DBusDaemonPath),
						Method:  DBusDaemonInterface + ".GetConnectionUnixProcessID",
						Args:    []any{entry.ID.BusName},
					}); pErr == nil && len(values) == 1 {
						if u, ok := unwrapVariant(values[0]).(uint32); ok {
							entryPID = int(u)
						}
					}
				}
				pidCache[entry.ID.BusName] = entryPID
			}
			if entryPID > 0 && entryPID != pid {
				continue
			}
		}
		inside, cErr := run.geometry.Contains(ctx, entry.ID, x, y, ATSPICoordScreen)
		if cErr != nil || !inside {
			continue
		}
		area := int64(1 << 62)
		if rect, rErr := run.geometry.GetExtents(ctx, entry.ID, ATSPICoordScreen); rErr == nil && rect.Valid() {
			area = int64(rect.Width) * int64(rect.Height)
		}
		if !best.Valid() || area <= bestArea {
			best = entry.ID
			bestArea = area
		}
	}
	return best, nil
}

// --- Pure-Go document ops ---

func (a *GoAdapter) currentDocumentTree() *AccessibleTree {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	tree := a.documentTree
	a.stateMu.Unlock()
	return tree
}

func goDocumentPositionMatchesFocus(tree *AccessibleTree, position ObjectReference, focus ObjectID) error {
	if !position.Valid() || !focus.Valid() {
		return ErrStaleObject
	}
	if tree == nil {
		return ErrStaleObject
	}
	if _, err := tree.Resolve(position); err != nil {
		return err
	}
	if position.ID().BusName != focus.BusName {
		return ErrStaleObject
	}
	return nil
}

// CaptureDocumentContext resolves the innermost and outermost web document
// enclosing focus via GoDocumentOps.ResolveDocumentContext.
func (a *GoAdapter) CaptureDocumentContext(ctx context.Context, focus ObjectID) (DocumentContext, error) {
	if a == nil {
		return DocumentContext{}, ErrGoAdapterStopped
	}
	if !focus.Valid() {
		return DocumentContext{}, ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.documentOps == nil {
		return DocumentContext{}, ErrGoAdapterStopped
	}
	if !a.isRetainedDocumentObject(run, focus) {
		return DocumentContext{}, fmt.Errorf("%w: document focus bus %q path %q", ErrObjectNotFound, focus.BusName, focus.Path)
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return DocumentContext{}, err
	}
	defer cancel()
	goCtx, err := run.documentOps.ResolveDocumentContext(reqCtx, focus, func(id ObjectID) (Snapshot, ObjectID, bool) {
		snap, ok := a.lookupCachedSnapshot(id)
		return snap, ObjectID{}, ok
	})
	if err != nil {
		return DocumentContext{}, err
	}
	if !goCtx.InDocument() {
		return DocumentContext{}, ErrNotInDocument
	}
	result := DocumentContext{Ancestors: goCtx.Ancestors}
	if tree := a.currentDocumentTree(); tree != nil {
		if goCtx.Document.Valid() {
			if ref, rErr := tree.Reference(goCtx.Document); rErr == nil {
				result.Document = ref
			}
		}
		if goCtx.TopLevel.Valid() {
			if ref, rErr := tree.Reference(goCtx.TopLevel); rErr == nil {
				result.TopLevel = ref
			}
		}
	}
	if !result.Document.Valid() && goCtx.Document.Valid() {
		result.Document = ObjectReference{id: goCtx.Document, generation: 1}
	}
	if !result.TopLevel.Valid() && goCtx.TopLevel.Valid() {
		result.TopLevel = ObjectReference{id: goCtx.TopLevel, generation: 1}
	}
	return result, nil
}

// CaptureDocumentSoundGeometry refreshes sound geometry for object and its
// optional linked target when sound geometry capture is enabled.
func (a *GoAdapter) CaptureDocumentSoundGeometry(ctx context.Context, object, link ObjectReference) ([2]SoundGeometry, error) {
	if a == nil {
		return [2]SoundGeometry{}, ErrGoAdapterStopped
	}
	if !object.Valid() {
		return [2]SoundGeometry{}, ErrStaleObject
	}
	if !a.captureSound.Load() {
		return [2]SoundGeometry{}, nil
	}
	run := a.currentRun()
	if run == nil || run.documentOps == nil {
		return [2]SoundGeometry{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return [2]SoundGeometry{}, err
	}
	defer cancel()
	return retryDocumentSoundGeometry(reqCtx, link.Valid(), func(attemptCtx context.Context) ([2]SoundGeometry, error) {
		tree := a.currentDocumentTree()
		if tree == nil {
			return [2]SoundGeometry{}, ErrStaleObject
		}
		var out [2]SoundGeometry
		for i, ref := range [2]ObjectReference{object, link} {
			if !ref.Valid() {
				continue
			}
			if _, err := tree.Resolve(ref); err != nil {
				return [2]SoundGeometry{}, err
			}
			sg, err := run.documentOps.GetSoundGeometry(attemptCtx, ref.ID(), true)
			if err != nil {
				return [2]SoundGeometry{}, err
			}
			out[i] = sg
		}
		return out, nil
	})
}

// SetDocumentPosition scrolls position into view via GoDocumentOps.
func (a *GoAdapter) SetDocumentPosition(ctx context.Context, position ObjectReference, focus ObjectID) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if !position.Valid() || !focus.Valid() {
		return ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.documentOps == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tree := a.currentDocumentTree()
	if err := goDocumentPositionMatchesFocus(tree, position, focus); err != nil {
		return err
	}
	return run.documentOps.ScrollDocumentTarget(reqCtx, position.ID(), ATSPIScrollAnywhere)
}

// SetDocumentCaretPosition places the browser caret at offset inside position
// via GoDocumentOps.PlaceDocumentCaret.
func (a *GoAdapter) SetDocumentCaretPosition(ctx context.Context, position ObjectReference, focus ObjectID, offset int) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if !position.Valid() || !focus.Valid() || offset < 0 {
		return ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.documentOps == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tree := a.currentDocumentTree()
	if err := goDocumentPositionMatchesFocus(tree, position, focus); err != nil {
		return err
	}
	snap, err := tree.Resolve(position)
	if err != nil {
		return err
	}
	_, err = run.documentOps.PlaceDocumentCaret(reqCtx, position.ID(), snap, offset)
	return err
}

// ActivateDocumentObject activates a link or clickable element in the active
// document tree via GoDocumentOps.ActivateDocumentTarget and invalidates its
// ancestry so subsequent navigation observes any newly opened content.
func (a *GoAdapter) ActivateDocumentObject(ctx context.Context, position ObjectReference, focus ObjectID) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if !position.Valid() || !focus.Valid() {
		return ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.documentOps == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tree := a.currentDocumentTree()
	if err := goDocumentPositionMatchesFocus(tree, position, focus); err != nil {
		return err
	}
	snap, err := tree.Resolve(position)
	if err != nil {
		return err
	}
	if snap.Role != "link" && !snap.SupportsClick {
		return errors.New("current document object is not activatable")
	}
	if err := run.documentOps.ActivateDocumentTarget(reqCtx, position.ID(), snap); err != nil {
		return err
	}
	a.treeInvalidations.Add(uint64(tree.markAncestorChildrenChanged(position.ID())))
	a.treeInvalidations.Add(uint64(tree.InvalidateSnapshot(position.ID())))
	return nil
}

// --- Pure-Go text / caret / attribute ops ---

// ReadDocumentCaret reads one bounded AT-SPI text unit at offset via
// GoTextClient without modifying the native caret or focus.
func (a *GoAdapter) ReadDocumentCaret(ctx context.Context, position ObjectReference, offset int, unit DocumentCaretUnit) (DocumentCaretText, error) {
	if a == nil {
		return DocumentCaretText{}, ErrGoAdapterStopped
	}
	if !position.Valid() || offset < 0 || !unit.Valid() {
		return DocumentCaretText{}, ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.textClient == nil {
		return DocumentCaretText{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return DocumentCaretText{}, err
	}
	defer cancel()
	tree := a.currentDocumentTree()
	if tree == nil {
		return DocumentCaretText{}, ErrStaleObject
	}
	snap, err := tree.Resolve(position)
	if err != nil {
		return DocumentCaretText{}, err
	}
	if isPasswordRole(snap.Role) {
		return DocumentCaretText{}, ErrNoDocumentCaret
	}
	id := position.ID()
	count, err := run.textClient.GetCharacterCount(reqCtx, id)
	if err != nil {
		return DocumentCaretText{}, err
	}
	if count == 0 {
		return DocumentCaretText{}, nil
	}
	if offset > count {
		offset = count
	}

	var rng ATSPITextRange
	switch unit {
	case DocumentCaretCharacter:
		rng, err = run.textClient.GetStringAtOffset(reqCtx, id, offset, ATSPITextGranularityChar)
	case DocumentCaretCharacters:
		end := min(count, offset+256)
		text, gErr := run.textClient.GetText(reqCtx, id, offset, end)
		if gErr != nil {
			return DocumentCaretText{}, gErr
		}
		return DocumentCaretText{
			Start:          offset,
			End:            offset + utf8.RuneCountInString(text),
			Text:           text,
			RawText:        text,
			CharacterCount: count,
		}, nil
	case DocumentCaretWord:
		rng, err = run.textClient.GetStringAtOffset(reqCtx, id, offset, ATSPITextGranularityWord)
	case DocumentCaretLine, DocumentCaretLineRemainder, DocumentCaretBrailleLine:
		rng, err = run.textClient.ReadLineAtCaret(reqCtx, id, offset)
	default:
		return DocumentCaretText{}, ErrStaleObject
	}
	if err != nil {
		return DocumentCaretText{}, err
	}
	text := rng.Text
	if unit == DocumentCaretLineRemainder && offset > int(rng.Start) {
		runes := []rune(text)
		drop := offset - int(rng.Start)
		if drop < len(runes) {
			text = string(runes[drop:])
		} else {
			text = ""
		}
	}
	out := DocumentCaretText{
		Start:          int(rng.Start),
		End:            int(rng.End),
		Text:           text,
		RawText:        rng.Text,
		CharacterCount: count,
	}
	if unit == DocumentCaretBrailleLine {
		out = expandGoDocumentText(reqCtx, run, id, snap, out)
	} else {
		out.Text = sanitizeSnapshotField(out.Text)
	}
	return out, nil
}

type goEmbeddedTextBudget struct {
	nodes      int
	characters int
	deadline   time.Time
	incomplete bool
}

func expandGoDocumentText(ctx context.Context, run *goAdapterRun, id ObjectID, snapshot Snapshot, line DocumentCaretText) DocumentCaretText {
	line.RawText = line.Text
	if run == nil || run.textClient == nil || snapshot.Editable || snapshot.Role == "password text" || snapshot.Role == "terminal" || !strings.ContainsRune(line.Text, '\ufffc') {
		return line
	}
	deadline := time.Now().Add(100 * time.Millisecond)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	budget := goEmbeddedTextBudget{nodes: 32, characters: maxSnapshotFieldLength, deadline: deadline}
	expanded := expandGoEmbeddedText(ctx, run.textClient, id, line.Text, line.Start, 0, &budget)
	line.applyExpandedText(expanded, snapshot.Name, budget.incomplete)
	return line
}

func expandGoEmbeddedText(ctx context.Context, tc *GoTextClient, id ObjectID, content string, start, depth int, budget *goEmbeddedTextBudget) string {
	var result strings.Builder
	offset := start - 1
	for _, char := range content {
		offset++
		if budget.characters <= 0 {
			budget.incomplete = true
			break
		}
		if char != '\ufffc' {
			result.WriteRune(char)
			budget.characters--
			continue
		}
		if depth >= 8 || budget.nodes <= 0 || time.Now().After(budget.deadline) {
			budget.incomplete = true
			continue
		}
		budget.nodes--
		result.WriteString(expandGoEmbeddedChild(ctx, tc, id, offset, depth+1, budget))
	}
	return result.String()
}

func expandGoEmbeddedChild(ctx context.Context, tc *GoTextClient, parent ObjectID, offset, depth int, budget *goEmbeddedTextBudget) string {
	idxVals, err := tc.call(ctx, parent, ATSPIHypertextGetLinkIndex, int32(offset))
	if err != nil {
		budget.incomplete = true
		return ""
	}
	idx, err := goTextDecodeInt32Reply(idxVals, "link index")
	if err != nil || idx < 0 {
		budget.incomplete = true
		return ""
	}
	linkVals, err := tc.call(ctx, parent, ATSPIHypertextGetLink, idx)
	if err != nil {
		budget.incomplete = true
		return ""
	}
	linkRef, err := DecodeObjectReferenceValues(linkVals)
	if err != nil || !linkRef.Valid() {
		budget.incomplete = true
		return ""
	}
	objVals, err := tc.call(ctx, linkRef.ObjectID(), atspiHyperlinkGetObject, int32(0))
	if err != nil {
		budget.incomplete = true
		return ""
	}
	objRef, err := DecodeObjectReferenceValues(objVals)
	if err != nil || !objRef.Valid() {
		budget.incomplete = true
		return ""
	}
	childID := objRef.ObjectID()
	var roleCode uint32
	if roleVals, rErr := tc.call(ctx, childID, ATSPIAccessibleGetRole); rErr == nil && len(roleVals) == 1 {
		if rc, ok := roleVals[0].(uint32); ok {
			roleCode = rc
		}
	}
	if roleCode == ATSPIRolePasswordText {
		return ""
	}
	count, err := tc.GetCharacterCount(ctx, childID)
	if err != nil || count <= 0 || time.Now().After(budget.deadline) {
		budget.incomplete = true
		return ""
	}
	if count > maxSnapshotFieldLength {
		budget.incomplete = true
	}
	limit := min(count, maxSnapshotFieldLength)
	value, err := tc.GetText(ctx, childID, 0, limit)
	if err != nil {
		budget.incomplete = true
		return ""
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) != limit {
		budget.incomplete = true
	}
	expanded := expandGoEmbeddedText(ctx, tc, childID, value, 0, depth, budget)
	switch roleCode {
	case ATSPIRoleHeading, ATSPIRoleList, ATSPIRoleListItem, ATSPIRoleParagraph,
		ATSPIRoleSection, ATSPIRoleTable, ATSPIRoleTableCell, ATSPIRoleTableRow:
		if budget.characters > 0 {
			expanded += " "
			budget.characters--
		}
	}
	return expanded
}

// ReadDocumentCharacters returns a bounded block of raw characters starting at offset.
func (a *GoAdapter) ReadDocumentCharacters(ctx context.Context, position ObjectReference, offset int) (DocumentCaretText, error) {
	return a.ReadDocumentCaret(ctx, position, offset, DocumentCaretCharacters)
}

// ReadFocusedLine reads the line containing the current caret of focus via
// GoFocusedSnapshotReader and GoTextClient, refusing password controls.
func (a *GoAdapter) ReadFocusedLine(ctx context.Context, focus ObjectID) (DocumentContent, error) {
	if a == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	if !focus.Valid() {
		return DocumentContent{}, ErrStaleObject
	}
	if a.isSecureInputActive() {
		return DocumentContent{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.textClient == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return DocumentContent{}, err
	}
	defer cancel()

	content, err := a.ReadFocusedSnapshot(reqCtx, focus)
	if err != nil {
		return DocumentContent{}, err
	}
	if isPasswordRole(content.Snapshot.Role) {
		return DocumentContent{}, ErrNoDocumentCaret
	}
	count, err := run.textClient.GetCharacterCount(reqCtx, focus)
	if err != nil {
		if IsInterfaceUnsupportedError(err) {
			content.Text = content.Snapshot.Name
			return content, nil
		}
		return DocumentContent{}, err
	}
	if count == 0 {
		return content, nil
	}
	offset, err := run.textClient.GetCaretOffset(reqCtx, focus)
	if err != nil {
		return DocumentContent{}, err
	}
	offset = min(max(0, offset), count)
	rng, err := run.textClient.ReadLineAtCaret(reqCtx, focus, offset)
	if err != nil {
		return DocumentContent{}, err
	}
	content.Start = int(rng.Start)
	content.End = int(rng.End)
	content.RawText = rng.Text
	content.Text = sanitizeSnapshotField(rng.Text)
	return content, nil
}

// ReadFocusedText reads bounded text (up to 1 MiB) from focus via GoTextClient,
// redacting password controls.
func (a *GoAdapter) ReadFocusedText(ctx context.Context, focus ObjectID) (DocumentContent, error) {
	if a == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	if !focus.Valid() {
		return DocumentContent{}, ErrStaleObject
	}
	if a.isSecureInputActive() {
		return DocumentContent{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.textClient == nil {
		return DocumentContent{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return DocumentContent{}, err
	}
	defer cancel()

	content, err := a.ReadFocusedSnapshot(reqCtx, focus)
	if err != nil {
		return DocumentContent{}, err
	}
	if isPasswordRole(content.Snapshot.Role) {
		return content, nil
	}
	count, err := run.textClient.GetCharacterCount(reqCtx, focus)
	if err != nil {
		if IsInterfaceUnsupportedError(err) {
			return content, nil
		}
		return DocumentContent{}, err
	}
	if count == 0 {
		return content, nil
	}
	offset, err := run.textClient.GetCaretOffset(reqCtx, focus)
	if err != nil {
		return DocumentContent{}, err
	}
	start := min(max(0, offset), count)
	if content.Snapshot.Role == "terminal" {
		if rng, lErr := run.textClient.ReadLineAtCaret(reqCtx, focus, start); lErr == nil {
			start = min(max(0, int(rng.Start)), count)
		}
	}
	end := min(count, start+maxGoFocusedTextBytes)
	text, err := run.textClient.GetText(reqCtx, focus, start, end)
	if err != nil {
		return DocumentContent{}, err
	}
	if len(text) > maxGoFocusedTextBytes {
		text = text[:maxGoFocusedTextBytes]
	}
	content.Start = start
	content.End = end
	content.RawText = text
	content.Text = text
	return content, nil
}

// SetFocusedTextCaret moves the caret of focus to offset via GoTextClient while
// refusing secure input and password controls.
func (a *GoAdapter) SetFocusedTextCaret(ctx context.Context, focus ObjectID, offset int) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if !focus.Valid() || offset < 0 {
		return ErrStaleObject
	}
	if a.isSecureInputActive() {
		return ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.textClient == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	if snap, ok := a.lookupCachedSnapshot(focus); ok && isPasswordRole(snap.Role) {
		return ErrNoDocumentCaret
	}
	a.stateMu.Lock()
	if a.navigationEcho == nil {
		a.navigationEcho = make(map[ObjectID]uint8)
	}
	a.navigationEcho[focus] = 7
	a.stateMu.Unlock()

	placed, err := run.textClient.SetCaretOffset(reqCtx, focus, offset)
	if err != nil || !placed {
		a.stateMu.Lock()
		delete(a.navigationEcho, focus)
		a.stateMu.Unlock()
		if err != nil {
			return err
		}
		return ErrNoDocumentCaret
	}
	return nil
}

// ReadCharacterAttributes reads the filtered spoken text attributes at the
// current caret of object via GoTextClient.GetAttributeRun, returning empty
// values for password controls.
func (a *GoAdapter) ReadCharacterAttributes(ctx context.Context, object ObjectID) (CharacterAttributes, error) {
	if a == nil {
		return CharacterAttributes{}, ErrGoAdapterStopped
	}
	if !object.Valid() {
		return CharacterAttributes{}, ErrStaleObject
	}
	if a.isSecureInputActive() {
		return CharacterAttributes{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.textClient == nil {
		return CharacterAttributes{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return CharacterAttributes{}, err
	}
	defer cancel()

	if snap, ok := a.lookupCachedSnapshot(object); ok && isPasswordRole(snap.Role) {
		return CharacterAttributes{Object: object}, nil
	}
	count, err := run.textClient.GetCharacterCount(reqCtx, object)
	if err != nil {
		if IsInterfaceUnsupportedError(err) {
			return CharacterAttributes{Object: object}, nil
		}
		return CharacterAttributes{}, err
	}
	offset := 0
	if count > 0 {
		if caret, cErr := run.textClient.GetCaretOffset(reqCtx, object); cErr == nil && caret > 0 {
			offset = caret
		}
		if offset >= count {
			offset = count - 1
		}
	}
	attrRun, err := run.textClient.GetAttributeRun(reqCtx, object, offset, true)
	if err != nil {
		if IsInterfaceUnsupportedError(err) {
			return CharacterAttributes{Object: object}, nil
		}
		return CharacterAttributes{}, err
	}
	filtered := make(map[string]string)
	for _, key := range goSpokenCharacterAttributeKeys {
		if val := strings.TrimSpace(attrRun.Attributes[key]); val != "" {
			filtered[key] = val
		}
	}
	if len(filtered) == 0 {
		return CharacterAttributes{Object: object}, nil
	}
	return CharacterAttributes{Object: object, Values: filtered}, nil
}

// --- Pure-Go actions and braille routing ---

// AccessibleActions lists deduplicated actions for object via GoActionClient.
func (a *GoAdapter) AccessibleActions(ctx context.Context, object ObjectID) (ActionSet, error) {
	if a == nil {
		return ActionSet{}, ErrGoAdapterStopped
	}
	if !object.Valid() {
		return ActionSet{}, ErrObjectNotFound
	}
	if a.isSecureInputActive() {
		return ActionSet{}, ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil || run.actions == nil {
		return ActionSet{}, ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return ActionSet{}, err
	}
	defer cancel()

	target := ActionTarget{
		Object: object,
		Epoch:  a.Foreground().Epoch,
	}
	if snap, ok := a.lookupCachedSnapshot(object); ok {
		if snap.Defunct {
			return ActionSet{}, ErrStaleObject
		}
		target.Role = snap.Role
	}
	listed, err := run.actions.ListActions(reqCtx, object)
	if err != nil {
		if IsInterfaceUnsupportedError(err) {
			return ActionSet{Target: target}, nil
		}
		return ActionSet{}, err
	}
	result := ActionSet{Target: target}
	seen := make(map[string]bool, len(listed))
	for _, item := range listed {
		name := sanitizeSnapshotField(item.Name)
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		label := sanitizeSnapshotField(item.Description)
		if label == "" {
			label = name
		}
		result.Actions = append(result.Actions, AccessibleAction{Name: name, Label: label})
	}
	return result, nil
}

// PerformAccessibleAction revalidates target and executes the named action via
// GoActionClient, invalidating document ancestry on success.
func (a *GoAdapter) PerformAccessibleAction(ctx context.Context, target ActionTarget, name string) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if !target.Object.Valid() || name == "" {
		return ErrStaleObject
	}
	if a.isSecureInputActive() {
		return ErrStaleObject
	}
	if target.Epoch != a.Foreground().Epoch {
		return ErrStaleObject
	}
	run := a.currentRun()
	if run == nil || run.actions == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return ErrStaleObject
	}
	defer cancel()

	listed, err := run.actions.ListActions(reqCtx, target.Object)
	if err != nil {
		return err
	}
	matchedIndex := -1
	for _, item := range listed {
		if sanitizeSnapshotField(item.Name) == name {
			matchedIndex = item.Index
			break
		}
	}
	if matchedIndex < 0 {
		return ErrStaleObject
	}
	if a.isSecureInputActive() || target.Epoch != a.Foreground().Epoch {
		return ErrStaleObject
	}
	if err := run.actions.DoAction(reqCtx, target.Object, matchedIndex); err != nil {
		return err
	}
	if tree := a.currentDocumentTree(); tree != nil {
		a.treeInvalidations.Add(uint64(tree.markAncestorChildrenChanged(target.Object)))
		a.treeInvalidations.Add(uint64(tree.InvalidateSnapshot(target.Object)))
	}
	return nil
}

func validGoBrailleRoute(snapshot Snapshot, route BrailleRoute) bool {
	return route.Focus.Valid() &&
		snapshot.ID() == route.Focus &&
		!snapshot.Defunct &&
		snapshot.StatesKnown &&
		snapshot.Focused &&
		!isPasswordRole(snapshot.Role) &&
		snapshot.TextCaretKnown &&
		snapshot.BrailleLineStart == route.Start &&
		snapshot.BrailleLine == route.Line &&
		route.Start >= 0 &&
		route.Offset >= route.Start &&
		route.Offset-route.Start <= utf8.RuneCountInString(route.Line)
}

// RouteBraille revalidates route against fresh state and routes the caret via
// GoTextClient or GoDocumentOps.
func (a *GoAdapter) RouteBraille(ctx context.Context, route BrailleRoute) error {
	if a == nil {
		return ErrGoAdapterStopped
	}
	if a.isSecureInputActive() {
		return ErrSecureInputActive
	}
	run := a.currentRun()
	if run == nil {
		return ErrGoAdapterStopped
	}
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return err
	}
	defer cancel()

	if route.Position.Valid() {
		if run.documentOps == nil {
			return ErrGoAdapterStopped
		}
		tree := a.currentDocumentTree()
		if err := goDocumentPositionMatchesFocus(tree, route.Position, route.Focus); err != nil {
			return err
		}
		snap, err := tree.Resolve(route.Position)
		if err != nil {
			return err
		}
		if isPasswordRole(snap.Role) || route.Offset < 0 {
			return ErrStaleObject
		}
		_, err = run.documentOps.PlaceDocumentCaret(reqCtx, route.Position.ID(), snap, route.Offset)
		return err
	}

	if run.focusedSnapshot == nil || run.textClient == nil {
		return ErrGoAdapterStopped
	}
	content, err := a.ReadFocusedSnapshot(reqCtx, route.Focus)
	if err != nil {
		return err
	}
	a.enrichGoBrailleLineSnapshot(reqCtx, run, route.Focus, &content.Snapshot, -1)
	if !validGoBrailleRoute(content.Snapshot, route) {
		return ErrStaleObject
	}
	placed, err := run.textClient.SetCaretOffset(reqCtx, route.Focus, route.Offset)
	if err != nil {
		return err
	}
	if !placed {
		return ErrNoDocumentCaret
	}
	return nil
}
