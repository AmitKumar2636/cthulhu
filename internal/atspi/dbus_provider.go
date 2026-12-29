// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// InterfaceCapability is the cached capability state of one AT-SPI
// interface on one provider generation.
type InterfaceCapability uint8

const (
	InterfaceCapabilityUnknown InterfaceCapability = iota
	InterfaceCapabilitySupported
	InterfaceCapabilityUnsupported
)

func (capability InterfaceCapability) String() string {
	switch capability {
	case InterfaceCapabilitySupported:
		return "supported"
	case InterfaceCapabilityUnsupported:
		return "unsupported"
	default:
		return "unknown"
	}
}

// ProviderInfo is an immutable snapshot of one provider's ownership and
// routing state.
type ProviderInfo struct {
	BusName        string
	Owner          string
	OwnerKnown     bool
	Generation     uint64
	Alive          bool
	Private        bool
	PrivateAddress string
	RouteResolved  bool
	Cache          CacheState
}

// ProviderRoute describes the connection route currently authoritative for a
// provider generation.
type ProviderRoute struct {
	BusName        string
	Generation     uint64
	Caller         DBusCaller
	Private        bool
	PrivateAddress string
}

// providerDialFunc dials a provider's private bus. ctx bounds only the dial
// and handshake; canceling ctx after a successful return must not close the
// returned caller.
type providerDialFunc func(ctx context.Context, address string) (DBusCaller, func() error, error)

type providerRecord struct {
	busName string

	generation uint64
	owner      string
	ownerKnown bool
	alive      bool

	privateAddress   string
	private          bool
	routeCaller      DBusCaller
	closeRoute       func() error
	routeResolvedFor uint64
	resolveLock      chan struct{}

	capabilities    map[string]InterfaceCapability
	interfacesKnown bool
	interfaces      map[string]struct{}

	cache *ProviderCache
}

// ProviderRegistry tracks providers by bus name, their generations and
// private/shared connection routes, capabilities, cache state, and hung
// cooldowns.
type ProviderRegistry struct {
	mu           sync.Mutex
	shared       DBusCaller
	providers    map[string]*providerRecord
	hung         map[string]time.Time
	dialProvider providerDialFunc
	callTimeout  time.Duration
	now          func() time.Time
	lookupEnv    func(string) (string, bool)
	closed       bool
}

func (registry *ProviderRegistry) sharedCaller() DBusCaller {
	if registry == nil {
		return nil
	}
	registry.mu.Lock()
	shared := registry.shared
	registry.mu.Unlock()
	return shared
}

// NewProviderRegistry creates a provider registry that falls back to shared
// for providers without a private application bus.
func NewProviderRegistry(shared DBusCaller) *ProviderRegistry {
	return &ProviderRegistry{
		shared:       shared,
		providers:    make(map[string]*providerRecord),
		hung:         make(map[string]time.Time),
		dialProvider: dialProviderP2P,
		callTimeout:  DefaultDBusCallTimeout,
		now:          time.Now,
		lookupEnv:    os.LookupEnv,
	}
}

func dialProviderP2P(ctx context.Context, address string) (DBusCaller, func() error, error) {
	conn, err := DialP2P(ctx, address)
	if err != nil {
		return nil, nil, err
	}
	return GodbusCaller{Conn: conn}, conn.Close, nil
}

func (registry *ProviderRegistry) nowTime() time.Time {
	if registry != nil && registry.now != nil {
		return registry.now()
	}
	return time.Now()
}

func (registry *ProviderRegistry) timeoutValue() time.Duration {
	if registry != nil && registry.callTimeout > 0 {
		return registry.callTimeout
	}
	return DefaultDBusCallTimeout
}

func newProviderRecord(busName string, generation uint64) *providerRecord {
	return &providerRecord{
		busName:      busName,
		generation:   generation,
		alive:        true,
		resolveLock:  make(chan struct{}, 1),
		capabilities: make(map[string]InterfaceCapability),
		interfaces:   make(map[string]struct{}),
	}
}

