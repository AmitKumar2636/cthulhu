// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

var _ Backend = (*GoAdapter)(nil)

func waitForGoroutinesAtMost(t *testing.T, baseline, slack int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline+slack {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("goroutine leak: got %d, baseline %d (slack %d)", runtime.NumGoroutine(), baseline, slack)
}

func makeFakeATSPICaller(handle func(ctx context.Context, call DBusCall) ([]any, error)) *providerFakeCaller {
	return &providerFakeCaller{handle: handle}
}

func handleRegistryAndMatch(call DBusCall) ([]any, error, bool) {
	switch call.Method {
	case DBusAddMatchMethod, DBusRemoveMatch, ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent:
		return nil, nil, true
	default:
		return nil, nil, false
	}
}

func handleSimpleAccessible(role uint32, name string, children []DBusObjRef, states []uint32) func(DBusCall) ([]any, error, bool) {
	return func(call DBusCall) ([]any, error, bool) {
		switch call.Method {
		case ATSPIApplicationBusAddress:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, true
		case CacheGetItemsMethod:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}, true
		case ATSPIAccessibleGetInterfaces:
			return []any{[]string{ATSPIAccessibleIface}}, nil, true
		case ATSPIAccessibleGetRole:
			return []any{role}, nil, true
		case ATSPIAccessibleGetRoleName:
			return []any{"document web"}, nil, true
		case ATSPIAccessibleGetState:
			return []any{states}, nil, true
		case ATSPIAccessibleGetChildren:
			raw := make([]any, 0, len(children))
			for _, child := range children {
				raw = append(raw, []any{child.BusName, child.Path})
			}
			return []any{raw}, nil, true
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil, true
		case dbusPropertiesGetMethod:
			if len(call.Args) == 2 {
				prop, _ := call.Args[1].(string)
				switch prop {
				case "Name":
					return []any{dbus.MakeVariant(name)}, nil, true
				case "Description":
					return []any{dbus.MakeVariant("")}, nil, true
				case "ChildCount":
					return []any{dbus.MakeVariant(int32(len(children)))}, nil, true
				case "IndexInParent":
					return []any{dbus.MakeVariant(int32(0))}, nil, true
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}, true
		default:
			return nil, nil, false
		}
	}
}

func TestGoAdapterBackendCompliance(t *testing.T) {
	var backend Backend = NewGoAdapter(GoAdapterConfig{})
	if backend == nil {
		t.Fatal("NewGoAdapter returned nil")
	}
	if backend.Events() == nil {
		t.Fatal("Events channel must be non-nil")
	}
	if got := backend.Overflow(); got != 0 {
		t.Fatalf("Overflow = %d, want 0", got)
	}
	if got := backend.TreeInvalidations(); got != 0 {
		t.Fatalf("TreeInvalidations = %d, want 0", got)
	}
}

func TestGoAdapterSequentialRestartNoLeak(t *testing.T) {
	baseline := runtime.NumGoroutine()
	var closes atomic.Int32
	var registers atomic.Int32
	var deregisters atomic.Int32

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent:
			registers.Add(1)
			return nil, nil
		case ATSPIRegistryDeregisterEvent:
			deregisters.Add(1)
			return nil, nil
		case DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		}
		return nil, nil
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		EventTypes: []string{FocusedStateEvent, WindowActivatedEvent},
		Connect: func(ctx context.Context) (GoBackendTransport, error) {
			return GoBackendTransport{
				Shared:  caller,
				Signals: make(chan *dbus.Signal, 4),
				Close: func() error {
					closes.Add(1)
					return nil
				},
			}, nil
		},
	})

	ctx := context.Background()
	for cycle := 1; cycle <= 2; cycle++ {
		if err := adapter.Start(ctx); err != nil {
			t.Fatalf("cycle %d Start: %v", cycle, err)
		}
		if err := adapter.Start(ctx); err == nil {
			t.Fatalf("cycle %d second Start should fail", cycle)
		}
		if err := adapter.Stop(ctx); err != nil {
			t.Fatalf("cycle %d Stop: %v", cycle, err)
		}
		waitForGoroutinesAtMost(t, baseline, 0)
	}

	if closes.Load() != 2 {
		t.Fatalf("transport Close count = %d, want 2", closes.Load())
	}
	if registers.Load() != 4 || deregisters.Load() != 4 {
		t.Fatalf("register/deregister = %d/%d, want 4/4", registers.Load(), deregisters.Load())
	}
}

func TestGoAdapterCanceledStartCleansUp(t *testing.T) {
	baseline := runtime.NumGoroutine()
	var closed atomic.Bool
	var registered atomic.Int32
	var deregistered atomic.Int32

	startCtx, cancel := context.WithCancel(context.Background())
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case ATSPIRegistryRegisterEvent:
			if registered.Add(1) == 1 {
				cancel()
			}
			return nil, nil
		case ATSPIRegistryDeregisterEvent:
			deregistered.Add(1)
			return nil, nil
		}
		return nil, nil
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
			Close: func() error {
				closed.Store(true)
				return nil
			},
		},
		EventTypes: []string{FocusedStateEvent, WindowActivatedEvent, CaretEvent},
	})

	err := adapter.Start(startCtx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Start error = %v, want context.Canceled", err)
	}
	if !closed.Load() {
		t.Fatal("canceled Start did not close transport")
	}
	if registered.Load() != 1 || deregistered.Load() != 1 {
		t.Fatalf("partial register/deregister = %d/%d, want 1/1", registered.Load(), deregistered.Load())
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoAdapterStopInterruptsPendingCapture(t *testing.T) {
	baseline := runtime.NumGoroutine()
	fetchStarted := make(chan struct{})
	var startedOnce sync.Once
	focus := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/doc"}

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.Method == CacheGetItemsMethod {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
		}
		if call.Method == ATSPIApplicationBusAddress {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
		if call.Method == ATSPIAccessibleGetRoleName {
			return []any{"document web"}, nil
		}
		if call.Method == ATSPIAccessibleGetState {
			return []any{[]uint32{0}}, nil
		}
		if call.Method == ATSPIAccessibleGetRole {
			startedOnce.Do(func() { close(fetchStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:         []string{FocusedStateEvent},
		CaptureTimeout:     5 * time.Second,
		CachePrepareBudget: 50 * time.Millisecond,
	})

	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	adapter.retainFocusObject(focus)
	captureDone := make(chan error, 1)
	go func() {
		_, err := adapter.CaptureDocument(context.Background(), focus)
		captureDone <- err
	}()

	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDocument did not reach provider call")
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := adapter.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	select {
	case err := <-captureDone:
		if err == nil {
			t.Fatal("CaptureDocument unexpectedly succeeded after Stop")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDocument deadlocked during Stop")
	}

	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoAdapterDoubleStopIdempotent(t *testing.T) {
	var closes atomic.Int32
	var deregisters atomic.Int32
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if call.Method == ATSPIRegistryDeregisterEvent {
			deregisters.Add(1)
		}
		vals, err, _ := handleRegistryAndMatch(call)
		return vals, err
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
			Close: func() error {
				closes.Add(1)
				return nil
			},
		},
		EventTypes: []string{FocusedStateEvent},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("first Stop: %v", err)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if closes.Load() != 1 {
		t.Fatalf("Close called %d times, want 1", closes.Load())
	}
	if deregisters.Load() != 1 {
		t.Fatalf("DeregisterEvent called %d times, want 1", deregisters.Load())
	}
}

func TestGoAdapterSignalReaderNonBlocking(t *testing.T) {
	baseline := runtime.NumGoroutine()
	ownerBlocked := make(chan struct{})
	releaseOwner := make(chan struct{})
	var blockOnce sync.Once

	signals := make(chan *dbus.Signal, 32)
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		vals, err, _ := handleRegistryAndMatch(call)
		return vals, err
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: signals,
		},
		EventTypes:   []string{},
		SignalBuffer: 2,
		HandleSignal: func(sig *dbus.Signal) {
			blockOnce.Do(func() {
				close(ownerBlocked)
				<-releaseOwner
			})
		},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// First signal blocks the owner loop.
	signals <- &dbus.Signal{Name: "org.a11y.atspi.Event.Focus.Focus", Path: "/1"}
	select {
	case <-ownerBlocked:
	case <-time.After(2 * time.Second):
		t.Fatal("owner loop never received first signal")
	}

	// Flooding well past SignalBuffer must still drain without blocking sender.
	sent := make(chan struct{})
	go func() {
		for i := 0; i < 20; i++ {
			signals <- &dbus.Signal{Name: "org.a11y.atspi.Event.Object.StateChanged", Path: "/x"}
		}
		close(sent)
	}()

	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("signal reader blocked while owner was busy")
	}

	deadline := time.Now().Add(2 * time.Second)
	for adapter.Overflow() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if adapter.Overflow() == 0 {
		t.Fatal("expected Overflow > 0 when owner was blocked during signal flood")
	}

	close(releaseOwner)
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoAdapterProtocolVersion(t *testing.T) {
	// Queried version path (lowercase uint32 "version" property, matching version_go.go).
	callerWithVersion := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.Method == dbusPropertiesGetMethod && call.BusName == ATSPIRegistryBusName &&
			len(call.Args) == 2 && call.Args[1] == "version" {
			return []any{dbus.MakeVariant(uint32(3))}, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
	})
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: callerWithVersion, Signals: make(chan *dbus.Signal, 1)},
		EventTypes: []string{},
	})
	// Before Start, returns fallback.
	if got := adapter.ProtocolVersion(context.Background()); got != GoBackendVersionFallback {
		t.Fatalf("stopped ProtocolVersion = %q, want %q", got, GoBackendVersionFallback)
	}
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := adapter.ProtocolVersion(context.Background()); got != "go-atspi/3.0" {
		t.Fatalf("queried ProtocolVersion = %q, want go-atspi/3.0", got)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Fallback path when registry does not expose "version".
	callerNoVersion := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
	})
	fallbackAdapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: callerNoVersion, Signals: make(chan *dbus.Signal, 1)},
		EventTypes: []string{},
	})
	if err := fallbackAdapter.Start(context.Background()); err != nil {
		t.Fatalf("fallback Start: %v", err)
	}
	if got := fallbackAdapter.ProtocolVersion(context.Background()); got != GoBackendVersionFallback {
		t.Fatalf("fallback ProtocolVersion = %q, want %q", got, GoBackendVersionFallback)
	}
	if err := fallbackAdapter.Stop(context.Background()); err != nil {
		t.Fatalf("fallback Stop: %v", err)
	}
}

func TestGoAdapterCaptureAndResetSecureState(t *testing.T) {
	var resets atomic.Int32
	desktopID := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	rootID := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	desktopHandler := handleSimpleAccessible(
		ATSPIRoleDesktopFrame,
		"main",
		[]DBusObjRef{{BusName: rootID.BusName, Path: dbus.ObjectPath(rootID.Path)}},
		[]uint32{0},
	)
	accessibleHandler := handleSimpleAccessible(ATSPIRoleDocumentWeb, "Example", nil, []uint32{0})

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == desktopID.BusName && string(call.Path) == desktopID.Path {
			if vals, err, ok := desktopHandler(call); ok {
				return vals, err
			}
		}
		if call.BusName == rootID.BusName && string(call.Path) == rootID.Path {
			if vals, err, ok := accessibleHandler(call); ok {
				return vals, err
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:         []string{},
		CachePrepareBudget: 20 * time.Millisecond,
		OnReset: func() {
			resets.Add(1)
		},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	tree, err := adapter.CaptureReviewWindow(context.Background(), rootID)
	if err != nil {
		t.Fatalf("CaptureReviewWindow: %v", err)
	}
	if tree == nil || adapter.Tree() != tree {
		t.Fatal("CaptureReviewWindow did not install Tree")
	}

	adapter.retainFocusObject(rootID)
	docTree, err := adapter.CaptureDocument(context.Background(), rootID)
	if err != nil {
		t.Fatalf("CaptureDocument: %v", err)
	}
	if docTree == nil {
		t.Fatal("CaptureDocument returned nil tree")
	}

	adapter.ResetSecureState()
	if adapter.Tree() != nil {
		t.Fatal("ResetSecureState did not clear Tree")
	}
	if adapter.TreeInvalidations() == 0 {
		t.Fatal("ResetSecureState did not increment TreeInvalidations")
	}
	if resets.Load() != 1 {
		t.Fatalf("OnReset count = %d, want 1", resets.Load())
	}
}

func TestGoAdapterCaptureReviewWindow(t *testing.T) {
	desktopID := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	appBus := ":1.42"
	otherBus := ":1.99"
	appID := ObjectID{BusName: appBus, Path: "/org/a11y/atspi/accessible/root"}
	frameID := ObjectID{BusName: appBus, Path: "/org/a11y/atspi/accessible/frame"}
	focusID := ObjectID{BusName: appBus, Path: "/org/a11y/atspi/accessible/focus"}
	otherAppID := ObjectID{BusName: otherBus, Path: "/org/a11y/atspi/accessible/root"}

	makeNodeHandler := func(role uint32, roleName, name string, children []DBusObjRef, states []uint32, ifaces []string) func(DBusCall) ([]any, error, bool) {
		base := handleSimpleAccessible(role, name, children, states)
		return func(call DBusCall) ([]any, error, bool) {
			switch call.Method {
			case ATSPIAccessibleGetRoleName:
				return []any{roleName}, nil, true
			case ATSPIAccessibleGetInterfaces:
				return []any{ifaces}, nil, true
			default:
				return base(call)
			}
		}
	}
	var otherCalls atomic.Int32
	var focusBoundsCalls atomic.Int32
	desktopHandler := makeNodeHandler(
		ATSPIRoleDesktopFrame,
		"desktop frame",
		"main",
		[]DBusObjRef{
			{BusName: otherAppID.BusName, Path: dbus.ObjectPath(otherAppID.Path)},
			{BusName: appID.BusName, Path: dbus.ObjectPath(appID.Path)},
		},
		[]uint32{0},
		[]string{ATSPIAccessibleIface},
	)
	appHandler := makeNodeHandler(
		ATSPIRoleApplication,
		"application",
		"Probe",
		[]DBusObjRef{{BusName: frameID.BusName, Path: dbus.ObjectPath(frameID.Path)}},
		[]uint32{0},
		[]string{ATSPIAccessibleIface},
	)
	frameHandler := makeNodeHandler(
		ATSPIRoleFrame,
		"frame",
		"Probe Window",
		[]DBusObjRef{{BusName: focusID.BusName, Path: dbus.ObjectPath(focusID.Path)}},
		encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing),
		[]string{ATSPIAccessibleIface, ATSPIComponentIface},
	)
	focusHandler := makeNodeHandler(
		ATSPIRoleText,
		"text",
		"Review text probe",
		nil,
		encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing),
		[]string{ATSPIAccessibleIface, ATSPIComponentIface},
	)

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == otherBus {
			otherCalls.Add(1)
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}
		}
		if call.BusName == appBus && string(call.Path) == focusID.Path && call.Method == ATSPIComponentGetExtents {
			focusBoundsCalls.Add(1)
			return []any{[]any{int32(10), int32(20), int32(200), int32(100)}}, nil
		}
		if call.BusName == desktopID.BusName && string(call.Path) == desktopID.Path {
			if vals, err, ok := desktopHandler(call); ok {
				return vals, err
			}
		}
		if call.BusName == appBus {
			switch string(call.Path) {
			case appID.Path:
				if vals, err, ok := appHandler(call); ok {
					return vals, err
				}
			case frameID.Path:
				if vals, err, ok := frameHandler(call); ok {
					return vals, err
				}
			case focusID.Path:
				if vals, err, ok := focusHandler(call); ok {
					return vals, err
				}
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:         []string{},
		CachePrepareBudget: 20 * time.Millisecond,
	})
	ctx := context.Background()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(ctx) }()

	// Seed desktop tree with focus bus filtered only to appBus after a review capture.
	tree, err := adapter.CaptureReviewWindow(ctx, focusID)
	if err != nil {
		t.Fatalf("CaptureReviewWindow: %v", err)
	}
	if otherCalls.Load() != 0 {
		t.Fatalf("CaptureReviewWindow queried unrelated bus %q %d times", otherBus, otherCalls.Load())
	}
	snapshot, err := tree.ReviewWindow(ctx, focusID)
	if err != nil {
		t.Fatalf("ReviewWindow: %v", err)
	}
	if len(snapshot.Nodes) != 2 || snapshot.Nodes[0].Snapshot.ID() != frameID || snapshot.Nodes[1].Snapshot.ID() != focusID {
		t.Fatalf("ReviewWindow nodes = %#v", snapshot.Nodes)
	}
	if !snapshot.Nodes[1].Geometry.BoundsKnown {
		t.Fatal("ReviewWindow focus node missing bounds")
	}

	// Ensure a prior CaptureDesktop (no bounds) does not suppress bounds fetching
	// on a subsequent CaptureReviewWindow.
	adapter.stateMu.Lock()
	noBoundsTree, err := NewAccessibleTree(desktopID, []TreeNode{
		{Snapshot: Snapshot{BusName: desktopID.BusName, Path: desktopID.Path, Role: "desktop frame"}, Children: []ObjectID{appID}},
		{Snapshot: Snapshot{BusName: appID.BusName, Path: appID.Path, Role: "application"}, Children: []ObjectID{frameID}},
		{Snapshot: Snapshot{BusName: frameID.BusName, Path: frameID.Path, Role: "frame"}, Children: []ObjectID{focusID}, Geometry: Geometry{VisibilityKnown: true, Visible: true, Showing: true}},
		{Snapshot: Snapshot{BusName: focusID.BusName, Path: focusID.Path, Role: "text"}, Geometry: Geometry{VisibilityKnown: true, Visible: true, Showing: true}},
	})
	if err != nil {
		adapter.stateMu.Unlock()
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.tree = noBoundsTree
	adapter.reviewBus = ""
	adapter.stateMu.Unlock()

	before := focusBoundsCalls.Load()
	tree, err = adapter.CaptureReviewWindow(ctx, focusID)
	if err != nil {
		t.Fatalf("CaptureReviewWindow after CaptureDesktop: %v", err)
	}
	if focusBoundsCalls.Load() <= before {
		t.Fatal("CaptureReviewWindow reused bounds-less desktop cache instead of fetching bounds")
	}
	snapshot, err = tree.ReviewWindow(ctx, focusID)
	if err != nil {
		t.Fatalf("ReviewWindow after CaptureDesktop: %v", err)
	}
	if !snapshot.Nodes[1].Geometry.BoundsKnown {
		t.Fatal("ReviewWindow after CaptureDesktop missing bounds")
	}
}

