// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

func encodeTestStateWords(states ...uint32) []uint32 {
	words := []uint32{0, 0}
	for _, state := range states {
		if state >= 128 {
			continue
		}
		idx := int(state / 32)
		for len(words) <= idx {
			words = append(words, 0)
		}
		words[idx] |= 1 << (state % 32)
	}
	return words
}

func encodeTestStateSet(states ...uint32) []any {
	return []any{encodeTestStateWords(states...)}
}

func encodeTestRef(bus, path string) []any {
	return []any{[]any{bus, dbus.ObjectPath(path)}}
}

func startTestGoAdapter(t *testing.T, handler func(ctx context.Context, call DBusCall) ([]any, error)) (*GoAdapter, *fakeOpsCaller) {
	t.Helper()
	caller := &fakeOpsCaller{handler: func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent:
			return nil, nil
		case DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		}
		if handler != nil {
			return handler(ctx, call)
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	}}
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared: caller,
			DialProvider: func(ctx context.Context, address string) (DBusCaller, func() error, error) {
				return caller, nil, nil
			},
		},
		EventTypes:     []string{},
		CaptureTimeout: 250 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("GoAdapter.Start failed: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = adapter.Stop(ctx)
	})
	if run := adapter.currentRun(); run != nil && run.keyboard != nil {
		run.keyboard.PaceDelay = -1
	}
	return adapter, caller
}

func installTestDocumentTree(adapter *GoAdapter, root ObjectID, nodes []TreeNode) *AccessibleTree {
	tree, err := NewAccessibleTree(root, nodes)
	if err != nil {
		panic(err)
	}
	adapter.stateMu.Lock()
	adapter.documentTree = tree
	adapter.stateMu.Unlock()
	return tree
}

