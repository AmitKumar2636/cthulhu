// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func cacheLookup(values map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
}

func TestCacheStateMachine(t *testing.T) {
	lookup := cacheLookup(map[string]string{})
	cache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	if cache.BusName() != ":1.42" || cache.Generation() != 1 {
		t.Fatalf("cache identity = %q/%d", cache.BusName(), cache.Generation())
	}
	if cache.State() != CacheStateUnknown || !cache.Awaiting() {
		t.Fatalf("initial cache = %v awaiting %v", cache.State(), cache.Awaiting())
	}
	if cache.WaitState().Layout != CacheLayoutLegacy {
		t.Fatalf("initial layout = %v, want legacy", cache.WaitState().Layout)
	}
	if !cache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("BeginGetItems returned false")
	}
	if cache.State() != CacheStatePending || !cache.Awaiting() {
		t.Fatalf("pending cache = %v awaiting %v", cache.State(), cache.Awaiting())
	}
	if cache.BeginGetItems(CacheLayoutGetItemsStatus) {
		t.Fatal("BeginGetItems succeeded while already pending")
	}

	second := []any{
		[]any{":1.7", dbus.ObjectPath("/org/a11y/atspi/accessible/button")},
		[]any{":1.7", dbus.ObjectPath("/org/a11y/atspi/accessible/app")},
		[]any{":1.7", dbus.ObjectPath("/org/a11y/atspi/accessible/window")},
		int32(0),
		int32(0),
		[]string{},
		"Save",
		uint32(43),
		"",
		[]uint32{},
	}
	items, err := DecodeCacheItems([]any{validCacheItemTuple(), second})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.CompleteGetItems(items); err != nil {
		t.Fatal(err)
	}
	if cache.State() != CacheStateReady || cache.Awaiting() {
		t.Fatalf("ready cache = %v awaiting %v", cache.State(), cache.Awaiting())
	}
	if cache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("BeginGetItems succeeded on a ready cache")
	}
	if got := cache.Items(); len(got) != 2 {
		t.Fatalf("cache has %d items, want 2", len(got))
	}

	buttonID := ObjectID{BusName: ":1.7", Path: "/org/a11y/atspi/accessible/button"}
	button, ok := cache.CachedItem(buttonID)
	if !ok {
		t.Fatal("cached button missing")
	}
	if !button.Has(CacheFieldDescription) || !button.Has(CacheFieldChildCount) ||
		!button.Has(CacheFieldIndexInParent) || !button.Has(CacheFieldStates) {
		t.Fatalf("explicit presence flags missing: %#x", button.Fields)
	}
	if button.Item.Description != "" || button.Item.ChildCount != 0 || button.Item.IndexInParent != 0 {
		t.Fatalf("cached zero/empty values = %#v", button.Item)
	}
	button.Item.Interfaces = append(button.Item.Interfaces, "mutated")
	button.Item.States = append(button.Item.States, 99)
	again, _ := cache.CachedItem(buttonID)
	if len(again.Item.Interfaces) != 0 || len(again.Item.States) != 0 {
		t.Fatalf("cache item was mutated through returned slices: %#v", again.Item)
	}

	badItems := append([]CacheItem(nil), items...)
	badItems[0].Object.Path = ""
	if err := cache.CompleteGetItems(badItems); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("CompleteGetItems malformed error = %v", err)
	}
	if cache.State() != CacheStateReady || len(cache.Items()) != 2 {
		t.Fatalf("malformed completion changed state to %v with %d items", cache.State(), len(cache.Items()))
	}

	cache.Reset(9)
	if cache.Generation() != 9 || cache.State() != CacheStateUnknown || len(cache.Items()) != 0 {
		t.Fatalf("reset cache = gen %d state %v items %d", cache.Generation(), cache.State(), len(cache.Items()))
	}
	if _, ok := cache.CachedItem(buttonID); ok {
		t.Fatal("reset cache retained an item")
	}
}