func TestGoAdapterSemanticInvalidationOnlyAffectsDocumentTree(t *testing.T) {
	bus := ":1.55"
	rootID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/root"}
	itemID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/item"}
	makeTree := func() *AccessibleTree {
		tree, err := NewAccessibleTree(rootID, []TreeNode{
			{Snapshot: Snapshot{BusName: bus, Path: rootID.Path, Role: "document web", Name: "Doc"}, Children: []ObjectID{itemID}},
			{Snapshot: Snapshot{BusName: bus, Path: itemID.Path, Role: "push button", Name: "Button"}},
		})
		if err != nil {
			t.Fatalf("NewAccessibleTree: %v", err)
		}
		return tree
	}

	adapter := NewGoAdapter(GoAdapterConfig{EventTypes: []string{}})
	desktopTree := makeTree()
	docTree := makeTree()
	docTextTree := makeTree()
	adapter.stateMu.Lock()
	adapter.tree = desktopTree
	adapter.documentTree = docTree
	adapter.documentTextTree = docTextTree
	adapter.stateMu.Unlock()

	desktopRef, _ := desktopTree.Reference(itemID)
	docRef, _ := docTree.Reference(itemID)
	docTextRef, _ := docTextTree.Reference(itemID)

	// Non-semantic ATK/GObject property changes must not invalidate any tree.
	for _, prop := range []string{"widget", "renderer", "accessible-parent"} {
		adapter.invalidateFromEvent(ATSPIEvent{
			Type:   "object:property-change:" + prop,
			Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(itemID.Path)},
		})
	}
	if _, err := docTree.Resolve(docRef); err != nil {
		t.Fatalf("non-semantic property change invalidated documentTree: %v", err)
	}
	if _, err := desktopTree.Resolve(desktopRef); err != nil {
		t.Fatalf("non-semantic property change invalidated desktopTree: %v", err)
	}
	if _, err := docTextTree.Resolve(docTextRef); err != nil {
		t.Fatalf("non-semantic property change invalidated docTextTree: %v", err)
	}

	// Semantic property/state changes invalidate documentTree only, matching legacy.
	adapter.invalidateFromEvent(ATSPIEvent{
		Type:   AccessibleNameEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(itemID.Path)},
	})
	if _, err := docTree.Resolve(docRef); !errors.Is(err, ErrStaleSnapshot) {
		t.Fatalf("docTree Resolve = %v, want ErrStaleSnapshot", err)
	}
	if _, err := desktopTree.Resolve(desktopRef); err != nil {
		t.Fatalf("semantic event invalidated desktopTree: %v", err)
	}
	if _, err := docTextTree.Resolve(docTextRef); err != nil {
		t.Fatalf("semantic event invalidated docTextTree: %v", err)
	}
}

