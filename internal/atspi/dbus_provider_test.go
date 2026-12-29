// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"bufio"
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type providerFakeCaller struct {
	mu        sync.Mutex
	calls     []DBusCall
	active    int
	maxActive int
	handle    func(ctx context.Context, call DBusCall) ([]any, error)
}

func (caller *providerFakeCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	copied := DBusCall{
		BusName: call.BusName,
		Path:    call.Path,
		Method:  call.Method,
		Args:    append([]any(nil), call.Args...),
	}
	caller.mu.Lock()
	caller.calls = append(caller.calls, copied)
	caller.active++
	if caller.active > caller.maxActive {
		caller.maxActive = caller.active
	}
	handle := caller.handle
	caller.mu.Unlock()
	var values []any
	var err error
	if handle != nil {
		values, err = handle(ctx, call)
	}
	caller.mu.Lock()
	caller.active--
	caller.mu.Unlock()
	return values, err
}

func (caller *providerFakeCaller) snapshot() []DBusCall {
	caller.mu.Lock()
	defer caller.mu.Unlock()
	calls := make([]DBusCall, len(caller.calls))
	copy(calls, caller.calls)
	return calls
}

func (caller *providerFakeCaller) peakActive() int {
	caller.mu.Lock()
	defer caller.mu.Unlock()
	return caller.maxActive
}

func startTestDBusDaemon(t *testing.T) string {
	t.Helper()
	daemon, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not available")
	}
	address := "unix:path=" + filepath.Join(t.TempDir(), "bus")
	process := exec.Command(daemon, "--session", "--nofork", "--address="+address, "--print-address=1")
	stdout, err := process.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := process.Start(); err != nil {
		t.Skipf("cannot start dbus-daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = process.Process.Kill()
		_, _ = process.Process.Wait()
	})
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read dbus-daemon address: %v", err)
	}
	line = strings.TrimSpace(line)
	if line == "" {
		t.Fatal("dbus-daemon returned an empty address")
	}
	return line
}

func newTestProviderRegistry(shared DBusCaller) *ProviderRegistry {
	return NewProviderRegistry(shared)
}

func TestProviderRegistryBasics(t *testing.T) {
	shared := &providerFakeCaller{}
	registry := newTestProviderRegistry(shared)
	t.Cleanup(func() { _ = registry.Close() })

	if _, err := registry.EnsureProvider("bad name"); err == nil {
		t.Fatal("EnsureProvider accepted an invalid bus name")
	}
	info, err := registry.EnsureProvider(":1.42")
	if err != nil {
		t.Fatal(err)
	}
	if info.BusName != ":1.42" || info.Generation != 1 || !info.Alive ||
		info.OwnerKnown || info.Owner != "" || info.Private || info.RouteResolved ||
		info.Cache != CacheStateUnknown {
		t.Fatalf("initial provider info = %#v", info)
	}
	if again, err := registry.EnsureProvider(":1.42"); err != nil || again != info {
		t.Fatalf("second EnsureProvider = %#v, %v", again, err)
	}
	if _, ok := registry.LookupProvider(":1.43"); ok {
		t.Fatal("LookupProvider found an unknown provider")
	}
	if got, ok := registry.LookupProvider(":1.42"); !ok || got != info {
		t.Fatalf("LookupProvider = %#v, %v", got, ok)
	}
	if generation, ok := registry.Generation(":1.42"); !ok || generation != 1 {
		t.Fatalf("Generation = %d, %v", generation, ok)
	}
	if _, ok := registry.Generation(":1.43"); ok {
		t.Fatal("Generation reported an unknown provider")
	}

	if _, err := registry.EnsureProvider(":1.9"); err != nil {
		t.Fatal(err)
	}
	providers := registry.Providers()
	if len(providers) != 2 || providers[0].BusName != ":1.42" || providers[1].BusName != ":1.9" {
		t.Fatalf("Providers = %#v", providers)
	}

	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
	if err := registry.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
	if _, err := registry.EnsureProvider(":1.42"); err == nil {
		t.Fatal("EnsureProvider succeeded after Close")
	}
	if _, err := registry.ResolveRoute(context.Background(), ":1.42"); err == nil {
		t.Fatal("ResolveRoute succeeded after Close")
	}
	if registry.Cache(":1.42") != nil {
		t.Fatal("Cache returned state after Close")
	}

	var nilRegistry *ProviderRegistry
	if nilRegistry.Providers() == nil || len(nilRegistry.Providers()) != 0 {
		t.Fatalf("nil registry Providers = %#v", nilRegistry.Providers())
	}
	if err := nilRegistry.Close(); err != nil {
		t.Fatalf("nil registry Close = %v", err)
	}
	if _, err := nilRegistry.EnsureProvider(":1.42"); err == nil {
		t.Fatal("nil registry EnsureProvider succeeded")
	}
	if _, err := nilRegistry.ResolveRoute(context.Background(), ":1.42"); err == nil {
		t.Fatal("nil registry ResolveRoute succeeded")
	}
	if nilRegistry.Cache(":1.42") != nil {
		t.Fatal("nil registry returned cache")
	}
}