func TestCacheATSPINoCache(t *testing.T) {
	cases := []struct {
		name   string
		values map[string]string
		want   bool
	}{
		{"unset", map[string]string{}, false},
		{"empty", map[string]string{"ATSPI_NO_CACHE": ""}, false},
		{"zero", map[string]string{"ATSPI_NO_CACHE": "0"}, false},
		{"one", map[string]string{"ATSPI_NO_CACHE": "1"}, true},
		{"true", map[string]string{"ATSPI_NO_CACHE": " true "}, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := CacheWaitDisabled(cacheLookup(testCase.values)); got != testCase.want {
				t.Fatalf("CacheWaitDisabled = %v, want %v", got, testCase.want)
			}
		})
	}

	cache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{"ATSPI_NO_CACHE": "1"}))
	if cache.Awaiting() {
		t.Fatal("disabled cache is awaiting")
	}
	if cache.BeginGetItems(CacheLayoutGetItemsStatus) {
		t.Fatal("BeginGetItems succeeded with ATSPI_NO_CACHE")
	}
	if cache.State() != CacheStateDisabled {
		t.Fatalf("state = %v, want disabled", cache.State())
	}
	cache.MarkDisabled()
	if cache.State() != CacheStateDisabled || cache.Awaiting() {
		t.Fatalf("MarkDisabled state = %v awaiting %v", cache.State(), cache.Awaiting())
	}

	enabled := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{"ATSPI_NO_CACHE": "0"}))
	if !enabled.Awaiting() {
		t.Fatal("ATSPI_NO_CACHE=0 disabled cache waiting")
	}
	if !enabled.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("ATSPI_NO_CACHE=0 refused GetItems")
	}
}

func TestCacheOldAndModernLayouts(t *testing.T) {
	// Legacy layout: one bounded wait, then the expiry marker suppresses all
	// later implicit waits.
	legacy := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	if !legacy.Awaiting() {
		t.Fatal("legacy cache initially not awaiting")
	}
	if !legacy.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("legacy BeginGetItems failed")
	}
	if state := legacy.WaitState(); state.GetItemsPending || state.GetItemsFinished {
		t.Fatalf("legacy wait state = %#v", state)
	}
	legacy.MarkWaitExpired()
	if legacy.State() != CacheStateExpired || legacy.Awaiting() {
		t.Fatalf("expired legacy cache = %v awaiting %v", legacy.State(), legacy.Awaiting())
	}
	if !legacy.WaitState().WaitExpired {
		t.Fatal("legacy expiry marker not set")
	}
	legacy.MarkWaitExpired()

	// Modern layout mirrors libatspi's get_items_finished/get_items_pending
	// checks.
	modern := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	modern.SetLayout(CacheLayoutGetItemsStatus)
	if !modern.Awaiting() {
		t.Fatal("modern cache without completed request is not awaiting")
	}
	modern.SetGetItemsPending(true)
	if !modern.Awaiting() {
		t.Fatal("modern pending request is not awaiting")
	}
	modern.SetGetItemsFinished(true)
	if modern.Awaiting() {
		t.Fatal("modern finished request still awaiting")
	}
	if state := modern.WaitState(); state.GetItemsPending || !state.GetItemsFinished {
		t.Fatalf("finished modern wait state = %#v", state)
	}
	modern.MarkWaitExpired()
	if modern.WaitState().WaitExpired {
		t.Fatal("expiry marker applied over a finished modern request")
	}

	// A modern request that is still genuinely outstanding remains awaited
	// even after one budget expires; clearing the request stops the wait.
	modernPending := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	if !modernPending.BeginGetItems(CacheLayoutGetItemsStatus) {
		t.Fatal("modern BeginGetItems failed")
	}
	if state := modernPending.WaitState(); !state.GetItemsPending || state.GetItemsFinished {
		t.Fatalf("modern pending wait state = %#v", state)
	}
	modernPending.MarkWaitExpired()
	if !modernPending.WaitState().WaitExpired {
		t.Fatal("modern pending expiry marker missing")
	}
	if !modernPending.Awaiting() {
		t.Fatal("modern outstanding request stopped awaiting")
	}
	modernPending.SetGetItemsPending(false)
	if modernPending.Awaiting() {
		t.Fatal("modern request cleared but still awaiting")
	}
	modernPending.SetGetItemsFinished(true)
	if modernPending.Awaiting() {
		t.Fatal("modern finished cache awaiting")
	}

	// A modern cache with finished=true never switches to expired.
	finished := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	finished.SetLayout(CacheLayoutGetItemsStatus)
	finished.SetGetItemsFinished(true)
	finished.MarkWaitExpired()
	if finished.State() != CacheStateUnknown || finished.WaitState().WaitExpired || finished.Awaiting() {
		t.Fatalf("finished cache expiry changed state: %v %#v", finished.State(), finished.WaitState())
	}

	// Disabling cache via environment suppresses both layouts.
	disabled := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{"ATSPI_NO_CACHE": "1"}))
	disabled.SetLayout(CacheLayoutGetItemsStatus)
	disabled.SetGetItemsPending(true)
	if disabled.Awaiting() {
		t.Fatal("disabled modern cache awaiting")
	}
}