func TestGoAdapterPrivateDBusDaemonLifecycle(t *testing.T) {
	address := startTestDBusDaemon(t)
	serviceConn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serviceConn.Close() })

	reply, err := serviceConn.RequestName(ATSPIRegistryBusName, 0)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName = %v, %v", reply, err)
	}
	service := &legacyRegistryTestService{events: make(map[string]int)}
	if err := serviceConn.Export(service, dbus.ObjectPath(ATSPIRegistryPath), ATSPIRegistryIface); err != nil {
		t.Fatal(err)
	}

	baseline := runtime.NumGoroutine()

	var gotSignal atomic.Bool
	adapter := NewGoAdapter(GoAdapterConfig{
		EventTypes: []string{FocusedStateEvent},
		Connect: func(ctx context.Context) (GoBackendTransport, error) {
			conn, dialErr := dbus.Connect(address, dbus.WithContext(ctx))
			if dialErr != nil {
				return GoBackendTransport{}, dialErr
			}
			signals := make(chan *dbus.Signal, 32)
			conn.Signal(signals)
			return GoBackendTransport{
				Shared:  GodbusCaller{Conn: conn},
				Signals: signals,
				Close: func() error {
					conn.RemoveSignal(signals)
					return conn.Close()
				},
			}, nil
		},
		HandleSignal: func(sig *dbus.Signal) {
			if strings.HasPrefix(sig.Name, ATSPIEventInterfaceBase) {
				gotSignal.Store(true)
			}
		},
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}

	service.mu.Lock()
	count := service.events[FocusedStateEvent]
	service.mu.Unlock()
	if count != 1 {
		t.Fatalf("registry registered count = %d, want 1", count)
	}

	if err := serviceConn.Emit(dbus.ObjectPath("/org/a11y/atspi/accessible/1"),
		ATSPIEventInterfaceBase+"Object.StateChanged",
		"focused", int32(1), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{},
	); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !gotSignal.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !gotSignal.Load() {
		t.Fatal("GoAdapter did not receive signal emitted on private dbus-daemon")
	}

	if got := adapter.ProtocolVersion(ctx); got != GoBackendVersionFallback {
		t.Fatalf("ProtocolVersion = %q, want %q", got, GoBackendVersionFallback)
	}

	if err := adapter.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	service.mu.Lock()
	count = service.events[FocusedStateEvent]
	service.mu.Unlock()
	if count != 0 {
		t.Fatalf("registry retained %d events after Stop", count)
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func waitForEvent(t *testing.T, ch <-chan Event, timeout time.Duration) Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for event after %s", timeout)
		return Event{}
	}
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func atspiEventSignal(busName, path, iface, member, detail string, detail1 int32, anyData any) *dbus.Signal {
	return &dbus.Signal{
		Sender: busName,
		Path:   dbus.ObjectPath(path),
		Name:   iface + "." + member,
		Body: []any{
			detail,
			detail1,
			int32(0),
			dbus.MakeVariant(anyData),
			map[string]dbus.Variant{},
		},
	}
}

func TestGoAdapterM3EndToEnd(t *testing.T) {
	baseline := runtime.NumGoroutine()

	fgBus := ":1.fg"
	bgBus := ":1.bg"
	docRoot := ObjectID{BusName: fgBus, Path: "/org/a11y/atspi/accessible/doc"}
	docChild := ObjectID{BusName: fgBus, Path: "/org/a11y/atspi/accessible/item"}
	fgWin := ObjectID{BusName: fgBus, Path: "/org/a11y/atspi/accessible/fgwin"}
	fgTab := ObjectID{BusName: fgBus, Path: "/org/a11y/atspi/accessible/fgtab"}
	fgTable := ObjectID{BusName: fgBus, Path: "/org/a11y/atspi/accessible/table"}
	bgWin := ObjectID{BusName: bgBus, Path: "/org/a11y/atspi/accessible/bgwin"}
	bgBtn := ObjectID{BusName: bgBus, Path: "/org/a11y/atspi/accessible/bgbtn"}
	bgAnn := ObjectID{BusName: bgBus, Path: "/org/a11y/atspi/accessible/announcement"}
	desktopRoot := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}

	rootHandler := handleSimpleAccessible(
		ATSPIRoleDocumentWeb,
		"Doc",
		[]DBusObjRef{{BusName: docChild.BusName, Path: dbus.ObjectPath(docChild.Path)}},
		[]uint32{0},
	)
	childHandler := handleSimpleAccessible(ATSPIRoleListItem, "Item", nil, []uint32{0})

	var postCaptureCalls atomic.Int32
	var trackCalls atomic.Bool
	var registeredEvents atomic.Int32

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if trackCalls.Load() {
			postCaptureCalls.Add(1)
		}
		if call.Method == ATSPIRegistryRegisterEvent {
			registeredEvents.Add(1)
		}
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		switch string(call.Path) {
		case docRoot.Path:
			if vals, err, ok := rootHandler(call); ok {
				return vals, err
			}
		case docChild.Path:
			if vals, err, ok := childHandler(call); ok {
				return vals, err
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	signals := make(chan *dbus.Signal, 32)
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: signals,
		},
		CachePrepareBudget: 20 * time.Millisecond,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if int(registeredEvents.Load()) != len(DefaultEventTypes()) {
		t.Fatalf("registered %d default events, want %d", registeredEvents.Load(), len(DefaultEventTypes()))
	}

	adapter.retainFocusObject(docRoot)
	docTree, err := adapter.CaptureDocument(ctx, docRoot)
	if err != nil {
		t.Fatalf("CaptureDocument: %v", err)
	}
	parentRef, err := docTree.Root()
	if err != nil {
		t.Fatalf("docTree.Root: %v", err)
	}
	if !docTree.ChildrenSettled(parentRef) {
		t.Fatal("expected freshly captured document root to have settled children")
	}

	desktopTree, err := NewAccessibleTree(desktopRoot, []TreeNode{
		{
			Snapshot: Snapshot{BusName: desktopRoot.BusName, Path: desktopRoot.Path, Role: "desktop frame", Name: "main"},
			Children: []ObjectID{fgWin, bgWin},
		},
		{
			Snapshot: Snapshot{BusName: fgWin.BusName, Path: fgWin.Path, Role: "frame", Name: "Browser", ApplicationName: "Firefox"},
			Children: []ObjectID{fgTab, fgTable},
		},
		{
			Snapshot: Snapshot{
				BusName:         fgTab.BusName,
				Path:            fgTab.Path,
				Role:            "page tab",
				Name:            "Tab 1",
				ApplicationName: "Firefox",
				BrowserTab:      true,
				Selected:        true,
				StatesKnown:     true,
			},
		},
		{
			Snapshot: Snapshot{
				BusName:         fgTable.BusName,
				Path:            fgTable.Path,
				Role:            "table",
				Name:            "Table",
				ApplicationName: "Firefox",
			},
		},
		{
			Snapshot: Snapshot{BusName: bgWin.BusName, Path: bgWin.Path, Role: "frame", Name: "Background", ApplicationName: "BackgroundApp"},
			Children: []ObjectID{bgBtn, bgAnn},
		},
		{
			Snapshot: Snapshot{BusName: bgBtn.BusName, Path: bgBtn.Path, Role: "push button", Name: "BG Button", ApplicationName: "BackgroundApp"},
		},
		{
			Snapshot: Snapshot{BusName: bgAnn.BusName, Path: bgAnn.Path, Role: "alert", Name: "Background alert", ApplicationName: "BackgroundApp"},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree(desktop): %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = desktopTree
	adapter.stateMu.Unlock()

	adapter.Filter().SetForeground(GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{Known: true, Window: 100, PID: 1000},
		},
		Window: fgWin,
	})

	// From here on, event filtering and invalidation must perform zero D-Bus I/O.
	trackCalls.Store(true)

	// 1. object:children-changed:remove invalidates parent and bumps TreeInvalidations.
	invalBefore := adapter.TreeInvalidations()
	signals <- atspiEventSignal(
		fgBus,
		docRoot.Path,
		ATSPIEventInterfaceBase+"Object",
		"ChildrenChanged",
		"remove",
		0,
		[]any{docChild.BusName, dbus.ObjectPath(docChild.Path)},
	)
	removeEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if removeEv.Type != ChildrenRemovedEvent {
		t.Fatalf("remove event type = %q, want %q", removeEv.Type, ChildrenRemovedEvent)
	}
	if docTree.ChildrenSettled(parentRef) {
		t.Fatal("expected parent ChildrenSettled == false after children-changed:remove")
	}
	if adapter.TreeInvalidations() <= invalBefore {
		t.Fatalf("TreeInvalidations did not bump: before=%d after=%d", invalBefore, adapter.TreeInvalidations())
	}

	// 2. object:selection-changed defers and flushes on idle.
	signals <- atspiEventSignal(
		fgBus,
		"/org/a11y/atspi/accessible/table",
		ATSPIEventInterfaceBase+"Object",
		"SelectionChanged",
		"",
		1,
		int32(0),
	)
	waitForCondition(t, 2*time.Second, "deferred selection queued", func() bool {
		return adapter.Dispatcher().HasPendingSelection()
	})
	select {
	case ev := <-adapter.Events():
		t.Fatalf("deferred selection delivered immediately: %#v", ev)
	case <-time.After(10 * time.Millisecond):
	}
	idleSel := waitForEvent(t, adapter.Events(), 2*time.Second)
	if idleSel.Type != SelectionChangedEvent {
		t.Fatalf("idle flushed event type = %q, want %q", idleSel.Type, SelectionChangedEvent)
	}

	// 3. Background object:state-changed:focused is dropped by GoEventFilter.
	filteredBefore := adapter.Filter().FilteredCount()
	signals <- atspiEventSignal(
		bgBus,
		bgBtn.Path,
		ATSPIEventInterfaceBase+"Object",
		"StateChanged",
		"focused",
		1,
		int32(0),
	)
	waitForCondition(t, 2*time.Second, "background focus filtered", func() bool {
		return adapter.Filter().FilteredCount() > filteredBefore
	})
	select {
	case ev := <-adapter.Events():
		t.Fatalf("background focused event leaked through filter: %#v", ev)
	case <-time.After(20 * time.Millisecond):
	}

	// 4. Deferred selection flushes before the next live event (object:announcement).
	// Also confirm object:announcement bypasses background filtering and carries
	// a non-zero Event.Captured timestamp.
	signals <- atspiEventSignal(
		fgBus,
		"/org/a11y/atspi/accessible/table",
		ATSPIEventInterfaceBase+"Object",
		"SelectionChanged",
		"",
		2,
		int32(0),
	)
	waitForCondition(t, 2*time.Second, "second deferred selection queued", func() bool {
		return adapter.Dispatcher().HasPendingSelection()
	})
	signals <- atspiEventSignal(
		bgBus,
		"/org/a11y/atspi/accessible/announcement",
		ATSPIEventInterfaceBase+"Object",
		"Announcement",
		"",
		0,
		"Background alert",
	)
	flushedSel := waitForEvent(t, adapter.Events(), 2*time.Second)
	if flushedSel.Type != SelectionChangedEvent || flushedSel.Detail1 != 2 {
		t.Fatalf("event before announcement = (%q, %d), want (%q, 2)", flushedSel.Type, flushedSel.Detail1, SelectionChangedEvent)
	}
	annEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if annEv.Type != AnnouncementEvent {
		t.Fatalf("announcement event type = %q, want %q", annEv.Type, AnnouncementEvent)
	}
	if annEv.Source.BusName != bgBus {
		t.Fatalf("announcement bus = %q, want %q", annEv.Source.BusName, bgBus)
	}
	if annEv.Captured.IsZero() {
		t.Fatal("announcement Event.Captured must be non-zero")
	}

	// Verify OnSelectedTab hooks run.selectedTabs.Remember using active tree metadata.
	run := adapter.currentRun()
	if run == nil {
		t.Fatal("active run is nil")
	}
	signals <- atspiEventSignal(
		fgBus,
		fgTab.Path,
		ATSPIEventInterfaceBase+"Object",
		"StateChanged",
		"selected",
		1,
		int32(0),
	)
	tabEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if tabEv.Type != SelectedStateEvent {
		t.Fatalf("selected tab event type = %q, want %q", tabEv.Type, SelectedStateEvent)
	}
	if gotTab, ok := run.selectedTabs.Lookup(fgWin); !ok || gotTab != fgTab {
		t.Fatalf("selectedTabs.Lookup(%v) = (%v, %v), want (%v, true)", fgWin, gotTab, ok, fgTab)
	}

	if calls := postCaptureCalls.Load(); calls != 0 {
		t.Fatalf("GoEventFilter/dispatcher issued %d D-Bus calls after capture, want 0", calls)
	}

	// 5. ResetSecureState drops stale epoch events and clears tabs/slots/trees.
	oldEpoch := adapter.Dispatcher().SecureEpoch()
	staleSig := atspiEventSignal(
		fgBus,
		"/org/a11y/atspi/accessible/stale",
		ATSPIEventInterfaceBase+"Focus",
		"Focus",
		"",
		0,
		int32(0),
	)
	if _, _, err := adapter.Dispatcher().DispatchSignal(atspiEventSignal(
		fgBus,
		"/org/a11y/atspi/accessible/table",
		ATSPIEventInterfaceBase+"Object",
		"SelectionChanged",
		"",
		99,
		int32(0),
	), oldEpoch); err != nil {
		t.Fatalf("queue pre-reset selection: %v", err)
	}
	adapter.ResetSecureState()

	if adapter.Dispatcher().SecureEpoch() != oldEpoch+1 {
		t.Fatalf("dispatcher SecureEpoch = %d, want %d", adapter.Dispatcher().SecureEpoch(), oldEpoch+1)
	}
	if adapter.Dispatcher().HasPendingSelection() {
		t.Fatal("pending selection survived ResetSecureState")
	}
	if enq, _, err := adapter.Dispatcher().DispatchSignal(staleSig, oldEpoch); err != nil || enq {
		t.Fatalf("stale epoch signal accepted after reset: enq=%v err=%v", enq, err)
	}
	if run.selectedTabs.Len() != 0 {
		t.Fatalf("selectedTabs.Len = %d after ResetSecureState, want 0", run.selectedTabs.Len())
	}
	if run.docSlots.ActiveRoot().Valid() {
		t.Fatalf("docSlots.ActiveRoot = %v after ResetSecureState, want empty", run.docSlots.ActiveRoot())
	}
	if adapter.Tree() != nil {
		t.Fatal("Tree was not cleared by ResetSecureState")
	}
	select {
	case ev := <-adapter.Events():
		t.Fatalf("stale event remained in Events() after ResetSecureState: %#v", ev)
	default:
	}

	// 6. Stop shuts down cleanly with zero leaked goroutines.
	trackCalls.Store(false)
	if err := adapter.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoAdapterEnrichCacheMissLiveEvents(t *testing.T) {
	baseline := runtime.NumGoroutine()
	bus := ":1.live"
	entryPath := "/org/a11y/atspi/accessible/entry"
	rowPath := "/org/a11y/atspi/accessible/row"
	appPath := "/org/a11y/atspi/accessible/root"

	var sawChildren, sawExtents, sawText, sawActions atomic.Bool
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		switch call.Method {
		case ATSPIAccessibleGetChildren:
			sawChildren.Store(true)
		case ATSPIComponentGetExtents:
			sawExtents.Store(true)
		case ATSPITextGetText:
			sawText.Store(true)
		case ATSPIApplicationBusAddress:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		case ATSPIAccessibleGetApplication:
			return []any{[]any{bus, dbus.ObjectPath(appPath)}}, nil
		case dbusPropertiesGetMethod:
			if len(call.Args) == 2 {
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPIActionIface && prop == "NActions" {
					sawActions.Store(true)
				}
				if iface == ATSPIApplicationIface && prop == "ToolkitName" {
					return []any{dbus.MakeVariant("GTK")}, nil
				}
				if iface == ATSPIAccessibleIface && string(call.Path) == appPath && prop == "Name" {
					return []any{dbus.MakeVariant("ProbeApp")}, nil
				}
				if iface == ATSPIAccessibleIface && prop == "Name" {
					if string(call.Path) == entryPath {
						return []any{dbus.MakeVariant("Search")}, nil
					}
					if string(call.Path) == rowPath {
						return []any{dbus.MakeVariant("Alpha")}, nil
					}
				}
				if iface == ATSPIAccessibleIface && prop == "Description" {
					return []any{dbus.MakeVariant("")}, nil
				}
				if iface == ATSPIAccessibleIface && prop == "ChildCount" {
					return []any{dbus.MakeVariant(int32(0))}, nil
				}
				if iface == ATSPIAccessibleIface && prop == "Parent" {
					return []any{[]any{bus, dbus.ObjectPath(appPath)}}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
		case ATSPIAccessibleGetInterfaces:
			return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface, ATSPIActionIface}}, nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetRole:
			if string(call.Path) == entryPath {
				return []any{uint32(ATSPIRoleEntry)}, nil
			}
			return []any{uint32(ATSPIRoleTableCell)}, nil
		case ATSPIAccessibleGetRoleName:
			if string(call.Path) == entryPath {
				return []any{"entry"}, nil
			}
			return []any{"table cell"}, nil
		case ATSPIAccessibleGetState:
			if string(call.Path) == entryPath {
				return []any{encodeTestStateWords(
					ATSPIStateVisible,
					ATSPIStateShowing,
					ATSPIStateSensitive,
					ATSPIStateFocused,
					ATSPIStateEditable,
					ATSPIStateSingleLine,
					ATSPIStateSupportsAutocompletion,
					ATSPIStateHasPopup,
				)}, nil
			}
			return []any{encodeTestStateWords(
				ATSPIStateVisible,
				ATSPIStateShowing,
				ATSPIStateSensitive,
				ATSPIStateSelected,
			)}, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	signals := make(chan *dbus.Signal, 8)
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: signals,
		},
		EventTypes: []string{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = adapter.Stop(ctx)
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	// Disable sound-geometry capture so this test specifically verifies that
	// enrichEvent's FetchNode options remain bounded (no children/extents/text).
	adapter.SetCaptureSoundGeometry(false)

	// 1. Live focus: event on uncached entry.
	signals <- atspiEventSignal(bus, entryPath, ATSPIEventInterfaceBase+"Focus", "Focus", "", 0, int32(0))
	focusEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if focusEv.Source.Name != "Search" || focusEv.Source.Role != "entry" || !focusEv.Source.Focused ||
		focusEv.Source.ApplicationName != "ProbeApp" || focusEv.Source.ToolkitName != "GTK" {
		t.Fatalf("focus: enriched source = %+v", focusEv.Source)
	}
	if !focusEv.Source.Editable || !focusEv.Source.Autocomplete || !focusEv.Source.HasPopup ||
		!focusEv.Source.Visible || !focusEv.Source.Showing || !focusEv.Source.Sensitive || !focusEv.Source.SensitiveKnown {
		t.Fatalf("focus: missing enriched state flags: %+v", focusEv.Source)
	}

	// 2. Live state-changed:focused on uncached entry.
	signals <- atspiEventSignal(bus, entryPath, ATSPIEventInterfaceBase+"Object", "StateChanged", "focused", 1, int32(0))
	focusedEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if focusedEv.Source.Name != "Search" || focusedEv.Source.Role != "entry" || !focusedEv.Source.Focused ||
		focusedEv.Source.ApplicationName != "ProbeApp" {
		t.Fatalf("state-changed:focused enriched source = %+v", focusedEv.Source)
	}

	// 3. Live state-changed:selected on uncached table cell.
	signals <- atspiEventSignal(bus, rowPath, ATSPIEventInterfaceBase+"Object", "StateChanged", "selected", 1, int32(0))
	selEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if selEv.Source.Name != "Alpha" || selEv.Source.Role != "table cell" || !selEv.Source.Selected ||
		selEv.Source.ApplicationName != "ProbeApp" {
		t.Fatalf("state-changed:selected enriched source = %+v", selEv.Source)
	}

	if sawChildren.Load() || sawExtents.Load() || sawText.Load() {
		t.Fatalf("enrichment violated bounded FetchNode opts: children=%v extents=%v text=%v",
			sawChildren.Load(), sawExtents.Load(), sawText.Load())
	}
	_ = sawActions.Load()
}

func TestGoAdapterEnrichSkipsCachedIgnoredHungAndSecure(t *testing.T) {
	baseline := runtime.NumGoroutine()
	bus := ":1.skip"
	cachedID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/cached"}
	missID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/miss"}
	pwID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/pw"}

	var calls atomic.Int32
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		calls.Add(1)
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes: []string{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = adapter.Stop(ctx)
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	tree, err := NewAccessibleTree(cachedID, []TreeNode{
		{
			Snapshot: Snapshot{
				BusName:         cachedID.BusName,
				Path:            cachedID.Path,
				Role:            "push button",
				Name:            "OK",
				ApplicationName: "CachedApp",
			},
			Children: []ObjectID{pwID},
		},
		{
			Snapshot: Snapshot{
				BusName:         pwID.BusName,
				Path:            pwID.Path,
				Role:            "password text",
				Name:            "Password",
				ApplicationName: "CachedApp",
				Text:            "super-secret",
				ValueText:       "super-secret",
				SelectionText:   "secret",
				BrailleLine:     "super-secret",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	// 1. Cached node uses fast path (0 D-Bus calls).
	ev := NewEvent(FocusedStateEvent, Snapshot{BusName: cachedID.BusName, Path: cachedID.Path})
	ev.Detail1 = 1
	adapter.enrichEvent(ATSPIEvent{Type: FocusedStateEvent, Detail1: 1, Source: ATSPIObjectReference{BusName: cachedID.BusName, Path: dbus.ObjectPath(cachedID.Path)}}, &ev)
	if calls.Load() != 0 || ev.Source.Name != "OK" || ev.Source.Role != "push button" || !ev.Source.Focused || ev.Source.ApplicationName != "CachedApp" {
		t.Fatalf("cached enrich: calls=%d source=%+v", calls.Load(), ev.Source)
	}

	// 2. Password text is always redacted when enriching.
	pwEv := NewEvent(FocusEvent, Snapshot{BusName: pwID.BusName, Path: pwID.Path})
	adapter.enrichEvent(ATSPIEvent{Type: FocusEvent, Source: ATSPIObjectReference{BusName: pwID.BusName, Path: dbus.ObjectPath(pwID.Path)}}, &pwEv)
	if calls.Load() != 0 || pwEv.Source.Role != "password text" ||
		pwEv.Source.Text != "" || pwEv.Source.ValueText != "" || pwEv.Source.SelectionText != "" || pwEv.Source.BrailleLine != "" {
		t.Fatalf("password enrich leaked text: calls=%d source=%+v", calls.Load(), pwEv.Source)
	}

	// 3. Non-semantic property-change events never hit D-Bus.
	for _, propType := range []string{
		"object:property-change:widget",
		"object:property-change:renderer",
		"object:property-change:accessible-parent",
	} {
		ignEv := NewEvent(propType, Snapshot{BusName: missID.BusName, Path: missID.Path})
		adapter.enrichEvent(ATSPIEvent{Type: propType, Source: ATSPIObjectReference{BusName: missID.BusName, Path: dbus.ObjectPath(missID.Path)}}, &ignEv)
	}
	if calls.Load() != 0 {
		t.Fatalf("ignored property-change events issued %d D-Bus calls", calls.Load())
	}

	// 4. Hung provider never hits D-Bus.
	run := adapter.currentRun()
	run.registry.MarkProviderHung(bus, time.Now())
	hungEv := NewEvent(FocusEvent, Snapshot{BusName: missID.BusName, Path: missID.Path})
	adapter.enrichEvent(ATSPIEvent{Type: FocusEvent, Source: ATSPIObjectReference{BusName: missID.BusName, Path: dbus.ObjectPath(missID.Path)}}, &hungEv)
	if calls.Load() != 0 {
		t.Fatalf("hung provider enrichment issued %d D-Bus calls", calls.Load())
	}
	run.registry.MarkProviderHung(bus, time.Now().Add(-providerHungCooldown-time.Second))

	// 5. Secure input active skips enrichment completely.
	adapter.SetSecureInputActive(true)
	secEv := NewEvent(FocusEvent, Snapshot{BusName: missID.BusName, Path: missID.Path})
	adapter.enrichEvent(ATSPIEvent{Type: FocusEvent, Source: ATSPIObjectReference{BusName: missID.BusName, Path: dbus.ObjectPath(missID.Path)}}, &secEv)
	if calls.Load() != 0 || secEv.Source.Role != "" {
		t.Fatalf("secure-input enrichment issued %d D-Bus calls, role=%q", calls.Load(), secEv.Source.Role)
	}
}

func TestGoAdapterEnrichCachedListTableRedirect(t *testing.T) {
	baseline := runtime.NumGoroutine()
	bus := ":1.gtktable"
	appID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/root"}
	winID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/window"}
	listID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/list"}
	cell00 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/cell00"}
	cell01 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/cell01"}
	cell10 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/cell10"}
	cell11 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/cell11"}

	var selectedRow atomic.Int32
	selectedRow.Store(0)

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		path := string(call.Path)
		switch call.Method {
		case ATSPIApplicationBusAddress:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		case ATSPIAccessibleGetApplication:
			return []any{[]any{bus, dbus.ObjectPath(appID.Path)}}, nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetInterfaces:
			if path == listID.Path {
				return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPISelectionIface, ATSPITableIface}}, nil
			}
			return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITableCellIface}}, nil
		case ATSPIAccessibleGetRole:
			if path == listID.Path {
				return []any{uint32(ATSPIRoleList)}, nil
			}
			return []any{uint32(ATSPIRoleTableCell)}, nil
		case ATSPIAccessibleGetRoleName:
			if path == listID.Path {
				return []any{"list"}, nil
			}
			return []any{"table cell"}, nil
		case ATSPIAccessibleGetState:
			if path == listID.Path {
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive, ATSPIStateFocusable, ATSPIStateFocused)}, nil
			}
			return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive, ATSPIStateSelected)}, nil
		case ATSPITableGetSelectedRows:
			return []any{[]int32{selectedRow.Load()}}, nil
		case atspiSelectionGetSelectedChild:
			if selectedRow.Load() == 1 {
				return []any{[]any{bus, dbus.ObjectPath(cell10.Path)}}, nil
			}
			return []any{[]any{bus, dbus.ObjectPath(cell00.Path)}}, nil
		case ATSPITableGetAccessibleAt:
			if len(call.Args) == 2 {
				row, _ := call.Args[0].(int32)
				col, _ := call.Args[1].(int32)
				var target string
				switch {
				case row == 0 && col == 0:
					target = cell00.Path
				case row == 0 && col == 1:
					target = cell01.Path
				case row == 1 && col == 0:
					target = cell10.Path
				case row == 1 && col == 1:
					target = cell11.Path
				}
				if target != "" {
					return []any{[]any{bus, dbus.ObjectPath(target)}}, nil
				}
			}
		case atspiTableCellRowColSpanMeth:
			row := int32(0)
			if path == cell10.Path || path == cell11.Path {
				row = 1
			}
			col := int32(0)
			if path == cell01.Path || path == cell11.Path {
				col = 1
			}
			return []any{row, col, int32(1), int32(1)}, nil
		case dbusPropertiesGetMethod:
			if len(call.Args) == 2 {
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				switch {
				case iface == ATSPIApplicationIface && prop == "ToolkitName":
					return []any{dbus.MakeVariant("GTK")}, nil
				case iface == ATSPIAccessibleIface && path == appID.Path && prop == "Name":
					return []any{dbus.MakeVariant("ProbeApp")}, nil
				case iface == ATSPIAccessibleIface && path == listID.Path && prop == "Name":
					return []any{dbus.MakeVariant("Probe items")}, nil
				case iface == ATSPIAccessibleIface && prop == "Name":
					switch path {
					case cell00.Path:
						return []any{dbus.MakeVariant("Alpha")}, nil
					case cell01.Path:
						return []any{dbus.MakeVariant("Document")}, nil
					case cell10.Path:
						return []any{dbus.MakeVariant("Beta")}, nil
					case cell11.Path:
						return []any{dbus.MakeVariant("Shortcut")}, nil
					}
				case iface == ATSPIAccessibleIface && prop == "Description":
					return []any{dbus.MakeVariant("")}, nil
				case iface == ATSPIAccessibleIface && prop == "ChildCount":
					if path == listID.Path {
						return []any{dbus.MakeVariant(int32(4))}, nil
					}
					return []any{dbus.MakeVariant(int32(0))}, nil
				case iface == ATSPIAccessibleIface && prop == "Parent":
					return []any{[]any{bus, dbus.ObjectPath(listID.Path)}}, nil
				case iface == ATSPITableIface && prop == "NRows":
					return []any{dbus.MakeVariant(int32(2))}, nil
				case iface == ATSPITableIface && prop == "NColumns":
					return []any{dbus.MakeVariant(int32(2))}, nil
				case iface == ATSPITableCellIface && prop == "Table":
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(listID.Path)})}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	signals := make(chan *dbus.Signal, 8)
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: signals,
		},
		EventTypes: []string{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = adapter.Stop(ctx)
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	// Install a cached tree matching CaptureDesktop on a GTK list-table.
	tree, err := NewAccessibleTree(winID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: winID.BusName, Path: winID.Path, Role: "frame", Name: "Table presentation probe"},
			Children: []ObjectID{listID},
		},
		{
			Snapshot: Snapshot{
				BusName:         listID.BusName,
				Path:            listID.Path,
				Role:            "list",
				Name:            "Probe items",
				ToolkitName:     "GTK",
				ChildCountKnown: true,
				ChildCount:      4,
				StatesKnown:     true,
			},
			Children: []ObjectID{cell00, cell01, cell10, cell11},
		},
		{Snapshot: Snapshot{BusName: cell00.BusName, Path: cell00.Path, Role: "table cell", Name: "Alpha"}},
		{Snapshot: Snapshot{BusName: cell01.BusName, Path: cell01.Path, Role: "table cell", Name: "Document"}},
		{Snapshot: Snapshot{BusName: cell10.BusName, Path: cell10.Path, Role: "table cell", Name: "Beta"}},
		{Snapshot: Snapshot{BusName: cell11.BusName, Path: cell11.Path, Role: "table cell", Name: "Shortcut"}},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	// Cached populated GTK list-table redirects focus and selection-changed to selected child.
	signals <- atspiEventSignal(bus, listID.Path, ATSPIEventInterfaceBase+"Focus", "Focus", "", 0, int32(0))
	focusEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if focusEv.Source.Name != "Alpha" || focusEv.Source.TableName != "Probe items" ||
		focusEv.Source.TableRowText != "Alpha, Document" || !focusEv.Source.GUITable {
		t.Fatalf("cached list-table focus = %+v", focusEv.Source)
	}

	selectedRow.Store(1)
	signals <- atspiEventSignal(bus, listID.Path, ATSPIEventInterfaceBase+"Object", "SelectionChanged", "", 0, int32(0))
	selEv := waitForEvent(t, adapter.Events(), 2*time.Second)
	if selEv.Source.Name != "Beta" || selEv.Source.TableName != "Probe items" ||
		selEv.Source.TableRowText != "Beta, Shortcut" || !selEv.Source.GUITable {
		t.Fatalf("cached list-table selection = %+v", selEv.Source)
	}
}

