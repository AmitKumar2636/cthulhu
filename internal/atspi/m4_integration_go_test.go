// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

func TestGoAdapterM4Integration(t *testing.T) {
	const (
		bus       = ":1.200"
		appPath   = ATSPIRootPath
		winPath   = "/org/a11y/atspi/accessible/win1"
		docPath   = "/org/a11y/atspi/accessible/doc1"
		btnPath   = "/org/a11y/atspi/accessible/btn1"
		tablePath = "/org/a11y/atspi/accessible/table1"
	)

	desktopID := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	appID := ObjectID{BusName: bus, Path: appPath}
	winID := ObjectID{BusName: bus, Path: winPath}
	docID := ObjectID{BusName: bus, Path: docPath}
	btnID := ObjectID{BusName: bus, Path: btnPath}
	tableID := ObjectID{BusName: bus, Path: tablePath}

	var getAppCalls atomic.Int32
	var appNameCalls atomic.Int32

	makeStateBits := func(states ...uint32) []uint32 {
		bits := []uint32{0, 0}
		for _, s := range states {
			bits[s/32] |= 1 << (s % 32)
		}
		return bits
	}
	activeVisibleShowing := makeStateBits(ATSPIStateActive, ATSPIStateVisible, ATSPIStateShowing)

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == ATSPIRegistryBusName && call.Path == dbus.ObjectPath(ATSPIRootPath) && call.Method == ATSPIAccessibleGetChildren {
			return []any{[]any{[]any{appID.BusName, dbus.ObjectPath(appID.Path)}}}, nil
		}
		switch call.Method {
		case ATSPIApplicationBusAddress:
			return []any{""}, nil
		case CacheGetItemsMethod:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
		case ATSPIAccessibleGetApplication:
			getAppCalls.Add(1)
			return []any{[]any{appID.BusName, dbus.ObjectPath(appID.Path)}}, nil
		case ATSPIAccessibleGetInterfaces:
			switch string(call.Path) {
			case docPath:
				return []any{[]string{ATSPIAccessibleIface, ATSPIDocumentIface, ATSPITextIface, ATSPIComponentIface}}, nil
			case btnPath:
				return []any{[]string{ATSPIAccessibleIface, ATSPIActionIface}}, nil
			default:
				return []any{[]string{ATSPIAccessibleIface}}, nil
			}
		case ATSPIAccessibleGetRole:
			switch string(call.Path) {
			case winPath:
				return []any{ATSPIRoleFrame}, nil
			case docPath:
				return []any{ATSPIRoleDocumentWeb}, nil
			case btnPath:
				return []any{ATSPIRolePushButton}, nil
			case tablePath:
				return []any{ATSPIRoleTable}, nil
			default:
				return []any{ATSPIRoleApplication}, nil
			}
		case ATSPIAccessibleGetRoleName:
			switch string(call.Path) {
			case docPath:
				return []any{"document web"}, nil
			case btnPath:
				return []any{"push button"}, nil
			default:
				return []any{"application"}, nil
			}
		case ATSPIAccessibleGetState:
			return []any{activeVisibleShowing}, nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetChildren:
			switch string(call.Path) {
			case appPath:
				return []any{[]any{[]any{winID.BusName, dbus.ObjectPath(winID.Path)}}}, nil
			case docPath:
				return []any{[]any{[]any{btnID.BusName, dbus.ObjectPath(btnID.Path)}}}, nil
			default:
				return []any{[]any{}}, nil
			}
		case dbusPropertiesGetMethod:
			if len(call.Args) != 2 {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs"}
			}
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch {
			case iface == ATSPIAccessibleIface && prop == "Name":
				switch string(call.Path) {
				case appPath:
					appNameCalls.Add(1)
					return []any{dbus.MakeVariant("Firefox")}, nil
				case winPath:
					return []any{dbus.MakeVariant("Example Window")}, nil
				case docPath:
					return []any{dbus.MakeVariant("Example Doc")}, nil
				case btnPath:
					return []any{dbus.MakeVariant("Submit")}, nil
				}
			case iface == ATSPIAccessibleIface && prop == "Description":
				return []any{dbus.MakeVariant("")}, nil
			case iface == ATSPIAccessibleIface && prop == "ChildCount":
				if string(call.Path) == docPath {
					return []any{dbus.MakeVariant(int32(1))}, nil
				}
				return []any{dbus.MakeVariant(int32(0))}, nil
			case iface == ATSPIAccessibleIface && prop == "Parent":
				if string(call.Path) == btnPath {
					return []any{dbus.MakeVariant([]any{docID.BusName, dbus.ObjectPath(docID.Path)})}, nil
				}
				return []any{dbus.MakeVariant([]any{ATSPIRegistryBusName, dbus.ObjectPath(ATSPIRootPath)})}, nil
			case iface == ATSPIApplicationIface && prop == "ToolkitName":
				return []any{dbus.MakeVariant("Gecko")}, nil
			case iface == ATSPIApplicationIface && prop == "Version":
				return []any{dbus.MakeVariant("128.0")}, nil
			case iface == ATSPIActionIface && prop == "NActions":
				if string(call.Path) == btnPath {
					return []any{dbus.MakeVariant(int32(1))}, nil
				}
				return []any{dbus.MakeVariant(int32(0))}, nil
			case iface == ATSPITableIface && prop == "NRows":
				return []any{dbus.MakeVariant(int32(2))}, nil
			case iface == ATSPITableIface && prop == "NColumns":
				return []any{dbus.MakeVariant(int32(3))}, nil
			case iface == ATSPITextIface && prop == atspiTextCharacterCount:
				return []any{dbus.MakeVariant(int32(11))}, nil
			case iface == ATSPIValueIface:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
		case ATSPITextGetText:
			const sample = "Hello world"
			if len(call.Args) == 2 {
				start, okS := call.Args[0].(int32)
				end, okE := call.Args[1].(int32)
				if okS && okE && start >= 0 && int(start) <= len(sample) {
					if end < 0 || int(end) > len(sample) {
						end = int32(len(sample))
					}
					if end >= start {
						return []any{sample[start:end]}, nil
					}
				}
			}
			return []any{sample}, nil
		case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
			t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
		case ATSPIDocumentGetLocale:
			return []any{"en-US"}, nil
		case atspiActionGetNameMethod:
			return []any{"click"}, nil
		case atspiActionGetDescriptionMethod:
			return []any{"Press button"}, nil
		case atspiActionGetKeyBindMethod:
			return []any{"Alt+S"}, nil
		case ATSPITableGetSelectedRows:
			return []any{[]int32{1}}, nil
		case ATSPITableGetSelectedColumns:
			return []any{[]int32{2}}, nil
		case ATSPIComponentGetExtents:
			return []any{[]any{int32(10), int32(20), int32(800), int32(600)}}, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:      GoBackendTransport{Shared: caller},
		EventTypes:     []string{},
		CaptureTimeout: time.Second,
	})

	// All M4 client accessors must be nil before Start.
	assertClientsNil := func(label string) {
		t.Helper()
		if adapter.Text() != nil || adapter.DocumentOps() != nil ||
			adapter.Actions() != nil || adapter.Selections() != nil ||
			adapter.Values() != nil || adapter.Tables() != nil ||
			adapter.Geometry() != nil || adapter.WindowSwitcher() != nil {
			t.Fatalf("%s: expected all M4 client accessors to be nil when stopped", label)
		}
	}
	assertClientsNil("before Start")
	var nilAdapter *GoAdapter
	if nilAdapter.Text() != nil || nilAdapter.DocumentOps() != nil ||
		nilAdapter.Actions() != nil || nilAdapter.Selections() != nil ||
		nilAdapter.Values() != nil || nilAdapter.Tables() != nil ||
		nilAdapter.Geometry() != nil || nilAdapter.WindowSwitcher() != nil {
		t.Fatal("expected nil *GoAdapter M4 accessors to return nil")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Capture document tree; GoSnapshotFetcher must fetch and cache ApplicationName once per generation.
	adapter.retainFocusObject(docID)
	docTree, err := adapter.CaptureDocument(ctx, docID)
	if err != nil {
		t.Fatalf("CaptureDocument: %v", err)
	}
	docRef, err := docTree.Reference(docID)
	if err != nil {
		t.Fatalf("doc ref lookup: %v", err)
	}
	docSnap, err := docTree.Resolve(docRef)
	if err != nil {
		t.Fatalf("doc snapshot lookup: %v", err)
	}
	btnRef, err := docTree.Reference(btnID)
	if err != nil {
		t.Fatalf("button ref lookup: %v", err)
	}
	btnSnap, err := docTree.Resolve(btnRef)
	if err != nil {
		t.Fatalf("button snapshot lookup: %v", err)
	}
	if docSnap.ApplicationName != "Firefox" || btnSnap.ApplicationName != "Firefox" {
		t.Fatalf("captured ApplicationName: doc=%q btn=%q, want Firefox", docSnap.ApplicationName, btnSnap.ApplicationName)
	}
	if getAppCalls.Load() != 1 || appNameCalls.Load() != 1 {
		t.Fatalf("application metadata fetched %d (GetApplication) / %d (Name) times for 2 nodes in same generation, want 1/1",
			getAppCalls.Load(), appNameCalls.Load())
	}

	// Exercise live M4 clients through GoAdapter accessors.
	if text, err := adapter.Text().GetText(ctx, docID, 0, 5); err != nil || text != "Hello" {
		t.Fatalf("Text.GetText = %q, %v", text, err)
	}
	if locale, err := adapter.DocumentOps().GetDocumentLocale(ctx, docID); err != nil || locale != "en-US" {
		t.Fatalf("DocumentOps.GetDocumentLocale = %q, %v", locale, err)
	}
	actions, err := adapter.Actions().ListActions(ctx, btnID)
	if err != nil || len(actions) != 1 || actions[0].Name != "click" {
		t.Fatalf("Actions.ListActions = %#v, %v", actions, err)
	}
	if adapter.Selections() == nil || adapter.Values() == nil {
		t.Fatal("Selections or Values accessor returned nil while running")
	}
	summary, err := adapter.Tables().ReadTableSummary(ctx, tableID)
	if err != nil || summary.Rows != 2 || summary.Columns != 3 || len(summary.SelectedRows) != 1 || summary.SelectedRows[0] != 1 {
		t.Fatalf("Tables.ReadTableSummary = %#v, %v", summary, err)
	}
	extents, err := adapter.Geometry().GetExtents(ctx, docID, ATSPICoordScreen)
	if err != nil || extents != (Rectangle{X: 10, Y: 20, Width: 800, Height: 600}) {
		t.Fatalf("Geometry.GetExtents = %#v, %v", extents, err)
	}
	windows, err := adapter.WindowSwitcher().ListTopLevelWindows(ctx, desktopID, 10, 10)
	if err != nil || len(windows) != 1 || windows[0].ID != winID || windows[0].Name != "Example Window" {
		t.Fatalf("WindowSwitcher.ListTopLevelWindows = %#v, %v", windows, err)
	}

	// Verify ApplicationName reaches GoEventFilter through the captured tree
	// without manual snapshot injection. With empty foreground (Window=0),
	// missing ApplicationName would pass as unknown metadata, whereas merged
	// "Firefox" is rejected with "no foreground X11 window".
	adapter.Filter().SetForeground(GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{Known: true, Window: 0},
		},
	})
	decision := adapter.Filter().ClassifyEvent(Event{
		Type: FocusEvent,
		Source: Snapshot{
			BusName: bus,
			Path:    btnPath,
			Role:    "push button",
		},
	})
	if decision.Allow || decision.Reason != "no foreground X11 window" {
		t.Fatalf("Filter.ClassifyEvent = %#v, want reject('no foreground X11 window') using tree ApplicationName", decision)
	}

	// Verify Properties.Get UnknownInterface marks target interface unsupported
	// without poisoning org.freedesktop.DBus.Properties.
	run := adapter.currentRun()
	if run == nil || run.registry == nil {
		t.Fatal("active run registry missing")
	}
	_, _, err = run.registry.CallProvider(ctx, bus, DBusCall{
		Path:   dbus.ObjectPath(docPath),
		Method: dbusPropertiesGetMethod,
		Args:   []any{ATSPIValueIface, "CurrentValue"},
	}, time.Second)
	if !errors.Is(err, ErrDBusUnsupported) {
		t.Fatalf("Properties.Get(Value) err = %v, want ErrDBusUnsupported", err)
	}
	if got := run.registry.InterfaceCapability(bus, ATSPIValueIface); got != InterfaceCapabilityUnsupported {
		t.Fatalf("Value capability = %v, want unsupported", got)
	}
	if got := run.registry.InterfaceCapability(bus, dbusPropertiesIface); got != InterfaceCapabilityUnknown {
		t.Fatalf("Properties capability = %v, want unknown", got)
	}

	// Confirm all 6 M4 clients are wired exclusively to ProviderRegistry
	// (no direct Caller fallback) and route calls through the registry.
	if adapter.Actions().Registry != run.registry || adapter.Actions().Caller != nil {
		t.Fatalf("Actions client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.Actions().Registry, run.registry, adapter.Actions().Caller)
	}
	if adapter.Selections().Registry != run.registry || adapter.Selections().Caller != nil {
		t.Fatalf("Selections client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.Selections().Registry, run.registry, adapter.Selections().Caller)
	}
	if adapter.Values().Registry != run.registry || adapter.Values().Caller != nil {
		t.Fatalf("Values client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.Values().Registry, run.registry, adapter.Values().Caller)
	}
	if adapter.Tables().Registry != run.registry || adapter.Tables().Caller != nil {
		t.Fatalf("Tables client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.Tables().Registry, run.registry, adapter.Tables().Caller)
	}
	if adapter.Geometry().Registry != run.registry || adapter.Geometry().Caller != nil {
		t.Fatalf("Geometry client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.Geometry().Registry, run.registry, adapter.Geometry().Caller)
	}
	if adapter.WindowSwitcher().Registry != run.registry || adapter.WindowSwitcher().Caller != nil {
		t.Fatalf("WindowSwitcher client not exclusively registry-backed: Registry=%p (want %p), Caller=%v",
			adapter.WindowSwitcher().Registry, run.registry, adapter.WindowSwitcher().Caller)
	}

	run.registry.MarkProviderHung(bus, time.Now())
	if _, err := adapter.Actions().ListActions(ctx, btnID); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("Actions.ListActions while hung = %v, want ErrProviderHung", err)
	}
	if _, err := adapter.Selections().GetNSelectedChildren(ctx, docID); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("Selections.GetNSelectedChildren while hung = %v, want ErrProviderHung", err)
	}
	if _, err := adapter.Values().ReadValue(ctx, docID); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("Values.ReadValue while hung = %v, want ErrProviderHung", err)
	}
	if _, err := adapter.Tables().ReadTableSummary(ctx, tableID); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("Tables.ReadTableSummary while hung = %v, want ErrProviderHung", err)
	}
	if _, err := adapter.Geometry().GetExtents(ctx, docID, ATSPICoordScreen); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("Geometry.GetExtents while hung = %v, want ErrProviderHung", err)
	}
	// WindowSwitcher reads desktop root via Registry.shared and skips hung per-app queries via Registry.
	if windows, err := adapter.WindowSwitcher().ListTopLevelWindows(ctx, desktopID, 10, 10); err != nil || len(windows) != 0 {
		t.Fatalf("WindowSwitcher.ListTopLevelWindows while hung = %#v, %v, want empty slice and nil error", windows, err)
	}

	if err := adapter.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	assertClientsNil("after Stop")
}