func (record *providerRecord) info() ProviderInfo {
	info := ProviderInfo{
		BusName:        record.busName,
		Owner:          record.owner,
		OwnerKnown:     record.ownerKnown,
		Generation:     record.generation,
		Alive:          record.alive,
		Private:        record.private,
		PrivateAddress: record.privateAddress,
		RouteResolved:  record.routeResolvedFor == record.generation && record.routeCaller != nil,
	}
	if record.cache != nil {
		info.Cache = record.cache.State()
	}
	return info
}

func (record *providerRecord) snapshotRoute() ProviderRoute {
	return ProviderRoute{
		BusName:        record.busName,
		Generation:     record.generation,
		Caller:         record.routeCaller,
		Private:        record.private,
		PrivateAddress: record.privateAddress,
	}
}

func (registry *ProviderRegistry) ensureRecordLocked(busName string) *providerRecord {
	record := registry.providers[busName]
	if record == nil {
		record = newProviderRecord(busName, 1)
		registry.providers[busName] = record
	} else if record.resolveLock == nil {
		record.resolveLock = make(chan struct{}, 1)
	}
	return record
}

// EnsureProvider creates provider state for busName if needed and returns a
// snapshot.
func (registry *ProviderRegistry) EnsureProvider(busName string) (ProviderInfo, error) {
	if registry == nil {
		return ProviderInfo{}, errors.New("AT-SPI provider registry is nil")
	}
	if !validBusName(busName) {
		return ProviderInfo{}, fmt.Errorf("invalid AT-SPI provider bus name %q", busName)
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.closed {
		return ProviderInfo{}, errors.New("AT-SPI provider registry is closed")
	}
	record := registry.ensureRecordLocked(busName)
	return record.info(), nil
}

// LookupProvider returns an immutable provider snapshot when busName is
// already known.
func (registry *ProviderRegistry) LookupProvider(busName string) (ProviderInfo, bool) {
	if registry == nil {
		return ProviderInfo{}, false
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	record := registry.providers[busName]
	if record == nil {
		return ProviderInfo{}, false
	}
	return record.info(), true
}

// Providers returns snapshots of all known providers sorted by bus name.
func (registry *ProviderRegistry) Providers() []ProviderInfo {
	if registry == nil {
		return []ProviderInfo{}
	}
	registry.mu.Lock()
	infos := make([]ProviderInfo, 0, len(registry.providers))
	for _, record := range registry.providers {
		infos = append(infos, record.info())
	}
	registry.mu.Unlock()
	sort.Slice(infos, func(left, right int) bool {
		return infos[left].BusName < infos[right].BusName
	})
	return infos
}

// Generation returns the current provider generation.
func (registry *ProviderRegistry) Generation(busName string) (uint64, bool) {
	info, ok := registry.LookupProvider(busName)
	return info.Generation, ok
}

// ApplyNameOwnerChanged updates provider ownership and bumps the generation
// on an ownership change, invalidating routes, capabilities, cache, and hung
// cooldown state for the old owner.
func (registry *ProviderRegistry) ApplyNameOwnerChanged(name, oldOwner, newOwner string) (ProviderInfo, bool) {
	if registry == nil || name == "" {
		return ProviderInfo{}, false
	}
	registry.mu.Lock()
	if registry.closed {
		registry.mu.Unlock()
		return ProviderInfo{}, false
	}
	record, existed := registry.providers[name]
	if !existed {
		record = newProviderRecord(name, 1)
		registry.providers[name] = record
	} else if record.ownerKnown && record.owner == newOwner {
		info := record.info()
		registry.mu.Unlock()
		return info, false
	} else {
		record.generation++
	}

	var closeRoute func() error
	if existed {
		closeRoute = record.closeRoute
		record.closeRoute = nil
		record.routeCaller = nil
		record.private = false
		record.privateAddress = ""
		record.routeResolvedFor = 0
		record.capabilities = make(map[string]InterfaceCapability)
		record.interfacesKnown = false
		record.interfaces = make(map[string]struct{})
		delete(registry.hung, name)
		if record.cache != nil {
			record.cache.Reset(record.generation)
		}
	}
	record.owner = newOwner
	record.ownerKnown = true
	record.alive = newOwner != ""
	_ = oldOwner
	info := record.info()
	registry.mu.Unlock()

	if closeRoute != nil {
		_ = closeRoute()
	}
	return info, true
}

// DecodeNameOwnerChanged decodes the org.freedesktop.DBus NameOwnerChanged
// signal body.
func DecodeNameOwnerChanged(body []any) (name, oldOwner, newOwner string, err error) {
	if len(body) != 3 {
		return "", "", "", fmt.Errorf("%w: NameOwnerChanged has %d fields, want 3", ErrWireMalformed, len(body))
	}
	name, ok := body[0].(string)
	if !ok {
		return "", "", "", fmt.Errorf("%w: NameOwnerChanged name has type %T", ErrWireMalformed, body[0])
	}
	oldOwner, ok = body[1].(string)
	if !ok {
		return "", "", "", fmt.Errorf("%w: NameOwnerChanged old owner has type %T", ErrWireMalformed, body[1])
	}
	newOwner, ok = body[2].(string)
	if !ok {
		return "", "", "", fmt.Errorf("%w: NameOwnerChanged new owner has type %T", ErrWireMalformed, body[2])
	}
	return name, oldOwner, newOwner, nil
}

// HandleDBusSignal applies a NameOwnerChanged signal. Unrelated signals are
// ignored. The bool reports whether provider state changed.
func (registry *ProviderRegistry) HandleDBusSignal(signal *dbus.Signal) (ProviderInfo, bool, error) {
	if signal == nil {
		return ProviderInfo{}, false, fmt.Errorf("%w: nil D-Bus signal", ErrWireMalformed)
	}
	interfaceName, member, ok := splitDBusMember(signal.Name)
	if !ok {
		return ProviderInfo{}, false, fmt.Errorf("%w: D-Bus signal name %q is not qualified", ErrWireMalformed, signal.Name)
	}
	if interfaceName != DBusDaemonInterface || member != "NameOwnerChanged" {
		return ProviderInfo{}, false, nil
	}
	name, oldOwner, newOwner, err := DecodeNameOwnerChanged(signal.Body)
	if err != nil {
		return ProviderInfo{}, false, err
	}
	info, changed := registry.ApplyNameOwnerChanged(name, oldOwner, newOwner)
	return info, changed, nil
}

func (registry *ProviderRegistry) invalidateRecordLocked(record *providerRecord) func() error {
	record.generation++
	record.alive = false
	closeRoute := record.closeRoute
	record.closeRoute = nil
	record.routeCaller = nil
	record.private = false
	record.privateAddress = ""
	record.routeResolvedFor = 0
	record.capabilities = make(map[string]InterfaceCapability)
	record.interfacesKnown = false
	record.interfaces = make(map[string]struct{})
	delete(registry.hung, record.busName)
	if record.cache != nil {
		record.cache.Reset(record.generation)
	}
	return closeRoute
}

// InvalidateProvider marks a provider unavailable, bumps its generation, and
// releases its private transport and cached state.
func (registry *ProviderRegistry) InvalidateProvider(busName string) ProviderInfo {
	if registry == nil || !validBusName(busName) {
		return ProviderInfo{}
	}
	registry.mu.Lock()
	if registry.closed {
		info := ProviderInfo{BusName: busName}
		if record := registry.providers[busName]; record != nil {
			info = record.info()
		}
		registry.mu.Unlock()
		return info
	}
	record := registry.ensureRecordLocked(busName)
	closeRoute := registry.invalidateRecordLocked(record)
	info := record.info()
	registry.mu.Unlock()
	if closeRoute != nil {
		_ = closeRoute()
	}
	return info
}

// invalidateProviderIfGeneration invalidates a provider only if generation is
// still current. Async D-Bus outcomes are discarded after an ownership change
// instead of poisoning the restarted provider generation.
func (registry *ProviderRegistry) invalidateProviderIfGeneration(busName string, generation uint64) (ProviderInfo, bool) {
	if registry == nil || !validBusName(busName) || generation == 0 {
		return ProviderInfo{}, false
	}
	registry.mu.Lock()
	if registry.closed {
		info := ProviderInfo{BusName: busName}
		if record := registry.providers[busName]; record != nil {
			info = record.info()
		}
		registry.mu.Unlock()
		return info, false
	}
	record := registry.providers[busName]
	if record == nil || record.generation != generation {
		info := ProviderInfo{}
		if record != nil {
			info = record.info()
		}
		registry.mu.Unlock()
		return info, false
	}
	closeRoute := registry.invalidateRecordLocked(record)
	info := record.info()
	registry.mu.Unlock()
	if closeRoute != nil {
		_ = closeRoute()
	}
	return info, true
}

// ResolveRoute discovers a provider's private bus address through
// GetApplicationBusAddress, opens it with DialP2P, and falls back to the
// shared accessibility bus when no private address is available.
func (registry *ProviderRegistry) ResolveRoute(ctx context.Context, busName string) (ProviderRoute, error) {
	if registry == nil {
		return ProviderRoute{}, errors.New("AT-SPI provider registry is nil")
	}
	if !validBusName(busName) {
		return ProviderRoute{}, fmt.Errorf("invalid AT-SPI provider bus name %q", busName)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	registry.mu.Lock()
	if registry.closed {
		registry.mu.Unlock()
		return ProviderRoute{}, errors.New("AT-SPI provider registry is closed")
	}
	record := registry.ensureRecordLocked(busName)
	resolveLock := record.resolveLock
	registry.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return ProviderRoute{}, err
	}
	select {
	case resolveLock <- struct{}{}:
	case <-ctx.Done():
		return ProviderRoute{}, ctx.Err()
	}
	defer func() { <-resolveLock }()

	for {
		if err := ctx.Err(); err != nil {
			return ProviderRoute{}, err
		}
		registry.mu.Lock()
		if registry.closed {
			registry.mu.Unlock()
			return ProviderRoute{}, errors.New("AT-SPI provider registry is closed")
		}
		if record.routeResolvedFor == record.generation && record.routeCaller != nil {
			route := record.snapshotRoute()
			registry.mu.Unlock()
			return route, nil
		}
		generation := record.generation
		shared := registry.shared
		timeout := registry.timeoutValue()
		dialer := registry.dialProvider
		registry.mu.Unlock()

		route, closeRoute, err := registry.discoverRoute(ctx, busName, generation, shared, timeout, dialer)
		if err != nil {
			return ProviderRoute{}, err
		}

		registry.mu.Lock()
		if registry.closed {
			registry.mu.Unlock()
			if closeRoute != nil {
				_ = closeRoute()
			}
			return ProviderRoute{}, errors.New("AT-SPI provider registry is closed")
		}
		if record.generation != generation {
			registry.mu.Unlock()
			if closeRoute != nil {
				_ = closeRoute()
			}
			continue
		}
		record.routeCaller = route.Caller
		record.private = route.Private
		record.privateAddress = route.PrivateAddress
		record.routeResolvedFor = generation
		record.closeRoute = closeRoute
		route = record.snapshotRoute()
		registry.mu.Unlock()
		return route, nil
	}
}

func (registry *ProviderRegistry) discoverRoute(ctx context.Context, busName string, generation uint64, shared DBusCaller, timeout time.Duration, dialer providerDialFunc) (ProviderRoute, func() error, error) {
	if shared == nil {
		return ProviderRoute{}, nil, errors.New("AT-SPI shared D-Bus caller is nil")
	}
	fallback := ProviderRoute{
		BusName:    busName,
		Generation: generation,
		Caller:     shared,
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	values, err := shared.Call(callCtx, DBusCall{
		BusName: busName,
		Path:    dbus.ObjectPath(ATSPIRootPath),
		Method:  ATSPIApplicationBusAddress,
	})
	callErr := callCtx.Err()
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return ProviderRoute{}, nil, ctx.Err()
		}
		kind := ClassifyDBusError(err)
		if callErr != nil && kind == DBusErrorOther {
			kind = DBusErrorUnanswered
		}
		switch kind {
		case DBusErrorUnsupported, DBusErrorObjectMissing:
			// Providers without private-bus support or a root object stay on the shared bus.
			return fallback, nil, nil
		case DBusErrorMalformed:
			return ProviderRoute{}, nil, WrapDBusError(err)
		case DBusErrorServiceGone:
			registry.invalidateProviderIfGeneration(busName, generation)
			return ProviderRoute{}, nil, WrapDBusError(err)
		case DBusErrorUnanswered:
			registry.markProviderHungIfGeneration(busName, generation, registry.nowTime())
			if callErr != nil && !errors.Is(err, context.DeadlineExceeded) {
				err = errors.Join(err, callErr)
			}
			return ProviderRoute{}, nil, WrapDBusError(err)
		default:
			return ProviderRoute{}, nil, WrapDBusError(err)
		}
	}
	if len(values) != 1 {
		return ProviderRoute{}, nil, fmt.Errorf("%w: GetApplicationBusAddress returned %d values, want 1", ErrWireMalformed, len(values))
	}
	address, ok := values[0].(string)
	if !ok {
		return ProviderRoute{}, nil, fmt.Errorf("%w: GetApplicationBusAddress returned type %T, want string", ErrWireMalformed, values[0])
	}
	address = strings.TrimSpace(address)
	if address == "" {
		return fallback, nil, nil
	}
	if dialer == nil {
		return fallback, nil, nil
	}
	dialCtx, cancelDial := context.WithTimeout(ctx, timeout)
	caller, closeFn, dialErr := dialer(dialCtx, address)
	dialCtxErr := dialCtx.Err()
	cancelDial()
	if dialErr != nil {
		if ctx.Err() != nil {
			return ProviderRoute{}, nil, ctx.Err()
		}
		if dialCtxErr != nil && errors.Is(dialCtxErr, context.DeadlineExceeded) {
			registry.markProviderHungIfGeneration(busName, generation, registry.nowTime())
			return ProviderRoute{}, nil, WrapDBusError(dialErr)
		}
		return fallback, nil, nil
	}
	if caller == nil {
		if closeFn != nil {
			_ = closeFn()
		}
		return fallback, nil, nil
	}
	return ProviderRoute{
		BusName:        busName,
		Generation:     generation,
		Caller:         caller,
		Private:        true,
		PrivateAddress: address,
	}, closeFn, nil
}

// Cache returns the provider's cache state machine, creating it if needed.
func (registry *ProviderRegistry) Cache(busName string) *ProviderCache {
	if registry == nil || busName == "" {
		return nil
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.closed {
		return nil
	}
	record := registry.ensureRecordLocked(busName)
	if record.cache == nil {
		lookup := registry.lookupEnv
		if lookup == nil {
			lookup = os.LookupEnv
		}
		record.cache = NewProviderCacheWithLookup(busName, record.generation, lookup)
	}
	return record.cache
}

// InterfaceCapability returns the cached capability state for interfaceName
// on the provider's current generation.
func (registry *ProviderRegistry) InterfaceCapability(busName, interfaceName string) InterfaceCapability {
	if registry == nil || busName == "" || interfaceName == "" {
		return InterfaceCapabilityUnknown
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	record := registry.providers[busName]
	if record == nil {
		return InterfaceCapabilityUnknown
	}
	if capability, ok := record.capabilities[interfaceName]; ok {
		return capability
	}
	if record.interfacesKnown {
		if _, ok := record.interfaces[interfaceName]; ok {
			return InterfaceCapabilitySupported
		}
		return InterfaceCapabilityUnsupported
	}
	return InterfaceCapabilityUnknown
}

// SetInterfaceCapability caches one interface capability for the provider's
// current generation.
func (registry *ProviderRegistry) SetInterfaceCapability(busName, interfaceName string, capability InterfaceCapability) {
	if registry == nil || busName == "" || interfaceName == "" {
		return
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	record := registry.ensureRecordLocked(busName)
	record.capabilities[interfaceName] = capability
}

// setInterfaceCapabilityIfGeneration caches one interface capability only if
// generation is still current, preventing stale async results from poisoning
// a restarted provider generation.
func (registry *ProviderRegistry) setInterfaceCapabilityIfGeneration(busName string, generation uint64, interfaceName string, capability InterfaceCapability) bool {
	if registry == nil || busName == "" || interfaceName == "" || generation == 0 {
		return false
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.closed {
		return false
	}
	record := registry.providers[busName]
	if record == nil || record.generation != generation {
		return false
	}
	record.capabilities[interfaceName] = capability
	return true
}

// LearnInterfaces records the authoritative GetInterfaces list for the
// provider's current generation.
func (registry *ProviderRegistry) LearnInterfaces(busName string, interfaces []string) {
	if registry == nil || busName == "" {
		return
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	record := registry.ensureRecordLocked(busName)
	record.interfacesKnown = true
	record.interfaces = make(map[string]struct{}, len(interfaces))
	record.capabilities = make(map[string]InterfaceCapability)
	for _, interfaceName := range interfaces {
		interfaceName = strings.TrimSpace(interfaceName)
		if interfaceName == "" {
			continue
		}
		record.interfaces[interfaceName] = struct{}{}
	}
}

func interfaceNameFromMethod(method string) string {
	separator := strings.LastIndexByte(method, '.')
	if separator <= 0 {
		return ""
	}
	return method[:separator]
}

func unsupportedInterfaceForCall(call DBusCall) string {
	interfaceName := interfaceNameFromMethod(call.Method)
	if interfaceName == dbusPropertiesIface {
		if len(call.Args) == 0 {
			return ""
		}
		target, ok := call.Args[0].(string)
		if !ok {
			return ""
		}
		return strings.TrimSpace(target)
	}
	return interfaceName
}

// MarkProviderHung records a provider timeout for the standard cooldown.
func (registry *ProviderRegistry) MarkProviderHung(busName string, at time.Time) {
	if registry == nil || busName == "" {
		return
	}
	if at.IsZero() {
		at = registry.nowTime()
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	registry.markProviderHungLocked(busName, at)
}

// markProviderHungIfGeneration records a provider timeout only if generation
// is still current, preventing stale async timeouts from poisoning a restarted
// provider generation.
func (registry *ProviderRegistry) markProviderHungIfGeneration(busName string, generation uint64, at time.Time) bool {
	if registry == nil || busName == "" || generation == 0 {
		return false
	}
	if at.IsZero() {
		at = registry.nowTime()
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	if registry.closed {
		return false
	}
	record := registry.providers[busName]
	if record == nil || record.generation != generation {
		return false
	}
	registry.markProviderHungLocked(busName, at)
	return true
}

func (registry *ProviderRegistry) markProviderHungLocked(busName string, at time.Time) {
	if registry.hung == nil {
		registry.hung = make(map[string]time.Time)
	}
	for bus, since := range registry.hung {
		if at.Sub(since) > providerHungCooldown {
			delete(registry.hung, bus)
		}
	}
	registry.hung[busName] = at
}

// IsProviderHung reports whether the provider is inside its hung cooldown.
func (registry *ProviderRegistry) IsProviderHung(busName string, at time.Time) bool {
	if registry == nil || busName == "" {
		return false
	}
	if at.IsZero() {
		at = registry.nowTime()
	}
	registry.mu.Lock()
	defer registry.mu.Unlock()
	since, ok := registry.hung[busName]
	if !ok {
		return false
	}
	if at.Sub(since) > providerHungCooldown {
		delete(registry.hung, busName)
		return false
	}
	return true
}

// BatchProvider invokes calls over the provider's resolved route with bounded
// concurrency and per-call timeouts using BatchCall. It returns the provider
// generation used for the route.
func (registry *ProviderRegistry) BatchProvider(ctx context.Context, busName string, calls []DBusCall, inFlight int, timeout time.Duration) ([]DBusBatchResult, uint64, error) {
	if registry == nil {
		return nil, 0, errors.New("AT-SPI provider registry is nil")
	}
	if !validBusName(busName) {
		return nil, 0, fmt.Errorf("invalid AT-SPI provider bus name %q", busName)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	generation, _ := registry.Generation(busName)
	if generation == 0 {
		info, err := registry.EnsureProvider(busName)
		if err != nil {
			return nil, 0, err
		}
		generation = info.Generation
	}
	if registry.IsProviderHung(busName, registry.nowTime()) {
		return nil, generation, fmt.Errorf("%w: bus %q", ErrProviderHung, busName)
	}
	if len(calls) == 0 {
		return []DBusBatchResult{}, generation, nil
	}
	route, err := registry.ResolveRoute(ctx, busName)
	if err != nil {
		return nil, generation, err
	}
	generation = route.Generation
	routed := make([]DBusCall, len(calls))
	for index, call := range calls {
		routed[index] = call
		if routed[index].BusName == "" {
			routed[index].BusName = busName
		}
	}
	results := BatchCall(ctx, route.Caller, routed, inFlight, timeout)
	now := registry.nowTime()
	serviceGone := false
	for index := range results {
		if results[index].Unanswered {
			registry.markProviderHungIfGeneration(busName, generation, now)
			continue
		}
		if results[index].Err == nil {
			continue
		}
		results[index].Err = WrapDBusError(results[index].Err)
		kind := ClassifyDBusError(results[index].Err)
		switch kind {
		case DBusErrorUnsupported:
			if interfaceName := unsupportedInterfaceForCall(routed[index]); interfaceName != "" {
				registry.setInterfaceCapabilityIfGeneration(busName, generation, interfaceName, InterfaceCapabilityUnsupported)
			}
		case DBusErrorUnanswered:
			registry.markProviderHungIfGeneration(busName, generation, now)
		case DBusErrorServiceGone:
			serviceGone = true
		}
	}
	if serviceGone {
		registry.invalidateProviderIfGeneration(busName, generation)
	}
	return results, generation, nil
}

// CallProvider invokes one bounded provider call over its resolved route.
func (registry *ProviderRegistry) CallProvider(ctx context.Context, busName string, call DBusCall, timeout time.Duration) ([]any, uint64, error) {
	results, generation, err := registry.BatchProvider(ctx, busName, []DBusCall{call}, 1, timeout)
	if err != nil {
		return nil, generation, err
	}
	if len(results) != 1 {
		return nil, generation, fmt.Errorf("AT-SPI provider call returned %d results, want 1", len(results))
	}
	if results[0].Err != nil {
		return nil, generation, results[0].Err
	}
	return results[0].Values, generation, nil
}

// Close releases all private provider transports. It is idempotent.
func (registry *ProviderRegistry) Close() error {
	if registry == nil {
		return nil
	}
	registry.mu.Lock()
	if registry.closed {
		registry.mu.Unlock()
		return nil
	}
	registry.closed = true
	var closers []func() error
	for _, record := range registry.providers {
		if record.closeRoute != nil {
			closers = append(closers, record.closeRoute)
			record.closeRoute = nil
		}
		record.routeCaller = nil
		record.private = false
		record.privateAddress = ""
		record.routeResolvedFor = 0
	}
	registry.mu.Unlock()
	var errs []error
	for _, closeFn := range closers {
		if err := closeFn(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