func TestGoAdapterOpsNilAndStoppedSafety(t *testing.T) {
	ctx := context.Background()
	obj := NewObjectID(":1.42", "/org/a11y/atspi/accessible/1")
	ref := ObjectReference{id: obj, generation: 1}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	var nilAdapter *GoAdapter
	if got := nilAdapter.Foreground(); got != (ForegroundState{}) {
		t.Fatalf("nil Foreground = %+v, want zero", got)
	}
	if ch := nilAdapter.ForegroundChanges(); ch != nil {
		t.Fatalf("nil ForegroundChanges = %v, want nil", ch)
	}
	if got := nilAdapter.ForegroundTitle(); got != (ForegroundTitle{}) {
		t.Fatalf("nil ForegroundTitle = %+v, want zero", got)
	}
	if ch := nilAdapter.TitleChanges(); ch != nil {
		t.Fatalf("nil TitleChanges = %v, want nil", ch)
	}
	nilAdapter.SetForeground(xorg.Foreground{Known: true, Window: 1})
	nilAdapter.SetForegroundTitle(xorg.WindowTitle{Window: 1, Title: "x"})
	nilAdapter.SetPreferencesProcess(123)
	if nilAdapter.PreferencesProcess() != 0 {
		t.Fatal("nil PreferencesProcess != 0")
	}
	nilAdapter.SetSecureInputActive(true)
	nilAdapter.SetCaptureLogger(logger)
	if nilAdapter.CaptureLogger() != nil {
		t.Fatal("nil CaptureLogger != nil")
	}
	nilAdapter.SetCaptureSoundGeometry(false)
	if nilAdapter.CaptureSoundGeometryEnabled() {
		t.Fatal("nil CaptureSoundGeometryEnabled == true")
	}
	nilAdapter.SetCaptureTextAttributes(true)
	if nilAdapter.CaptureTextAttributesEnabled() {
		t.Fatal("nil CaptureTextAttributesEnabled == true")
	}
	if nilAdapter.EditFieldFocused() {
		t.Fatal("nil EditFieldFocused == true")
	}
	nilAdapter.ObserveEchoFocus(Event{})
	nilAdapter.RetireEchoFocus(FocusedStateEvent, 0, obj)
	if err := nilAdapter.ConfigureLibreOfficeHeader(Snapshot{}, obj, true, false); err == nil {
		t.Fatal("nil ConfigureLibreOfficeHeader succeeded")
	}
	if nilAdapter.Keyboard() != nil || nilAdapter.Transfer() != nil || nilAdapter.FocusedSnapshot() != nil {
		t.Fatal("nil client accessors should be nil")
	}
	if !errors.Is(nilAdapter.TypeText(ctx, "hi"), ErrGoAdapterStopped) {
		t.Fatal("nil TypeText should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadTransferItem(ctx, obj, -1); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadTransferItem should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadFocusedSnapshot(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadFocusedSnapshot should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.CaptureOCRGeometry(ctx, obj, nil); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil CaptureOCRGeometry should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReviewAtPoint(ctx, 1, 1, 10); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReviewAtPoint should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.CaptureDocumentContext(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil CaptureDocumentContext should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.CaptureDocumentSoundGeometry(ctx, ref, ObjectReference{}); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil CaptureDocumentSoundGeometry should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.SetDocumentPosition(ctx, ref, obj), ErrGoAdapterStopped) {
		t.Fatal("nil SetDocumentPosition should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.SetDocumentCaretPosition(ctx, ref, obj, 0), ErrGoAdapterStopped) {
		t.Fatal("nil SetDocumentCaretPosition should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.ActivateDocumentObject(ctx, ref, obj), ErrGoAdapterStopped) {
		t.Fatal("nil ActivateDocumentObject should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadDocumentCaret(ctx, ref, 0, DocumentCaretLine); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadDocumentCaret should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadDocumentCharacters(ctx, ref, 0); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadDocumentCharacters should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadFocusedLine(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadFocusedLine should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadFocusedText(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadFocusedText should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.SetFocusedTextCaret(ctx, obj, 0), ErrGoAdapterStopped) {
		t.Fatal("nil SetFocusedTextCaret should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.ReadCharacterAttributes(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil ReadCharacterAttributes should return ErrGoAdapterStopped")
	}
	if _, err := nilAdapter.AccessibleActions(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("nil AccessibleActions should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.PerformAccessibleAction(ctx, ActionTarget{Object: obj}, "click"), ErrGoAdapterStopped) {
		t.Fatal("nil PerformAccessibleAction should return ErrGoAdapterStopped")
	}
	if !errors.Is(nilAdapter.RouteBraille(ctx, BrailleRoute{Focus: obj}), ErrGoAdapterStopped) {
		t.Fatal("nil RouteBraille should return ErrGoAdapterStopped")
	}

	// Stopped (non-nil) GoAdapter.
	stopped := NewGoAdapter(GoAdapterConfig{})
	if stopped.Keyboard() != nil || stopped.Transfer() != nil || stopped.FocusedSnapshot() != nil {
		t.Fatal("stopped client accessors should be nil")
	}
	if !errors.Is(stopped.TypeText(ctx, "hi"), ErrGoAdapterStopped) {
		t.Fatal("stopped TypeText should return ErrGoAdapterStopped")
	}
	if _, err := stopped.ReadTransferItem(ctx, obj, -1); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("stopped ReadTransferItem should return ErrGoAdapterStopped")
	}
	if _, err := stopped.ReadFocusedSnapshot(ctx, obj); !errors.Is(err, ErrGoAdapterStopped) {
		t.Fatal("stopped ReadFocusedSnapshot should return ErrGoAdapterStopped")
	}
	if _, err := stopped.ReviewAtPoint(ctx, 1, 1, 10); err == nil {
		t.Fatal("stopped ReviewAtPoint should fail")
	}
	if !errors.Is(stopped.RouteBraille(ctx, BrailleRoute{Focus: obj}), ErrGoAdapterStopped) {
		t.Fatal("stopped RouteBraille should return ErrGoAdapterStopped")
	}
}

func TestGoAdapterOpsForegroundTitleConfigEchoAndCalc(t *testing.T) {
	adapter := NewGoAdapter(GoAdapterConfig{})

	// Default config flags match legacy New().
	if !adapter.CaptureSoundGeometryEnabled() {
		t.Fatal("CaptureSoundGeometry should default to true")
	}
	if adapter.CaptureTextAttributesEnabled() {
		t.Fatal("CaptureTextAttributes should default to false")
	}
	adapter.SetCaptureSoundGeometry(false)
	adapter.SetCaptureTextAttributes(true)
	if adapter.CaptureSoundGeometryEnabled() || !adapter.CaptureTextAttributesEnabled() {
		t.Fatal("capture config setters did not persist")
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	adapter.SetCaptureLogger(logger)
	if adapter.CaptureLogger() != logger {
		t.Fatal("CaptureLogger did not return configured logger")
	}

	adapter.SetPreferencesProcess(4242)
	if adapter.PreferencesProcess() != 4242 {
		t.Fatalf("PreferencesProcess = %d, want 4242", adapter.PreferencesProcess())
	}

	// Non-blocking foreground updates and epoch semantics.
	winA := xorg.Foreground{Known: true, Window: 100, PID: 10, X: 0, Y: 0, Width: 800, Height: 600}
	winAMoved := xorg.Foreground{Known: true, Window: 100, PID: 10, X: 50, Y: 50, Width: 900, Height: 700}
	winB := xorg.Foreground{Known: true, Window: 200, PID: 20, X: 0, Y: 0, Width: 800, Height: 600}

	adapter.SetForeground(winA)
	fg1 := adapter.Foreground()
	if fg1.Epoch != 1 || fg1.Client != winA {
		t.Fatalf("initial Foreground = %+v, want epoch 1", fg1)
	}
	// Multiple updates without draining must never block.
	adapter.SetForeground(winAMoved)
	fg2 := adapter.Foreground()
	if fg2.Epoch != 1 || fg2.Client != winAMoved {
		t.Fatalf("moved Foreground = %+v, want epoch unchanged at 1", fg2)
	}
	adapter.SetForeground(winB)
	fg3 := adapter.Foreground()
	if fg3.Epoch != 2 || fg3.Client != winB {
		t.Fatalf("switched Foreground = %+v, want epoch 2", fg3)
	}
	select {
	case <-adapter.ForegroundChanges():
	default:
		t.Fatal("expected ForegroundChanges notification")
	}
	// Duplicate identical state does not notify again.
	adapter.SetForeground(winB)
	select {
	case <-adapter.ForegroundChanges():
		t.Fatal("unexpected duplicate ForegroundChanges notification")
	default:
	}

	// Title updates bind to epoch and remain non-blocking.
	t1 := xorg.WindowTitle{Window: 200, Title: "First"}
	t2 := xorg.WindowTitle{Window: 200, Title: "Second"}
	adapter.SetForegroundTitle(t1)
	adapter.SetForegroundTitle(t2)
	gotTitle := adapter.ForegroundTitle()
	if gotTitle.Title != t2 || gotTitle.Epoch != fg3.Epoch {
		t.Fatalf("ForegroundTitle = %+v, want (%+v, epoch %d)", gotTitle, t2, fg3.Epoch)
	}
	select {
	case <-adapter.TitleChanges():
	default:
		t.Fatal("expected TitleChanges notification")
	}
	adapter.SetForegroundTitle(t2)
	select {
	case <-adapter.TitleChanges():
		t.Fatal("unexpected duplicate TitleChanges notification")
	default:
	}

	// Echo focus tracking.
	bus := ":1.55"
	winID := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	editID := NewObjectID(bus, "/org/a11y/atspi/accessible/edit")
	editSnap := Snapshot{BusName: bus, Path: editID.Path, Role: "text", Editable: true, Focused: true}
	adapter.ObserveEchoFocus(Event{
		Type:       FocusEvent,
		Window:     winID,
		Source:     editSnap,
		Foreground: fg3,
	})
	if !adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused() == true for editable focus")
	}
	// Password or terminal never enable edit echo.
	pwSnap := editSnap
	pwSnap.Role = "password text"
	adapter.ObserveEchoFocus(Event{Type: FocusEvent, Window: winID, Source: pwSnap, Foreground: fg3})
	if adapter.EditFieldFocused() {
		t.Fatal("password text must not report EditFieldFocused")
	}
	// Restore editable and retire on focus loss.
	adapter.ObserveEchoFocus(Event{Type: FocusEvent, Window: winID, Source: editSnap, Foreground: fg3})
	if !adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused() == true after restoring edit focus")
	}
	adapter.RetireEchoFocus(FocusedStateEvent, 0, editID)
	if adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused() == false after retire")
	}
	// Epoch change invalidates stale edit focus without explicit retire.
	adapter.ObserveEchoFocus(Event{Type: FocusEvent, Window: winID, Source: editSnap, Foreground: fg3})
	adapter.SetForeground(winA)
	if adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused() == false after foreground epoch change")
	}

	// LibreOffice Calc header store.
	docID := NewObjectID(bus, "/org/a11y/atspi/accessible/doc")
	cell := Snapshot{
		BusName:            bus,
		Path:               "/org/a11y/atspi/accessible/cell",
		Role:               "table cell",
		ApplicationProcess: "soffice.bin",
		TablePositionKnown: true,
		TableRowIndex:      0,
		TableColumnIndex:   1,
		TablePath:          "/org/a11y/atspi/accessible/sheet",
		LibreOffice: &LibreOfficeContext{
			Document:      docID,
			SheetName:     "Sheet1",
			InSpreadsheet: true,
			Cell:          true,
		},
	}
	if err := adapter.ConfigureLibreOfficeHeader(cell, winID, true, false); err != nil {
		t.Fatalf("ConfigureLibreOfficeHeader failed: %v", err)
	}
	if err := adapter.ConfigureLibreOfficeHeader(cell, winID, false, false); err != nil {
		t.Fatalf("ConfigureLibreOfficeHeader row header failed: %v", err)
	}
	if err := adapter.ConfigureLibreOfficeHeader(cell, winID, true, true); err != nil {
		t.Fatalf("ConfigureLibreOfficeHeader clear column failed: %v", err)
	}
	if err := adapter.ConfigureLibreOfficeHeader(cell, winID, false, true); err != nil {
		t.Fatalf("ConfigureLibreOfficeHeader clear row failed: %v", err)
	}
	// Reject non-Calc snapshot.
	nonCalc := cell
	nonCalc.ApplicationProcess = "gedit"
	if err := adapter.ConfigureLibreOfficeHeader(nonCalc, winID, true, false); err == nil {
		t.Fatal("expected non-Calc ConfigureLibreOfficeHeader to fail")
	}
	// Reject 65th distinct sheet key.
	for i := 0; i < maxGoLibreOfficeHeaderKeys; i++ {
		c := cell
		lo := *cell.LibreOffice
		lo.SheetName = fmt.Sprintf("Sheet%d", i)
		c.LibreOffice = &lo
		if err := adapter.ConfigureLibreOfficeHeader(c, winID, true, false); err != nil {
			t.Fatalf("ConfigureLibreOfficeHeader sheet %d failed: %v", i, err)
		}
	}
	extra := cell
	extraLO := *cell.LibreOffice
	extraLO.SheetName = "Overflow"
	extra.LibreOffice = &extraLO
	if err := adapter.ConfigureLibreOfficeHeader(extra, winID, true, false); err == nil {
		t.Fatal("expected 65th Calc header choice to be rejected")
	}
}

func TestGoAdapterOpsSecureInputGate(t *testing.T) {
	var resetCalls atomic.Int32
	adapter, caller := startTestGoAdapter(t, func(ctx context.Context, call DBusCall) ([]any, error) {
		t.Fatalf("unexpected D-Bus call while secure input active: %s", call.Method)
		return nil, nil
	})
	adapter.cfg.OnReset = func() { resetCalls.Add(1) }

	bus := ":1.77"
	obj := NewObjectID(bus, "/org/a11y/atspi/accessible/target")
	win := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	fg := xorg.Foreground{Known: true, Window: 42, PID: 100, Width: 800, Height: 600}
	adapter.SetForeground(fg)
	adapter.ObserveEchoFocus(Event{
		Type:       FocusEvent,
		Window:     win,
		Source:     Snapshot{BusName: bus, Path: obj.Path, Role: "text", Editable: true, Focused: true},
		Foreground: adapter.Foreground(),
	})
	if !adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused before lock")
	}
	installTestDocumentTree(adapter, obj, []TreeNode{{Snapshot: Snapshot{BusName: bus, Path: obj.Path, Role: "document web"}}})

	epochBefore := adapter.Dispatcher().SecureEpoch()
	resetBefore := adapter.resetEpoch.Load()

	adapter.SetSecureInputActive(true)
	callsBefore := caller.callCount()

	if adapter.Dispatcher().SecureEpoch() <= epochBefore {
		t.Fatal("expected dispatcher SecureEpoch to advance on lock")
	}
	if adapter.resetEpoch.Load() <= resetBefore {
		t.Fatal("expected adapter resetEpoch to advance on lock")
	}
	if resetCalls.Load() == 0 {
		t.Fatal("expected OnReset callback on SetSecureInputActive(true)")
	}
	if adapter.currentDocumentTree() != nil {
		t.Fatal("expected documentTree to be cleared on lock")
	}
	if adapter.EditFieldFocused() {
		t.Fatal("expected EditFieldFocused() == false when locked")
	}

	ctx := context.Background()
	if err := adapter.TypeText(ctx, "hello"); !errors.Is(err, ErrScreenLockActive) {
		t.Fatalf("TypeText while locked = %v, want ErrScreenLockActive", err)
	}
	if _, err := adapter.ReadTransferItem(ctx, obj, -1); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReadTransferItem while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.ReadFocusedSnapshot(ctx, obj); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReadFocusedSnapshot while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.ReadFocusedLine(ctx, obj); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReadFocusedLine while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.ReadFocusedText(ctx, obj); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReadFocusedText while locked = %v, want ErrSecureInputActive", err)
	}
	if err := adapter.SetFocusedTextCaret(ctx, obj, 0); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("SetFocusedTextCaret while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.ReadCharacterAttributes(ctx, obj); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReadCharacterAttributes while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.AccessibleActions(ctx, obj); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("AccessibleActions while locked = %v, want ErrSecureInputActive", err)
	}
	if err := adapter.PerformAccessibleAction(ctx, ActionTarget{Object: obj, Epoch: adapter.Foreground().Epoch}, "click"); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("PerformAccessibleAction while locked = %v, want ErrStaleObject", err)
	}
	if err := adapter.RouteBraille(ctx, BrailleRoute{Focus: obj}); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("RouteBraille while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.CaptureOCRGeometry(ctx, obj, nil); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("CaptureOCRGeometry while locked = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.ReviewAtPoint(ctx, 10, 10, 100); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("ReviewAtPoint while locked = %v, want ErrSecureInputActive", err)
	}
	if caller.callCount() != callsBefore {
		t.Fatalf("expected 0 D-Bus calls while locked, got %d", caller.callCount()-callsBefore)
	}

	// Unlock bumps epoch again and clears the secure flag.
	epochLocked := adapter.Dispatcher().SecureEpoch()
	adapter.SetSecureInputActive(false)
	if adapter.Dispatcher().SecureEpoch() <= epochLocked {
		t.Fatal("expected dispatcher SecureEpoch to advance on unlock")
	}
	if adapter.isSecureInputActive() {
		t.Fatal("expected secure flag cleared on unlock")
	}
}