func TestCacheMalformedAndWrapperItems(t *testing.T) {
	if _, err := DecodeGetItemsReply(nil); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("empty reply error = %v", err)
	}
	if _, err := DecodeGetItemsReply([]any{}); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("missing value error = %v", err)
	}
	items, err := DecodeGetItemsReply([]any{[]any{}})
	if err != nil || len(items) != 0 {
		t.Fatalf("empty wrapper = %#v, %v", items, err)
	}
	items, err = DecodeGetItemsReply([]any{[][]any{}})
	if err != nil || len(items) != 0 {
		t.Fatalf("empty [][]any wrapper = %#v, %v", items, err)
	}
	if _, err := DecodeGetItemsReply([]any{[]any{"bad"}}); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("malformed wrapper error = %v", err)
	}
	badPath := replaceCacheField(0, []any{":1.42", dbus.ObjectPath("")})
	if _, err := DecodeGetItemsReply([]any{[]any{badPath}}); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("invalid object reference error = %v", err)
	}
	if _, err := DecodeGetItemsValue(42); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("wrong GetItems type error = %v", err)
	}

	cached, err := DecodeCachedCacheItem(validCacheItemTuple())
	if err != nil {
		t.Fatal(err)
	}
	if cached.Fields != CacheFieldsAll || !cached.Has(CacheFieldName) || cached.Item.Name != "Document" {
		t.Fatalf("decoded cached item = %#v", cached)
	}
	if _, err := DecodeCachedCacheItem("bad"); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("malformed cached item error = %v", err)
	}
	if _, err := DecodeCachedCacheItem(badPath); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("invalid cached reference error = %v", err)
	}

	cache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	if err := cache.ApplyGetItemsReply([]any{[]any{validCacheItemTuple()}}, nil); err != nil {
		t.Fatal(err)
	}
	if cache.State() != CacheStateReady || len(cache.Items()) != 1 {
		t.Fatalf("applied GetItems = %v with %d items", cache.State(), len(cache.Items()))
	}
	callErr := errors.New("provider unavailable")
	if err := cache.ApplyGetItemsReply(nil, callErr); err != callErr {
		t.Fatalf("ApplyGetItemsReply call error = %v, want %v", err, callErr)
	}
	if cache.State() != CacheStateExpired {
		t.Fatalf("failed call state = %v, want expired", cache.State())
	}
	timeoutCache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	timeoutCache.BeginGetItems(CacheLayoutLegacy)
	if err := timeoutCache.ApplyGetItemsReply(nil, context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout error = %v", err)
	}
	if timeoutCache.State() != CacheStateExpired || timeoutCache.WaitState().GetItemsPending {
		t.Fatalf("timeout cache = %v %#v", timeoutCache.State(), timeoutCache.WaitState())
	}
	malformedCache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	malformedCache.BeginGetItems(CacheLayoutLegacy)
	if err := malformedCache.ApplyGetItemsReply([]any{[]any{"bad"}}, nil); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("malformed reply error = %v", err)
	}
	if malformedCache.State() != CacheStateUnsupported || !malformedCache.WaitState().WaitExpired {
		t.Fatalf("malformed cache = %v %#v", malformedCache.State(), malformedCache.WaitState())
	}
	if malformedCache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("unsupported cache accepted a new GetItems")
	}
	goneCache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	goneCache.BeginGetItems(CacheLayoutLegacy)
	goneErr := dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner", Body: []any{"owner gone"}}
	if err := goneCache.ApplyGetItemsReply(nil, goneErr); err == nil {
		t.Fatal("service gone reply succeeded")
	}
	if goneCache.State() != CacheStateExpired || !goneCache.WaitState().WaitExpired {
		t.Fatalf("service gone cache = %v %#v, want expired", goneCache.State(), goneCache.WaitState())
	}
	if !goneCache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("transient service gone permanently blocked BeginGetItems")
	}
}