func TestGoAdapterDesktopPrefetchCacheGetItemsOnce(t *testing.T) {
	const (
		appBus    = ":1.ff"
		leafCount = 99
	)
	appRoot := ObjectID{BusName: appBus, Path: "/org/a11y/atspi/accessible/root"}
	desktopRoot := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}

	leafRefs := make([]DBusObjRef, 0, leafCount)
	cacheItems := make([][]any, 0, leafCount+1)
	leafSet := make(map[string]int, leafCount)
	for i := 0; i < leafCount; i++ {
		p := dbus.ObjectPath("/org/a11y/atspi/accessible/p" + string(rune('a'+i/26)) + string(rune('a'+i%26)))
		leafRefs = append(leafRefs, DBusObjRef{BusName: appBus, Path: p})
		leafSet[string(p)] = i
		cacheItems = append(cacheItems, []any{
			[]any{appBus, p},
			[]any{appBus, dbus.ObjectPath(appRoot.Path)},
			[]any{appBus, dbus.ObjectPath(appRoot.Path)},
			[]any{}, // legacy 9-field: empty children
			[]string{ATSPIAccessibleIface},
			"Paragraph",
			uint32(ATSPIRoleParagraph),
			"",
			encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive),
		})
	}
	rawChildRefs := make([]any, 0, len(leafRefs))
	for _, ref := range leafRefs {
		rawChildRefs = append(rawChildRefs, []any{ref.BusName, ref.Path})
	}
	// Prepend appRoot (with legacy 9-field children list).
	cacheItems = append([][]any{{
		[]any{appBus, dbus.ObjectPath(appRoot.Path)},
		[]any{appBus, dbus.ObjectPath(appRoot.Path)},
		[]any{desktopRoot.BusName, dbus.ObjectPath(desktopRoot.Path)},
		rawChildRefs,
		[]string{ATSPIAccessibleIface, ATSPIApplicationIface},
		"Firefox",
		uint32(ATSPIRoleApplication),
		"",
		encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive),
	}}, cacheItems...)

	runScenario := func(t *testing.T, noCache bool, failGetItems bool) (totalCalls int32, getItemsCalls int32, appPropCalls int32, nodes int) {
		t.Helper()
		var total, getItems, appProps atomic.Int32
		caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
			if vals, err, ok := handleRegistryAndMatch(call); ok {
				return vals, err
			}
			if call.BusName == appBus {
				total.Add(1)
			}
			if call.BusName == desktopRoot.BusName && call.Path == dbus.ObjectPath(desktopRoot.Path) {
				handler := handleSimpleAccessible(
					ATSPIRoleDesktopFrame,
					"main",
					[]DBusObjRef{{BusName: appBus, Path: dbus.ObjectPath(appRoot.Path)}},
					encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing),
				)
				if vals, err, ok := handler(call); ok {
					return vals, err
				}
			}
			if call.Method == CacheGetItemsMethod && call.BusName == appBus {
				getItems.Add(1)
				if failGetItems {
					return nil, context.DeadlineExceeded
				}
				return []any{cacheItems}, nil
			}
			if call.BusName == appBus {
				if call.Method == ATSPIApplicationBusAddress {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				}
				if call.Method == ATSPIAccessibleGetApplication {
					return []any{[]any{appBus, dbus.ObjectPath(appRoot.Path)}}, nil
				}
				if call.Method == dbusPropertiesGetMethod && len(call.Args) == 2 {
					iface, _ := call.Args[0].(string)
					prop, _ := call.Args[1].(string)
					if iface == ATSPIAccessibleIface {
						appProps.Add(1)
						switch prop {
						case "Name":
							if call.Path == dbus.ObjectPath(appRoot.Path) {
								return []any{dbus.MakeVariant("Firefox")}, nil
							}
							return []any{dbus.MakeVariant("Paragraph")}, nil
						case "Description":
							return []any{dbus.MakeVariant("")}, nil
						case "ChildCount":
							if call.Path == dbus.ObjectPath(appRoot.Path) {
								return []any{dbus.MakeVariant(int32(leafCount))}, nil
							}
							return []any{dbus.MakeVariant(int32(0))}, nil
						case "Parent":
							return []any{dbus.MakeVariant([]any{desktopRoot.BusName, dbus.ObjectPath(desktopRoot.Path)})}, nil
						}
					}
					if iface == ATSPIApplicationIface {
						switch prop {
						case "ToolkitName":
							return []any{dbus.MakeVariant("Gecko")}, nil
						case "Version":
							return []any{dbus.MakeVariant("135.0")}, nil
						}
					}
				}
				if call.Method == ATSPIAccessibleGetRole {
					if call.Path == dbus.ObjectPath(appRoot.Path) {
						return []any{uint32(ATSPIRoleApplication)}, nil
					}
					return []any{uint32(ATSPIRoleParagraph)}, nil
				}
				if call.Method == ATSPIAccessibleGetRoleName {
					if call.Path == dbus.ObjectPath(appRoot.Path) {
						return []any{"application"}, nil
					}
					return []any{"paragraph"}, nil
				}
				if call.Method == ATSPIAccessibleGetState {
					return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)}, nil
				}
				if call.Method == ATSPIAccessibleGetInterfaces {
					return []any{[]string{ATSPIAccessibleIface}}, nil
				}
				if call.Method == ATSPIAccessibleGetAttributes {
					return []any{map[string]string{}}, nil
				}
				if call.Method == ATSPIAccessibleGetChildren {
					if call.Path == dbus.ObjectPath(appRoot.Path) {
						return []any{rawChildRefs}, nil
					}
					return []any{[]any{}}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		})

		lookup := func(key string) (string, bool) {
			if noCache && key == "ATSPI_NO_CACHE" {
				return "1", true
			}
			return "", false
		}
		adapter := NewGoAdapter(GoAdapterConfig{
			Transport: GoBackendTransport{
				Shared:    caller,
				Signals:   make(chan *dbus.Signal, 4),
				LookupEnv: lookup,
			},
			EventTypes:         []string{},
			CachePrepareBudget: 20 * time.Millisecond,
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := adapter.Start(ctx); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = adapter.Stop(context.Background()) }()

		tree, err := adapter.CaptureDesktop(ctx)
		if err != nil {
			t.Fatalf("CaptureDesktop: %v", err)
		}
		tree.mu.RLock()
		nodeCount := len(tree.nodes)
		tree.mu.RUnlock()
		return total.Load(), getItems.Load(), appProps.Load(), nodeCount
	}

	coldTotal, coldGetItems, coldProps, coldNodes := runScenario(t, true, false)
	warmTotal, warmGetItems, warmProps, warmNodes := runScenario(t, false, false)
	_, expiredGetItems, _, expiredNodes := runScenario(t, false, true)

	t.Logf("100-node app bus D-Bus calls: no_cache=%d (props=%d, getItems=%d, nodes=%d) | cache_enabled=%d (props=%d, getItems=%d, nodes=%d)",
		coldTotal, coldProps, coldGetItems, coldNodes,
		warmTotal, warmProps, warmGetItems, warmNodes)

	if coldNodes != leafCount+2 || warmNodes != leafCount+2 || expiredNodes != leafCount+2 {
		t.Fatalf("unexpected node counts: cold=%d warm=%d expired=%d want=%d", coldNodes, warmNodes, expiredNodes, leafCount+2)
	}
	if coldGetItems != 0 {
		t.Fatalf("ATSPI_NO_CACHE=1 called Cache.GetItems %d times, want 0", coldGetItems)
	}
	if warmGetItems != 1 {
		t.Fatalf("cache-enabled CaptureDesktop called Cache.GetItems %d times, want 1", warmGetItems)
	}
	if warmProps != 0 {
		t.Fatalf("cache-enabled CaptureDesktop issued %d Accessible Properties.Get calls, want 0", warmProps)
	}
	if warmTotal >= coldTotal/4 {
		t.Fatalf("expected >4x D-Bus call reduction: warm=%d cold=%d", warmTotal, coldTotal)
	}
	if expiredGetItems != 1 {
		t.Fatalf("timed-out Cache.GetItems retried (%d calls), want 1", expiredGetItems)
	}
}