func TestGoAdapterOpsRuntimeAndGeometryWrappers(t *testing.T) {
	bus := ":1.88"
	appPath := "/org/a11y/atspi/accessible/app"
	winPath := "/org/a11y/atspi/accessible/win"
	childPath := "/org/a11y/atspi/accessible/child"
	pwPath := "/org/a11y/atspi/accessible/pw"
	winID := NewObjectID(bus, winPath)
	childID := NewObjectID(bus, childPath)
	pwID := NewObjectID(bus, pwPath)

	var flipForeground atomic.Bool
	var adapter *GoAdapter
	adapter, caller := startTestGoAdapter(t, func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIGenerateKeyboardEventMethod:
			return nil, nil
		case DBusDaemonInterface + ".GetConnectionUnixProcessID":
			return []any{uint32(500)}, nil
		case ATSPIAccessibleGetRole:
			switch string(call.Path) {
			case appPath:
				return []any{uint32(ATSPIRoleApplication)}, nil
			case winPath:
				return []any{uint32(ATSPIRoleFrame)}, nil
			case pwPath:
				return []any{uint32(ATSPIRolePasswordText)}, nil
			default:
				return []any{uint32(ATSPIRoleEntry)}, nil
			}
		case ATSPIAccessibleGetRoleName:
			switch string(call.Path) {
			case appPath:
				return []any{"application"}, nil
			case winPath:
				return []any{"frame"}, nil
			case pwPath:
				return []any{"password text"}, nil
			default:
				return []any{"entry"}, nil
			}
		case ATSPIAccessibleGetState:
			switch string(call.Path) {
			case winPath:
				return encodeTestStateSet(ATSPIStateActive, ATSPIStateShowing, ATSPIStateVisible), nil
			default:
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateShowing, ATSPIStateVisible), nil
			}
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetChildren:
			if string(call.Path) == ATSPIRootPath {
				return []any{[]ATSPIObjectReference{{BusName: bus, Path: dbus.ObjectPath(appPath)}}}, nil
			}
			if string(call.Path) == appPath {
				return []any{[]ATSPIObjectReference{{BusName: bus, Path: dbus.ObjectPath(winPath)}}}, nil
			}
			return []any{[]ATSPIObjectReference{}}, nil
		case ATSPIAccessibleGetChildAtIndex:
			idx, _ := call.Args[0].(int32)
			if string(call.Path) == ATSPIRootPath && idx == 0 {
				return encodeTestRef(bus, appPath), nil
			}
			if string(call.Path) == appPath && idx == 0 {
				return encodeTestRef(bus, winPath), nil
			}
			return encodeTestRef("", ATSPINullPath), nil
		case ATSPIComponentContains:
			return []any{true}, nil
		case ATSPIComponentGetExtents:
			if flipForeground.Load() && string(call.Path) == winPath {
				adapter.SetForeground(xorg.Foreground{Known: true, Window: 999, PID: 500, Width: 800, Height: 600})
			}
			if string(call.Path) == winPath {
				return []any{[]any{int32(0), int32(0), int32(800), int32(600)}}, nil
			}
			return []any{[]any{int32(100), int32(100), int32(200), int32(40)}}, nil
		case ATSPIComponentGetAtPoint:
			if string(call.Path) == winPath {
				return encodeTestRef(bus, childPath), nil
			}
			return encodeTestRef("", ATSPINullPath), nil
		case ATSPITextGetOffsetAtPoint:
			return []any{int32(2)}, nil
		case ATSPITextGetNSelections:
			return []any{int32(0)}, nil
		case ATSPITextGetCaretOffset, ATSPITextGetCharacterCount:
			t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
		case ATSPITextGetStringAtOffset:
			gran, _ := call.Args[1].(uint32)
			if gran == ATSPITextGranularityWord {
				return []any{"hello", int32(0), int32(5)}, nil
			}
			return []any{"hello world", int32(0), int32(11)}, nil
		case ATSPITextGetText:
			if string(call.Path) == pwPath {
				return []any{"secret123"}, nil
			}
			return []any{"hello world"}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch {
			case iface == ATSPITextIface && prop == atspiTextCaretOffset:
				return []any{dbus.MakeVariant(int32(2))}, nil
			case iface == ATSPITextIface && prop == atspiTextCharacterCount:
				return []any{dbus.MakeVariant(int32(11))}, nil
			case iface == ATSPIAccessibleIface && prop == "ChildCount":
				if string(call.Path) == ATSPIRootPath || string(call.Path) == appPath {
					return []any{dbus.MakeVariant(int32(1))}, nil
				}
				return []any{dbus.MakeVariant(int32(0))}, nil
			case iface == ATSPIAccessibleIface && prop == "Name":
				return []any{dbus.MakeVariant("Input")}, nil
			case iface == ATSPIAccessibleIface && prop == "Parent":
				if string(call.Path) == childPath || string(call.Path) == pwPath {
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(winPath)})}, nil
				}
				if string(call.Path) == winPath {
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(appPath)})}, nil
				}
				return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(ATSPINullPath)})}, nil
			case iface == ATSPIAccessibleIface && prop == "Interfaces":
				return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface})}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	ctx := context.Background()
	fg := xorg.Foreground{
		Known: true, Window: 77, PID: 500,
		X: 0, Y: 0, Width: 800, Height: 600,
		OuterX: 0, OuterY: 0, OuterWidth: 800, OuterHeight: 600,
	}
	adapter.SetForeground(fg)

	// TypeText.
	if err := adapter.TypeText(ctx, "ab"); err != nil {
		t.Fatalf("TypeText failed: %v", err)
	}
	if got := len(caller.methodCalls(ATSPIGenerateKeyboardEventMethod)); got != 2 {
		t.Fatalf("GenerateKeyboardEvent calls = %d, want 2", got)
	}

	// ReadTransferItem.
	item, err := adapter.ReadTransferItem(ctx, childID, -1)
	if err != nil {
		t.Fatalf("ReadTransferItem failed: %v", err)
	}
	if item.Text != "hello world" {
		t.Fatalf("TransferItem.Text = %q, want %q", item.Text, "hello world")
	}

	// ReadFocusedSnapshot (normal + password redaction).
	snapContent, err := adapter.ReadFocusedSnapshot(ctx, childID)
	if err != nil {
		t.Fatalf("ReadFocusedSnapshot failed: %v", err)
	}
	if snapContent.Snapshot.ID() != childID {
		t.Fatalf("snapshot ID = %v, want %v", snapContent.Snapshot.ID(), childID)
	}
	if len(snapContent.SourceContext) == 0 {
		t.Fatal("expected non-empty SourceContext")
	}
	pwContent, err := adapter.ReadFocusedSnapshot(ctx, pwID)
	if err != nil {
		t.Fatalf("ReadFocusedSnapshot(password) failed: %v", err)
	}
	if pwContent.Snapshot.Text != "" {
		t.Fatalf("expected password text redacted, got %q", pwContent.Snapshot.Text)
	}

	// CaptureOCRGeometry (valid + stale zone + epoch change).
	ocr, err := adapter.CaptureOCRGeometry(ctx, childID, nil)
	if err != nil {
		t.Fatalf("CaptureOCRGeometry failed: %v", err)
	}
	wantScreen := image.Rect(100, 100, 300, 140)
	if ocr.ScreenBounds != wantScreen {
		t.Fatalf("OCR ScreenBounds = %v, want %v", ocr.ScreenBounds, wantScreen)
	}
	zone := Rectangle{X: 110, Y: 110, Width: 50, Height: 20}
	ocrZone, err := adapter.CaptureOCRGeometry(ctx, childID, &zone)
	if err != nil {
		t.Fatalf("CaptureOCRGeometry(zone) failed: %v", err)
	}
	if ocrZone.ScreenBounds != image.Rect(110, 110, 160, 130) {
		t.Fatalf("OCR zone ScreenBounds = %v, want (110,110)-(160,130)", ocrZone.ScreenBounds)
	}
	badZone := Rectangle{X: 50, Y: 50, Width: 200, Height: 200}
	if _, err := adapter.CaptureOCRGeometry(ctx, childID, &badZone); !errors.Is(err, ErrStaleGeometry) {
		t.Fatalf("CaptureOCRGeometry(badZone) = %v, want ErrStaleGeometry", err)
	}
	flipForeground.Store(true)
	if _, err := adapter.CaptureOCRGeometry(ctx, childID, nil); !errors.Is(err, ErrStaleGeometry) {
		t.Fatalf("CaptureOCRGeometry(epochChange) = %v, want ErrStaleGeometry", err)
	}
	flipForeground.Store(false)
	adapter.SetForeground(fg)

	// ReviewAtPoint.
	review, err := adapter.ReviewAtPoint(ctx, 120, 120, 500)
	if err != nil {
		t.Fatalf("ReviewAtPoint failed: %v", err)
	}
	if review.Window != winID || review.Snapshot.ID() != childID {
		t.Fatalf("ReviewAtPoint = (win=%v, obj=%v), want (%v, %v)", review.Window, review.Snapshot.ID(), winID, childID)
	}
	if review.Word != "hello" || review.Line != "hello world" || review.Offset != 2 {
		t.Fatalf("ReviewAtPoint text = (%q, %q, %d), want (hello, hello world, 2)", review.Word, review.Line, review.Offset)
	}
}