func TestCacheAddRemoveAccessibleAndSignals(t *testing.T) {
	cache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	tuple := replaceCacheField(8, "")
	added, err := cache.ApplyAddAccessibleValues([]any{tuple})
	if err != nil {
		t.Fatal(err)
	}
	if !added.Has(CacheFieldDescription) || added.Item.Description != "" {
		t.Fatalf("added presence = %#x item %#v", added.Fields, added.Item)
	}
	id := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	if _, ok := cache.CachedItem(id); !ok {
		t.Fatal("AddAccessible did not store item")
	}
	if _, err := cache.ApplyAddAccessibleValues(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty AddAccessible body error = %v", err)
	}
	if _, err := cache.ApplyAddAccessibleValues([]any{tuple, tuple}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("long AddAccessible body error = %v", err)
	}
	if _, err := cache.ApplyAddAccessibleValues([]any{"bad"}); !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("malformed AddAccessible item error = %v", err)
	}

	reference := []any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")}
	removedRef, removed, err := cache.ApplyRemoveAccessibleValues([]any{reference})
	if err != nil || !removed || removedRef.Path != "/org/a11y/atspi/accessible/root" {
		t.Fatalf("RemoveAccessible = %#v removed=%v err=%v", removedRef, removed, err)
	}
	if _, removed, err := cache.ApplyRemoveAccessibleValues([]any{reference}); err != nil || removed {
		t.Fatalf("second RemoveAccessible = removed %v err %v", removed, err)
	}
	if _, _, err := cache.ApplyRemoveAccessibleValues(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty RemoveAccessible body error = %v", err)
	}
	if _, _, err := cache.ApplyRemoveAccessible([]any{"", dbus.ObjectPath("")}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty reference error = %v", err)
	}

	addSignal := &dbus.Signal{
		Name: CacheInterface + ".AddAccessible",
		Body: []any{tuple},
	}
	if applied, err := cache.ApplyCacheSignal(addSignal); err != nil || !applied {
		t.Fatalf("ApplyCacheSignal add = %v, %v", applied, err)
	}
	if _, ok := cache.CachedItem(id); !ok {
		t.Fatal("cache signal did not add item")
	}
	removeSignal := &dbus.Signal{
		Name: CacheInterface + ".RemoveAccessible",
		Body: []any{reference},
	}
	if applied, err := cache.ApplyCacheSignal(removeSignal); err != nil || !applied {
		t.Fatalf("ApplyCacheSignal remove = %v, %v", applied, err)
	}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("cache signal did not remove item")
	}
	if applied, err := cache.ApplyCacheSignal(&dbus.Signal{Name: "org.example.Other.AddAccessible"}); applied || err != nil {
		t.Fatalf("foreign interface signal = %v, %v", applied, err)
	}
	if applied, err := cache.ApplyCacheSignal(&dbus.Signal{Name: CacheInterface + ".Ready"}); applied || err != nil {
		t.Fatalf("Ready signal = %v, %v", applied, err)
	}
	if _, err := cache.ApplyCacheSignal(&dbus.Signal{Name: "unqualified"}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("unqualified cache signal error = %v", err)
	}
	if _, err := cache.ApplyCacheSignal(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("nil cache signal error = %v", err)
	}
}