func TestGoAdapterCaptureDocumentResolvesRoot(t *testing.T) {
	bus := ":1.77"
	appID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/app"}
	frameID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/frame"}
	chromeID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/chrome"}
	docID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/doc"}
	headingID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/heading"}
	linkID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/link"}

	type fakeNode struct {
		role     uint32
		roleName string
		name     string
		parent   ObjectID
		children []DBusObjRef
	}
	nodes := map[string]fakeNode{
		appID.Path: {
			role:     ATSPIRoleApplication,
			roleName: "application",
			name:     "Browser",
			children: []DBusObjRef{{BusName: bus, Path: dbus.ObjectPath(frameID.Path)}},
		},
		frameID.Path: {
			role:     ATSPIRoleFrame,
			roleName: "frame",
			name:     "Browser Window",
			parent:   appID,
			children: []DBusObjRef{
				{BusName: bus, Path: dbus.ObjectPath(chromeID.Path)},
				{BusName: bus, Path: dbus.ObjectPath(docID.Path)},
			},
		},
		chromeID.Path: {
			role:     ATSPIRoleComboBox,
			roleName: "combo box",
			name:     "Address bar",
			parent:   frameID,
		},
		docID.Path: {
			role:     ATSPIRoleDocumentWeb,
			roleName: "document web",
			name:     "Test Page",
			parent:   frameID,
			children: []DBusObjRef{
				{BusName: bus, Path: dbus.ObjectPath(headingID.Path)},
				{BusName: bus, Path: dbus.ObjectPath(linkID.Path)},
			},
		},
		headingID.Path: {
			role:     ATSPIRoleHeading,
			roleName: "heading",
			name:     "Page Heading",
			parent:   docID,
		},
		linkID.Path: {
			role:     ATSPIRoleLink,
			roleName: "link",
			name:     "Page Link",
			parent:   docID,
		},
	}

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.Method == CacheGetItemsMethod {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
		}
		if call.Method == ATSPIApplicationBusAddress {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
		node, ok := nodes[string(call.Path)]
		if !ok {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}
		}
		if call.Method == dbusPropertiesGetMethod && len(call.Args) == 2 {
			if prop, _ := call.Args[1].(string); prop == "Parent" {
				if node.parent.Valid() {
					return []any{dbus.MakeVariant([]any{node.parent.BusName, dbus.ObjectPath(node.parent.Path)})}, nil
				}
				return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(atspiNullObjectPath)})}, nil
			}
		}
		if call.Method == ATSPIAccessibleGetRoleName {
			return []any{node.roleName}, nil
		}
		base := handleSimpleAccessible(node.role, node.name, node.children, encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing))
		if vals, err, handled := base(call); handled {
			return vals, err
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:         []string{},
		CachePrepareBudget: 20 * time.Millisecond,
	})
	ctx := context.Background()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(ctx) }()

	// Capturing from a child link resolves the enclosing document root and includes sibling heading.
	adapter.retainFocusObject(linkID)
	adapter.retainFocusObject(headingID)
	adapter.retainFocusObject(chromeID)
	linkTree, err := adapter.CaptureDocument(ctx, linkID)
	if err != nil {
		t.Fatalf("CaptureDocument(linkID): %v", err)
	}
	rootRef, err := linkTree.Root()
	if err != nil {
		t.Fatalf("Root: %v", err)
	}
	if rootRef.ID() != docID {
		t.Fatalf("CaptureDocument(linkID) root = %v, want %v", rootRef.ID(), docID)
	}
	headingRef, err := linkTree.Reference(headingID)
	if err != nil {
		t.Fatalf("sibling heading missing from document tree: %v", err)
	}
	headingSnap, err := linkTree.Resolve(headingRef)
	if err != nil || headingSnap.Name != "Page Heading" {
		t.Fatalf("sibling heading resolve = %+v, err=%v", headingSnap, err)
	}

	// Capturing from a different child of the same document reuses the same document root slot.
	headingTree, err := adapter.CaptureDocument(ctx, headingID)
	if err != nil {
		t.Fatalf("CaptureDocument(headingID): %v", err)
	}
	headingRootRef, err := headingTree.Root()
	if err != nil {
		t.Fatalf("headingTree.Root: %v", err)
	}
	if headingRootRef.ID() != docID {
		t.Fatalf("CaptureDocument(headingID) root = %v, want %v", headingRootRef.ID(), docID)
	}
	run := adapter.currentRun()
	if run == nil || run.docSlots.ActiveRoot() != docID || run.docSlots.StashedLen() != 0 {
		t.Fatalf("docSlots active=%v stashed=%d, want active=%v stashed=0",
			run.docSlots.ActiveRoot(), run.docSlots.StashedLen(), docID)
	}

	// CaptureDocumentText also resolves the enclosing document root.
	textTree, err := adapter.CaptureDocumentText(ctx, linkID)
	if err != nil {
		t.Fatalf("CaptureDocumentText(linkID): %v", err)
	}
	textRootRef, err := textTree.Root()
	if err != nil {
		t.Fatalf("textTree.Root: %v", err)
	}
	if textRootRef.ID() != docID {
		t.Fatalf("CaptureDocumentText(linkID) root = %v, want %v", textRootRef.ID(), docID)
	}

	// Non-document chrome node returns ErrNotInDocument.
	if _, err := adapter.CaptureDocument(ctx, chromeID); !errors.Is(err, ErrNotInDocument) {
		t.Fatalf("CaptureDocument(chromeID) = %v, want ErrNotInDocument", err)
	}
	if _, err := adapter.CaptureDocumentText(ctx, chromeID); !errors.Is(err, ErrNotInDocument) {
		t.Fatalf("CaptureDocumentText(chromeID) = %v, want ErrNotInDocument", err)
	}
}

func TestGoAdapterRetainedFocusDocumentGate(t *testing.T) {
	bus := ":1.71"
	docID := NewObjectID(bus, "/org/a11y/atspi/accessible/doc")
	unknownID := NewObjectID(bus, "/org/a11y/atspi/accessible/unknown")

	var providerCalls atomic.Int32
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		}
		providerCalls.Add(1)
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:         []string{},
		CachePrepareBudget: 20 * time.Millisecond,
	})
	ctx := context.Background()
	if err := adapter.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(ctx) }()

	// Unretained object must fail immediately with ErrObjectNotFound and zero provider calls.
	if _, err := adapter.CaptureDocument(ctx, unknownID); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("CaptureDocument(unknownID) = %v, want ErrObjectNotFound", err)
	}
	if _, err := adapter.CaptureDocumentContext(ctx, unknownID); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("CaptureDocumentContext(unknownID) = %v, want ErrObjectNotFound", err)
	}
	if got := providerCalls.Load(); got != 0 {
		t.Fatalf("expected 0 provider D-Bus calls for unretained focus, got %d", got)
	}

	// Retain maxGoRetainedFocus+5 objects and verify oldest entries are evicted.
	adapter.retainFocusObject(docID)
	for i := 0; i < maxGoRetainedFocus; i++ {
		adapter.retainFocusObject(NewObjectID(bus, fmt.Sprintf("/org/a11y/atspi/accessible/extra_%d", i)))
	}
	if adapter.isRetainedDocumentObject(adapter.currentRun(), docID) {
		t.Fatal("expected oldest retained focus object to be evicted past maxGoRetainedFocus")
	}

	// ResetSecureState clears retained focus entries.
	adapter.retainFocusObject(docID)
	if !adapter.isRetainedDocumentObject(adapter.currentRun(), docID) {
		t.Fatal("expected docID to be retained")
	}
	adapter.ResetSecureState()
	if adapter.isRetainedDocumentObject(adapter.currentRun(), docID) {
		t.Fatal("expected ResetSecureState to clear retained focus")
	}
}

func TestGoAdapterEnrichWindowDescription(t *testing.T) {
	bus := ":1.72"
	winID := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	cellID := NewObjectID(bus, "/org/a11y/atspi/accessible/cell")

	t.Run("cached braille context", func(t *testing.T) {
		adapter := NewGoAdapter(GoAdapterConfig{})
		tree, err := NewAccessibleTree(winID, []TreeNode{
			{
				Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Servers", Description: "Server List Description"},
				Children: []ObjectID{cellID},
			},
			{
				Snapshot: Snapshot{BusName: bus, Path: cellID.Path, Role: "table cell", Name: "alpha"},
			},
		})
		if err != nil {
			t.Fatalf("NewAccessibleTree: %v", err)
		}
		adapter.stateMu.Lock()
		adapter.tree = tree
		adapter.stateMu.Unlock()

		ev := Event{
			Type:   FocusEvent,
			Window: winID,
			Source: Snapshot{BusName: bus, Path: cellID.Path, Role: "table cell"},
		}
		adapter.enrichEvent(ATSPIEvent{Type: FocusEvent, Source: ATSPIObjectReference{BusName: cellID.BusName, Path: dbus.ObjectPath(cellID.Path)}}, &ev)
		if ev.WindowDescription != "Server List Description" {
			t.Fatalf("WindowDescription = %q, want %q", ev.WindowDescription, "Server List Description")
		}
	})

	t.Run("live dbus description property", func(t *testing.T) {
		caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
				return nil, nil
			case ATSPIAccessibleGetRoleName:
				if string(call.Path) == cellID.Path {
					return []any{"table cell"}, nil
				}
				return []any{"frame"}, nil
			case ATSPIAccessibleGetRole:
				if string(call.Path) == cellID.Path {
					return []any{uint32(ATSPIRoleTableCell)}, nil
				}
				return []any{uint32(ATSPIRoleFrame)}, nil
			case ATSPIAccessibleGetState:
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateShowing, ATSPIStateVisible), nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				switch {
				case iface == ATSPIAccessibleIface && prop == "Description" && string(call.Path) == winID.Path:
					return []any{dbus.MakeVariant("Live Window Description")}, nil
				case iface == ATSPIAccessibleIface && prop == "Name":
					return []any{dbus.MakeVariant("beta")}, nil
				case iface == ATSPIAccessibleIface && prop == "Interfaces":
					return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface})}, nil
				case iface == ATSPIAccessibleIface && prop == "Parent":
					if string(call.Path) == cellID.Path {
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(winID.Path)})}, nil
					}
					return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(ATSPINullPath)})}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		})
		adapter := NewGoAdapter(GoAdapterConfig{
			Transport: GoBackendTransport{
				Shared:  caller,
				Signals: make(chan *dbus.Signal, 4),
			},
			EventTypes:     []string{},
			CaptureTimeout: 250 * time.Millisecond,
		})
		if err := adapter.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = adapter.Stop(context.Background()) }()

		ev := Event{
			Type:   FocusEvent,
			Window: winID,
			Source: Snapshot{BusName: bus, Path: cellID.Path},
		}
		adapter.enrichEvent(ATSPIEvent{Type: FocusEvent, Source: ATSPIObjectReference{BusName: cellID.BusName, Path: dbus.ObjectPath(cellID.Path)}}, &ev)
		if ev.WindowDescription != "Live Window Description" {
			t.Fatalf("WindowDescription = %q, want %q", ev.WindowDescription, "Live Window Description")
		}
	})

	t.Run("selection changed redirect from cached table populates window description", func(t *testing.T) {
		tableID := NewObjectID(bus, "/org/a11y/atspi/accessible/table")
		wantDesc := "Select an item and press Enter to open it."
		caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
				return nil, nil
			case ATSPIAccessibleGetRoleName:
				switch string(call.Path) {
				case tableID.Path:
					return []any{"table"}, nil
				case cellID.Path:
					return []any{"table cell"}, nil
				default:
					return []any{"frame"}, nil
				}
			case ATSPIAccessibleGetRole:
				switch string(call.Path) {
				case tableID.Path:
					return []any{uint32(ATSPIRoleTable)}, nil
				case cellID.Path:
					return []any{uint32(ATSPIRoleTableCell)}, nil
				default:
					return []any{uint32(ATSPIRoleFrame)}, nil
				}
			case ATSPIAccessibleGetState:
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateShowing, ATSPIStateVisible), nil
			case ATSPIAccessibleGetInterfaces:
				switch string(call.Path) {
				case tableID.Path:
					return []any{[]string{ATSPIAccessibleIface, ATSPISelectionIface, ATSPITableIface}}, nil
				case cellID.Path:
					return []any{[]string{ATSPIAccessibleIface, ATSPITableCellIface}}, nil
				default:
					return []any{[]string{ATSPIAccessibleIface}}, nil
				}
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{"toolkit": "gtk"}}, nil
			case ATSPITableGetSelectedRows:
				return []any{[]int32{1}}, nil
			case atspiSelectionGetSelectedChild:
				return []any{[]any{bus, dbus.ObjectPath(cellID.Path)}}, nil
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				switch {
				case iface == ATSPIAccessibleIface && prop == "Name" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant("Beta")}, nil
				case iface == ATSPIAccessibleIface && prop == "Name" && string(call.Path) == tableID.Path:
					return []any{dbus.MakeVariant("Probe items")}, nil
				case iface == ATSPIAccessibleIface && prop == "Interfaces" && string(call.Path) == tableID.Path:
					return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPISelectionIface, ATSPITableIface})}, nil
				case iface == ATSPIAccessibleIface && prop == "Interfaces" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPITableCellIface})}, nil
				case iface == ATSPITableCellIface && prop == "Table" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(tableID.Path)})}, nil
				case iface == ATSPITableIface && prop == "NRows":
					return []any{dbus.MakeVariant(int32(2))}, nil
				case iface == ATSPITableIface && prop == "NColumns":
					return []any{dbus.MakeVariant(int32(2))}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		})
		adapter := NewGoAdapter(GoAdapterConfig{
			Transport: GoBackendTransport{
				Shared:  caller,
				Signals: make(chan *dbus.Signal, 4),
			},
			EventTypes:     []string{},
			CaptureTimeout: 250 * time.Millisecond,
		})
		if err := adapter.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = adapter.Stop(context.Background()) }()

		tree, err := NewAccessibleTree(winID, []TreeNode{
			{
				Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Table presentation probe", Description: wantDesc},
				Children: []ObjectID{tableID},
			},
			{
				Snapshot: Snapshot{BusName: bus, Path: tableID.Path, Role: "table", Name: "Probe items", TableRowCount: 2, TableColumnCount: 2},
				Children: []ObjectID{cellID},
			},
			{
				Snapshot: Snapshot{BusName: bus, Path: cellID.Path, Role: "table cell", Name: "Beta"},
			},
		})
		if err != nil {
			t.Fatalf("NewAccessibleTree: %v", err)
		}
		adapter.stateMu.Lock()
		adapter.tree = tree
		adapter.stateMu.Unlock()

		ev := Event{
			Type:   SelectionChangedEvent,
			Source: Snapshot{BusName: bus, Path: tableID.Path},
		}
		adapter.enrichEvent(ATSPIEvent{Type: SelectionChangedEvent, Source: ATSPIObjectReference{BusName: tableID.BusName, Path: dbus.ObjectPath(tableID.Path)}}, &ev)
		if ev.Source.Name != "Beta" || ev.Source.Role != "table cell" {
			t.Fatalf("redirected source = (%q, %q), want (Beta, table cell)", ev.Source.Name, ev.Source.Role)
		}
		if ev.WindowDescription != wantDesc {
			t.Fatalf("WindowDescription = %q, want %q", ev.WindowDescription, wantDesc)
		}
	})

	t.Run("selection changed redirect without cache walks parent for window description", func(t *testing.T) {
		tableID := NewObjectID(bus, "/org/a11y/atspi/accessible/table_uncached")
		wantDesc := "Uncached Window Description"
		caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
				return nil, nil
			case ATSPIAccessibleGetRoleName:
				switch string(call.Path) {
				case tableID.Path:
					return []any{"table"}, nil
				case cellID.Path:
					return []any{"table cell"}, nil
				default:
					return []any{"frame"}, nil
				}
			case ATSPIAccessibleGetRole:
				switch string(call.Path) {
				case tableID.Path:
					return []any{uint32(ATSPIRoleTable)}, nil
				case cellID.Path:
					return []any{uint32(ATSPIRoleTableCell)}, nil
				default:
					return []any{uint32(ATSPIRoleFrame)}, nil
				}
			case ATSPIAccessibleGetState:
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateShowing, ATSPIStateVisible), nil
			case ATSPIAccessibleGetInterfaces:
				switch string(call.Path) {
				case tableID.Path:
					return []any{[]string{ATSPIAccessibleIface, ATSPISelectionIface, ATSPITableIface}}, nil
				case cellID.Path:
					return []any{[]string{ATSPIAccessibleIface, ATSPITableCellIface}}, nil
				default:
					return []any{[]string{ATSPIAccessibleIface}}, nil
				}
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{"toolkit": "gtk"}}, nil
			case ATSPITableGetSelectedRows:
				return []any{[]int32{0}}, nil
			case atspiSelectionGetSelectedChild:
				return []any{[]any{bus, dbus.ObjectPath(cellID.Path)}}, nil
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				switch {
				case iface == ATSPIAccessibleIface && prop == "Name" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant("Beta")}, nil
				case iface == ATSPIAccessibleIface && prop == "Description" && string(call.Path) == winID.Path:
					return []any{dbus.MakeVariant(wantDesc)}, nil
				case iface == ATSPIAccessibleIface && prop == "Interfaces" && string(call.Path) == tableID.Path:
					return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPISelectionIface, ATSPITableIface})}, nil
				case iface == ATSPIAccessibleIface && prop == "Interfaces" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant([]string{ATSPIAccessibleIface, ATSPITableCellIface})}, nil
				case iface == ATSPIAccessibleIface && prop == "Parent":
					switch string(call.Path) {
					case cellID.Path:
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(tableID.Path)})}, nil
					case tableID.Path:
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(winID.Path)})}, nil
					default:
						return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(ATSPINullPath)})}, nil
					}
				case iface == ATSPITableCellIface && prop == "Table" && string(call.Path) == cellID.Path:
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(tableID.Path)})}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		})
		adapter := NewGoAdapter(GoAdapterConfig{
			Transport: GoBackendTransport{
				Shared:  caller,
				Signals: make(chan *dbus.Signal, 4),
			},
			EventTypes:     []string{},
			CaptureTimeout: 250 * time.Millisecond,
		})
		if err := adapter.Start(context.Background()); err != nil {
			t.Fatalf("Start: %v", err)
		}
		defer func() { _ = adapter.Stop(context.Background()) }()

		ev := Event{
			Type:   SelectionChangedEvent,
			Source: Snapshot{BusName: bus, Path: tableID.Path},
		}
		adapter.enrichEvent(ATSPIEvent{Type: SelectionChangedEvent, Source: ATSPIObjectReference{BusName: tableID.BusName, Path: dbus.ObjectPath(tableID.Path)}}, &ev)
		if ev.Window != winID {
			t.Fatalf("Window = %v, want %v", ev.Window, winID)
		}
		if ev.WindowDescription != wantDesc {
			t.Fatalf("WindowDescription = %q, want %q", ev.WindowDescription, wantDesc)
		}
	})
}

