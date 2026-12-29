// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	// ATSPICacheWaitBudget bounds one cache preparation attempt.
	ATSPICacheWaitBudget = 100 * time.Millisecond
	// ATSPICacheSliceBudget is the bounded dispatch slice used while preparing
	// cache data.
	ATSPICacheSliceBudget = 5 * time.Millisecond

	// ATSPICacheWaitExpiredMarker is the legacy per-application marker name
	// used by libatspi to avoid charging every later capture for a cache that
	// never arrives.
	ATSPICacheWaitExpiredMarker = "cthulhu-document-cache-wait-expired"

	cacheWaitSleepSlice = time.Millisecond
)

// CacheState is the per-provider cache lifecycle state.
type CacheState uint8

const (
	CacheStateUnknown CacheState = iota
	CacheStatePending
	CacheStateReady
	CacheStateDisabled
	CacheStateUnsupported
	CacheStateExpired
)

func (state CacheState) String() string {
	switch state {
	case CacheStatePending:
		return "pending"
	case CacheStateReady:
		return "ready"
	case CacheStateDisabled:
		return "disabled"
	case CacheStateUnsupported:
		return "unsupported"
	case CacheStateExpired:
		return "expired"
	default:
		return "unknown"
	}
}

// CacheLayout distinguishes the legacy libatspi application layout from the
// AT-SPI 2.62+ layout exposing GetItems request status.
type CacheLayout uint8

const (
	CacheLayoutLegacy CacheLayout = iota
	CacheLayoutGetItemsStatus
)

// CacheWaitState mirrors libatspi's GetItems readiness signals and the
// one-time expiry marker used when a provider never answers.
type CacheWaitState struct {
	Layout           CacheLayout
	GetItemsFinished bool
	GetItemsPending  bool
	WaitExpired      bool
}

// CacheWaitDisabled reports whether ATSPI_NO_CACHE disables cache waiting.
// An unset, empty, or "0" value leaves cache waiting enabled.
func CacheWaitDisabled(lookup func(string) (string, bool)) bool {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	value, ok := lookup("ATSPI_NO_CACHE")
	if !ok {
		return false
	}
	value = strings.TrimSpace(value)
	return value != "" && value != "0"
}

// Awaiting reports whether a capture should wait for cache preparation using
// the supplied environment lookup.
func (state CacheWaitState) Awaiting(lookup func(string) (string, bool)) bool {
	if state.Layout == CacheLayoutGetItemsStatus && state.GetItemsFinished {
		return false
	}
	if CacheWaitDisabled(lookup) {
		return false
	}
	if state.Layout == CacheLayoutGetItemsStatus && state.GetItemsPending {
		return true
	}
	return !state.WaitExpired
}

// Expire marks the bounded wait as spent. Completed modern requests keep their
// completed status.
func (state *CacheWaitState) Expire(lookup func(string) (string, bool)) {
	if state == nil {
		return
	}
	if state.Layout == CacheLayoutGetItemsStatus && state.GetItemsFinished {
		return
	}
	state.WaitExpired = true
}

// CacheItemField identifies which fields of a cache item are explicitly
// present. This lets consumers distinguish a missing field from a cached
// empty string or zero value.
type CacheItemField uint16

const (
	CacheFieldObject CacheItemField = 1 << iota
	CacheFieldApplication
	CacheFieldParent
	CacheFieldIndexInParent
	CacheFieldChildCount
	CacheFieldInterfaces
	CacheFieldName
	CacheFieldRole
	CacheFieldDescription
	CacheFieldStates
)

const CacheFieldsAll = CacheFieldObject |
	CacheFieldApplication |
	CacheFieldParent |
	CacheFieldIndexInParent |
	CacheFieldChildCount |
	CacheFieldInterfaces |
	CacheFieldName |
	CacheFieldRole |
	CacheFieldDescription |
	CacheFieldStates

