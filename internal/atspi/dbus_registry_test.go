// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type registryFakeCaller struct {
	mu     sync.Mutex
	calls  []DBusCall
	handle func(ctx context.Context, call DBusCall) ([]any, error)
}

func (caller *registryFakeCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	copied := DBusCall{
		BusName: call.BusName,
		Path:    call.Path,
		Method:  call.Method,
		Args:    append([]any(nil), call.Args...),
	}
	caller.mu.Lock()
	caller.calls = append(caller.calls, copied)
	handle := caller.handle
	caller.mu.Unlock()
	if handle == nil {
		return nil, nil
	}
	return handle(ctx, call)
}

func (caller *registryFakeCaller) snapshot() []DBusCall {
	caller.mu.Lock()
	defer caller.mu.Unlock()
	calls := make([]DBusCall, len(caller.calls))
	copy(calls, caller.calls)
	return calls
}

func registryCallMethods(calls []DBusCall) []string {
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return methods
}

func TestRegistryRegisterDeregisterAndMatchRules(t *testing.T) {
	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.99")
	ctx := context.Background()

	if err := client.RegisterEvent(ctx, FocusedStateEvent, []string{"property", "detail"}); err != nil {
		t.Fatal(err)
	}
	calls := caller.snapshot()
	if len(calls) != 2 {
		t.Fatalf("register calls = %v, want AddMatch then RegisterEvent", registryCallMethods(calls))
	}
	rule := "type='signal',interface='org.a11y.atspi.Event.Object'"
	if calls[0].BusName != DBusDaemonBusName || string(calls[0].Path) != DBusDaemonPath ||
		calls[0].Method != DBusAddMatchMethod || len(calls[0].Args) != 1 || calls[0].Args[0] != rule {
		t.Fatalf("AddMatch call = %#v", calls[0])
	}
	if calls[1].BusName != ATSPIRegistryBusName || string(calls[1].Path) != ATSPIRegistryPath ||
		calls[1].Method != ATSPIRegistryRegisterEvent || len(calls[1].Args) != 3 ||
		calls[1].Args[0] != FocusedStateEvent ||
		len(calls[1].Args[1].([]string)) != 2 ||
		calls[1].Args[2] != ":1.99" {
		t.Fatalf("RegisterEvent call = %#v", calls[1])
	}

	if err := client.RegisterEvent(ctx, FocusedStateEvent, []string{"different"}); err != nil {
		t.Fatal(err)
	}
	if len(caller.snapshot()) != 2 {
		t.Fatalf("duplicate RegisterEvent added calls: %v", registryCallMethods(caller.snapshot()))
	}

	if err := client.RegisterEvent(ctx, ChildrenChangedEvent, nil); err != nil {
		t.Fatal(err)
	}
	calls = caller.snapshot()
	if len(calls) != 3 {
		t.Fatalf("same-interface register calls = %v, want one new registry call", registryCallMethods(calls))
	}
	props, ok := calls[2].Args[1].([]string)
	if !ok || props == nil || len(props) != 0 {
		t.Fatalf("empty properties = %#v", calls[2].Args[1])
	}
	if got := client.MatchRules(); len(got) != 1 || got[0] != rule {
		t.Fatalf("match rules = %#v, want [%q]", got, rule)
	}
	wantEvents := []string{ChildrenChangedEvent, FocusedStateEvent}
	if got := client.RegistrationEvents(); len(got) != 2 || got[0] != wantEvents[0] || got[1] != wantEvents[1] {
		t.Fatalf("registration events = %#v, want %#v", got, wantEvents)
	}

	if err := client.DeregisterEvent(ctx, FocusedStateEvent); err != nil {
		t.Fatal(err)
	}
	calls = caller.snapshot()
	if len(calls) != 4 || calls[3].Method != ATSPIRegistryDeregisterEvent ||
		len(calls[3].Args) != 2 || calls[3].Args[0] != FocusedStateEvent || calls[3].Args[1] != ":1.99" {
		t.Fatalf("DeregisterEvent call = %#v", calls[3:])
	}
	if got := client.MatchRules(); len(got) != 1 {
		t.Fatalf("match rules after first deregister = %#v", got)
	}
	if got := client.RegistrationEvents(); len(got) != 1 || got[0] != ChildrenChangedEvent {
		t.Fatalf("events after first deregister = %#v", got)
	}

	if err := client.DeregisterEvent(ctx, ChildrenChangedEvent); err != nil {
		t.Fatal(err)
	}
	calls = caller.snapshot()
	if len(calls) != 6 || calls[4].Method != ATSPIRegistryDeregisterEvent || calls[5].Method != DBusRemoveMatch {
		t.Fatalf("final deregister calls = %v", registryCallMethods(calls))
	}
	if len(client.MatchRules()) != 0 || len(client.RegistrationEvents()) != 0 {
		t.Fatalf("client state after deregister = rules %v events %v", client.MatchRules(), client.RegistrationEvents())
	}
	if err := client.DeregisterEvent(ctx, FocusedStateEvent); err != nil {
		t.Fatalf("idempotent deregister error = %v", err)
	}
	if len(caller.snapshot()) != 6 {
		t.Fatal("deregister of absent event made a call")
	}
	if err := client.RegisterEvent(ctx, " ", nil); err == nil {
		t.Fatal("empty event registration succeeded")
	}
	if err := client.DeregisterEvent(ctx, ""); err == nil {
		t.Fatal("empty event deregistration succeeded")
	}
}