func TestGoAdapterCapturesRejectedWhileSecureInputActive(t *testing.T) {
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		default:
			t.Errorf("unexpected D-Bus call while locked: %s on %s", call.Method, call.Path)
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared:  caller,
			Signals: make(chan *dbus.Signal, 4),
		},
		EventTypes:     []string{},
		CaptureTimeout: 250 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	adapter.SetSecureInputActive(true)
	focus := NewObjectID(":1.72", "/org/a11y/atspi/accessible/1")

	if _, err := adapter.CaptureDesktop(context.Background()); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("CaptureDesktop err = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.CaptureReviewWindow(context.Background(), focus); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("CaptureReviewWindow err = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.CaptureDocument(context.Background(), focus); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("CaptureDocument err = %v, want ErrSecureInputActive", err)
	}
	if _, err := adapter.CaptureDocumentText(context.Background(), focus); !errors.Is(err, ErrSecureInputActive) {
		t.Fatalf("CaptureDocumentText err = %v, want ErrSecureInputActive", err)
	}
}

func TestGoAdapterSecureModeDropsSignalsAndInFlightDispatch(t *testing.T) {
	var enrichCalls atomic.Int32
	bus := ":1.lock"
	cellPath := dbus.ObjectPath("/org/a11y/atspi/accessible/cell")
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		default:
			enrichCalls.Add(1)
			return nil, fmt.Errorf("unexpected D-Bus call while locked: %s", call.Method)
		}
	})
	signals := make(chan *dbus.Signal, 4)
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{Shared: caller, Signals: signals},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	adapter.SetSecureInputActive(true)
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   cellPath,
		Name:   "org.a11y.atspi.Event.Object.ActiveDescendantChanged",
		Body: []any{
			"",
			int32(0),
			int32(0),
			dbus.MakeVariant(ATSPIObjectReference{BusName: bus, Path: cellPath}),
			map[string]dbus.Variant{},
		},
	}

	// Direct dispatch using the post-lock epoch must still be rejected while locked.
	enqueued, _, err := adapter.Dispatcher().Dispatch(ATSPIEvent{
		Type:   ActiveDescendantEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: cellPath},
	}, adapter.Dispatcher().SecureEpoch())
	if err != nil {
		t.Fatalf("Dispatch while locked returned error: %v", err)
	}
	if enqueued {
		t.Fatal("Dispatch enqueued event while secure input was active")
	}

	select {
	case ev := <-adapter.Events():
		t.Fatalf("AT-SPI event escaped secure mode: %+v", ev)
	case <-time.After(80 * time.Millisecond):
	}
	if got := enrichCalls.Load(); got != 0 {
		t.Fatalf("expected 0 D-Bus calls while locked, got %d", got)
	}

	// Unlock must not release the dropped signal.
	adapter.SetSecureInputActive(false)
	select {
	case ev := <-adapter.Events():
		t.Fatalf("dropped locked-mode event leaked after unlock: %+v", ev)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestGoAdapterEnrichActiveDescendantTablePosition(t *testing.T) {
	bus := ":1.activedesc"
	winID := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	tableID := NewObjectID(bus, "/org/a11y/atspi/accessible/table")
	cellID := NewObjectID(bus, "/org/a11y/atspi/accessible/cell")

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case ATSPIAccessibleGetRoleName:
			switch string(call.Path) {
			case cellID.Path:
				return []any{"table cell"}, nil
			case tableID.Path:
				return []any{"table"}, nil
			default:
				return []any{"frame"}, nil
			}
		case ATSPIAccessibleGetRole:
			switch string(call.Path) {
			case cellID.Path:
				return []any{uint32(ATSPIRoleTableCell)}, nil
			case tableID.Path:
				return []any{uint32(ATSPIRoleTable)}, nil
			default:
				return []any{uint32(ATSPIRoleFrame)}, nil
			}
		case ATSPIAccessibleGetState:
			return encodeTestStateSet(ATSPIStateShowing, ATSPIStateSelected), nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetInterfaces:
			if string(call.Path) == cellID.Path {
				return []any{[]string{ATSPIAccessibleIface, ATSPITableCellIface}}, nil
			}
			return []any{[]string{ATSPIAccessibleIface, ATSPITableIface}}, nil
		case ATSPITableCellIface + ".GetRowColumnSpan":
			return []any{true, int32(1), int32(1), int32(1), int32(1)}, nil
		case ATSPITableGetAccessibleAt:
			return []any{[]any{bus, dbus.ObjectPath(cellID.Path)}}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch iface + "." + prop {
			case ATSPIAccessibleIface + ".Name":
				if string(call.Path) == cellID.Path {
					return []any{dbus.MakeVariant("Shortcut")}, nil
				}
				return []any{dbus.MakeVariant("Probe items")}, nil
			case ATSPIAccessibleIface + ".Description":
				if string(call.Path) == winID.Path {
					return []any{dbus.MakeVariant("Select an item and press Enter to open it.")}, nil
				}
				return []any{dbus.MakeVariant("")}, nil
			case ATSPITableCellIface + ".Table":
				return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(tableID.Path)})}, nil
			case ATSPITableIface + ".NRows":
				return []any{dbus.MakeVariant(int32(2))}, nil
			case ATSPITableIface + ".NColumns":
				return []any{dbus.MakeVariant(int32(2))}, nil
			default:
				return []any{dbus.MakeVariant("")}, nil
			}
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	// Seed cached tree with a table cell lacking TablePositionKnown / TablePath.
	tree, err := NewAccessibleTree(winID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Table Window", Description: "Select an item and press Enter to open it."},
			Children: []ObjectID{tableID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: tableID.Path, Role: "table", Name: "Probe items"},
			Children: []ObjectID{cellID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: cellID.Path, Role: "table cell", Name: "Shortcut", StatesKnown: true, Selected: false},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	ev := NewEvent(ActiveDescendantEvent, Snapshot{BusName: bus, Path: cellID.Path})
	adapter.enrichEvent(ATSPIEvent{
		Type:   ActiveDescendantEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(cellID.Path)},
	}, &ev)

	if !ev.Source.TablePositionKnown || ev.Source.TableRowIndex != 1 || ev.Source.TableColumnIndex != 1 {
		t.Fatalf("ActiveDescendantEvent missing table position: %+v", ev.Source)
	}
	if ev.Source.TablePath != tableID.Path || !ev.Source.GUITable {
		t.Fatalf("ActiveDescendantEvent table metadata = path:%q gui:%v, want path:%q gui:true", ev.Source.TablePath, ev.Source.GUITable, tableID.Path)
	}
	if !ev.Source.StatesKnown || !ev.Source.Selected {
		t.Fatalf("ActiveDescendantEvent let stale cache overwrite live Selected state: %+v", ev.Source)
	}
}

func TestGoAdapterEnrichFocusBrailleLineAndPasswordRedaction(t *testing.T) {
	bus := ":1.braillefocus"
	winID := NewObjectID(bus, "/org/a11y/atspi/accessible/win")
	editID := NewObjectID(bus, "/org/a11y/atspi/accessible/edit")
	pwID := NewObjectID(bus, "/org/a11y/atspi/accessible/pw")

	var pwTextCalls atomic.Int32
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if string(call.Path) == pwID.Path && strings.HasPrefix(call.Method, ATSPITextIface+".") {
			pwTextCalls.Add(1)
		}
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case ATSPIAccessibleGetRoleName:
			if string(call.Path) == editID.Path {
				return []any{"text"}, nil
			}
			return []any{"password text"}, nil
		case ATSPIAccessibleGetRole:
			if string(call.Path) == editID.Path {
				return []any{uint32(ATSPIRoleText)}, nil
			}
			return []any{uint32(ATSPIRolePasswordText)}, nil
		case ATSPIAccessibleGetState:
			return encodeTestStateSet(ATSPIStateFocused, ATSPIStateEditable), nil
		case ATSPIAccessibleGetAttributes:
			return []any{map[string]string{}}, nil
		case ATSPIAccessibleGetInterfaces:
			return []any{[]string{ATSPIAccessibleIface, ATSPITextIface}}, nil
		case ATSPITextIface + ".GetCaretOffset":
			return []any{int32(6)}, nil
		case ATSPITextIface + ".GetStringAtOffset":
			return []any{"Caret 猫 text", int32(0), int32(12)}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch iface + "." + prop {
			case ATSPIAccessibleIface + ".Name":
				if string(call.Path) == editID.Path {
					return []any{dbus.MakeVariant("Caret review probe")}, nil
				}
				return []any{dbus.MakeVariant("Protected text probe")}, nil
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

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	tree, err := NewAccessibleTree(winID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Tree Probe"},
			Children: []ObjectID{editID, pwID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: editID.Path, Role: "text", Name: "Caret review probe", Editable: true, StatesKnown: true},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: pwID.Path, Role: "password text", Name: "Protected text probe", Editable: true, StatesKnown: true},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	ev := NewEvent(FocusEvent, Snapshot{BusName: bus, Path: editID.Path})
	adapter.enrichEvent(ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(editID.Path)},
	}, &ev)
	if !ev.Source.TextCaretKnown || ev.Source.BrailleLine != "Caret 猫 text" || ev.Source.BrailleLineStart != 0 || ev.Source.BrailleCaret != 6 {
		t.Fatalf("FocusEvent braille line = %+v, want known=true line=%q start=0 caret=6", ev.Source, "Caret 猫 text")
	}

	pwEv := NewEvent(FocusEvent, Snapshot{BusName: bus, Path: pwID.Path})
	adapter.enrichEvent(ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(pwID.Path)},
	}, &pwEv)
	if pwEv.Source.TextCaretKnown || pwEv.Source.BrailleLine != "" || pwTextCalls.Load() != 0 {
		t.Fatalf("password FocusEvent leaked braille data or called Text iface: calls=%d source=%+v", pwTextCalls.Load(), pwEv.Source)
	}
}