// CacheFieldsMutable identifies the cache item fields that commonly change
// after initial Cache.GetItems population and should be cleared when an
// invalidation event reports a change without supplying the new value.
const CacheFieldsMutable = CacheFieldParent |
	CacheFieldIndexInParent |
	CacheFieldChildCount |
	CacheFieldName |
	CacheFieldRole |
	CacheFieldDescription |
	CacheFieldStates

// Has reports whether field is explicitly present.
func (fields CacheItemField) Has(field CacheItemField) bool {
	return fields&field != 0
}

// CachedCacheItem is a cache item with explicit field presence flags.
type CachedCacheItem struct {
	Item   CacheItem
	Fields CacheItemField
}

// Has reports whether field is present in the cached item.
func (item CachedCacheItem) Has(field CacheItemField) bool {
	return item.Fields.Has(field)
}

// CachedItemFromCacheItem wraps a decoded cache item, treating every wire
// field as present.
func CachedItemFromCacheItem(item CacheItem) CachedCacheItem {
	return CachedCacheItem{
		Item:   cloneCacheItem(item),
		Fields: CacheFieldsAll,
	}
}

func cloneCacheItem(item CacheItem) CacheItem {
	item.Interfaces = append([]string(nil), item.Interfaces...)
	item.States = append([]uint32(nil), item.States...)
	if item.Children != nil {
		item.Children = append([]DBusObjRef(nil), item.Children...)
	}
	return item
}

// DecodeCachedCacheItem decodes one cache item tuple and marks every tuple
// field present, including empty strings, empty arrays, and zero integers.
func DecodeCachedCacheItem(raw any) (CachedCacheItem, error) {
	item, err := decodeCacheItem(raw)
	if err != nil {
		return CachedCacheItem{}, fmt.Errorf("%w: %w", ErrInvalidCacheItem, err)
	}
	if err := validateCacheItemReference(item); err != nil {
		return CachedCacheItem{}, err
	}
	return CachedItemFromCacheItem(item), nil
}

func validateCacheItemReference(item CacheItem) error {
	object := ATSPIObjectReference{
		BusName: item.Object.BusName,
		Path:    item.Object.Path,
	}
	if !object.Valid() {
		return fmt.Errorf("%w: cache item has invalid object reference (%q, %q)", ErrInvalidCacheItem, item.Object.BusName, item.Object.Path)
	}
	return nil
}

// DecodeGetItemsValue decodes the single return value of Cache.GetItems.
func DecodeGetItemsValue(raw any) ([]CacheItem, error) {
	switch value := raw.(type) {
	case nil:
		return []CacheItem{}, nil
	case []CacheItem:
		items := make([]CacheItem, 0, len(value))
		for _, item := range value {
			if err := validateCacheItemReference(item); err != nil {
				return nil, err
			}
			items = append(items, cloneCacheItem(item))
		}
		return items, nil
	case []any:
		items, err := DecodeCacheItems(value)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if err := validateCacheItemReference(item); err != nil {
				return nil, err
			}
		}
		return items, nil
	case [][]any:
		entries := make([]any, len(value))
		for index := range value {
			entries[index] = value[index]
		}
		items, err := DecodeCacheItems(entries)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if err := validateCacheItemReference(item); err != nil {
				return nil, err
			}
		}
		return items, nil
	default:
		return nil, fmt.Errorf("%w: GetItems result has type %T", ErrInvalidCacheItem, raw)
	}
}

// DecodeGetItemsReply decodes the full GetItems reply body.
func DecodeGetItemsReply(values []any) ([]CacheItem, error) {
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetItems returned %d values, want 1", ErrInvalidCacheItem, len(values))
	}
	return DecodeGetItemsValue(values[0])
}

// ProviderCache owns the cache state, wait status, and decoded cache entries
// for one application/provider generation.
type ProviderCache struct {
	mu         sync.RWMutex
	busName    string
	generation uint64
	state      CacheState
	wait       CacheWaitState
	items      map[ObjectID]CachedCacheItem
	lookupEnv  func(string) (string, bool)
}