func TestCacheBarrier(t *testing.T) {
	cache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	var barrier CacheBarrier
	if err := barrier.Enqueue("Bogus", nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad barrier member error = %v", err)
	}
	tuple := validCacheItemTuple()
	reference := []any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")}
	if err := barrier.Enqueue("AddAccessible", []any{tuple}); err != nil {
		t.Fatal(err)
	}
	if err := barrier.Enqueue("RemoveAccessible", []any{"bad"}); err != nil {
		t.Fatal(err)
	}
	if err := barrier.Enqueue("RemoveAccessible", []any{reference}); err != nil {
		t.Fatal(err)
	}
	if barrier.Pending() != 3 {
		t.Fatalf("barrier pending = %d, want 3", barrier.Pending())
	}
	applied, err := barrier.Flush(cache)
	if applied != 2 || !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("first barrier flush = %d, %v", applied, err)
	}
	if barrier.Pending() != 0 {
		t.Fatalf("barrier pending after malformed drop = %d, want 0", barrier.Pending())
	}
	id := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("barrier did not drain trailing RemoveAccessible after dropping malformed update")
	}

	// Leading malformed AddAccessible must not block subsequent valid updates.
	var poison CacheBarrier
	if err := poison.Enqueue("AddAccessible", []any{"malformed"}); err != nil {
		t.Fatal(err)
	}
	if err := poison.Enqueue("AddAccessible", []any{tuple}); err != nil {
		t.Fatal(err)
	}
	applied, err = poison.Flush(cache)
	if applied != 1 || !errors.Is(err, ErrInvalidCacheItem) {
		t.Fatalf("poison barrier flush = %d, %v", applied, err)
	}
	if poison.Pending() != 0 {
		t.Fatalf("poison barrier pending = %d, want 0", poison.Pending())
	}
	if _, ok := cache.CachedItem(id); !ok {
		t.Fatal("poison barrier did not apply trailing valid AddAccessible")
	}

	var clean CacheBarrier
	if err := clean.Enqueue("AddAccessible", []any{tuple}); err != nil {
		t.Fatal(err)
	}
	if err := clean.Enqueue("RemoveAccessible", []any{reference}); err != nil {
		t.Fatal(err)
	}
	if applied, err := clean.Flush(cache); err != nil || applied != 2 {
		t.Fatalf("clean barrier flush = %d, %v", applied, err)
	}
	if clean.Pending() != 0 {
		t.Fatalf("clean barrier pending = %d", clean.Pending())
	}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("clean barrier left an item behind")
	}
	if _, err := clean.Flush(nil); err == nil {
		t.Fatal("barrier flush with nil cache succeeded")
	}
}