func TestGoAdapterOpsDocumentTextActionsAndBraille(t *testing.T) {
	bus := ":1.99"
	docPath := "/org/a11y/atspi/accessible/doc"
	linkPath := "/org/a11y/atspi/accessible/link"
	chromePath := "/org/a11y/atspi/accessible/chrome_combo"
	docID := NewObjectID(bus, docPath)
	linkID := NewObjectID(bus, linkPath)
	chromeID := NewObjectID(bus, chromePath)

	var scrollCalls, caretCalls, doActionCalls atomic.Int32
	adapter, _ := startTestGoAdapter(t, func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIAccessibleGetRole:
			switch string(call.Path) {
			case docPath:
				return []any{uint32(ATSPIRoleDocumentWeb)}, nil
			case chromePath:
				return []any{uint32(ATSPIRoleComboBox)}, nil
			default:
				return []any{uint32(ATSPIRoleLink)}, nil
			}
		case ATSPIAccessibleGetRoleName:
			switch string(call.Path) {
			case docPath:
				return []any{"document web"}, nil
			case chromePath:
				return []any{"combo box"}, nil
			default:
				return []any{"link"}, nil
			}
		case ATSPIAccessibleGetState:
			return encodeTestStateSet(ATSPIStateFocused, ATSPIStateShowing, ATSPIStateVisible), nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIComponentGetExtents:
			return []any{[]any{int32(10), int32(20), int32(100), int32(30)}}, nil
		case ATSPIComponentScrollTo:
			scrollCalls.Add(1)
			return []any{true}, nil
		case ATSPIComponentGrabFocus:
			return []any{true}, nil
		case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
			t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
		case ATSPITextIface + ".SetCaretOffset":
			caretCalls.Add(1)
			return []any{true}, nil
		case ATSPITextGetNSelections:
			return []any{int32(0)}, nil
		case ATSPITextGetText:
			return []any{"hello world"}, nil
		case ATSPITextGetStringAtOffset:
			gran, _ := call.Args[1].(uint32)
			switch gran {
			case ATSPITextGranularityChar:
				return []any{"l", int32(3), int32(4)}, nil
			case ATSPITextGranularityWord:
				return []any{"hello", int32(0), int32(5)}, nil
			default:
				return []any{"hello world", int32(0), int32(11)}, nil
			}
		case ATSPITextGetAttributeRun:
			return []any{map[string]string{
				"weight":        "700",
				"style":         "italic",
				"custom-ignore": "drop-me",
			}, int32(0), int32(5)}, nil
		case ATSPIActionIface + ".GetName":
			return []any{"click"}, nil
		case ATSPIActionIface + ".GetDescription":
			return []any{"Activate link"}, nil
		case ATSPIActionIface + ".GetKeyBinding":
			return []any{""}, nil
		case ATSPIActionIface + ".DoAction":
			doActionCalls.Add(1)
			return []any{true}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch {
			case iface == ATSPITextIface && prop == atspiTextCharacterCount:
				return []any{dbus.MakeVariant(int32(11))}, nil
			case iface == ATSPITextIface && prop == atspiTextCaretOffset:
				return []any{dbus.MakeVariant(int32(3))}, nil
			case iface == ATSPIActionIface && prop == "NActions":
				return []any{dbus.MakeVariant(int32(1))}, nil
			case iface == ATSPIAccessibleIface && prop == "Name":
				return []any{dbus.MakeVariant("Example")}, nil
			case iface == ATSPIAccessibleIface && prop == "Parent":
				if string(call.Path) == linkPath {
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(docPath)})}, nil
				}
				return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(ATSPINullPath)})}, nil
			case iface == ATSPIAccessibleIface && prop == "Interfaces":
				return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface, ATSPIActionIface})}, nil
			case iface == ATSPIAccessibleIface && prop == "ChildCount":
				return []any{dbus.MakeVariant(int32(0))}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	ctx := context.Background()
	tree := installTestDocumentTree(adapter, docID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: docPath, Role: "document web", StatesKnown: true, Showing: true, Visible: true},
			Children: []ObjectID{linkID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: linkPath, Role: "link", Name: "Example", SupportsClick: true, StatesKnown: true, Focused: true, Showing: true, Visible: true},
		},
	})
	linkRef, err := tree.Reference(linkID)
	if err != nil {
		t.Fatalf("tree.Reference failed: %v", err)
	}

	// CaptureDocumentContext.
	docCtx, err := adapter.CaptureDocumentContext(ctx, linkID)
	if err != nil {
		t.Fatalf("CaptureDocumentContext failed: %v", err)
	}
	if !docCtx.Document.Valid() || !docCtx.TopLevel.Valid() {
		t.Fatalf("DocumentContext invalid refs: Document=%+v TopLevel=%+v", docCtx.Document, docCtx.TopLevel)
	}
	if docCtx.Document.ID() != docID || docCtx.TopLevel.ID() != docID {
		t.Fatalf("DocumentContext = (doc=%v top=%v), want %v", docCtx.Document.ID(), docCtx.TopLevel.ID(), docID)
	}
	// CaptureDocumentContext without an installed documentTree still returns valid refs
	// when the focus object is retained.
	adapter.retainFocusObject(linkID)
	adapter.stateMu.Lock()
	savedTree := adapter.documentTree
	adapter.documentTree = nil
	adapter.stateMu.Unlock()
	noTreeCtx, err := adapter.CaptureDocumentContext(ctx, linkID)
	adapter.stateMu.Lock()
	adapter.documentTree = savedTree
	adapter.stateMu.Unlock()
	if err != nil {
		t.Fatalf("CaptureDocumentContext (no documentTree) failed: %v", err)
	}
	if !noTreeCtx.Document.Valid() || !noTreeCtx.TopLevel.Valid() {
		t.Fatalf("DocumentContext (no documentTree) invalid refs: Document=%+v TopLevel=%+v", noTreeCtx.Document, noTreeCtx.TopLevel)
	}
	if noTreeCtx.Document.ID() != docID || noTreeCtx.TopLevel.ID() != docID {
		t.Fatalf("DocumentContext (no documentTree) = (doc=%v top=%v), want %v", noTreeCtx.Document.ID(), noTreeCtx.TopLevel.ID(), docID)
	}
	// Retained non-document chrome node returns ErrNotInDocument.
	adapter.retainFocusObject(chromeID)
	if _, err := adapter.CaptureDocumentContext(ctx, chromeID); !errors.Is(err, ErrNotInDocument) {
		t.Fatalf("CaptureDocumentContext(chrome combo box) = %v, want ErrNotInDocument", err)
	}
	// Unretained object returns ErrObjectNotFound without D-Bus calls.
	unretainedID := NewObjectID(bus, "/org/a11y/atspi/accessible/unretained")
	if _, err := adapter.CaptureDocumentContext(ctx, unretainedID); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("CaptureDocumentContext(unretained) = %v, want ErrObjectNotFound", err)
	}

	// CaptureDocumentSoundGeometry respects toggle.
	adapter.SetCaptureSoundGeometry(false)
	sgOff, err := adapter.CaptureDocumentSoundGeometry(ctx, linkRef, ObjectReference{})
	if err != nil || sgOff != ([2]SoundGeometry{}) {
		t.Fatalf("sound geometry while disabled = (%+v, %v), want zero", sgOff, err)
	}
	adapter.SetCaptureSoundGeometry(true)
	sgOn, err := adapter.CaptureDocumentSoundGeometry(ctx, linkRef, ObjectReference{})
	if err != nil || !sgOn[0].ObjectKnown {
		t.Fatalf("sound geometry while enabled = (%+v, %v), want known bounds", sgOn, err)
	}

	// SetDocumentPosition / SetDocumentCaretPosition.
	if err := adapter.SetDocumentPosition(ctx, linkRef, linkID); err != nil {
		t.Fatalf("SetDocumentPosition failed: %v", err)
	}
	if scrollCalls.Load() == 0 {
		t.Fatal("expected ScrollTo call")
	}
	if err := adapter.SetDocumentCaretPosition(ctx, linkRef, linkID, 2); err != nil {
		t.Fatalf("SetDocumentCaretPosition failed: %v", err)
	}

	// ReadDocumentCaret / ReadDocumentCharacters (before activation invalidates linkRef).
	line, err := adapter.ReadDocumentCaret(ctx, linkRef, 3, DocumentCaretLine)
	if err != nil || line.Text != "hello world" {
		t.Fatalf("ReadDocumentCaret(line) = (%+v, %v)", line, err)
	}
	rem, err := adapter.ReadDocumentCaret(ctx, linkRef, 6, DocumentCaretLineRemainder)
	if err != nil || rem.Text != "world" {
		t.Fatalf("ReadDocumentCaret(remainder) = (%+v, %v), want world", rem, err)
	}
	chars, err := adapter.ReadDocumentCharacters(ctx, linkRef, 0)
	if err != nil || !strings.HasPrefix(chars.Text, "hello") {
		t.Fatalf("ReadDocumentCharacters = (%+v, %v)", chars, err)
	}

	// RouteBraille (document route) while linkRef is valid.
	caretBefore := caretCalls.Load()
	if err := adapter.RouteBraille(ctx, BrailleRoute{Focus: linkID, Position: linkRef, Offset: 1}); err != nil {
		t.Fatalf("RouteBraille(document) failed: %v", err)
	}
	if caretCalls.Load() <= caretBefore {
		t.Fatal("expected SetCaretOffset call from RouteBraille")
	}

	// ActivateDocumentObject invalidates the snapshot and bumps TreeInvalidations.
	invBefore := adapter.TreeInvalidations()
	if err := adapter.ActivateDocumentObject(ctx, linkRef, linkID); err != nil {
		t.Fatalf("ActivateDocumentObject failed: %v", err)
	}
	if adapter.TreeInvalidations() <= invBefore {
		t.Fatal("expected TreeInvalidations bump after ActivateDocumentObject")
	}

	// ReadFocusedLine / ReadFocusedText / SetFocusedTextCaret.
	fLine, err := adapter.ReadFocusedLine(ctx, linkID)
	if err != nil || fLine.Text != "hello world" {
		t.Fatalf("ReadFocusedLine = (%+v, %v)", fLine, err)
	}
	fText, err := adapter.ReadFocusedText(ctx, linkID)
	if err != nil || fText.Text != "hello world" {
		t.Fatalf("ReadFocusedText = (%+v, %v)", fText, err)
	}
	if err := adapter.SetFocusedTextCaret(ctx, linkID, 4); err != nil {
		t.Fatalf("SetFocusedTextCaret failed: %v", err)
	}

	// ReadCharacterAttributes filters to spoken keys.
	attrs, err := adapter.ReadCharacterAttributes(ctx, linkID)
	if err != nil {
		t.Fatalf("ReadCharacterAttributes failed: %v", err)
	}
	wantAttrs := map[string]string{"weight": "700", "style": "italic"}
	if !reflect.DeepEqual(attrs.Values, wantAttrs) {
		t.Fatalf("ReadCharacterAttributes = %v, want %v", attrs.Values, wantAttrs)
	}

	// AccessibleActions / PerformAccessibleAction.
	actionSet, err := adapter.AccessibleActions(ctx, linkID)
	if err != nil || len(actionSet.Actions) != 1 || actionSet.Actions[0].Name != "click" {
		t.Fatalf("AccessibleActions = (%+v, %v)", actionSet, err)
	}
	// Install a fresh document tree to confirm PerformAccessibleAction bumps TreeInvalidations.
	installTestDocumentTree(adapter, docID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: docPath, Role: "document web", StatesKnown: true, Showing: true, Visible: true},
			Children: []ObjectID{linkID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: linkPath, Role: "link", Name: "Example", SupportsClick: true, StatesKnown: true, Focused: true, Showing: true, Visible: true},
		},
	})
	invBefore = adapter.TreeInvalidations()
	if err := adapter.PerformAccessibleAction(ctx, actionSet.Target, "click"); err != nil {
		t.Fatalf("PerformAccessibleAction failed: %v", err)
	}
	if doActionCalls.Load() == 0 {
		t.Fatal("expected DoAction call")
	}
	if adapter.TreeInvalidations() <= invBefore {
		t.Fatal("expected TreeInvalidations bump after PerformAccessibleAction")
	}

	// Stale epoch rejected.
	stale := actionSet.Target
	stale.Epoch++
	if err := adapter.PerformAccessibleAction(ctx, stale, "click"); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("PerformAccessibleAction(stale epoch) = %v, want ErrStaleObject", err)
	}
}