func TestProviderCapabilitiesAndCacheInvalidation(t *testing.T) {
	shared := &providerFakeCaller{}
	registry := newTestProviderRegistry(shared)
	t.Cleanup(func() { _ = registry.Close() })
	if _, err := registry.EnsureProvider(":1.42"); err != nil {
		t.Fatal(err)
	}

	if got := registry.InterfaceCapability(":1.42", ATSPIComponentIface); got != InterfaceCapabilityUnknown {
		t.Fatalf("initial capability = %v", got)
	}
	registry.SetInterfaceCapability(":1.42", ATSPIComponentIface, InterfaceCapabilitySupported)
	if got := registry.InterfaceCapability(":1.42", ATSPIComponentIface); got != InterfaceCapabilitySupported {
		t.Fatalf("cached capability = %v", got)
	}
	registry.LearnInterfaces(":1.42", []string{ATSPIAccessibleIface, " ", ATSPITextIface})
	if got := registry.InterfaceCapability(":1.42", ATSPITextIface); got != InterfaceCapabilitySupported {
		t.Fatalf("learned text capability = %v", got)
	}
	if got := registry.InterfaceCapability(":1.42", ATSPIAccessibleIface); got != InterfaceCapabilitySupported {
		t.Fatalf("learned accessible capability = %v", got)
	}
	if got := registry.InterfaceCapability(":1.42", ATSPIComponentIface); got != InterfaceCapabilityUnsupported {
		t.Fatalf("learned missing component capability = %v", got)
	}
	registry.SetInterfaceCapability(":1.42", ATSPIComponentIface, InterfaceCapabilitySupported)
	if got := registry.InterfaceCapability(":1.42", ATSPIComponentIface); got != InterfaceCapabilitySupported {
		t.Fatalf("individual component override = %v", got)
	}
	registry.SetInterfaceCapability(":1.42", ATSPITextIface, InterfaceCapabilityUnsupported)
	if got := registry.InterfaceCapability(":1.42", ATSPITextIface); got != InterfaceCapabilityUnsupported {
		t.Fatalf("individual text override = %v", got)
	}
	if got := registry.InterfaceCapability(":1.42", ATSPIApplicationIface); got != InterfaceCapabilityUnsupported {
		t.Fatalf("learned missing application capability = %v", got)
	}

	cache := registry.Cache(":1.42")
	if cache == nil || cache != registry.Cache(":1.42") {
		t.Fatal("Cache did not return one shared state machine")
	}
	if cache.BusName() != ":1.42" || cache.Generation() != 1 {
		t.Fatalf("cache identity = %q gen %d", cache.BusName(), cache.Generation())
	}
	if !cache.BeginGetItems(CacheLayoutGetItemsStatus) || cache.State() != CacheStatePending {
		t.Fatalf("pending cache = %v", cache.State())
	}
	if info, ok := registry.LookupProvider(":1.42"); !ok || info.Cache != CacheStatePending {
		t.Fatalf("provider cache snapshot = %#v, %v", info, ok)
	}

	invalidated := registry.InvalidateProvider(":1.42")
	if invalidated.Generation != 2 || invalidated.Alive || invalidated.RouteResolved ||
		invalidated.Cache != CacheStateUnknown {
		t.Fatalf("invalidated provider info = %#v", invalidated)
	}
	if cache.Generation() != 2 || cache.State() != CacheStateUnknown {
		t.Fatalf("invalidated cache = gen %d state %v", cache.Generation(), cache.State())
	}
	if got := registry.InterfaceCapability(":1.42", ATSPITextIface); got != InterfaceCapabilityUnknown {
		t.Fatalf("capability survived invalidation: %v", got)
	}
	if got := registry.InterfaceCapability(":1.42", ATSPIApplicationIface); got != InterfaceCapabilityUnknown {
		t.Fatalf("learned interface survived invalidation: %v", got)
	}
	if nilRegistry := (*ProviderRegistry)(nil); nilRegistry.Cache(":1.42") != nil {
		t.Fatal("nil registry returned cache")
	}
	if invalid := registry.InvalidateProvider("bad name"); invalid != (ProviderInfo{}) {
		t.Fatalf("invalid bus name invalidation = %#v", invalid)
	}
	if _, ok := registry.LookupProvider("bad name"); ok {
		t.Fatal("invalid bus name created provider record")
	}
}