func TestCachePrepareProviderCache(t *testing.T) {
	lookup := cacheLookup(map[string]string{})

	// Realistic modern pending request completed by the provider slice.
	cache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	if !cache.BeginGetItems(CacheLayoutGetItemsStatus) {
		t.Fatal("BeginGetItems failed")
	}
	var sharedCalls, providerCalls, roleCalls int
	result, err := PrepareProviderCache(context.Background(), cache, CachePrepareOps{
		Awaiting: cache.Awaiting,
		DispatchShared: func(ctx context.Context, slice time.Duration) (bool, error) {
			sharedCalls++
			if slice <= 0 || slice > 50*time.Millisecond {
				t.Errorf("shared slice = %v", slice)
			}
			return true, nil
		},
		DispatchProvider: func(ctx context.Context, slice time.Duration) (bool, error) {
			providerCalls++
			if providerCalls == 2 {
				cache.SetGetItemsFinished(true)
			}
			return true, nil
		},
		ForceRoleQuery: func(ctx context.Context) error {
			roleCalls++
			return nil
		},
		Budget: time.Second,
		Slice:  time.Millisecond,
	})
	if err != nil || !result.Ready || result.Expired || !result.FlushedMetadata {
		t.Fatalf("prepare result = %#v, %v", result, err)
	}
	if sharedCalls != 2 || providerCalls != 2 || roleCalls != 1 {
		t.Fatalf("calls shared=%d provider=%d role=%d, want 2/2/1", sharedCalls, providerCalls, roleCalls)
	}

	// Readiness also requires both dispatch queues to report completion.
	readyCache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	if err := readyCache.CompleteGetItems(nil); err != nil {
		t.Fatal(err)
	}
	sharedCalls = 0
	roleCalls = 0
	result, err = PrepareProviderCache(context.Background(), readyCache, CachePrepareOps{
		DispatchShared: func(ctx context.Context, slice time.Duration) (bool, error) {
			sharedCalls++
			return sharedCalls >= 3, nil
		},
		DispatchProvider: func(ctx context.Context, slice time.Duration) (bool, error) {
			return true, nil
		},
		ForceRoleQuery: func(ctx context.Context) error {
			roleCalls++
			return nil
		},
		Budget: 100 * time.Millisecond,
		Slice:  time.Millisecond,
	})
	if err != nil || !result.Ready || sharedCalls != 3 || roleCalls != 1 {
		t.Fatalf("dispatch readiness = %#v shared=%d role=%d err=%v", result, sharedCalls, roleCalls, err)
	}

	// Budget expiry records the one-time marker and falls back after forcing
	// metadata once.
	expireCache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	roleCalls = 0
	result, err = PrepareProviderCache(context.Background(), expireCache, CachePrepareOps{
		Awaiting: func() bool { return true },
		DispatchShared: func(ctx context.Context, slice time.Duration) (bool, error) {
			return true, nil
		},
		DispatchProvider: func(ctx context.Context, slice time.Duration) (bool, error) {
			return true, nil
		},
		ForceRoleQuery: func(ctx context.Context) error {
			roleCalls++
			return nil
		},
		Budget: 5 * time.Millisecond,
		Slice:  time.Millisecond,
	})
	if err != nil || !result.Expired || result.Ready || !result.FlushedMetadata || roleCalls != 1 {
		t.Fatalf("expired prepare = %#v role=%d err=%v", result, roleCalls, err)
	}
	if expireCache.State() != CacheStateExpired || !expireCache.WaitState().WaitExpired {
		t.Fatalf("expired cache state = %v %#v", expireCache.State(), expireCache.WaitState())
	}

	// Dispatch errors stop immediately without forcing a role query.
	roleCalls = 0
	dispatchErr := errors.New("dispatch failed")
	_, err = PrepareProviderCache(context.Background(), readyCache, CachePrepareOps{
		DispatchShared: func(ctx context.Context, slice time.Duration) (bool, error) {
			return false, dispatchErr
		},
		ForceRoleQuery: func(ctx context.Context) error {
			roleCalls++
			return nil
		},
		Budget: time.Second,
		Slice:  time.Millisecond,
	})
	if !errors.Is(err, dispatchErr) || roleCalls != 0 {
		t.Fatalf("dispatch error = %v role=%d", err, roleCalls)
	}

	// Already-canceled context performs no work.
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	roleCalls = 0
	if _, err := PrepareProviderCache(canceled, readyCache, CachePrepareOps{
		ForceRoleQuery: func(ctx context.Context) error {
			roleCalls++
			return nil
		},
	}); !errors.Is(err, context.Canceled) || roleCalls != 0 {
		t.Fatalf("pre-canceled prepare error = %v role=%d", err, roleCalls)
	}

	// Cancellation during dispatch propagates without forcing metadata.
	midCtx, midCancel := context.WithCancel(context.Background())
	var started sync.Once
	startedCh := make(chan struct{})
	roleCalls = 0
	done := make(chan error, 1)
	go func() {
		_, prepareErr := PrepareProviderCache(midCtx, expireCache, CachePrepareOps{
			Awaiting: func() bool { return true },
			DispatchShared: func(ctx context.Context, slice time.Duration) (bool, error) {
				started.Do(func() { close(startedCh) })
				<-ctx.Done()
				return false, ctx.Err()
			},
			ForceRoleQuery: func(ctx context.Context) error {
				roleCalls++
				return nil
			},
			Budget: time.Second,
			Slice:  100 * time.Millisecond,
		})
		done <- prepareErr
	}()
	select {
	case <-startedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch slice did not start")
	}
	midCancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("mid-canceled prepare error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("mid-canceled prepare did not return")
	}
	if roleCalls != 0 {
		t.Fatalf("mid-canceled prepare forced %d role queries", roleCalls)
	}

	if _, err := PrepareProviderCache(context.Background(), nil, CachePrepareOps{}); err == nil {
		t.Fatal("PrepareProviderCache with nil cache succeeded")
	}
}

type testDBusCacheReference struct {
	BusName string
	Path    dbus.ObjectPath
}

type testDBusCacheItem struct {
	Object        testDBusCacheReference
	Application   testDBusCacheReference
	Parent        testDBusCacheReference
	IndexInParent int32
	ChildCount    int32
	Interfaces    []string
	Name          string
	Role          uint32
	Description   string
	States        []uint32
}