func TestGoAdapterOpsAtomicForegroundAndTitle(t *testing.T) {
	adapter := NewGoAdapter(GoAdapterConfig{})

	const workers = 8
	const iters = 200
	done := make(chan struct{})
	var lastEpoch atomic.Uint64

	go func() {
		for {
			select {
			case <-done:
				return
			default:
				_ = adapter.Foreground()
				_ = adapter.ForegroundTitle()
			}
		}
	}()

	errCh := make(chan error, workers)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 1; i <= iters; i++ {
				win := uint64(id*10000 + i)
				adapter.SetForeground(xorg.Foreground{Known: true, Window: win, PID: id + 1})
				adapter.SetForegroundTitle(xorg.WindowTitle{Window: win, Title: fmt.Sprintf("title-%d", win)})
				fg := adapter.Foreground()
				for {
					prev := lastEpoch.Load()
					if fg.Epoch <= prev || lastEpoch.CompareAndSwap(prev, fg.Epoch) {
						break
					}
				}
			}
			errCh <- nil
		}(w)
	}
	wg.Wait()
	close(done)

	fg := adapter.Foreground()
	if fg.Epoch == 0 {
		t.Fatal("expected positive foreground epoch after concurrent updates")
	}
	title := adapter.ForegroundTitle()
	if title.Epoch > fg.Epoch {
		t.Fatalf("title epoch %d exceeded foreground epoch %d", title.Epoch, fg.Epoch)
	}
}