func TestProviderNameOwnerGeneration(t *testing.T) {
	var current = time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	shared := &providerFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPIApplicationBusAddress {
				return []any{"unix:path=/tmp/cthulhu-private-provider"}, nil
			}
			return nil, nil
		},
	}
	privateCaller := &providerFakeCaller{}
	var dialMu sync.Mutex
	var dialAddresses []string
	closeCalls := 0
	registry := newTestProviderRegistry(shared)
	t.Cleanup(func() { _ = registry.Close() })
	registry.now = func() time.Time { return current }
	registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
		dialMu.Lock()
		dialAddresses = append(dialAddresses, address)
		dialMu.Unlock()
		return privateCaller, func() error {
			dialMu.Lock()
			closeCalls++
			dialMu.Unlock()
			return nil
		}, nil
	}
	ctx := context.Background()
	if _, err := registry.EnsureProvider(":1.7"); err != nil {
		t.Fatal(err)
	}
	route, err := registry.ResolveRoute(ctx, ":1.7")
	if err != nil {
		t.Fatal(err)
	}
	if !route.Private || route.PrivateAddress != "unix:path=/tmp/cthulhu-private-provider" ||
		route.Caller != privateCaller {
		t.Fatalf("initial private route = %#v", route)
	}
	cache := registry.Cache(":1.7")
	if !cache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("cache BeginGetItems failed")
	}
	registry.SetInterfaceCapability(":1.7", ATSPIComponentIface, InterfaceCapabilitySupported)
	registry.MarkProviderHung(":1.7", current)
	if !registry.IsProviderHung(":1.7", current) {
		t.Fatal("provider not hung after MarkProviderHung")
	}

	info, changed := registry.ApplyNameOwnerChanged(":1.7", "", ":1.7")
	if !changed || info.Generation != 2 || !info.OwnerKnown || info.Owner != ":1.7" ||
		!info.Alive || info.Private || info.PrivateAddress != "" || info.RouteResolved {
		t.Fatalf("first owner change = %#v changed %v", info, changed)
	}
	dialMu.Lock()
	if closeCalls != 1 {
		dialMu.Unlock()
		t.Fatalf("owner change closed route %d times, want 1", closeCalls)
	}
	dialMu.Unlock()
	if cache.Generation() != 2 || cache.State() != CacheStateUnknown {
		t.Fatalf("owner change cache = gen %d state %v", cache.Generation(), cache.State())
	}
	if got := registry.InterfaceCapability(":1.7", ATSPIComponentIface); got != InterfaceCapabilityUnknown {
		t.Fatalf("owner change capability = %v", got)
	}
	if registry.IsProviderHung(":1.7", current) {
		t.Fatal("owner change preserved hung cooldown")
	}

	if same, changed := registry.ApplyNameOwnerChanged(":1.7", ":1.7", ":1.7"); changed || same.Generation != 2 || same.Owner != ":1.7" {
		t.Fatalf("same owner change = %#v changed %v", same, changed)
	}
	if rotated, changed := registry.ApplyNameOwnerChanged(":1.7", ":1.7", ":1.8"); !changed || rotated.Generation != 3 || rotated.Owner != ":1.8" || !rotated.Alive {
		t.Fatalf("owner rotation = %#v changed %v", rotated, changed)
	}
	if gone, changed := registry.ApplyNameOwnerChanged(":1.7", ":1.8", ""); !changed || gone.Generation != 4 || gone.Owner != "" || gone.Alive {
		t.Fatalf("owner disappearance = %#v changed %v", gone, changed)
	}

	// A new bus name observed for the first time starts at generation 1 with
	// its owner recorded.
	if fresh, changed := registry.ApplyNameOwnerChanged(":1.99", "", ":1.99"); !changed || fresh.Generation != 1 || fresh.Owner != ":1.99" || !fresh.Alive {
		t.Fatalf("fresh owner change = %#v changed %v", fresh, changed)
	}
	if _, changed := registry.ApplyNameOwnerChanged("", "", ":1.99"); changed {
		t.Fatal("empty bus name owner change reported changed")
	}

	for name, body := range map[string][]any{
		"short":     {":1.7", ":1.7"},
		"name type": {int32(1), "", ":1.9"},
		"old type":  {":1.7", int32(1), ":1.9"},
		"new type":  {":1.7", ":1.7", int32(1)},
		"too many":  {":1.7", ":1.7", ":1.9", "extra"},
	} {
		if _, _, _, err := DecodeNameOwnerChanged(body); !errors.Is(err, ErrWireMalformed) {
			t.Errorf("DecodeNameOwnerChanged(%s) error = %v", name, err)
		}
	}
	if name, oldOwner, newOwner, err := DecodeNameOwnerChanged([]any{":1.7", "", ":1.9"}); err != nil ||
		name != ":1.7" || oldOwner != "" || newOwner != ":1.9" {
		t.Fatalf("DecodeNameOwnerChanged = %q %q %q %v", name, oldOwner, newOwner, err)
	}

	if _, changed, err := registry.HandleDBusSignal(nil); !errors.Is(err, ErrWireMalformed) || changed {
		t.Fatalf("nil signal = changed %v err %v", changed, err)
	}
	if _, changed, err := registry.HandleDBusSignal(&dbus.Signal{Name: "unqualified"}); !errors.Is(err, ErrWireMalformed) || changed {
		t.Fatalf("unqualified signal = changed %v err %v", changed, err)
	}
	if _, changed, err := registry.HandleDBusSignal(&dbus.Signal{
		Name: DBusDaemonInterface + ".NameAcquired",
		Body: []any{":1.7"},
	}); err != nil || changed {
		t.Fatalf("unrelated signal = changed %v err %v", changed, err)
	}
	if _, _, err := registry.HandleDBusSignal(&dbus.Signal{
		Name: DBusDaemonInterface + ".NameOwnerChanged",
		Body: []any{":1.7"},
	}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("malformed signal error = %v", err)
	}
	info, changed, err = registry.HandleDBusSignal(&dbus.Signal{
		Name: DBusDaemonInterface + ".NameOwnerChanged",
		Body: []any{":1.7", "", ":1.7"},
	})
	if err != nil || !changed || info.Generation != 5 || info.Owner != ":1.7" || !info.Alive {
		t.Fatalf("HandleDBusSignal = %#v changed %v err %v", info, changed, err)
	}
}