func TestRegistryLegacyFallback(t *testing.T) {
	event := DefunctStateEvent
	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryRegisterEvent:
				if len(call.Args) == 3 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"modern missing"}}
				}
				if len(call.Args) == 2 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"2-arg mismatch"}}
				}
				if len(call.Args) == 1 && call.Args[0] == event {
					return nil, nil
				}
			case ATSPIRegistryDeregisterEvent:
				if len(call.Args) == 2 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"modern missing"}}
				}
				if len(call.Args) == 1 && call.Args[0] == event {
					return nil, nil
				}
			case ATSPIRegistryRegistered:
				return []any{[][]any{{":1.5", event}, {"", FocusedStateEvent}}}, nil
			}
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.5")
	ctx := context.Background()
	if err := client.RegisterEvent(ctx, event, []string{"p"}); err != nil {
		t.Fatal(err)
	}
	calls := caller.snapshot()
	wantMethods := []string{DBusAddMatchMethod, ATSPIRegistryRegisterEvent, ATSPIRegistryRegisterEvent, ATSPIRegistryRegisterEvent}
	if got := registryCallMethods(calls); len(got) != len(wantMethods) {
		t.Fatalf("fallback register methods = %v, want %v", got, wantMethods)
	}
	for index, want := range wantMethods {
		if calls[index].Method != want {
			t.Fatalf("fallback register call %d = %s, want %s", index, calls[index].Method, want)
		}
	}
	if len(calls[1].Args) != 3 || len(calls[2].Args) != 2 || len(calls[3].Args) != 1 || calls[3].Args[0] != event {
		t.Fatalf("fallback register args = %#v / %#v / %#v", calls[1].Args, calls[2].Args, calls[3].Args)
	}

	registered, err := client.GetRegisteredEvents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(registered) != 2 || registered[0] != (ATSPIRegisteredEvent{BusName: ":1.5", Event: event}) ||
		registered[1] != (ATSPIRegisteredEvent{BusName: "", Event: FocusedStateEvent}) {
		t.Fatalf("GetRegisteredEvents = %#v", registered)
	}

	if err := client.DeregisterEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	calls = caller.snapshot()
	if len(calls) != 8 {
		t.Fatalf("fallback deregister calls = %v", registryCallMethods(calls))
	}
	if calls[5].Method != ATSPIRegistryDeregisterEvent || len(calls[5].Args) != 2 ||
		calls[6].Method != ATSPIRegistryDeregisterEvent || len(calls[6].Args) != 1 ||
		calls[7].Method != DBusRemoveMatch {
		t.Fatalf("fallback deregister sequence = %#v", calls[5:])
	}
	if len(client.RegistrationEvents()) != 0 || len(client.MatchRules()) != 0 {
		t.Fatalf("fallback client state = %v / %v", client.RegistrationEvents(), client.MatchRules())
	}
}