func TestGoAdapterCaretEventCacheMissPasswordAndFetchErrorFailClosed(t *testing.T) {
	const bus = ":1.801"
	pwID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/pw"}
	errID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/err"}
	var textCalls atomic.Int32

	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case ATSPITextIface + ".GetCaretOffset", ATSPITextIface + ".GetStringAtOffset", ATSPITextIface + ".GetText":
			textCalls.Add(1)
			return []any{"secret-password", int32(0), int32(15)}, nil
		}
		if string(call.Path) == errID.Path {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Body: []any{"node disappeared"}}
		}
		if string(call.Path) == pwID.Path {
			switch call.Method {
			case ATSPIAccessibleGetRoleName:
				return []any{"password text"}, nil
			case ATSPIAccessibleGetRole:
				return []any{uint32(39)}, nil
			case ATSPIAccessibleGetState:
				return encodeTestStateSet(ATSPIStateFocused, ATSPIStateEditable), nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPITextIface}}, nil
			case dbusPropertiesGetMethod:
				return []any{dbus.MakeVariant("")}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	// Cache-miss CaretEvent on a password field must fetch metadata first and
	// never call Text.GetCaretOffset / GetStringAtOffset.
	pwEv := NewEvent(CaretEvent, Snapshot{BusName: bus, Path: pwID.Path})
	pwEv.Detail1 = 3
	adapter.enrichEvent(ATSPIEvent{
		Type:    CaretEvent,
		Source:  ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(pwID.Path)},
		Detail1: 3,
	}, &pwEv)
	if textCalls.Load() != 0 || pwEv.Source.TextCaretKnown || pwEv.Source.BrailleLine != "" {
		t.Fatalf("cache-miss password CaretEvent leaked text: calls=%d source=%+v", textCalls.Load(), pwEv.Source)
	}

	// Cache-miss CaretEvent where FetchNode fails must fail closed (0 Text calls).
	errEv := NewEvent(CaretEvent, Snapshot{BusName: bus, Path: errID.Path})
	errEv.Detail1 = 3
	adapter.enrichEvent(ATSPIEvent{
		Type:    CaretEvent,
		Source:  ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(errID.Path)},
		Detail1: 3,
	}, &errEv)
	if textCalls.Load() != 0 || errEv.Source.TextCaretKnown || errEv.Source.BrailleLine != "" {
		t.Fatalf("FetchNode-error CaretEvent leaked text: calls=%d source=%+v", textCalls.Load(), errEv.Source)
	}

	// Direct enrichGoBrailleLineSnapshot with empty role must also fail closed.
	emptySnap := Snapshot{BusName: bus, Path: pwID.Path}
	adapter.enrichGoBrailleLineSnapshot(context.Background(), adapter.currentRun(), pwID, &emptySnap, 3)
	if textCalls.Load() != 0 || emptySnap.TextCaretKnown {
		t.Fatalf("empty-role enrichGoBrailleLineSnapshot called Text iface: calls=%d snap=%+v", textCalls.Load(), emptySnap)
	}
}