func TestCachePrivateBusSignals(t *testing.T) {
	address := startTestDBusDaemon(t)
	service, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	subscriber, err := dbus.Connect(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscriber.Close() })

	signals := make(chan *dbus.Signal, 4)
	subscriber.Signal(signals)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := subscriber.AddMatchSignalContext(ctx,
		dbus.WithMatchInterface(CacheInterface),
		dbus.WithMatchObjectPath(dbus.ObjectPath(CachePath)),
	); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = subscriber.RemoveMatchSignalContext(context.Background(), dbus.WithMatchInterface(CacheInterface))
	}()

	wireSignature := dbus.SignatureOf(testDBusCacheItem{}).String()
	if wireSignature != "((so)(so)(so)iiassusau)" {
		t.Fatalf("test cache item signature = %q", wireSignature)
	}
	reference := testDBusCacheReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	wireItem := testDBusCacheItem{
		Object:        reference,
		Application:   reference,
		Parent:        reference,
		IndexInParent: 2,
		ChildCount:    5,
		Interfaces:    []string{ATSPIAccessibleIface, ATSPIComponentIface},
		Name:          "Document",
		Role:          ATSPIRoleDocumentFrame,
		Description:   "",
		States:        encodeTestStateWords(ATSPIStateShowing, ATSPIStateVisible),
	}
	if err := service.Emit(dbus.ObjectPath(CachePath), CacheInterface+".AddAccessible", wireItem); err != nil {
		t.Fatal(err)
	}
	addSignal := waitTestSignal(t, signals, CacheInterface+".AddAccessible")
	cache := NewProviderCacheWithLookup(":1.42", 1, cacheLookup(map[string]string{}))
	if applied, err := cache.ApplyCacheSignal(addSignal); err != nil || !applied {
		t.Fatalf("real AddAccessible signal = %v, %v", applied, err)
	}
	id := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	item, ok := cache.CachedItem(id)
	if !ok || item.Item.Name != "Document" || item.Item.Role != ATSPIRoleDocumentFrame ||
		!item.Has(CacheFieldDescription) || item.Item.Description != "" {
		t.Fatalf("real cache item = %#v, present %v", item, ok)
	}

	if err := service.Emit(dbus.ObjectPath(CachePath), CacheInterface+".RemoveAccessible", reference); err != nil {
		t.Fatal(err)
	}
	removeSignal := waitTestSignal(t, signals, CacheInterface+".RemoveAccessible")
	if applied, err := cache.ApplyCacheSignal(removeSignal); err != nil || !applied {
		t.Fatalf("real RemoveAccessible signal = %v, %v", applied, err)
	}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("real RemoveAccessible signal left item cached")
	}
}