// NewProviderCache creates cache state for busName.
func NewProviderCache(busName string) *ProviderCache {
	return NewProviderCacheWithLookup(busName, 1, os.LookupEnv)
}

// NewProviderCacheWithLookup creates cache state with an injectable
// environment lookup and generation. Tests use it to avoid process-wide
// environment mutation.
func NewProviderCacheWithLookup(busName string, generation uint64, lookup func(string) (string, bool)) *ProviderCache {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return &ProviderCache{
		busName:    busName,
		generation: generation,
		items:      make(map[ObjectID]CachedCacheItem),
		lookupEnv:  lookup,
	}
}

func (cache *ProviderCache) BusName() string {
	if cache == nil {
		return ""
	}
	return cache.busName
}

func (cache *ProviderCache) Generation() uint64 {
	if cache == nil {
		return 0
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	return cache.generation
}

func (cache *ProviderCache) State() CacheState {
	if cache == nil {
		return CacheStateUnsupported
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	return cache.state
}

func (cache *ProviderCache) WaitState() CacheWaitState {
	if cache == nil {
		return CacheWaitState{}
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	return cache.wait
}

// Reset invalidates all cached entries and readiness state for a new
// provider generation.
func (cache *ProviderCache) Reset(generation uint64) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.generation = generation
	cache.state = CacheStateUnknown
	cache.wait = CacheWaitState{}
	cache.items = make(map[ObjectID]CachedCacheItem)
}

// SetLayout selects the provider's status layout and clears status fields
// whose meaning differs between layouts.
func (cache *ProviderCache) SetLayout(layout CacheLayout) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.wait.Layout = layout
	if layout != CacheLayoutGetItemsStatus {
		cache.wait.GetItemsFinished = false
		cache.wait.GetItemsPending = false
	}
}

// SetGetItemsPending updates the modern request-in-flight status.
func (cache *ProviderCache) SetGetItemsPending(pending bool) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.wait.GetItemsPending = pending
}

// SetGetItemsFinished updates the modern successful-completion status.
func (cache *ProviderCache) SetGetItemsFinished(finished bool) {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.wait.GetItemsFinished = finished
	if finished {
		cache.wait.GetItemsPending = false
	}
}