func TestProviderResolveRouteFallbacksAndDiscovery(t *testing.T) {
	ctx := context.Background()

	t.Run("empty address falls back to shared bus", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{"   "}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		dialed := 0
		registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
			dialed++
			return &providerFakeCaller{}, nil, nil
		}
		route, err := registry.ResolveRoute(ctx, ":1.42")
		if err != nil {
			t.Fatal(err)
		}
		if route.BusName != ":1.42" || route.Private || route.PrivateAddress != "" ||
			route.Caller != shared || route.Generation != 1 {
			t.Fatalf("fallback route = %#v", route)
		}
		if dialed != 0 {
			t.Fatalf("dialer called %d times for empty address", dialed)
		}
		calls := shared.snapshot()
		if len(calls) != 1 || calls[0].BusName != ":1.42" ||
			string(calls[0].Path) != ATSPIRootPath || calls[0].Method != ATSPIApplicationBusAddress ||
			len(calls[0].Args) != 0 {
			t.Fatalf("discovery calls = %#v", calls)
		}
		info, ok := registry.LookupProvider(":1.42")
		if !ok || !info.RouteResolved || info.Private || !info.Alive {
			t.Fatalf("resolved provider info = %#v, %v", info, ok)
		}
		if _, err := registry.ResolveRoute(ctx, ":1.42"); err != nil {
			t.Fatal(err)
		}
		if len(shared.snapshot()) != 1 {
			t.Fatalf("cached route rediscovered provider: %#v", shared.snapshot())
		}
	})

	t.Run("unsupported discovery method falls back", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"missing"}}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		route, err := registry.ResolveRoute(ctx, ":1.42")
		if err != nil || route.Private || route.Caller != shared {
			t.Fatalf("unsupported route = %#v, %v", route, err)
		}
	})

	t.Run("unknown object discovery falls back", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject", Body: []any{"no root"}}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		route, err := registry.ResolveRoute(ctx, ":1.42")
		if err != nil || route.Private || route.Caller != shared {
			t.Fatalf("unknown object route = %#v, %v", route, err)
		}
	})

	t.Run("private p2p route", func(t *testing.T) {
		const address = "unix:path=/tmp/cthulhu-private-bus"
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{address}, nil
			},
		}
		private := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{uint32(ATSPIRolePushButton)}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		var dialedAddress string
		closed := 0
		registry.dialProvider = func(ctx context.Context, got string) (DBusCaller, func() error, error) {
			dialedAddress = got
			return private, func() error {
				closed++
				return nil
			}, nil
		}
		route, err := registry.ResolveRoute(ctx, ":1.44")
		if err != nil {
			t.Fatal(err)
		}
		if !route.Private || route.PrivateAddress != address || route.Caller != private {
			t.Fatalf("private route = %#v", route)
		}
		if dialedAddress != address {
			t.Fatalf("dialed address = %q, want %q", dialedAddress, address)
		}
		values, generation, err := registry.CallProvider(ctx, ":1.44", DBusCall{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: ATSPIAccessibleGetRole,
		}, time.Second)
		if err != nil || generation != 1 || len(values) != 1 || values[0] != uint32(ATSPIRolePushButton) {
			t.Fatalf("private CallProvider = %#v gen %d err %v", values, generation, err)
		}
		privateCalls := private.snapshot()
		if len(privateCalls) != 1 || privateCalls[0].BusName != ":1.44" ||
			privateCalls[0].Method != ATSPIAccessibleGetRole {
			t.Fatalf("private route calls = %#v", privateCalls)
		}
		if len(shared.snapshot()) != 1 {
			t.Fatalf("private provider used shared bus for work: %#v", shared.snapshot())
		}
		registry.InvalidateProvider(":1.44")
		if closed != 1 {
			t.Fatalf("invalidate closed private route %d times, want 1", closed)
		}
	})

	t.Run("dial error falls back to shared", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{"unix:path=/tmp/unreachable"}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		dialed := 0
		registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
			dialed++
			return nil, nil, errors.New("dial failed")
		}
		route, err := registry.ResolveRoute(ctx, ":1.42")
		if err != nil || route.Private || route.Caller != shared || dialed != 1 {
			t.Fatalf("dial failure route = %#v dialed %d err %v", route, dialed, err)
		}
	})

	t.Run("nil dialed caller closes handle and falls back", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{"unix:path=/tmp/nil-caller"}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		closed := 0
		registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
			return nil, func() error {
				closed++
				return nil
			}, nil
		}
		route, err := registry.ResolveRoute(ctx, ":1.42")
		if err != nil || route.Private || route.Caller != shared || closed != 1 {
			t.Fatalf("nil caller route = %#v closed %d err %v", route, closed, err)
		}
	})

	t.Run("dial timeout marks provider hung", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{"unix:path=/tmp/hanging"}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.callTimeout = 20 * time.Millisecond
		registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		if _, err := registry.ResolveRoute(ctx, ":1.42"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("dial timeout error = %v", err)
		}
		if !registry.IsProviderHung(":1.42", time.Time{}) {
			t.Fatal("dial timeout did not mark provider hung")
		}
	})

	t.Run("service gone invalidates provider", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown", Body: []any{"gone"}}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		if _, err := registry.ResolveRoute(ctx, ":1.42"); !errors.Is(err, ErrDBusServiceGone) {
			t.Fatalf("service gone error = %v", err)
		}
		info, ok := registry.LookupProvider(":1.42")
		if !ok || info.Alive || info.Generation != 2 || info.RouteResolved {
			t.Fatalf("service gone provider = %#v, %v", info, ok)
		}
	})

	t.Run("malformed discovery replies", func(t *testing.T) {
		cases := []struct {
			name   string
			values []any
			err    error
		}{
			{"no values", nil, nil},
			{"too many values", []any{"a", "b"}, nil},
			{"wrong type", []any{int32(7)}, nil},
			{"malformed error", nil, errors.Join(ErrWireMalformed, errors.New("bad reply"))},
		}
		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				shared := &providerFakeCaller{
					handle: func(ctx context.Context, call DBusCall) ([]any, error) {
						return testCase.values, testCase.err
					},
				}
				registry := newTestProviderRegistry(shared)
				t.Cleanup(func() { _ = registry.Close() })
				if _, err := registry.ResolveRoute(ctx, ":1.42"); !errors.Is(err, ErrWireMalformed) {
					t.Fatalf("error = %v, want ErrWireMalformed", err)
				}
			})
		}
	})

	t.Run("timeout discovery marks provider hung", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.callTimeout = 20 * time.Millisecond
		if _, err := registry.ResolveRoute(ctx, ":1.42"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("discovery timeout error = %v", err)
		}
		if !registry.IsProviderHung(":1.42", time.Time{}) {
			t.Fatal("discovery timeout did not mark provider hung")
		}
	})

	t.Run("canceled and invalid resolution", func(t *testing.T) {
		shared := &providerFakeCaller{}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		if _, err := registry.ResolveRoute(ctx, "bad name"); err == nil {
			t.Fatal("ResolveRoute accepted an invalid bus name")
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := registry.ResolveRoute(canceled, ":1.42"); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled ResolveRoute error = %v", err)
		}
		if len(shared.snapshot()) != 0 {
			t.Fatalf("canceled ResolveRoute called shared bus: %#v", shared.snapshot())
		}
	})
}