func TestRegistryTwoArgFallback(t *testing.T) {
	event := FocusedStateEvent
	props := []string{"accessible-name", "accessible-role"}
	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryRegisterEvent:
				if len(call.Args) == 3 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"want sas"}}
				}
				if len(call.Args) == 2 {
					return nil, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"unexpected 1-arg"}}
			case ATSPIRegistryDeregisterEvent:
				if len(call.Args) == 2 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"want s"}}
				}
				if len(call.Args) == 1 && call.Args[0] == event {
					return nil, nil
				}
			}
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.42")
	ctx := context.Background()
	if err := client.RegisterEvent(ctx, event, props); err != nil {
		t.Fatal(err)
	}
	calls := caller.snapshot()
	wantMethods := []string{DBusAddMatchMethod, ATSPIRegistryRegisterEvent, ATSPIRegistryRegisterEvent}
	if got := registryCallMethods(calls); len(got) != len(wantMethods) {
		t.Fatalf("2-arg register methods = %v, want %v", got, wantMethods)
	}
	if len(calls[1].Args) != 3 || len(calls[2].Args) != 2 {
		t.Fatalf("2-arg register args = %#v / %#v", calls[1].Args, calls[2].Args)
	}
	gotProps, ok := calls[2].Args[1].([]string)
	if calls[2].Args[0] != event || !ok || len(gotProps) != 2 || gotProps[0] != props[0] || gotProps[1] != props[1] {
		t.Fatalf("2-arg register payload = %#v", calls[2].Args)
	}
	if err := client.DeregisterEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	calls = caller.snapshot()
	if len(calls) != 6 || calls[3].Method != ATSPIRegistryDeregisterEvent || len(calls[3].Args) != 2 ||
		calls[4].Method != ATSPIRegistryDeregisterEvent || len(calls[4].Args) != 1 ||
		calls[5].Method != DBusRemoveMatch {
		t.Fatalf("2-arg deregister sequence = %#v", calls[3:])
	}
}

func TestRegistryFallbackFailureAndRollback(t *testing.T) {
	modernErr := dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"modern missing"}}
	legacyErr := dbus.Error{Name: "org.example.Forbidden", Body: []any{"legacy denied"}}
	var methods []string
	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			methods = append(methods, call.Method)
			switch call.Method {
			case ATSPIRegistryRegisterEvent:
				if len(call.Args) == 3 {
					return nil, modernErr
				}
				if len(call.Args) == 2 {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"2-arg missing"}}
				}
				return nil, legacyErr
			}
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.5")
	err := client.RegisterEvent(context.Background(), FocusedStateEvent, nil)
	if err == nil {
		t.Fatal("registration succeeded when both signatures failed")
	}
	if !strings.Contains(err.Error(), "modern missing") || !strings.Contains(err.Error(), "legacy denied") {
		t.Fatalf("joined fallback error lost text: %v", err)
	}
	if !errors.Is(err, ErrDBusUnsupported) {
		t.Fatalf("joined fallback error = %v, want unsupported classification visible", err)
	}
	if len(client.RegistrationEvents()) != 0 || len(client.MatchRules()) != 0 {
		t.Fatalf("failed registration left state: %v / %v", client.RegistrationEvents(), client.MatchRules())
	}
	wantMethods := []string{DBusAddMatchMethod, ATSPIRegistryRegisterEvent, ATSPIRegistryRegisterEvent, ATSPIRegistryRegisterEvent, DBusRemoveMatch}
	if got := registryCallMethods(caller.snapshot()); len(got) != len(wantMethods) {
		t.Fatalf("failed fallback methods = %v, want %v", got, wantMethods)
	}

	// A non-unsupported modern error must not guess a legacy signature.
	methods = nil
	modernFailure := dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Body: []any{"modern failed"}}
	failed := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			methods = append(methods, call.Method)
			if call.Method == ATSPIRegistryRegisterEvent {
				return nil, modernFailure
			}
			return nil, nil
		},
	}
	client = NewRegistryClient(failed, ":1.5")
	err = client.RegisterEvent(context.Background(), FocusedStateEvent, nil)
	if err == nil || !strings.Contains(err.Error(), "modern failed") {
		t.Fatalf("non-fallback error = %v", err)
	}
	if got := registryCallMethods(failed.snapshot()); len(got) != 3 ||
		got[1] != ATSPIRegistryRegisterEvent || got[2] != DBusRemoveMatch {
		t.Fatalf("non-fallback rollback methods = %v", got)
	}

	// AddMatch failure prevents the registry call.
	addFailure := errors.New("add match failed")
	addFailed := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == DBusAddMatchMethod {
				return nil, addFailure
			}
			return nil, nil
		},
	}
	client = NewRegistryClient(addFailed, ":1.5")
	if err := client.RegisterEvent(context.Background(), FocusedStateEvent, nil); !errors.Is(err, addFailure) {
		t.Fatalf("AddMatch failure error = %v", err)
	}
	if got := registryCallMethods(addFailed.snapshot()); len(got) != 1 || got[0] != DBusAddMatchMethod {
		t.Fatalf("AddMatch failure calls = %v", got)
	}
}