func TestGoAdapterOpsSecureUnlockRecovery(t *testing.T) {
	adapter, _ := startTestGoAdapter(t, func(ctx context.Context, call DBusCall) ([]any, error) {
		t.Fatalf("unexpected D-Bus call during secure lock/unlock: %s", call.Method)
		return nil, nil
	})

	bus := ":1.78"
	winID := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	editID := NewObjectID(bus, "/org/a11y/atspi/accessible/edit")
	fg := xorg.Foreground{Known: true, Window: 424, PID: 100, Width: 800, Height: 600}
	adapter.SetForeground(fg)
	installTestDocumentTree(adapter, winID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Inbox", Description: "Mail Window", StatesKnown: true, Active: true},
			Children: []ObjectID{editID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: editID.Path, Role: "text", Name: "Subject", Text: "TOP SECRET BODY", ValueText: "SECRET VALUE", Editable: true, Focused: true, StatesKnown: true},
		},
	})
	adapter.ObserveEchoFocus(Event{
		Type:       FocusEvent,
		Window:     winID,
		Source:     Snapshot{BusName: bus, Path: editID.Path, Role: "text", Editable: true, Focused: true},
		Foreground: adapter.Foreground(),
	})

	adapter.SetSecureInputActive(true)
	// Ensure no stale events sit in queue after lock.
	select {
	case ev := <-adapter.Events():
		t.Fatalf("unexpected event queued while locked: %+v", ev)
	default:
	}

	adapter.SetSecureInputActive(false)
	select {
	case ev := <-adapter.Events():
		if ev.Type != WindowActivatedEvent {
			t.Fatalf("unlock recovery event type = %q, want %q", ev.Type, WindowActivatedEvent)
		}
		if ev.Window != winID {
			t.Fatalf("unlock recovery Window = %v, want %v", ev.Window, winID)
		}
		if ev.WindowDescription != "Mail Window" {
			t.Fatalf("unlock recovery WindowDescription = %q, want %q", ev.WindowDescription, "Mail Window")
		}
		if ev.Source.ID() != editID || ev.Source.Role != "text" {
			t.Fatalf("unlock recovery Source = %+v, want id=%v role=text", ev.Source, editID)
		}
		if ev.Source.Text != "" || ev.Source.ValueText != "" || ev.Source.Name != "" {
			t.Fatalf("unlock recovery must not leak sensitive text/value/name: %+v", ev.Source)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for unlock recovery WindowActivatedEvent")
	}

	// Second unlock without a prior lock does not emit a duplicate recovery event.
	adapter.SetSecureInputActive(false)
	select {
	case ev := <-adapter.Events():
		t.Fatalf("unexpected duplicate unlock recovery event: %+v", ev)
	default:
	}
}