func TestProviderBatchCallsCapabilitiesAndCooldown(t *testing.T) {
	ctx := context.Background()

	t.Run("unsupported calls cache interface capability", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIApplicationBusAddress:
					return []any{""}, nil
				case ATSPIAccessibleGetRole:
					return []any{uint32(ATSPIRolePushButton)}, nil
				case ATSPIComponentGetExtents:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"missing"}}
				default:
					return []any{"ok"}, nil
				}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		calls := []DBusCall{
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIAccessibleGetRole},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIComponentGetExtents, Args: []any{uint32(0)}},
		}
		results, generation, err := registry.BatchProvider(ctx, ":1.42", calls, 2, time.Second)
		if err != nil || generation != 1 || len(results) != 2 {
			t.Fatalf("BatchProvider = %#v gen %d err %v", results, generation, err)
		}
		if results[0].Err != nil || len(results[0].Values) != 1 || results[0].Values[0] != uint32(ATSPIRolePushButton) {
			t.Fatalf("role result = %#v", results[0])
		}
		if results[1].Err == nil || !errors.Is(results[1].Err, ErrDBusUnsupported) {
			t.Fatalf("unsupported result = %#v", results[1])
		}
		if got := registry.InterfaceCapability(":1.42", ATSPIComponentIface); got != InterfaceCapabilityUnsupported {
			t.Fatalf("component capability = %v", got)
		}
		values, generation, err := registry.CallProvider(ctx, ":1.42", DBusCall{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: ATSPIAccessibleGetRole,
		}, time.Second)
		if err != nil || generation != 1 || len(values) != 1 || values[0] != uint32(ATSPIRolePushButton) {
			t.Fatalf("CallProvider role = %#v gen %d err %v", values, generation, err)
		}
		if _, _, err := registry.CallProvider(ctx, ":1.42", DBusCall{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: ATSPIComponentGetExtents,
		}, time.Second); !errors.Is(err, ErrDBusUnsupported) {
			t.Fatalf("CallProvider unsupported error = %v", err)
		}
		for _, call := range shared.snapshot() {
			if call.Method != ATSPIApplicationBusAddress && call.BusName != ":1.42" {
				t.Fatalf("batch call bus name = %#v", call)
			}
		}
	})

	t.Run("invalid args and property errors do not disable interface", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIApplicationBusAddress:
					return []any{""}, nil
				case ATSPITextIface + ".GetText":
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"bad offset"}}
				case ATSPIValueIface + ".Get":
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty", Body: []any{"missing prop"}}
				default:
					return []any{"ok"}, nil
				}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		results, generation, err := registry.BatchProvider(ctx, ":1.42", []DBusCall{
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPITextIface + ".GetText"},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIValueIface + ".Get"},
		}, 2, time.Second)
		if err != nil || generation != 1 || len(results) != 2 {
			t.Fatalf("BatchProvider = %#v gen %d err %v", results, generation, err)
		}
		if !errors.Is(results[0].Err, ErrDBusInvalidArgs) || errors.Is(results[0].Err, ErrDBusUnsupported) {
			t.Fatalf("InvalidArgs result = %#v", results[0])
		}
		if !errors.Is(results[1].Err, ErrDBusInvalidArgs) || errors.Is(results[1].Err, ErrDBusUnsupported) {
			t.Fatalf("UnknownProperty result = %#v", results[1])
		}
		if got := registry.InterfaceCapability(":1.42", ATSPITextIface); got != InterfaceCapabilityUnknown {
			t.Fatalf("Text capability after InvalidArgs = %v, want unknown", got)
		}
		if got := registry.InterfaceCapability(":1.42", ATSPIValueIface); got != InterfaceCapabilityUnknown {
			t.Fatalf("Value capability after UnknownProperty = %v, want unknown", got)
		}
	})

	t.Run("properties unsupported marks target interface without poisoning Properties", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return []any{""}, nil
				}
				if strings.HasPrefix(call.Method, dbusPropertiesIface+".") {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface", Body: []any{"missing"}}
				}
				return []any{"ok"}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		calls := []DBusCall{
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: dbusPropertiesGetMethod, Args: []any{ATSPIValueIface, "CurrentValue"}},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: dbusPropertiesIface + ".GetAll", Args: []any{ATSPITableIface}},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: dbusPropertiesIface + ".Set", Args: []any{ATSPIApplicationIface, "Name", dbus.MakeVariant("x")}},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: dbusPropertiesGetMethod},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: dbusPropertiesGetMethod, Args: []any{int32(1)}},
		}
		results, generation, err := registry.BatchProvider(ctx, ":1.42", calls, 5, time.Second)
		if err != nil || generation != 1 || len(results) != len(calls) {
			t.Fatalf("BatchProvider = %#v gen %d err %v", results, generation, err)
		}
		for i, res := range results {
			if !errors.Is(res.Err, ErrDBusUnsupported) {
				t.Fatalf("result %d = %#v, want ErrDBusUnsupported", i, res)
			}
		}
		if got := registry.InterfaceCapability(":1.42", dbusPropertiesIface); got != InterfaceCapabilityUnknown {
			t.Fatalf("org.freedesktop.DBus.Properties capability = %v, want unknown", got)
		}
		for _, iface := range []string{ATSPIValueIface, ATSPITableIface, ATSPIApplicationIface} {
			if got := registry.InterfaceCapability(":1.42", iface); got != InterfaceCapabilityUnsupported {
				t.Fatalf("%s capability = %v, want unsupported", iface, got)
			}
		}
	})

	t.Run("bounded batch concurrency", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return []any{""}, nil
				}
				time.Sleep(15 * time.Millisecond)
				return []any{"ok"}, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		calls := make([]DBusCall, 8)
		for index := range calls {
			calls[index] = DBusCall{Path: dbus.ObjectPath(ATSPIRootPath), Method: "org.example.Work.Call"}
		}
		results, _, err := registry.BatchProvider(ctx, ":1.42", calls, 2, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		for index, result := range results {
			if result.Err != nil || result.Unanswered || len(result.Values) != 1 || result.Values[0] != "ok" {
				t.Fatalf("batch result %d = %#v", index, result)
			}
		}
		if peak := shared.peakActive(); peak > 2 {
			t.Fatalf("peak in-flight calls = %d, want <= 2", peak)
		}
	})

	t.Run("timeout cooldown and recovery", func(t *testing.T) {
		current := time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIApplicationBusAddress:
					return []any{""}, nil
				case "org.example.Slow.Call":
					<-ctx.Done()
					return nil, ctx.Err()
				default:
					return []any{"fast"}, nil
				}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.now = func() time.Time { return current }
		results, generation, err := registry.BatchProvider(ctx, ":1.42", []DBusCall{{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: "org.example.Slow.Call",
		}}, 1, 20*time.Millisecond)
		if err != nil || generation != 1 || len(results) != 1 {
			t.Fatalf("slow BatchProvider = %#v gen %d err %v", results, generation, err)
		}
		if !results[0].Unanswered || !errors.Is(results[0].Err, ErrDBusUnanswered) {
			t.Fatalf("slow result = %#v", results[0])
		}
		if !registry.IsProviderHung(":1.42", current) {
			t.Fatal("timeout did not mark provider hung")
		}
		if _, generation, err := registry.BatchProvider(ctx, ":1.42", []DBusCall{{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: "org.example.Fast.Call",
		}}, 1, time.Second); !errors.Is(err, ErrProviderHung) || generation != 1 {
			t.Fatalf("hung provider call = gen %d err %v", generation, err)
		}
		current = current.Add(providerHungCooldown + time.Millisecond)
		if registry.IsProviderHung(":1.42", current) {
			t.Fatal("provider still hung after cooldown")
		}
		results, _, err = registry.BatchProvider(ctx, ":1.42", []DBusCall{{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: "org.example.Fast.Call",
		}}, 1, time.Second)
		if err != nil || len(results) != 1 || results[0].Err != nil || results[0].Values[0] != "fast" {
			t.Fatalf("recovered provider call = %#v, %v", results, err)
		}
	})

	t.Run("service gone in batch invalidates provider", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return []any{""}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner", Body: []any{"gone"}}
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		results, generation, err := registry.BatchProvider(ctx, ":1.42", []DBusCall{{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: ATSPIAccessibleGetRole,
		}}, 1, time.Second)
		if err != nil || generation != 1 || len(results) != 1 || results[0].Err == nil ||
			!errors.Is(results[0].Err, ErrDBusServiceGone) {
			t.Fatalf("service gone batch = %#v gen %d err %v", results, generation, err)
		}
		info, ok := registry.LookupProvider(":1.42")
		if !ok || info.Alive || info.Generation != 2 || info.RouteResolved {
			t.Fatalf("service gone provider = %#v, %v", info, ok)
		}
	})

	t.Run("empty batch and canceled request", func(t *testing.T) {
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return []any{""}, nil
				}
				return nil, nil
			},
		}
		registry := newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		results, generation, err := registry.BatchProvider(ctx, ":1.42", nil, 0, 0)
		if err != nil || generation != 1 || len(results) != 0 {
			t.Fatalf("empty batch = %#v gen %d err %v", results, generation, err)
		}
		if len(shared.snapshot()) != 0 {
			t.Fatalf("empty batch contacted provider: %#v", shared.snapshot())
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := registry.BatchProvider(canceled, ":1.42", []DBusCall{{
			Path:   dbus.ObjectPath(ATSPIRootPath),
			Method: ATSPIAccessibleGetRole,
		}}, 1, time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled BatchProvider error = %v", err)
		}
		if _, _, err := registry.BatchProvider(ctx, "bad name", nil, 0, 0); err == nil {
			t.Fatal("BatchProvider accepted an invalid bus name")
		}
		if _, err := registry.ResolveRoute(ctx, ":1.43"); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.ResolveRoute(ctx, "bad name"); err == nil {
			t.Fatal("ResolveRoute accepted an invalid bus name")
		}
	})
}