// Awaiting reports whether this provider should make a caller wait for cache
// preparation.
func (cache *ProviderCache) Awaiting() bool {
	if cache == nil {
		return false
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	switch cache.state {
	case CacheStateReady, CacheStateDisabled, CacheStateUnsupported:
		return false
	}
	return cache.wait.Awaiting(cache.lookupEnv)
}

// BeginGetItems transitions an eligible provider into the pending state for
// a new GetItems request. It reports false when cache use is disabled or the
// provider is known not to support the cache.
func (cache *ProviderCache) BeginGetItems(layout CacheLayout) bool {
	if cache == nil {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if CacheWaitDisabled(cache.lookupEnv) {
		cache.state = CacheStateDisabled
		return false
	}
	switch cache.state {
	case CacheStatePending, CacheStateReady, CacheStateDisabled, CacheStateUnsupported:
		return false
	}
	cache.wait.Layout = layout
	if layout == CacheLayoutGetItemsStatus {
		cache.wait.GetItemsFinished = false
		cache.wait.GetItemsPending = true
	} else {
		cache.wait.GetItemsPending = false
		cache.wait.GetItemsFinished = false
	}
	cache.state = CacheStatePending
	return true
}

// CompleteGetItems stores a validated item set and marks the cache ready. A
// malformed item rejects the whole set and leaves the existing state intact.
func (cache *ProviderCache) CompleteGetItems(items []CacheItem) error {
	if cache == nil {
		return errors.New("AT-SPI provider cache is nil")
	}
	next := make(map[ObjectID]CachedCacheItem, len(items))
	for index, item := range items {
		if err := validateCacheItemReference(item); err != nil {
			return fmt.Errorf("item %d: %w", index, err)
		}
		id := ObjectID{BusName: item.Object.BusName, Path: string(item.Object.Path)}
		next[id] = CachedItemFromCacheItem(item)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.items = next
	cache.state = CacheStateReady
	cache.wait.GetItemsPending = false
	cache.wait.GetItemsFinished = true
	cache.wait.WaitExpired = false
	return nil
}

// ApplyGetItemsReply decodes and stores a full GetItems reply body.
func (cache *ProviderCache) ApplyGetItemsReply(values []any, callErr error) error {
	if callErr != nil {
		cache.FailGetItems(callErr)
		return callErr
	}
	items, err := DecodeGetItemsReply(values)
	if err != nil {
		cache.FailGetItems(err)
		return err
	}
	return cache.CompleteGetItems(items)
}

// MarkDisabled records that cache waiting is disabled by ATSPI_NO_CACHE.
func (cache *ProviderCache) MarkDisabled() {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.state = CacheStateDisabled
	cache.wait.GetItemsPending = false
}

// FailGetItems applies a failed GetItems outcome. Unsupported or malformed
// cache peers are marked unsupported once; timeouts, unanswered calls, and
// transient service loss use the one-time expired state.
//
// Callers must not pass their own short waiter context error
// (context.Canceled / context.DeadlineExceeded) into FailGetItems; use
// AbandonWait instead so a transient caller cancellation does not mark the
// cache expired for later captures.
func (cache *ProviderCache) FailGetItems(err error) {
	if cache == nil {
		return
	}
	kind := ClassifyDBusError(err)
	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.wait.GetItemsPending = false
	cache.wait.GetItemsFinished = false
	cache.wait.WaitExpired = true
	switch kind {
	case DBusErrorUnsupported, DBusErrorObjectMissing, DBusErrorMalformed:
		cache.state = CacheStateUnsupported
	case DBusErrorServiceGone:
		// Transient lifecycle loss does not mean the provider lacks Cache.
		cache.state = CacheStateExpired
	default:
		cache.state = CacheStateExpired
	}
}

// AbandonWait stops waiting on an in-flight GetItems attempt without marking
// the cache expired. Use this when a caller's own context expires or is
// canceled before the RPC outcome is known. It is a no-op outside
// CacheStatePending.
func (cache *ProviderCache) AbandonWait() {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.state != CacheStatePending {
		return
	}
	cache.state = CacheStateUnknown
	cache.wait.GetItemsPending = false
}

// ResetExpired clears CacheStateExpired back to CacheStateUnknown so a future
// capture can retry GetItems. It leaves ready, pending, disabled, and
// unsupported caches untouched and reports whether the state was reset.
func (cache *ProviderCache) ResetExpired() bool {
	if cache == nil {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.state != CacheStateExpired {
		return false
	}
	cache.state = CacheStateUnknown
	cache.wait.WaitExpired = false
	cache.wait.GetItemsPending = false
	cache.wait.GetItemsFinished = false
	return true
}

// MarkWaitExpired records that the bounded preparation budget was exhausted.
// The marker is applied once and moves an unfinished provider to expired.
func (cache *ProviderCache) MarkWaitExpired() {
	if cache == nil {
		return
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.wait.Layout == CacheLayoutGetItemsStatus && cache.wait.GetItemsFinished {
		return
	}
	cache.wait.Expire(cache.lookupEnv)
	if cache.state == CacheStateUnknown || cache.state == CacheStatePending {
		cache.state = CacheStateExpired
	}
}

// ApplyAddAccessible decodes and stores one Cache.AddAccessible node.
func (cache *ProviderCache) ApplyAddAccessible(raw any) (CachedCacheItem, error) {
	if cache == nil {
		return CachedCacheItem{}, errors.New("AT-SPI provider cache is nil")
	}
	item, err := DecodeCachedCacheItem(raw)
	if err != nil {
		return CachedCacheItem{}, err
	}
	id := ObjectID{BusName: item.Item.Object.BusName, Path: string(item.Item.Object.Path)}
	cache.mu.Lock()
	cache.items[id] = item
	cache.mu.Unlock()
	return item, nil
}

// ApplyAddAccessibleValues decodes an AddAccessible method/signal body.
func (cache *ProviderCache) ApplyAddAccessibleValues(body []any) (CachedCacheItem, error) {
	if len(body) != 1 {
		return CachedCacheItem{}, fmt.Errorf("%w: AddAccessible body has %d fields, want 1", ErrWireMalformed, len(body))
	}
	return cache.ApplyAddAccessible(body[0])
}

// ApplyRemoveAccessible removes one Cache.RemoveAccessible node and reports
// whether it was cached.
func (cache *ProviderCache) ApplyRemoveAccessible(raw any) (ATSPIObjectReference, bool, error) {
	if cache == nil {
		return ATSPIObjectReference{}, false, errors.New("AT-SPI provider cache is nil")
	}
	reference, err := DecodeObjectReference(raw)
	if err != nil {
		return ATSPIObjectReference{}, false, err
	}
	if reference.IsZero() {
		return ATSPIObjectReference{}, false, fmt.Errorf("%w: RemoveAccessible reference is empty", ErrWireMalformed)
	}
	id := reference.ObjectID()
	cache.mu.Lock()
	_, removed := cache.items[id]
	delete(cache.items, id)
	cache.mu.Unlock()
	return reference, removed, nil
}

// ApplyRemoveAccessibleValues decodes a RemoveAccessible method/signal body.
func (cache *ProviderCache) ApplyRemoveAccessibleValues(body []any) (ATSPIObjectReference, bool, error) {
	if len(body) != 1 {
		return ATSPIObjectReference{}, false, fmt.Errorf("%w: RemoveAccessible body has %d fields, want 1", ErrWireMalformed, len(body))
	}
	return cache.ApplyRemoveAccessible(body[0])
}

// ApplyCacheSignal applies one Cache interface signal. Signals for other
// interfaces are ignored and report false.
func (cache *ProviderCache) ApplyCacheSignal(signal *dbus.Signal) (bool, error) {
	if signal == nil {
		return false, fmt.Errorf("%w: nil cache signal", ErrWireMalformed)
	}
	interfaceName, member, ok := splitDBusMember(signal.Name)
	if !ok {
		return false, fmt.Errorf("%w: cache signal name %q is not qualified", ErrWireMalformed, signal.Name)
	}
	if interfaceName != CacheInterface {
		return false, nil
	}
	switch member {
	case "AddAccessible":
		_, err := cache.ApplyAddAccessibleValues(signal.Body)
		return err == nil, err
	case "RemoveAccessible":
		_, _, err := cache.ApplyRemoveAccessibleValues(signal.Body)
		return err == nil, err
	default:
		return false, nil
	}
}

func splitDBusMember(name string) (interfaceName, member string, ok bool) {
	separator := strings.LastIndexByte(name, '.')
	if separator <= 0 || separator == len(name)-1 {
		return "", "", false
	}
	return name[:separator], name[separator+1:], true
}

// CachedItem returns one cached entry by identity.
func (cache *ProviderCache) CachedItem(id ObjectID) (CachedCacheItem, bool) {
	if cache == nil {
		return CachedCacheItem{}, false
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	item, ok := cache.items[id]
	if !ok {
		return CachedCacheItem{}, false
	}
	item.Item = cloneCacheItem(item.Item)
	return item, true
}

// InvalidateObject evicts id from the cache and reports whether it was present.
func (cache *ProviderCache) InvalidateObject(id ObjectID) bool {
	if cache == nil {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	_, removed := cache.items[id]
	delete(cache.items, id)
	return removed
}

// ClearFields clears the field presence flags in mask for id and zeroes the
// corresponding cached values so consumers fall back to live D-Bus queries
// instead of reading stale data. If no fields remain present, id is evicted.
// It reports whether id was present in the cache.
func (cache *ProviderCache) ClearFields(id ObjectID, mask CacheItemField) bool {
	if cache == nil || mask == 0 {
		return false
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	entry, ok := cache.items[id]
	if !ok {
		return false
	}
	entry.Fields &^= mask
	if entry.Fields == 0 {
		delete(cache.items, id)
		return true
	}
	if mask.Has(CacheFieldObject) {
		entry.Item.Object = DBusObjRef{}
	}
	if mask.Has(CacheFieldApplication) {
		entry.Item.Application = DBusObjRef{}
	}
	if mask.Has(CacheFieldParent) {
		entry.Item.Parent = DBusObjRef{}
	}
	if mask.Has(CacheFieldIndexInParent) {
		entry.Item.IndexInParent = 0
	}
	if mask.Has(CacheFieldChildCount) {
		entry.Item.ChildCount = 0
		entry.Item.Children = nil
	}
	if mask.Has(CacheFieldInterfaces) {
		entry.Item.Interfaces = nil
	}
	if mask.Has(CacheFieldName) {
		entry.Item.Name = ""
	}
	if mask.Has(CacheFieldRole) {
		entry.Item.Role = 0
	}
	if mask.Has(CacheFieldDescription) {
		entry.Item.Description = ""
	}
	if mask.Has(CacheFieldStates) {
		entry.Item.States = nil
	}
	cache.items[id] = entry
	return true
}

// Items returns a stable copy of all cached entries.
func (cache *ProviderCache) Items() []CachedCacheItem {
	if cache == nil {
		return []CachedCacheItem{}
	}
	cache.mu.RLock()
	defer cache.mu.RUnlock()
	items := make([]CachedCacheItem, 0, len(cache.items))
	for _, item := range cache.items {
		item.Item = cloneCacheItem(item.Item)
		items = append(items, item)
	}
	return items
}

// CacheBarrier queues cache mutations so the capture owner can explicitly
// flush them before reading cache state. This replaces implicit event-loop
// dispatch side effects.
type CacheBarrier struct {
	mu      sync.Mutex
	pending []cacheBarrierUpdate
}

type cacheBarrierUpdate struct {
	member string
	body   []any
}

// Enqueue records a Cache.AddAccessible or Cache.RemoveAccessible update.
func (barrier *CacheBarrier) Enqueue(member string, body []any) error {
	if member != "AddAccessible" && member != "RemoveAccessible" {
		return fmt.Errorf("%w: unsupported cache barrier member %q", ErrWireMalformed, member)
	}
	copied := append([]any(nil), body...)
	barrier.mu.Lock()
	barrier.pending = append(barrier.pending, cacheBarrierUpdate{member: member, body: copied})
	barrier.mu.Unlock()
	return nil
}

// Pending reports how many updates have not been flushed.
func (barrier *CacheBarrier) Pending() int {
	barrier.mu.Lock()
	defer barrier.mu.Unlock()
	return len(barrier.pending)
}

// Flush applies all queued updates to cache in order. Malformed updates
// (ErrWireMalformed or ErrInvalidCacheItem) are dropped so subsequent valid
// updates continue to drain, and their errors are returned joined. Any other
// error stops flushing and leaves that update and following updates queued.
func (barrier *CacheBarrier) Flush(cache *ProviderCache) (int, error) {
	if cache == nil {
		return 0, errors.New("AT-SPI provider cache is nil")
	}
	barrier.mu.Lock()
	defer barrier.mu.Unlock()
	applied := 0
	var errs []error
	for len(barrier.pending) > 0 {
		update := barrier.pending[0]
		var err error
		switch update.member {
		case "AddAccessible":
			_, err = cache.ApplyAddAccessibleValues(update.body)
		case "RemoveAccessible":
			_, _, err = cache.ApplyRemoveAccessibleValues(update.body)
		}
		if err != nil {
			errs = append(errs, err)
			if errors.Is(err, ErrWireMalformed) || errors.Is(err, ErrInvalidCacheItem) {
				barrier.pending[0] = cacheBarrierUpdate{}
				barrier.pending = barrier.pending[1:]
				continue
			}
			return applied, errors.Join(errs...)
		}
		barrier.pending[0] = cacheBarrierUpdate{}
		barrier.pending = barrier.pending[1:]
		applied++
	}
	barrier.pending = nil
	return applied, errors.Join(errs...)
}

// CachePrepareOps supplies the transport operations used by
// PrepareProviderCache. Dispatch functions run in bounded slices and report
// whether their connection has no remaining queued messages.
type CachePrepareOps struct {
	Awaiting         func() bool
	DispatchShared   func(ctx context.Context, slice time.Duration) (complete bool, err error)
	DispatchProvider func(ctx context.Context, slice time.Duration) (complete bool, err error)
	ForceRoleQuery   func(ctx context.Context) error
	Budget           time.Duration
	Slice            time.Duration
}

// CachePrepareResult reports the outcome of one bounded preparation attempt.
type CachePrepareResult struct {
	Ready           bool
	Expired         bool
	FlushedMetadata bool
}

// PrepareProviderCache performs the bounded AT-SPI cache preparation loop:
// dispatch shared and provider events in short cancellable slices until the
// cache is ready or the budget expires, then force a fresh metadata query so
// deferred provider events are consumed before callers copy cache state.
func PrepareProviderCache(ctx context.Context, cache *ProviderCache, ops CachePrepareOps) (CachePrepareResult, error) {
	if cache == nil {
		return CachePrepareResult{}, errors.New("AT-SPI provider cache is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ops.Budget <= 0 {
		ops.Budget = ATSPICacheWaitBudget
	}
	if ops.Slice <= 0 {
		ops.Slice = ATSPICacheSliceBudget
	}
	if ops.Awaiting == nil {
		ops.Awaiting = cache.Awaiting
	}
	if err := ctx.Err(); err != nil {
		return CachePrepareResult{}, err
	}
	deadline := time.Now().Add(ops.Budget)
	result := CachePrepareResult{}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		slice := ops.Slice
		remaining := time.Until(deadline)
		if remaining < slice {
			slice = remaining
		}
		if slice < 0 {
			slice = 0
		}

		sharedComplete := true
		providerComplete := true
		dispatched := false
		if ops.DispatchShared != nil {
			complete, err := runCacheDispatchSlice(ctx, ops.DispatchShared, slice)
			if err != nil {
				return result, err
			}
			sharedComplete = complete
			dispatched = true
		}
		if ops.DispatchProvider != nil {
			complete, err := runCacheDispatchSlice(ctx, ops.DispatchProvider, slice)
			if err != nil {
				return result, err
			}
			providerComplete = complete
			dispatched = true
		}

		if !ops.Awaiting() && sharedComplete && providerComplete {
			result.Ready = true
			break
		}
		if !time.Now().Before(deadline) {
			result.Expired = true
			cache.MarkWaitExpired()
			break
		}
		if ops.Awaiting() && sharedComplete && providerComplete && dispatched {
			sleep := cacheWaitSleepSlice
			if left := time.Until(deadline); left < sleep {
				sleep = left
			}
			if sleep > 0 {
				timer := time.NewTimer(sleep)
				select {
				case <-ctx.Done():
					timer.Stop()
					return result, ctx.Err()
				case <-timer.C:
				}
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if ops.ForceRoleQuery != nil {
		if err := ops.ForceRoleQuery(ctx); err != nil {
			return result, err
		}
		result.FlushedMetadata = true
	}
	return result, nil
}

func runCacheDispatchSlice(ctx context.Context, dispatch func(context.Context, time.Duration) (bool, error), slice time.Duration) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	sliceCtx, cancel := context.WithTimeout(ctx, slice)
	defer cancel()
	complete, err := dispatch(sliceCtx, slice)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return false, ctxErr
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return complete, nil
		}
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return complete, nil
}
