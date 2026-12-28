// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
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
	// Queried version path.
	callerWithVersion := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if call.Method == dbusPropertiesGetMethod && call.BusName == ATSPIRegistryBusName {
			return []any{dbus.MakeVariant("2.62.1")}, nil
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
	if got := adapter.ProtocolVersion(context.Background()); got != "2.62.1" {
		t.Fatalf("queried ProtocolVersion = %q, want 2.62.1", got)
	}
	if err := adapter.Stop(context.Background()); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	// Fallback path when registry does not expose Version.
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
	rootID := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	accessibleHandler := handleSimpleAccessible(ATSPIRoleDocumentWeb, "Example", nil, []uint32{0})

	caller := makeFakeATSPICaller(func(ctx context.Context, call DBusCall) ([]any, error) {
		if vals, err, ok := handleRegistryAndMatch(call); ok {
			return vals, err
		}
		if vals, err, ok := accessibleHandler(call); ok {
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
	bgWin := ObjectID{BusName: bgBus, Path: "/org/a11y/atspi/accessible/bgwin"}
	bgBtn := ObjectID{BusName: bgBus, Path: "/org/a11y/atspi/accessible/bgbtn"}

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

	fgTree, err := NewAccessibleTree(fgWin, []TreeNode{
		{
			Snapshot: Snapshot{BusName: fgWin.BusName, Path: fgWin.Path, Role: "frame", Name: "Browser", ApplicationName: "Firefox"},
			Children: []ObjectID{fgTab},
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
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree(fg): %v", err)
	}
	bgTree, err := NewAccessibleTree(bgWin, []TreeNode{
		{
			Snapshot: Snapshot{BusName: bgWin.BusName, Path: bgWin.Path, Role: "frame", Name: "Background", ApplicationName: "BackgroundApp"},
			Children: []ObjectID{bgBtn},
		},
		{
			Snapshot: Snapshot{BusName: bgBtn.BusName, Path: bgBtn.Path, Role: "push button", Name: "BG Button", ApplicationName: "BackgroundApp"},
		},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree(bg): %v", err)
	}
	adapter.stateMu.Lock()
	adapter.tree = bgTree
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
	adapter.stateMu.Lock()
	adapter.tree = fgTree
	adapter.stateMu.Unlock()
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