func TestRegistryStopTeardown(t *testing.T) {
	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.5")
	ctx := context.Background()
	if err := client.RegisterEvent(ctx, FocusedStateEvent, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.RegisterEvent(ctx, ChildrenChangedEvent, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.RegisterEvent(ctx, WindowActivatedEvent, nil); err != nil {
		t.Fatal(err)
	}
	if got := len(client.MatchRules()); got != 2 {
		t.Fatalf("match rules before stop = %d, want 2", got)
	}
	if err := client.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	calls := caller.snapshot()
	var deregisters, removes int
	for _, call := range calls {
		switch call.Method {
		case ATSPIRegistryDeregisterEvent:
			deregisters++
			if len(call.Args) != 2 || call.Args[1] != ":1.5" {
				t.Fatalf("stop deregister args = %#v", call.Args)
			}
		case DBusRemoveMatch:
			removes++
		}
	}
	if deregisters != 3 || removes != 2 {
		t.Fatalf("stop calls = deregisters %d removes %d, want 3/2", deregisters, removes)
	}
	if len(client.RegistrationEvents()) != 0 || len(client.MatchRules()) != 0 {
		t.Fatalf("stopped client state = %v / %v", client.RegistrationEvents(), client.MatchRules())
	}
	before := len(caller.snapshot())
	if err := client.Stop(ctx); err != nil || len(caller.snapshot()) != before {
		t.Fatalf("second Stop = %v with %d new calls", err, len(caller.snapshot())-before)
	}
	if err := client.RegisterEvent(ctx, FocusedStateEvent, nil); !errors.Is(err, ErrRegistryClosed) {
		t.Fatalf("register after stop error = %v", err)
	}
	if err := client.DeregisterEvent(ctx, FocusedStateEvent); !errors.Is(err, ErrRegistryClosed) {
		t.Fatalf("deregister after stop error = %v", err)
	}
	if _, err := client.GetRegisteredEvents(ctx); !errors.Is(err, ErrRegistryClosed) {
		t.Fatalf("GetRegisteredEvents after stop error = %v", err)
	}

	// Failures during teardown are reported but still attempt every cleanup.
	deregFail := errors.New("deregister failed")
	removeFail := errors.New("remove match failed")
	failing := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIRegistryDeregisterEvent:
				if call.Args[0] == FocusedStateEvent {
					return nil, deregFail
				}
			case DBusRemoveMatch:
				if strings.Contains(call.Args[0].(string), "Event.Window") {
					return nil, removeFail
				}
			}
			return nil, nil
		},
	}
	failingClient := NewRegistryClient(failing, ":1.5")
	if err := failingClient.RegisterEvent(ctx, FocusedStateEvent, nil); err != nil {
		t.Fatal(err)
	}
	if err := failingClient.RegisterEvent(ctx, WindowActivatedEvent, nil); err != nil {
		t.Fatal(err)
	}
	err := failingClient.Stop(ctx)
	if !errors.Is(err, deregFail) && !strings.Contains(errString(err), "deregister failed") {
		t.Fatalf("Stop deregister failure = %v", err)
	}
	if !strings.Contains(errString(err), "remove match failed") {
		t.Fatalf("Stop remove failure = %v", err)
	}
	if len(failingClient.RegistrationEvents()) != 0 || len(failingClient.MatchRules()) != 0 {
		t.Fatalf("failed Stop left state: %v / %v", failingClient.RegistrationEvents(), failingClient.MatchRules())
	}
	stopCalls := failing.snapshot()
	var stopDeregisters, stopRemoves int
	for _, call := range stopCalls {
		switch call.Method {
		case ATSPIRegistryDeregisterEvent:
			stopDeregisters++
		case DBusRemoveMatch:
			stopRemoves++
		}
	}
	if stopDeregisters != 2 || stopRemoves != 2 {
		t.Fatalf("failed Stop attempts = deregisters %d removes %d, want 2/2", stopDeregisters, stopRemoves)
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestRegistryDecoderAndListenerSignals(t *testing.T) {
	events, err := DecodeRegisteredEvents([][]any{{":1.1", "object:state-changed:focused"}})
	if err != nil || len(events) != 1 || events[0].BusName != ":1.1" || events[0].Event != "object:state-changed:focused" {
		t.Fatalf("DecodeRegisteredEvents [][]any = %#v, %v", events, err)
	}
	events, err = DecodeRegisteredEvents([]any{[]string{":1.2", "focus:"}})
	if err != nil || len(events) != 1 || events[0].Event != "focus:" {
		t.Fatalf("DecodeRegisteredEvents []any = %#v, %v", events, err)
	}
	events, err = DecodeRegisteredEvents([][2]string{{":1.3", "window:activate"}})
	if err != nil || len(events) != 1 || events[0].BusName != ":1.3" {
		t.Fatalf("DecodeRegisteredEvents [][2]string = %#v, %v", events, err)
	}
	for name, raw := range map[string]any{
		"wrong root":   "bad",
		"wrong tuple":  []any{"bad"},
		"short tuple":  [][]any{{":1.1"}},
		"bus type":     [][]any{{int32(1), "event"}},
		"event type":   [][]any{{":1.1", int32(2)}},
		"wrong entry":  []any{[]any{":1.1", "e", "extra"}},
		"bad list":     []any{42},
	} {
		if _, err := DecodeRegisteredEvents(raw); !errors.Is(err, ErrWireMalformed) {
			t.Errorf("%s: DecodeRegisteredEvents error = %v", name, err)
		}
	}

	registered, err := DecodeEventListenerRegistered([]any{":1.2", FocusedStateEvent, []string{"p"}})
	if err != nil || registered.BusName != ":1.2" || registered.Event != FocusedStateEvent ||
		len(registered.Properties) != 1 || registered.Properties[0] != "p" {
		t.Fatalf("DecodeEventListenerRegistered = %#v, %v", registered, err)
	}
	registered, err = DecodeEventListenerRegistered([]any{":1.2", FocusedStateEvent, []any{"a", "b"}})
	if err != nil || len(registered.Properties) != 2 {
		t.Fatalf("DecodeEventListenerRegistered []any = %#v, %v", registered, err)
	}
	registered, err = DecodeEventListenerRegistered([]any{":1.2", FocusedStateEvent, nil})
	if err != nil || registered.Properties == nil || len(registered.Properties) != 0 {
		t.Fatalf("DecodeEventListenerRegistered nil props = %#v, %v", registered, err)
	}
	for name, body := range map[string][]any{
		"short":      {":1.2", "event"},
		"bus type":   {int32(1), "event", []string{}},
		"event type": {":1.2", int32(1), []string{}},
		"prop type":  {":1.2", "event", []any{int32(1)}},
		"prop map":   {":1.2", "event", map[string]string{}},
	} {
		if _, err := DecodeEventListenerRegistered(body); !errors.Is(err, ErrWireMalformed) {
			t.Errorf("%s: DecodeEventListenerRegistered error = %v", name, err)
		}
	}

	deregistered, err := DecodeEventListenerDeregistered([]any{":1.2", FocusedStateEvent})
	if err != nil || deregistered.BusName != ":1.2" || deregistered.Event != FocusedStateEvent {
		t.Fatalf("DecodeEventListenerDeregistered = %#v, %v", deregistered, err)
	}
	if _, err := DecodeEventListenerDeregistered([]any{":1.2"}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("short deregistered body error = %v", err)
	}
	if _, err := DecodeEventListenerDeregistered([]any{int32(1), "event"}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad deregistered bus error = %v", err)
	}
	if _, err := DecodeEventListenerDeregistered([]any{":1.2", int32(1)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad deregistered event error = %v", err)
	}
}

type testRegisteredEvent struct {
	BusName string
	Event   string
}

type legacyRegistryTestService struct {
	mu     sync.Mutex
	events map[string]int
}

func (service *legacyRegistryTestService) RegisterEvent(event string) *dbus.Error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.events == nil {
		service.events = make(map[string]int)
	}
	service.events[event]++
	return nil
}

func (service *legacyRegistryTestService) DeregisterEvent(event string) *dbus.Error {
	service.mu.Lock()
	defer service.mu.Unlock()
	delete(service.events, event)
	return nil
}

func (service *legacyRegistryTestService) GetRegisteredEvents() ([]testRegisteredEvent, *dbus.Error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	events := make([]testRegisteredEvent, 0, len(service.events))
	for event := range service.events {
		events = append(events, testRegisteredEvent{BusName: ":1.77", Event: event})
	}
	return events, nil
}

func TestRegistryPrivateBusIntegration(t *testing.T) {
	address := startTestDBusDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	clientConn, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientConn.Close() })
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

	client := NewRegistryClient(GodbusCaller{Conn: clientConn}, ":1.77")
	if err := client.RegisterEvent(ctx, FocusedStateEvent, []string{"property"}); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	count := service.events[FocusedStateEvent]
	service.mu.Unlock()
	if count != 1 {
		t.Fatalf("legacy service saw %d registrations, want 1", count)
	}
	if got := client.RegistrationEvents(); len(got) != 1 || got[0] != FocusedStateEvent {
		t.Fatalf("client events after integration register = %#v", got)
	}
	if got := client.MatchRules(); len(got) != 1 {
		t.Fatalf("client match rules after integration register = %#v", got)
	}

	registered, err := client.GetRegisteredEvents(ctx)
	if err != nil || len(registered) != 1 || registered[0].Event != FocusedStateEvent {
		t.Fatalf("integration GetRegisteredEvents = %#v, %v", registered, err)
	}

	if err := client.DeregisterEvent(ctx, FocusedStateEvent); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	count = service.events[FocusedStateEvent]
	service.mu.Unlock()
	if count != 0 {
		t.Fatalf("legacy service retained %d registrations", count)
	}
	if err := client.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if len(client.RegistrationEvents()) != 0 || len(client.MatchRules()) != 0 {
		t.Fatal("integration client not clean after stop")
	}
}