func TestGoAdapterRouteBrailleRevalidatesLiveLine(t *testing.T) {
	bus := ":1.brailleroute"
	editID := NewObjectID(bus, "/org/a11y/atspi/accessible/edit")

	var focused atomic.Bool
	focused.Store(true)
	var setCaretOffset atomic.Int32
	setCaretOffset.Store(-1)

	adapter, _ := startTestGoAdapter(t, func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIAccessibleGetRoleName:
			if string(call.Path) == editID.Path {
				return []any{"text"}, nil
			}
			return []any{"application"}, nil
		case ATSPIAccessibleGetRole:
			if string(call.Path) == editID.Path {
				return []any{uint32(ATSPIRoleText)}, nil
			}
			return []any{uint32(ATSPIRoleApplication)}, nil
		case ATSPIAccessibleGetState:
			if focused.Load() {
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateEditable), nil
			}
			return encodeTestStateSet(ATSPIStateEditable), nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetInterfaces:
			return []any{[]string{ATSPIAccessibleIface, ATSPITextIface}}, nil
		case ATSPITextIface + ".GetCaretOffset":
			return []any{int32(6)}, nil
		case ATSPITextIface + ".GetStringAtOffset":
			return []any{"Caret 猫 text", int32(0), int32(12)}, nil
		case ATSPITextIface + ".SetCaretOffset":
			if len(call.Args) == 1 {
				if off, ok := call.Args[0].(int32); ok {
					setCaretOffset.Store(off)
				}
			}
			return []any{true}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch iface + "." + prop {
			case ATSPIAccessibleIface + ".Name":
				return []any{dbus.MakeVariant("Caret review probe")}, nil
			case ATSPIAccessibleIface + ".Parent":
				return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(ATSPINullPath)})}, nil
			case ATSPITextIface + ".CharacterCount":
				return []any{dbus.MakeVariant(int32(12))}, nil
			case ATSPITextIface + ".CaretOffset":
				return []any{dbus.MakeVariant(int32(6))}, nil
			}
			return []any{dbus.MakeVariant("")}, nil
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	route := BrailleRoute{Focus: editID, Line: "Caret 猫 text", Start: 0, Offset: 1}
	if err := adapter.RouteBraille(context.Background(), route); err != nil {
		t.Fatalf("RouteBraille valid route failed: %v", err)
	}
	if got := setCaretOffset.Load(); got != 1 {
		t.Fatalf("SetCaretOffset = %d, want 1", got)
	}

	// Stale line text must fail with ErrStaleObject without moving the caret.
	setCaretOffset.Store(-1)
	staleLine := route
	staleLine.Line = "Old text"
	if err := adapter.RouteBraille(context.Background(), staleLine); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("RouteBraille stale line err = %v, want ErrStaleObject", err)
	}
	if got := setCaretOffset.Load(); got != -1 {
		t.Fatalf("SetCaretOffset called on stale line: %d", got)
	}

	// Unfocused object must fail with ErrStaleObject without moving the caret.
	focused.Store(false)
	if err := adapter.RouteBraille(context.Background(), route); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("RouteBraille unfocused err = %v, want ErrStaleObject", err)
	}
	if got := setCaretOffset.Load(); got != -1 {
		t.Fatalf("SetCaretOffset called on unfocused object: %d", got)
	}
}