func TestCacheAbandonWaitAndResetExpired(t *testing.T) {
	lookup := cacheLookup(map[string]string{})

	// AbandonWait reverts pending -> unknown without setting WaitExpired.
	cache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	if !cache.BeginGetItems(CacheLayoutGetItemsStatus) {
		t.Fatal("BeginGetItems failed")
	}
	cache.AbandonWait()
	if cache.State() != CacheStateUnknown || cache.WaitState().GetItemsPending || cache.WaitState().WaitExpired {
		t.Fatalf("after AbandonWait: state=%v wait=%#v", cache.State(), cache.WaitState())
	}
	if !cache.Awaiting() {
		t.Fatal("cache after AbandonWait should still be awaiting")
	}
	if !cache.BeginGetItems(CacheLayoutLegacy) {
		t.Fatal("BeginGetItems failed after AbandonWait")
	}

	// AbandonWait is a no-op outside CacheStatePending.
	ready := NewProviderCacheWithLookup(":1.42", 1, lookup)
	if err := ready.CompleteGetItems(nil); err != nil {
		t.Fatal(err)
	}
	ready.AbandonWait()
	if ready.State() != CacheStateReady {
		t.Fatalf("AbandonWait modified ready state: %v", ready.State())
	}

	unsupported := NewProviderCacheWithLookup(":1.42", 1, lookup)
	unsupported.FailGetItems(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"})
	unsupported.AbandonWait()
	if unsupported.State() != CacheStateUnsupported {
		t.Fatalf("AbandonWait modified unsupported state: %v", unsupported.State())
	}

	// ResetExpired resets only CacheStateExpired.
	expired := NewProviderCacheWithLookup(":1.42", 1, lookup)
	expired.BeginGetItems(CacheLayoutLegacy)
	expired.FailGetItems(context.DeadlineExceeded)
	if expired.State() != CacheStateExpired || !expired.WaitState().WaitExpired {
		t.Fatalf("expected expired state, got %v %#v", expired.State(), expired.WaitState())
	}
	if !expired.ResetExpired() {
		t.Fatal("ResetExpired returned false for expired cache")
	}
	if expired.State() != CacheStateUnknown || expired.WaitState().WaitExpired || expired.WaitState().GetItemsPending || expired.WaitState().GetItemsFinished {
		t.Fatalf("after ResetExpired: state=%v wait=%#v", expired.State(), expired.WaitState())
	}
	if expired.ResetExpired() {
		t.Fatal("ResetExpired returned true for unknown cache")
	}
	if ready.ResetExpired() || unsupported.ResetExpired() {
		t.Fatal("ResetExpired reset non-expired cache")
	}

	var nilCache *ProviderCache
	nilCache.AbandonWait()
	if nilCache.ResetExpired() {
		t.Fatal("nil ResetExpired returned true")
	}
}

func TestCacheInvalidateObjectAndClearFields(t *testing.T) {
	lookup := cacheLookup(map[string]string{})
	cache := NewProviderCacheWithLookup(":1.42", 1, lookup)
	items, err := DecodeCacheItems([]any{validCacheItemTuple()})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.CompleteGetItems(items); err != nil {
		t.Fatal(err)
	}
	id := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}

	if cache.ClearFields(id, 0) {
		t.Fatal("ClearFields with zero mask returned true")
	}
	if !cache.ClearFields(id, CacheFieldsMutable) {
		t.Fatal("ClearFields(CacheFieldsMutable) returned false")
	}
	got, ok := cache.CachedItem(id)
	if !ok {
		t.Fatal("ClearFields(CacheFieldsMutable) evicted item unexpectedly")
	}
	if !got.Has(CacheFieldObject) || !got.Has(CacheFieldApplication) || !got.Has(CacheFieldInterfaces) {
		t.Fatalf("immutable fields cleared unexpectedly: %#x", got.Fields)
	}
	for _, field := range []CacheItemField{
		CacheFieldParent, CacheFieldIndexInParent, CacheFieldChildCount,
		CacheFieldName, CacheFieldRole, CacheFieldDescription, CacheFieldStates,
	} {
		if got.Has(field) {
			t.Fatalf("mutable field %#x still marked present", field)
		}
	}
	if got.Item.Name != "" || got.Item.Description != "" || got.Item.Role != 0 ||
		got.Item.ChildCount != 0 || got.Item.IndexInParent != 0 || len(got.Item.States) != 0 ||
		got.Item.Parent != (DBusObjRef{}) {
		t.Fatalf("cleared mutable values retained stale data: %#v", got.Item)
	}

	// Clearing all remaining fields evicts the entry.
	if !cache.ClearFields(id, CacheFieldsAll) {
		t.Fatal("ClearFields(CacheFieldsAll) returned false")
	}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("ClearFields(CacheFieldsAll) left item behind")
	}
	if cache.ClearFields(id, CacheFieldName) {
		t.Fatal("ClearFields returned true for missing item")
	}

	// InvalidateObject evicts present item and returns false when absent.
	if err := cache.CompleteGetItems(items); err != nil {
		t.Fatal(err)
	}
	if !cache.InvalidateObject(id) {
		t.Fatal("InvalidateObject returned false for present item")
	}
	if _, ok := cache.CachedItem(id); ok {
		t.Fatal("InvalidateObject retained item")
	}
	if cache.InvalidateObject(id) {
		t.Fatal("InvalidateObject returned true for absent item")
	}

	var nilCache *ProviderCache
	if nilCache.InvalidateObject(id) || nilCache.ClearFields(id, CacheFieldName) {
		t.Fatal("nil cache reported mutation")
	}

	// Legacy 9-field Children slice is cloned on read.
	childRef := []any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/child")}
	legacy := []any{
		[]any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{"", dbus.ObjectPath("/org/a11y/atspi/null")},
		[]any{childRef},
		[]string{"org.a11y.atspi.Accessible"},
		"Root",
		uint32(75),
		"",
		[]uint32{},
	}
	legacyItems, err := DecodeCacheItems([]any{legacy})
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.CompleteGetItems(legacyItems); err != nil {
		t.Fatal(err)
	}
	read1, ok := cache.CachedItem(id)
	if !ok || len(read1.Item.Children) != 1 {
		t.Fatalf("legacy item = %#v, ok=%v", read1, ok)
	}
	read1.Item.Children[0].BusName = "mutated"
	read2, _ := cache.CachedItem(id)
	if read2.Item.Children[0].BusName != ":1.42" {
		t.Fatalf("legacy Children slice mutated through returned copy: %#v", read2.Item.Children)
	}
}

func waitTestSignal(t *testing.T, signals <-chan *dbus.Signal, name string) *dbus.Signal {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for {
		select {
		case signal := <-signals:
			if signal != nil && signal.Name == name {
				return signal
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for signal %s", name)
		}
	}
}