type testApplicationProviderService struct{}

func (testApplicationProviderService) GetApplicationBusAddress() (string, *dbus.Error) {
	return "", nil
}

type testAccessibleProviderService struct{}

func (testAccessibleProviderService) GetRole() (uint32, *dbus.Error) {
	return ATSPIRolePushButton, nil
}

type testA11yBusService struct {
	address string
}

func (service testA11yBusService) GetAddress() (string, *dbus.Error) {
	return service.address, nil
}

func TestProviderDialAccessibilityBusSurvivesContextCancel(t *testing.T) {
	sessionAddr := startTestDBusDaemon(t)
	a11yAddr := startTestDBusDaemon(t)
	serviceConn, err := dbus.Connect(sessionAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serviceConn.Close() })
	reply, err := serviceConn.RequestName("org.a11y.Bus", 0)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName(org.a11y.Bus) = %v, %v", reply, err)
	}
	if err := serviceConn.Export(testA11yBusService{address: a11yAddr}, dbus.ObjectPath("/org/a11y/bus"), "org.a11y.Bus"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", sessionAddr)

	startCtx, cancelStart := context.WithTimeout(context.Background(), 5*time.Second)
	conn, err := dialAccessibilityBus(startCtx)
	if err != nil {
		cancelStart()
		t.Fatalf("dialAccessibilityBus failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Simulate Start(ctx) returning and canceling its context.
	cancelStart()
	time.Sleep(25 * time.Millisecond)

	if !conn.Connected() {
		t.Fatal("accessibility bus connection closed after Start context was canceled")
	}
	callCtx, cancelCall := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCall()
	var names []string
	if err := conn.BusObject().CallWithContext(callCtx, "org.freedesktop.DBus.ListNames", 0).Store(&names); err != nil {
		t.Fatalf("ListNames failed after Start context cancellation: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("ListNames returned empty list")
	}
}

func TestProviderPrivateBusIntegration(t *testing.T) {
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

	const providerBus = "org.example.CthulhuProvider"
	reply, err := serviceConn.RequestName(providerBus, 0)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("RequestName = %v, %v", reply, err)
	}
	if err := serviceConn.Export(testApplicationProviderService{}, dbus.ObjectPath(ATSPIRootPath), ATSPIApplicationIface); err != nil {
		t.Fatal(err)
	}
	if err := serviceConn.Export(testAccessibleProviderService{}, dbus.ObjectPath(ATSPIRootPath), ATSPIAccessibleIface); err != nil {
		t.Fatal(err)
	}

	registry := newTestProviderRegistry(GodbusCaller{Conn: clientConn})
	t.Cleanup(func() { _ = registry.Close() })
	route, err := registry.ResolveRoute(ctx, providerBus)
	if err != nil {
		t.Fatal(err)
	}
	if route.Private || route.Caller == nil || route.BusName != providerBus || route.Generation != 1 {
		t.Fatalf("integration shared route = %#v", route)
	}
	info, ok := registry.LookupProvider(providerBus)
	if !ok || !info.RouteResolved || !info.Alive || info.Private {
		t.Fatalf("integration provider info = %#v, %v", info, ok)
	}

	values, generation, err := registry.CallProvider(ctx, providerBus, DBusCall{
		Path:   dbus.ObjectPath(ATSPIRootPath),
		Method: ATSPIAccessibleGetRole,
	}, time.Second)
	if err != nil || generation != 1 || len(values) != 1 || values[0] != uint32(ATSPIRolePushButton) {
		t.Fatalf("integration CallProvider = %#v gen %d err %v", values, generation, err)
	}

	results, generation, err := registry.BatchProvider(ctx, providerBus, []DBusCall{
		{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIAccessibleGetRole},
		{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIApplicationBusAddress},
	}, 2, time.Second)
	if err != nil || generation != 1 || len(results) != 2 {
		t.Fatalf("integration BatchProvider = %#v gen %d err %v", results, generation, err)
	}
	if results[0].Err != nil || len(results[0].Values) != 1 || results[0].Values[0] != uint32(ATSPIRolePushButton) {
		t.Fatalf("integration role batch result = %#v", results[0])
	}
	if results[1].Err != nil || len(results[1].Values) != 1 || results[1].Values[0] != "" {
		t.Fatalf("integration address batch result = %#v", results[1])
	}

	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
	if err := registry.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProviderCrossGenerationPoisoning(t *testing.T) {
	ctx := context.Background()

	t.Run("BatchProvider stale outcomes do not poison new generation", func(t *testing.T) {
		const bus = ":1.42"
		current := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
		var registry *ProviderRegistry
		var once sync.Once
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return []any{""}, nil
				}
				once.Do(func() {
					registry.ApplyNameOwnerChanged(bus, ":1.1", ":1.2")
				})
				switch call.Method {
				case ATSPIComponentGetExtents:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"stale unsupported"}}
				case ATSPITextIface + ".GetText":
					<-ctx.Done()
					return nil, ctx.Err()
				case ATSPIAccessibleGetRole:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner", Body: []any{"stale gone"}}
				default:
					return []any{"ok"}, nil
				}
			},
		}
		registry = newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.now = func() time.Time { return current }
		if _, changed := registry.ApplyNameOwnerChanged(bus, "", ":1.1"); !changed {
			t.Fatal("initial owner setup did not register change")
		}
		results, generation, err := registry.BatchProvider(ctx, bus, []DBusCall{
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIComponentGetExtents},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPITextIface + ".GetText"},
			{Path: dbus.ObjectPath(ATSPIRootPath), Method: ATSPIAccessibleGetRole},
		}, 3, 25*time.Millisecond)
		if err != nil || generation != 1 || len(results) != 3 {
			t.Fatalf("BatchProvider = %#v gen %d err %v", results, generation, err)
		}
		if !errors.Is(results[0].Err, ErrDBusUnsupported) {
			t.Fatalf("stale unsupported result = %#v", results[0])
		}
		if !results[1].Unanswered || !errors.Is(results[1].Err, ErrDBusUnanswered) {
			t.Fatalf("stale unanswered result = %#v", results[1])
		}
		if !errors.Is(results[2].Err, ErrDBusServiceGone) {
			t.Fatalf("stale service gone result = %#v", results[2])
		}
		info, ok := registry.LookupProvider(bus)
		if !ok || info.Generation != 2 || !info.Alive || info.Owner != ":1.2" {
			t.Fatalf("gen-2 provider poisoned = %#v, %v", info, ok)
		}
		if registry.IsProviderHung(bus, current) {
			t.Fatal("stale gen-1 timeout marked gen-2 hung")
		}
		if got := registry.InterfaceCapability(bus, ATSPIComponentIface); got != InterfaceCapabilityUnknown {
			t.Fatalf("stale gen-1 UnknownMethod poisoned gen-2 capability: %v", got)
		}
	})

	t.Run("ResolveRoute stale discovery timeout does not mark new generation hung", func(t *testing.T) {
		const bus = ":1.42"
		current := time.Date(2026, 12, 28, 13, 5, 0, 0, time.UTC)
		var registry *ProviderRegistry
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				registry.ApplyNameOwnerChanged(bus, ":1.1", ":1.2")
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		registry = newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.now = func() time.Time { return current }
		registry.callTimeout = 20 * time.Millisecond
		registry.ApplyNameOwnerChanged(bus, "", ":1.1")
		if _, err := registry.ResolveRoute(ctx, bus); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("discovery timeout error = %v", err)
		}
		info, ok := registry.LookupProvider(bus)
		if !ok || info.Generation != 2 || !info.Alive || info.Owner != ":1.2" {
			t.Fatalf("gen-2 provider after discovery timeout = %#v, %v", info, ok)
		}
		if registry.IsProviderHung(bus, current) {
			t.Fatal("stale gen-1 discovery timeout marked gen-2 hung")
		}
	})

	t.Run("ResolveRoute stale dial timeout does not mark new generation hung", func(t *testing.T) {
		const bus = ":1.42"
		current := time.Date(2026, 12, 28, 13, 10, 0, 0, time.UTC)
		var registry *ProviderRegistry
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return []any{"unix:path=/tmp/stale-p2p"}, nil
			},
		}
		registry = newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.now = func() time.Time { return current }
		registry.callTimeout = 20 * time.Millisecond
		registry.dialProvider = func(ctx context.Context, address string) (DBusCaller, func() error, error) {
			registry.ApplyNameOwnerChanged(bus, ":1.1", ":1.2")
			<-ctx.Done()
			return nil, nil, ctx.Err()
		}
		registry.ApplyNameOwnerChanged(bus, "", ":1.1")
		if _, err := registry.ResolveRoute(ctx, bus); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("dial timeout error = %v", err)
		}
		info, ok := registry.LookupProvider(bus)
		if !ok || info.Generation != 2 || !info.Alive || info.Owner != ":1.2" {
			t.Fatalf("gen-2 provider after dial timeout = %#v, %v", info, ok)
		}
		if registry.IsProviderHung(bus, current) {
			t.Fatal("stale gen-1 dial timeout marked gen-2 hung")
		}
	})

	t.Run("ResolveRoute stale service gone does not invalidate new generation", func(t *testing.T) {
		const bus = ":1.42"
		var registry *ProviderRegistry
		shared := &providerFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				registry.ApplyNameOwnerChanged(bus, ":1.1", ":1.2")
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown", Body: []any{"stale gone"}}
			},
		}
		registry = newTestProviderRegistry(shared)
		t.Cleanup(func() { _ = registry.Close() })
		registry.ApplyNameOwnerChanged(bus, "", ":1.1")
		if _, err := registry.ResolveRoute(ctx, bus); !errors.Is(err, ErrDBusServiceGone) {
			t.Fatalf("discovery service gone error = %v", err)
		}
		info, ok := registry.LookupProvider(bus)
		if !ok || info.Generation != 2 || !info.Alive || info.Owner != ":1.2" {
			t.Fatalf("gen-2 provider after stale service gone = %#v, %v", info, ok)
		}
	})
}