func TestRegistryStopRespectsContextWhileRegisterBlocked(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var enteredOnce sync.Once

	caller := &registryFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPIRegistryRegisterEvent {
				enteredOnce.Do(func() { close(entered) })
				<-release
			}
			return nil, nil
		},
	}
	client := NewRegistryClient(caller, ":1.88")

	regErr := make(chan error, 1)
	go func() {
		regErr <- client.RegisterEvent(context.Background(), FocusedStateEvent, nil)
	}()

	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("RegisterEvent did not enter fake caller")
	}

	shortCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := client.Stop(shortCtx)
	elapsed := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		close(release)
		t.Fatalf("Stop(shortCtx) error = %v, want context.DeadlineExceeded", err)
	}
	if elapsed > time.Second {
		close(release)
		t.Fatalf("Stop(shortCtx) took %v, expected prompt return on deadline", elapsed)
	}

	// Client must already be marked closed so no new registration starts while
	// the earlier call is still in flight.
	if err := client.RegisterEvent(context.Background(), WindowActivatedEvent, nil); !errors.Is(err, ErrRegistryClosed) {
		close(release)
		t.Fatalf("RegisterEvent while Stop waited error = %v, want ErrRegistryClosed", err)
	}

	close(release)
	select {
	case err := <-regErr:
		if err != nil {
			t.Fatalf("blocked RegisterEvent returned unexpected error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("blocked RegisterEvent did not return after release")
	}

	// A follow-up Stop with a live context must finish tearing down the event
	// and match rule registered by the in-flight call.
	if err := client.Stop(context.Background()); err != nil {
		t.Fatalf("follow-up Stop error = %v", err)
	}
	if len(client.RegistrationEvents()) != 0 || len(client.MatchRules()) != 0 {
		t.Fatalf("client not clean after follow-up Stop: events=%v rules=%v", client.RegistrationEvents(), client.MatchRules())
	}
	calls := caller.snapshot()
	var deregisters, removes int
	for _, call := range calls {
		switch call.Method {
		case ATSPIRegistryDeregisterEvent:
			deregisters++
		case DBusRemoveMatch:
			removes++
		}
	}
	if deregisters != 1 || removes != 1 {
		t.Fatalf("follow-up Stop calls = deregisters %d removes %d, want 1/1", deregisters, removes)
	}
	before := len(calls)
	if err := client.Stop(context.Background()); err != nil || len(caller.snapshot()) != before {
		t.Fatalf("third Stop = %v with %d new calls", err, len(caller.snapshot())-before)
	}
}

func TestRegistryRegisterMatchRuleAndStop(t *testing.T) {
	caller := &registryFakeCaller{}
	client := NewRegistryClient(caller, ":1.77")
	ctx := context.Background()

	cacheRule := "type='signal',interface='" + CacheInterface + "'"
	nocRule := "type='signal',sender='" + DBusDaemonBusName + "',interface='" + DBusDaemonInterface + "',member='NameOwnerChanged'"

	if err := client.RegisterMatchRule(ctx, " "); err == nil {
		t.Fatal("empty match rule registration succeeded")
	}
	if err := client.RegisterMatchRule(ctx, cacheRule); err != nil {
		t.Fatalf("RegisterMatchRule(cache): %v", err)
	}
	if err := client.RegisterMatchRule(ctx, cacheRule); err != nil {
		t.Fatalf("duplicate RegisterMatchRule(cache): %v", err)
	}
	if err := client.RegisterMatchRule(ctx, nocRule); err != nil {
		t.Fatalf("RegisterMatchRule(noc): %v", err)
	}

	calls := caller.snapshot()
	if len(calls) != 2 {
		t.Fatalf("AddMatch calls = %d (%v), want 2 (deduped)", len(calls), registryCallMethods(calls))
	}
	if got := client.MatchRules(); len(got) != 2 {
		t.Fatalf("MatchRules = %v, want 2 rules", got)
	}

	if err := client.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	calls = caller.snapshot()
	var removed []string
	for _, call := range calls {
		if call.Method == DBusRemoveMatch && len(call.Args) == 1 {
			if rule, ok := call.Args[0].(string); ok {
				removed = append(removed, rule)
			}
		}
	}
	if len(removed) != 2 {
		t.Fatalf("RemoveMatch calls = %v, want 2", removed)
	}
	if len(client.MatchRules()) != 0 {
		t.Fatalf("MatchRules after Stop = %v, want empty", client.MatchRules())
	}
	if err := client.RegisterMatchRule(ctx, cacheRule); !errors.Is(err, ErrRegistryClosed) {
		t.Fatalf("RegisterMatchRule after Stop = %v, want ErrRegistryClosed", err)
	}
}