func TestGoAdapterStartStopMatchRules(t *testing.T) {
	var mu sync.Mutex
	var added, removed []string
	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case DBusAddMatchMethod:
			if len(call.Args) == 1 {
				if rule, ok := call.Args[0].(string); ok {
					mu.Lock()
					added = append(added, rule)
					mu.Unlock()
				}
			}
			return nil, nil
		case DBusRemoveMatch:
			if len(call.Args) == 1 {
				if rule, ok := call.Args[0].(string); ok {
					mu.Lock()
					removed = append(removed, rule)
					mu.Unlock()
				}
			}
			return nil, nil
		default:
			return nil, nil
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	contains := func(list []string, want string) bool {
		for _, item := range list {
			if item == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{atspiCacheMatchRule, dbusNameOwnerChangedRule} {
		if !contains(added, want) {
			t.Fatalf("AddMatch missing %q; got %v", want, added)
		}
		if !contains(removed, want) {
			t.Fatalf("RemoveMatch missing %q; got %v", want, removed)
		}
	}
}

func TestGoAdapterPrepareBusCacheShortCallerTimeoutDoesNotExpire(t *testing.T) {
	const bus = ":1.802"
	getItemsStarted := make(chan struct{})
	releaseGetItems := make(chan struct{})

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case CacheGetItemsMethod:
			close(getItemsStarted)
			select {
			case <-releaseGetItems:
				return []any{[]any{}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:      GoBackendTransport{Shared: caller},
		EventTypes:     []string{},
		CaptureTimeout: 2 * time.Second,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	run := adapter.currentRun()
	shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	adapter.prepareBusCache(shortCtx, run, bus)
	select {
	case <-getItemsStarted:
	case <-time.After(time.Second):
		t.Fatal("Cache.GetItems did not start")
	}

	cache := run.registry.Cache(bus)
	if state := cache.State(); state == CacheStateExpired {
		t.Fatalf("short caller timeout expired provider cache: state=%v", state)
	}

	close(releaseGetItems)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cache.State() == CacheStateReady {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("cache did not reach CacheStateReady after GetItems completed: state=%v", cache.State())
}

func TestGoAdapterResolveGoDocumentRootNestedIframe(t *testing.T) {
	const bus = ":1.803"
	appID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/app"}
	winID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/win"}
	topDocID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/topdoc"}
	iframeDocID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/iframe"}

	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	tree, err := NewAccessibleTree(appID, []TreeNode{
		{Snapshot: Snapshot{BusName: bus, Path: appID.Path, Role: "application"}, Children: []ObjectID{winID}},
		{Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame"}, Children: []ObjectID{topDocID}},
		{Snapshot: Snapshot{BusName: bus, Path: topDocID.Path, Role: "document web"}, Children: []ObjectID{iframeDocID}},
		{Snapshot: Snapshot{BusName: bus, Path: iframeDocID.Path, Role: "document web"}},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	root, err := adapter.resolveGoDocumentRoot(context.Background(), adapter.currentRun(), iframeDocID)
	if err != nil {
		t.Fatalf("resolveGoDocumentRoot(iframe): %v", err)
	}
	if root != topDocID {
		t.Fatalf("resolveGoDocumentRoot(iframe) = %v, want outermost top-level doc %v", root, topDocID)
	}
}

func TestGoAdapterCaptureReviewWindowScopesToOwningWindow(t *testing.T) {
	const bus = ":1.804"
	desktopID := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	appID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/app"}
	winID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/win"}
	focusID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/btn"}

	roleOf := map[string]string{
		desktopID.Path: "desktop frame",
		appID.Path:     "application",
		winID.Path:     "frame",
		focusID.Path:   "push button",
	}
	parentOf := map[string]ObjectID{
		appID.Path:   desktopID,
		winID.Path:   appID,
		focusID.Path: winID,
	}
	childrenOf := map[string][]ObjectID{
		desktopID.Path: {appID},
		appID.Path:     {winID},
		winID.Path:     {focusID},
	}

	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		case ATSPIAccessibleGetRoleName:
			return []any{roleOf[string(call.Path)]}, nil
		case ATSPIAccessibleGetState:
			return encodeTestStateSet(ATSPIStateVisible, ATSPIStateShowing), nil
		case ATSPIAccessibleGetChildren:
			kids := childrenOf[string(call.Path)]
			refs := make([]ATSPIObjectReference, 0, len(kids))
			for _, kid := range kids {
				refs = append(refs, ATSPIObjectReference{BusName: kid.BusName, Path: dbus.ObjectPath(kid.Path)})
			}
			return []any{refs}, nil
		case dbusPropertiesGetMethod:
			iface, _ := call.Args[0].(string)
			prop, _ := call.Args[1].(string)
			switch iface + "." + prop {
			case ATSPIAccessibleIface + ".Parent":
				p, ok := parentOf[string(call.Path)]
				if !ok {
					p = ObjectID{BusName: "", Path: "/org/a11y/atspi/null"}
				}
				return []any{dbus.MakeVariant([]any{p.BusName, dbus.ObjectPath(p.Path)})}, nil
			case ATSPIAccessibleIface + ".Name":
				return []any{dbus.MakeVariant("Win")}, nil
			}
			return []any{dbus.MakeVariant("")}, nil
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	tree, err := adapter.CaptureReviewWindow(context.Background(), focusID)
	if err != nil {
		t.Fatalf("CaptureReviewWindow: %v", err)
	}
	root, err := tree.Root()
	if err != nil {
		t.Fatalf("tree.Root: %v", err)
	}
	if root.ID() != winID {
		t.Fatalf("CaptureReviewWindow tree root = %v, want owning window %v (not desktop root)", root.ID(), winID)
	}
}

func TestGoAdapterStampsEventForegroundAndBindsWindow(t *testing.T) {
	const bus = ":1.901"
	winID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/win"}
	btnID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/btn"}

	signals := make(chan *dbus.Signal, 8)
	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	tree, err := NewAccessibleTree(winID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: winID.Path, Role: "frame", Name: "Editor", ApplicationPID: 4242, StatesKnown: true, Active: true, Showing: true, Visible: true},
			Children: []ObjectID{btnID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: btnID.Path, Role: "push button", Name: "OK", ApplicationPID: 4242, StatesKnown: true, Showing: true, Visible: true},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	adapter.SetForeground(xorg.Foreground{Known: true, Window: 0x1234, PID: 4242})
	fg := adapter.Foreground()
	if fg.Epoch < 1 {
		t.Fatalf("expected foreground epoch >= 1, got %d", fg.Epoch)
	}

	// Normal focus event should be stamped with active Foreground state.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(btnID.Path),
		Name:   ATSPIEventInterfaceBase + "Object.StateChanged",
		Body:   []any{"focused", int32(1), int32(0), dbus.MakeVariant(""), map[string]dbus.Variant{}},
	}
	select {
	case ev := <-adapter.Events():
		if ev.Foreground.Epoch != fg.Epoch || ev.Foreground.Client.PID != 4242 || ev.Foreground.Client.Window != 0x1234 {
			t.Fatalf("event.Foreground = %+v, want %+v", ev.Foreground, fg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for focus event")
	}

	// WindowActivatedEvent matching active PID should bind foregroundWindow and filter state.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(winID.Path),
		Name:   ATSPIEventInterfaceBase + "Window.Activate",
		Body:   []any{"", int32(0), int32(0), dbus.MakeVariant(""), map[string]dbus.Variant{}},
	}
	select {
	case ev := <-adapter.Events():
		if ev.Foreground.Epoch != fg.Epoch {
			t.Fatalf("window activate event.Foreground.Epoch = %d, want %d", ev.Foreground.Epoch, fg.Epoch)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for window activate event")
	}

	adapter.stateMu.Lock()
	gotWin := adapter.foregroundWindow
	adapter.stateMu.Unlock()
	if gotWin != winID {
		t.Fatalf("adapter.foregroundWindow = %v, want %v", gotWin, winID)
	}
	filterFG := adapter.Filter().Foreground()
	if filterFG.Window != winID || filterFG.Foreground.Epoch != fg.Epoch {
		t.Fatalf("filter.Foreground() = %+v, want window=%v epoch=%d", filterFG, winID, fg.Epoch)
	}
}

func TestGoAdapterCacheInvalidationOnRemoveAndMutableEvents(t *testing.T) {
	const bus = ":1.902"
	id1 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/item1"}
	id2 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/item2"}

	signals := make(chan *dbus.Signal, 8)
	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:  GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes: []string{},
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	cache := adapter.currentRun().registry.Cache(bus)
	seedItem := func(id ObjectID, name string) {
		cache.mu.Lock()
		cache.items[id] = CachedCacheItem{
			Item: CacheItem{
				Object:      DBusObjRef{BusName: bus, Path: dbus.ObjectPath(id.Path)},
				Name:        name,
				Description: "desc",
				Role:        ATSPIRolePushButton,
				States:      []uint32{1 << ATSPIStateShowing, 0},
				Interfaces:  []string{ATSPIAccessibleIface},
			},
			Fields: CacheFieldObject | CacheFieldName | CacheFieldDescription | CacheFieldRole | CacheFieldStates | CacheFieldInterfaces,
		}
		cache.mu.Unlock()
	}

	seedItem(id1, "One")
	seedItem(id2, "Two")

	// 1. Cache.RemoveAccessible evicts id1.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(CachePath),
		Name:   CacheInterface + ".RemoveAccessible",
		Body:   []any{[]any{bus, dbus.ObjectPath(id1.Path)}},
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := cache.CachedItem(id1); !ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := cache.CachedItem(id1); ok {
		t.Fatal("expected Cache.RemoveAccessible to evict id1 from ProviderCache")
	}

	// 2. Mutable live events clear CacheFieldsMutable on id2 while preserving immutable fields.
	for _, ev := range []ATSPIEvent{
		{Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(id2.Path)}, Type: "object:state-changed:checked"},
		{Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(id2.Path)}, Type: AccessibleNameEvent},
		{Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(id2.Path)}, Type: "object:property-change:accessible-description"},
		{Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(id2.Path)}, Type: "object:children-changed:add"},
	} {
		seedItem(id2, "Two")
		adapter.invalidateFromEvent(ev)
		entry, ok := cache.CachedItem(id2)
		if !ok {
			t.Fatalf("event %q unexpectedly evicted id2", ev.Type)
		}
		if entry.Fields&CacheFieldsMutable != 0 {
			t.Fatalf("event %q left mutable cache fields set: %#x", ev.Type, entry.Fields&CacheFieldsMutable)
		}
		if !entry.Has(CacheFieldInterfaces) {
			t.Fatalf("event %q cleared immutable CacheFieldInterfaces", ev.Type)
		}
	}
}

func TestGoAdapterSlowCaptureDoesNotBlockOwnerLoop(t *testing.T) {
	baseline := runtime.NumGoroutine()
	const bus = ":1.910"
	const otherBus = ":1.911"
	id1 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/remove1"}
	id2 := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/defunct2"}

	captureStarted := make(chan struct{})
	releaseCapture := make(chan struct{})
	var startOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCapture) }) }

	signals := make(chan *dbus.Signal, 16)
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == ATSPIRegistryBusName && string(call.Path) == ATSPIRootPath && call.Method == ATSPIAccessibleGetRole {
			startOnce.Do(func() { close(captureStarted) })
			select {
			case <-releaseCapture:
			case <-time.After(500 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return []any{ATSPIRoleDesktopFrame}, nil
		}
		if call.BusName == ATSPIRegistryBusName && string(call.Path) == ATSPIRootPath {
			if vals, err, ok := handleSimpleAccessible(ATSPIRoleDesktopFrame, "main", nil, []uint32{0})(call); ok {
				return vals, err
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:          GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes:         []string{},
		CaptureTimeout:     2 * time.Second,
		CachePrepareBudget: 20 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		release()
		_ = adapter.Stop(context.Background())
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	run := adapter.currentRun()
	run.refs.Retain(GoObjectRef{ID: ObjectID{BusName: otherBus, Path: "/org/a11y/atspi/accessible/root"}, Generation: 1})
	cache := run.registry.Cache(bus)
	seedItem := func(id ObjectID) {
		cache.mu.Lock()
		cache.items[id] = CachedCacheItem{
			Item: CacheItem{
				Object:     DBusObjRef{BusName: bus, Path: dbus.ObjectPath(id.Path)},
				Name:       "item",
				Role:       ATSPIRolePushButton,
				States:     []uint32{1 << ATSPIStateShowing, 0},
				Interfaces: []string{ATSPIAccessibleIface},
			},
			Fields: CacheFieldObject | CacheFieldName | CacheFieldRole | CacheFieldStates | CacheFieldInterfaces,
		}
		cache.mu.Unlock()
	}
	seedItem(id1)
	seedItem(id2)

	// Record initial invalidations after seeding.
	invBefore := adapter.TreeInvalidations()

	captureDone := make(chan error, 1)
	go func() {
		_, err := adapter.CaptureDesktop(context.Background())
		captureDone <- err
	}()

	select {
	case <-captureStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDesktop did not start")
	}

	// 1. NameOwnerChanged must be handled immediately while CaptureDesktop is blocked.
	signals <- &dbus.Signal{
		Sender: DBusDaemonBusName,
		Path:   dbus.ObjectPath(DBusDaemonPath),
		Name:   DBusDaemonInterface + ".NameOwnerChanged",
		Body:   []any{otherBus, otherBus, ""},
	}
	// 2. Cache.RemoveAccessible must be handled immediately while CaptureDesktop is blocked.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(CachePath),
		Name:   CacheInterface + ".RemoveAccessible",
		Body:   []any{[]any{bus, dbus.ObjectPath(id1.Path)}},
	}
	// 3. Defunct state-changed event must invalidate id2 immediately on runOwner.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(id2.Path),
		Name:   "org.a11y.atspi.Event.Object.StateChanged",
		Body:   []any{"defunct", int32(1), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}},
	}

	deadline := time.Now().Add(350 * time.Millisecond)
	for time.Now().Before(deadline) {
		_, has1 := cache.CachedItem(id1)
		_, has2 := cache.CachedItem(id2)
		if !has1 && !has2 && adapter.TreeInvalidations() > invBefore {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, ok := cache.CachedItem(id1); ok {
		t.Fatal("Cache.RemoveAccessible was blocked by slow CaptureDesktop")
	}
	if _, ok := cache.CachedItem(id2); ok {
		t.Fatal("Defunct invalidation was blocked by slow CaptureDesktop")
	}
	if adapter.TreeInvalidations() <= invBefore {
		t.Fatal("NameOwnerChanged was blocked by slow CaptureDesktop")
	}

	// Confirm capture is still waiting when we checked the owner loop.
	select {
	case err := <-captureDone:
		t.Fatalf("CaptureDesktop finished prematurely before owner-loop assertions: %v", err)
	default:
	}

	release()
	select {
	case err := <-captureDone:
		if err != nil {
			t.Fatalf("CaptureDesktop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDesktop did not finish after releasing gate")
	}
}

func TestGoAdapterSecureInputCancelsInFlightWorkers(t *testing.T) {
	baseline := runtime.NumGoroutine()
	const bus = ":1.920"
	enrichID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/enrich"}
	docID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/doc"}

	enrichStarted := make(chan struct{})
	enrichCanceled := make(chan struct{})
	recoverStarted := make(chan struct{})
	recoverCanceled := make(chan struct{})
	captureStarted := make(chan struct{})
	var enrichOnce, enrichCancelOnce, recoverOnce, recoverCancelOnce, captureOnce sync.Once

	signals := make(chan *dbus.Signal, 8)
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == ATSPIRegistryBusName && string(call.Path) == ATSPIRootPath && call.Method == ATSPIAccessibleGetChildren {
			recoverOnce.Do(func() { close(recoverStarted) })
			<-ctx.Done()
			recoverCancelOnce.Do(func() { close(recoverCanceled) })
			return nil, ctx.Err()
		}
		if call.BusName == bus && string(call.Path) == enrichID.Path {
			enrichOnce.Do(func() { close(enrichStarted) })
			<-ctx.Done()
			enrichCancelOnce.Do(func() { close(enrichCanceled) })
			return nil, ctx.Err()
		}
		if call.BusName == bus && string(call.Path) == docID.Path {
			captureOnce.Do(func() { close(captureStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:          GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes:         []string{},
		CaptureTimeout:     5 * time.Second,
		CachePrepareBudget: 20 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = adapter.Stop(context.Background())
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	// Seed foreground so recoverGoForeground issues a desktop GetChildren call.
	adapter.foreground.Store(&ForegroundState{
		Client: xorg.Foreground{Known: true, Window: 42, PID: 1234},
		Epoch:  1,
	})
	adapter.retainFocusObject(docID)

	// Start capture worker.
	captureErrCh := make(chan error, 1)
	go func() {
		_, err := adapter.CaptureDocument(context.Background(), docID)
		captureErrCh <- err
	}()
	// Start recovery worker.
	adapter.currentRun().recoverUnlock <- struct{}{}
	// Start enrich worker.
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(enrichID.Path),
		Name:   "org.a11y.atspi.Event.Focus.Focus",
		Body:   []any{"", int32(0), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}},
	}

	for name, ch := range map[string]chan struct{}{
		"enrich":   enrichStarted,
		"recover":  recoverStarted,
		"capture":  captureStarted,
	} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s worker did not enter provider call", name)
		}
	}

	adapter.SetSecureInputActive(true)

	for name, ch := range map[string]chan struct{}{
		"enrich canceled":  enrichCanceled,
		"recover canceled": recoverCanceled,
	} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s did not happen after SetSecureInputActive(true)", name)
		}
	}
	select {
	case err := <-captureErrCh:
		if !errors.Is(err, ErrSecureInputActive) {
			t.Fatalf("CaptureDocument err = %v, want ErrSecureInputActive", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDocument did not exit after SetSecureInputActive(true)")
	}

	// Ensure no events emitted and no tree installed.
	select {
	case ev := <-adapter.Events():
		t.Fatalf("unexpected event emitted during secure lock: %+v", ev)
	default:
	}
	if adapter.Tree() != nil {
		t.Fatal("unexpected tree installed during secure lock")
	}
}

func TestGoAdapterEnrichWorkerPreservesSelectionBeforeActiveDescendant(t *testing.T) {
	baseline := runtime.NumGoroutine()
	const bus = ":1.930"
	listID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/list"}
	itemID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/item"}

	signals := make(chan *dbus.Signal, 8)
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == bus && string(call.Path) == listID.Path {
			if call.Method == ATSPIAccessibleGetRole {
				time.Sleep(50 * time.Millisecond)
			}
			if vals, err, ok := handleSimpleAccessible(ATSPIRoleList, "Inbox", nil, encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing))(call); ok {
				if call.Method == ATSPIAccessibleGetRoleName {
					return []any{"list"}, nil
				}
				return vals, err
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:          GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes:         []string{},
		CaptureTimeout:     2 * time.Second,
		CachePrepareBudget: 20 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = adapter.Stop(context.Background())
		waitForGoroutinesAtMost(t, baseline, 0)
	}()

	tree, err := NewAccessibleTree(listID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: listID.Path, Role: "list", Name: "Inbox", ChildCount: 1, ChildCountKnown: true, Showing: true, Visible: true, StatesKnown: true},
			Children: []ObjectID{itemID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: itemID.Path, Role: "list item", Name: "First", Showing: true, Visible: true, StatesKnown: true},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = tree
	adapter.stateMu.Unlock()

	// Send SelectionChangedEvent (slow 50ms enrichment because list has children)
	// immediately followed by ActiveDescendantEvent (fast cached hit).
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(listID.Path),
		Name:   "org.a11y.atspi.Event.Object.SelectionChanged",
		Body:   []any{"", int32(0), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}},
	}
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(itemID.Path),
		Name:   "org.a11y.atspi.Event.Object.ActiveDescendantChanged",
		Body:   []any{"", int32(0), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}},
	}

	var got []Event
	for i := 0; i < 2; i++ {
		select {
		case ev := <-adapter.Events():
			got = append(got, ev)
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for event %d (got %d)", i+1, len(got))
		}
	}
	if got[0].Type != SelectionChangedEvent {
		t.Fatalf("first event = %q, want %q", got[0].Type, SelectionChangedEvent)
	}
	if got[1].Type != ActiveDescendantEvent {
		t.Fatalf("second event = %q, want %q", got[1].Type, ActiveDescendantEvent)
	}
}

func TestGoAdapterStopDrainsSlowWorkersCleanly(t *testing.T) {
	baseline := runtime.NumGoroutine()
	const bus = ":1.940"
	enrichID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/enrich"}
	docID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/doc"}

	enrichStarted := make(chan struct{})
	recoverStarted := make(chan struct{})
	captureStarted := make(chan struct{})
	var enrichOnce, recoverOnce, captureOnce sync.Once

	signals := make(chan *dbus.Signal, 8)
	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.BusName == ATSPIRegistryBusName && string(call.Path) == ATSPIRootPath && call.Method == ATSPIAccessibleGetChildren {
			recoverOnce.Do(func() { close(recoverStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if call.BusName == bus && string(call.Path) == enrichID.Path {
			enrichOnce.Do(func() { close(enrichStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if call.BusName == bus && string(call.Path) == docID.Path {
			captureOnce.Do(func() { close(captureStarted) })
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:          GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes:         []string{},
		CaptureTimeout:     5 * time.Second,
		CachePrepareBudget: 20 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	run := adapter.currentRun()
	adapter.foreground.Store(&ForegroundState{
		Client: xorg.Foreground{Known: true, Window: 7, PID: 777},
		Epoch:  1,
	})
	adapter.retainFocusObject(docID)

	captureErrCh := make(chan error, 1)
	go func() {
		_, err := adapter.CaptureDocument(context.Background(), docID)
		captureErrCh <- err
	}()
	run.recoverUnlock <- struct{}{}
	signals <- &dbus.Signal{
		Sender: bus,
		Path:   dbus.ObjectPath(enrichID.Path),
		Name:   "org.a11y.atspi.Event.Focus.Focus",
		Body:   []any{"", int32(0), int32(0), dbus.MakeVariant(int32(0)), map[string]dbus.Variant{}},
	}

	for name, ch := range map[string]chan struct{}{
		"enrich":  enrichStarted,
		"recover": recoverStarted,
		"capture": captureStarted,
	} {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s worker did not start", name)
		}
	}

	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	if err := adapter.Stop(stopCtx); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	for name, ch := range map[string]chan struct{}{
		"readerDone":   run.readerDone,
		"ownerDone":    run.ownerDone,
		"enrichDone":   run.enrichDone,
		"captureDone":  run.captureDone,
		"recoveryDone": run.recoveryDone,
	} {
		select {
		case <-ch:
		default:
			t.Fatalf("%s was not closed by Stop", name)
		}
	}

	select {
	case err := <-captureErrCh:
		if err == nil {
			t.Fatal("CaptureDocument unexpectedly succeeded during Stop")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CaptureDocument deadlocked during Stop")
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoAdapterEnrichSoundGeometry(t *testing.T) {
	const bus = ":1.950"
	frameID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/frame"}
	btnID := ObjectID{BusName: bus, Path: "/org/a11y/atspi/accessible/btn"}

	visibleStates := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing)
	caller := makeFakeATSPICaller(func(_ context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		switch {
		case call.BusName == bus && string(call.Path) == btnID.Path:
			switch call.Method {
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface}}, nil
			case ATSPIComponentGetExtents:
				return []any{[]any{int32(25), int32(40), int32(120), int32(30)}}, nil
			case dbusPropertiesGetMethod:
				if len(call.Args) == 2 && call.Args[1] == "Parent" {
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(frameID.Path)})}, nil
				}
			}
			if vals, err, ok := handleSimpleAccessible(ATSPIRolePushButton, "OK", nil, visibleStates)(call); ok {
				if call.Method == ATSPIAccessibleGetRoleName {
					return []any{"push button"}, nil
				}
				return vals, err
			}
		case call.BusName == bus && string(call.Path) == frameID.Path:
			switch call.Method {
			case ATSPIAccessibleGetRoleName:
				return []any{"frame"}, nil
			case ATSPIAccessibleGetState:
				return []any{visibleStates}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface}}, nil
			case ATSPIComponentGetExtents:
				return []any{[]any{int32(10), int32(20), int32(800), int32(600)}}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	signals := make(chan *dbus.Signal, 4)
	adapter := NewGoAdapter(GoAdapterConfig{
		Transport:          GoBackendTransport{Shared: caller, Signals: signals},
		EventTypes:         []string{},
		CaptureTimeout:     2 * time.Second,
		CachePrepareBudget: 20 * time.Millisecond,
	})
	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = adapter.Stop(context.Background()) }()

	// 1. mergeEnrichedSnapshot copies SoundGeometry when only ReferenceKnown is set.
	var dst Snapshot
	refOnly := SoundGeometry{
		Reference:      Rectangle{X: 1, Y: 2, Width: 300, Height: 200},
		ReferenceKnown: true,
	}
	mergeEnrichedSnapshot(&dst, Snapshot{SoundGeometry: refOnly}, AccessibleNameEvent, 0)
	if !dst.SoundGeometry.ReferenceKnown || dst.SoundGeometry.Reference != refOnly.Reference {
		t.Fatalf("mergeEnrichedSnapshot dropped ReferenceKnown SoundGeometry: %+v", dst.SoundGeometry)
	}

	// 2. Live AccessibleNameEvent enriches SoundGeometry (object + reference frame).
	ev := NewEvent(AccessibleNameEvent, Snapshot{BusName: bus, Path: btnID.Path})
	adapter.enrichEvent(ATSPIEvent{
		Type:   AccessibleNameEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(btnID.Path)},
	}, &ev)
	if !ev.Source.SoundGeometry.ObjectKnown {
		t.Fatalf("expected ObjectKnown sound geometry, got %+v", ev.Source.SoundGeometry)
	}
	if got := ev.Source.SoundGeometry.Object; got != (Rectangle{X: 25, Y: 40, Width: 120, Height: 30}) {
		t.Fatalf("object rect = %+v, want {25 40 120 30}", got)
	}
	if !ev.Source.SoundGeometry.ReferenceKnown {
		t.Fatalf("expected ReferenceKnown sound geometry, got %+v", ev.Source.SoundGeometry)
	}
	if got := ev.Source.SoundGeometry.Reference; got != (Rectangle{X: 10, Y: 20, Width: 800, Height: 600}) {
		t.Fatalf("reference rect = %+v, want {10 20 800 600}", got)
	}

	// 3. Cached node emitting AccessibleNameEvent still enriches SoundGeometry.
	cachedTree, err := NewAccessibleTree(frameID, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bus, Path: frameID.Path, Role: "frame", Name: "Frame", Showing: true, Visible: true, StatesKnown: true},
			Children: []ObjectID{btnID},
		},
		{
			Snapshot: Snapshot{BusName: bus, Path: btnID.Path, Role: "push button", Name: "OK", Showing: true, Visible: true, StatesKnown: true},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = cachedTree
	adapter.stateMu.Unlock()

	cachedEv := NewEvent(AccessibleNameEvent, Snapshot{BusName: bus, Path: btnID.Path})
	adapter.enrichEvent(ATSPIEvent{
		Type:   AccessibleNameEvent,
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(btnID.Path)},
	}, &cachedEv)
	if !cachedEv.Source.SoundGeometry.ObjectKnown {
		t.Fatalf("cached AccessibleNameEvent missing ObjectKnown sound geometry: %+v", cachedEv.Source.SoundGeometry)
	}
	if got := cachedEv.Source.SoundGeometry.Object; got != (Rectangle{X: 25, Y: 40, Width: 120, Height: 30}) {
		t.Fatalf("cached object rect = %+v, want {25 40 120 30}", got)
	}
	if !cachedEv.Source.SoundGeometry.ReferenceKnown {
		t.Fatalf("cached AccessibleNameEvent missing ReferenceKnown sound geometry: %+v", cachedEv.Source.SoundGeometry)
	}
	if got := cachedEv.Source.SoundGeometry.Reference; got != (Rectangle{X: 10, Y: 20, Width: 800, Height: 600}) {
		t.Fatalf("cached reference rect = %+v, want {10 20 800 600}", got)
	}
}