func TestProviderResolveRouteWaiterRespectsContextCancel(t *testing.T) {
	const bus = ":1.42"
	inDiscover := make(chan struct{})
	releaseDiscover := make(chan struct{})
	var closeOnce sync.Once
	release := func() { closeOnce.Do(func() { close(releaseDiscover) }) }
	t.Cleanup(release)

	shared := &providerFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPIApplicationBusAddress {
				close(inDiscover)
				<-releaseDiscover
				return []any{""}, nil
			}
			return nil, nil
		},
	}
	registry := newTestProviderRegistry(shared)
	t.Cleanup(func() { _ = registry.Close() })

	// First caller blocks inside discoverRoute holding resolveLock.
	leaderDone := make(chan error, 1)
	go func() {
		_, err := registry.ResolveRoute(context.Background(), bus)
		leaderDone <- err
	}()
	<-inDiscover

	// Second caller with cancelable context returns context.Canceled immediately
	// while the leader is still blocked inside discoverRoute.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelDone := make(chan error, 1)
	go func() {
		_, err := registry.ResolveRoute(cancelCtx, bus)
		cancelDone <- err
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-cancelDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled waiter blocked on resolveLock while leader was in discoverRoute")
	}

	// Third caller with short deadline returns context.DeadlineExceeded immediately.
	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancelDeadline()
	_, err := registry.ResolveRoute(deadlineCtx, bus)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline waiter error = %v, want context.DeadlineExceeded", err)
	}

	// Releasing the leader completes cleanly and caches the resolved route.
	release()
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader ResolveRoute error = %v", err)
	}
	route, err := registry.ResolveRoute(context.Background(), bus)
	if err != nil {
		t.Fatalf("post-release ResolveRoute error = %v", err)
	}
	if route.BusName != bus || route.Caller != shared || route.Private {
		t.Fatalf("post-release route = %#v", route)
	}
	if calls := len(shared.snapshot()); calls != 1 {
		t.Fatalf("discovery called %d times, want 1", calls)
	}
}
