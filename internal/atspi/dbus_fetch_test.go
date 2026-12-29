// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"reflect"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type dbusFetchTestCaller struct {
	call func(ctx context.Context, call DBusCall) ([]any, error)
}

func (c dbusFetchTestCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	return c.call(ctx, call)
}

func TestNormalizeBatchInFlight(t *testing.T) {
	if DefaultBatchInFlight != 64 || MaxBatchInFlight != 128 {
		t.Fatalf("batch defaults = %d/%d, want 64/128", DefaultBatchInFlight, MaxBatchInFlight)
	}
	if DefaultDBusCallTimeout != time.Second {
		t.Fatalf("DefaultDBusCallTimeout = %v, want %v", DefaultDBusCallTimeout, time.Second)
	}
	if CacheInterface != "org.a11y.atspi.Cache" || CachePath != "/org/a11y/atspi/cache" ||
		CacheGetItemsMethod != "org.a11y.atspi.Cache.GetItems" {
		t.Fatalf("unexpected cache constants: %q %q %q", CacheInterface, CachePath, CacheGetItemsMethod)
	}
	cases := []struct {
		name     string
		inFlight int
		want     int
	}{
		{"zero", 0, DefaultBatchInFlight},
		{"negative", -8, DefaultBatchInFlight},
		{"one", 1, 1},
		{"default", DefaultBatchInFlight, DefaultBatchInFlight},
		{"mid", 80, 80},
		{"max", MaxBatchInFlight, MaxBatchInFlight},
		{"over max", MaxBatchInFlight + 1, MaxBatchInFlight},
		{"huge", 4096, MaxBatchInFlight},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := NormalizeBatchInFlight(testCase.inFlight); got != testCase.want {
				t.Fatalf("NormalizeBatchInFlight(%d) = %d, want %d", testCase.inFlight, got, testCase.want)
			}
		})
	}
}

func TestBatchCallPreservesOrder(t *testing.T) {
	const count = 8
	calls := make([]DBusCall, count)
	for index := range calls {
		calls[index] = DBusCall{Method: "Method", Args: []any{index}}
	}
	release := make([]chan struct{}, count)
	for index := range release {
		release[index] = make(chan struct{})
	}
	started := make(chan int, count)
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			index := call.Args[0].(int)
			started <- index
			select {
			case <-release[index]:
				return []any{index}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan []DBusBatchResult, 1)
	go func() {
		done <- BatchCall(ctx, caller, calls, count, 2*time.Second)
	}()
	for range count {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("batch calls did not start")
		}
	}
	for index := count - 1; index >= 0; index-- {
		close(release[index])
	}
	var results []DBusBatchResult
	select {
	case results = <-done:
	case <-ctx.Done():
		t.Fatal("batch calls did not finish")
	}
	if len(results) != count {
		t.Fatalf("len(results) = %d, want %d", len(results), count)
	}
	for index, result := range results {
		if result.Err != nil || result.Unanswered {
			t.Fatalf("result %d = %#v, want success", index, result)
		}
		if len(result.Values) != 1 || result.Values[0] != index {
			t.Fatalf("result %d values = %#v, want [%d]", index, result.Values, index)
		}
	}
}

func TestBatchCallConcurrencyLimit(t *testing.T) {
	const total = 20
	const limit = 4
	calls := make([]DBusCall, total)
	for index := range calls {
		calls[index] = DBusCall{Method: "Method", Args: []any{index}}
	}
	var active atomic.Int64
	var peak atomic.Int64
	entered := make(chan struct{}, total)
	release := make(chan struct{})
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			now := active.Add(1)
			for {
				previous := peak.Load()
				if now <= previous || peak.CompareAndSwap(previous, now) {
					break
				}
			}
			defer active.Add(-1)
			entered <- struct{}{}
			select {
			case <-release:
				return []any{call.Args[0]}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan []DBusBatchResult, 1)
	go func() {
		done <- BatchCall(ctx, caller, calls, limit, 2*time.Second)
	}()
	for range limit {
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal("batch did not reach the in-flight limit")
		}
	}
	select {
	case <-entered:
		t.Fatalf("more than %d calls entered concurrently", limit)
	case <-time.After(25 * time.Millisecond):
	}
	if got := active.Load(); got != limit {
		t.Fatalf("active calls = %d, want %d", got, limit)
	}
	close(release)
	var results []DBusBatchResult
	select {
	case results = <-done:
	case <-ctx.Done():
		t.Fatal("batch calls did not finish")
	}
	if len(results) != total {
		t.Fatalf("len(results) = %d, want %d", len(results), total)
	}
	for index, result := range results {
		if result.Err != nil || result.Unanswered {
			t.Fatalf("result %d = %#v, want success", index, result)
		}
		if len(result.Values) != 1 || result.Values[0] != index {
			t.Fatalf("result %d values = %#v, want [%d]", index, result.Values, index)
		}
	}
	if got := peak.Load(); got > limit {
		t.Fatalf("peak concurrency = %d, want at most %d", got, limit)
	}
	if got := active.Load(); got != 0 {
		t.Fatalf("active calls after completion = %d, want 0", got)
	}
}

func TestBatchCallClassifiesErrors(t *testing.T) {
	regularErr := errors.New("remote method failed")
	wrappedDeadline := errors.New("wrapped deadline")
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case "ok":
				return []any{"value"}, nil
			case "regular":
				return nil, regularErr
			case "timeout":
				<-ctx.Done()
				return nil, ctx.Err()
			case "deadline":
				return nil, context.DeadlineExceeded
			case "wrapped":
				return nil, errors.Join(wrappedDeadline, context.DeadlineExceeded)
			default:
				return nil, errors.New("unexpected method")
			}
		},
	}
	calls := []DBusCall{
		{Method: "ok"},
		{Method: "regular"},
		{Method: "timeout"},
		{Method: "deadline"},
		{Method: "wrapped"},
	}
	results := BatchCall(context.Background(), caller, calls, 0, 40*time.Millisecond)
	if len(results) != len(calls) {
		t.Fatalf("len(results) = %d, want %d", len(results), len(calls))
	}
	if results[0].Err != nil || results[0].Unanswered || len(results[0].Values) != 1 ||
		results[0].Values[0] != "value" {
		t.Fatalf("ok result = %#v", results[0])
	}
	if !errors.Is(results[1].Err, regularErr) || errors.Is(results[1].Err, ErrDBusUnanswered) ||
		results[1].Unanswered {
		t.Fatalf("regular error result = %#v", results[1])
	}
	for _, index := range []int{2, 3, 4} {
		result := results[index]
		if !result.Unanswered {
			t.Fatalf("result %d = %#v, want Unanswered", index, result)
		}
		if !errors.Is(result.Err, ErrDBusUnanswered) || !errors.Is(result.Err, context.DeadlineExceeded) {
			t.Fatalf("result %d error = %v, want joined unanswered deadline", index, result.Err)
		}
	}
}

func TestBatchCallContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 2)
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			started <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	calls := []DBusCall{{Method: "one"}, {Method: "two"}}
	done := make(chan []DBusBatchResult, 1)
	go func() {
		done <- BatchCall(ctx, caller, calls, 2, time.Second)
	}()
	for range calls {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("calls did not start")
		}
	}
	cancel()
	var results []DBusBatchResult
	select {
	case results = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled batch did not finish")
	}
	if len(results) != len(calls) {
		t.Fatalf("len(results) = %d, want %d", len(results), len(calls))
	}
	for index, result := range results {
		if !result.Unanswered || !errors.Is(result.Err, ErrDBusUnanswered) ||
			!errors.Is(result.Err, context.Canceled) {
			t.Fatalf("result %d = %#v, want joined canceled unanswered", index, result)
		}
	}
}

func TestBatchCallAlreadyCanceledSkipsCaller(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var invoked atomic.Int64
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			invoked.Add(1)
			return []any{"unexpected"}, nil
		},
	}
	calls := make([]DBusCall, 5)
	results := BatchCall(ctx, caller, calls, 2, time.Second)
	if got := invoked.Load(); got != 0 {
		t.Fatalf("caller invoked %d times after cancellation, want 0", got)
	}
	if len(results) != len(calls) {
		t.Fatalf("len(results) = %d, want %d", len(results), len(calls))
	}
	for index, result := range results {
		if !result.Unanswered || !errors.Is(result.Err, ErrDBusUnanswered) ||
			!errors.Is(result.Err, context.Canceled) {
			t.Fatalf("result %d = %#v, want joined canceled unanswered", index, result)
		}
	}
}

func TestBatchCallEmpty(t *testing.T) {
	var invoked atomic.Int64
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			invoked.Add(1)
			return nil, nil
		},
	}
	for _, calls := range [][]DBusCall{nil, {}} {
		results := BatchCall(context.Background(), caller, calls, 0, 0)
		if len(results) != 0 {
			t.Fatalf("len(results) = %d, want 0", len(results))
		}
		if results == nil {
			t.Fatal("BatchCall returned a nil slice for empty input")
		}
	}
	if got := invoked.Load(); got != 0 {
		t.Fatalf("caller invoked %d times for empty input, want 0", got)
	}
}

func TestBatchCallSingleCallFastPath(t *testing.T) {
	regularErr := errors.New("single failure")
	t.Run("success", func(t *testing.T) {
		caller := dbusFetchTestCaller{
			call: func(ctx context.Context, call DBusCall) ([]any, error) {
				if _, ok := ctx.Deadline(); !ok {
					t.Error("expected deadline on single-call context")
				}
				return []any{call.Method}, nil
			},
		}
		results := BatchCall(context.Background(), caller, []DBusCall{{Method: "ping"}}, 0, 0)
		if len(results) != 1 || results[0].Err != nil || results[0].Unanswered ||
			len(results[0].Values) != 1 || results[0].Values[0] != "ping" {
			t.Fatalf("results = %#v", results)
		}
	})
	t.Run("error", func(t *testing.T) {
		caller := dbusFetchTestCaller{
			call: func(ctx context.Context, call DBusCall) ([]any, error) {
				return nil, regularErr
			},
		}
		results := BatchCall(context.Background(), caller, []DBusCall{{Method: "fail"}}, 4, time.Second)
		if len(results) != 1 || !errors.Is(results[0].Err, regularErr) || results[0].Unanswered {
			t.Fatalf("results = %#v", results)
		}
	})
	t.Run("timeout unanswered", func(t *testing.T) {
		caller := dbusFetchTestCaller{
			call: func(ctx context.Context, call DBusCall) ([]any, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}
		results := BatchCall(context.Background(), caller, []DBusCall{{Method: "hang"}}, 4, 25*time.Millisecond)
		if len(results) != 1 || !results[0].Unanswered ||
			!errors.Is(results[0].Err, ErrDBusUnanswered) ||
			!errors.Is(results[0].Err, context.DeadlineExceeded) {
			t.Fatalf("results = %#v", results)
		}
	})
	t.Run("already canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var invoked atomic.Int64
		caller := dbusFetchTestCaller{
			call: func(ctx context.Context, call DBusCall) ([]any, error) {
				invoked.Add(1)
				return nil, nil
			},
		}
		results := BatchCall(ctx, caller, []DBusCall{{Method: "skip"}}, 4, time.Second)
		if invoked.Load() != 0 || len(results) != 1 || !results[0].Unanswered ||
			!errors.Is(results[0].Err, context.Canceled) {
			t.Fatalf("invoked=%d results=%#v", invoked.Load(), results)
		}
	})
	t.Run("nil caller", func(t *testing.T) {
		results := BatchCall(context.Background(), nil, []DBusCall{{Method: "nil"}}, 1, time.Second)
		if len(results) != 1 || results[0].Err == nil || results[0].Unanswered {
			t.Fatalf("results = %#v", results)
		}
	})
}

func validCacheItemTuple() []any {
	return []any{
		[]any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.42", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		int32(2),
		int32(5),
		[]string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Component"},
		"Document",
		uint32(42),
		"Main document",
		[]uint32{1, 2, 3},
	}
}

func TestDecodeCacheItemsValid(t *testing.T) {
	wantFirst := CacheItem{
		Object:        DBusObjRef{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"},
		Application:   DBusObjRef{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"},
		Parent:        DBusObjRef{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"},
		IndexInParent: 2,
		ChildCount:    5,
		Interfaces:    []string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Component"},
		Name:          "Document",
		Role:          42,
		Description:   "Main document",
		States:        []uint32{1, 2, 3},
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
	wantSecond := CacheItem{
		Object:        DBusObjRef{BusName: ":1.7", Path: "/org/a11y/atspi/accessible/button"},
		Application:   DBusObjRef{BusName: ":1.7", Path: "/org/a11y/atspi/accessible/app"},
		Parent:        DBusObjRef{BusName: ":1.7", Path: "/org/a11y/atspi/accessible/window"},
		IndexInParent: 0,
		ChildCount:    0,
		Interfaces:    []string{},
		Name:          "Save",
		Role:          43,
		Description:   "",
		States:        []uint32{},
	}
	items, err := DecodeCacheItems([]any{validCacheItemTuple(), second})
	if err != nil {
		t.Fatal(err)
	}
	want := []CacheItem{wantFirst, wantSecond}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("DecodeCacheItems = %#v, want %#v", items, want)
	}
	for _, raw := range [][]any{nil, {}} {
		items, err := DecodeCacheItems(raw)
		if err != nil {
			t.Fatal(err)
		}
		if items == nil || len(items) != 0 {
			t.Fatalf("DecodeCacheItems(%#v) = %#v, want non-nil empty slice", raw, items)
		}
	}
	wrapped, err := DecodeCacheItems([]any{[]any{validCacheItemTuple()}})
	if err != nil {
		t.Fatal(err)
	}
	if len(wrapped) != 1 || !reflect.DeepEqual(wrapped[0], wantFirst) {
		t.Fatalf("wrapped single item = %#v, want %#v", wrapped, wantFirst)
	}
}

func TestDecodeCacheItemsLegacyNineField(t *testing.T) {
	childOne := []any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/child1")}
	childTwo := []any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/child2")}
	legacyAnyChildren := []any{
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{"", dbus.ObjectPath("/org/a11y/atspi/null")},
		[]any{childOne, childTwo},
		[]string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Application"},
		"kdeconnect.daemon",
		uint32(75),
		"KDE Connect",
		[]uint32{1, 4},
	}
	legacyMatrixChildren := []any{
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/menu")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[][]any{childOne},
		[]string{"org.a11y.atspi.Accessible"},
		"Menu",
		uint32(32),
		"",
		[]uint32{},
	}
	legacyEmptyChildren := []any{
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/leaf")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/menu")},
		[][]any{},
		[]string{},
		"Leaf",
		uint32(43),
		"",
		[]uint32{},
	}
	items, err := DecodeCacheItems([]any{legacyAnyChildren, legacyMatrixChildren, legacyEmptyChildren})
	if err != nil {
		t.Fatal(err)
	}
	want := []CacheItem{
		{
			Object:        DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/root"},
			Application:   DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/root"},
			Parent:        DBusObjRef{BusName: "", Path: "/org/a11y/atspi/null"},
			IndexInParent: -1,
			ChildCount:    2,
			Children: []DBusObjRef{
				{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/child1"},
				{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/child2"},
			},
			Interfaces:  []string{"org.a11y.atspi.Accessible", "org.a11y.atspi.Application"},
			Name:        "kdeconnect.daemon",
			Role:        75,
			Description: "KDE Connect",
			States:      []uint32{1, 4},
		},
		{
			Object:        DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/menu"},
			Application:   DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/root"},
			Parent:        DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/root"},
			IndexInParent: -1,
			ChildCount:    1,
			Children: []DBusObjRef{
				{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/child1"},
			},
			Interfaces:  []string{"org.a11y.atspi.Accessible"},
			Name:        "Menu",
			Role:        32,
			Description: "",
			States:      []uint32{},
		},
		{
			Object:        DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/leaf"},
			Application:   DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/root"},
			Parent:        DBusObjRef{BusName: ":1.18", Path: "/org/a11y/atspi/accessible/menu"},
			IndexInParent: -1,
			ChildCount:    0,
			Children:      []DBusObjRef{},
			Interfaces:    []string{},
			Name:          "Leaf",
			Role:          43,
			Description:   "",
			States:        []uint32{},
		},
	}
	if !reflect.DeepEqual(items, want) {
		t.Fatalf("DecodeCacheItems(9-field) = %#v, want %#v", items, want)
	}
	wrapped, err := DecodeCacheItems([]any{legacyAnyChildren})
	if err != nil {
		t.Fatal(err)
	}
	if len(wrapped) != 1 || !reflect.DeepEqual(wrapped[0], want[0]) {
		t.Fatalf("wrapped 9-field item = %#v, want %#v", wrapped, want[0])
	}
}

func TestDecodeCacheItemsMalformed(t *testing.T) {
	cases := []struct {
		name string
		raw  []any
	}{
		{"item not tuple", []any{"bad"}},
		{"too few fields", []any{validCacheItemTuple()[:8]}},
		{"nine fields with int index", []any{validCacheItemTuple()[:9]}},
		{"too many fields", []any{append(validCacheItemTuple(), nil)}},
		{"legacy child not tuple", []any{replaceLegacyCacheField(3, []any{"bad"})}},
		{"legacy child wrong arity", []any{replaceLegacyCacheField(3, [][]any{{":1.18"}})}},
		{"legacy interfaces type", []any{replaceLegacyCacheField(4, []any{"x"})}},
		{"legacy states type", []any{replaceLegacyCacheField(8, []int{1, 2})}},
		{"object not tuple", []any{replaceCacheField(0, "bad")}},
		{"object wrong arity", []any{replaceCacheField(0, []any{":1.2"})}},
		{"object bus name type", []any{replaceCacheField(0, []any{int32(1), dbus.ObjectPath("/x")})}},
		{"object path type", []any{replaceCacheField(0, []any{":1.2", "/x"})}},
		{"application wrong", []any{replaceCacheField(1, []any{":1.2", int32(3)})}},
		{"parent wrong", []any{replaceCacheField(2, []any{})}},
		{"index type", []any{replaceCacheField(3, int(2))}},
		{"child count type", []any{replaceCacheField(4, uint32(5))}},
		{"interfaces type", []any{replaceCacheField(5, []any{"x"})}},
		{"name type", []any{replaceCacheField(6, []byte("name"))}},
		{"role type", []any{replaceCacheField(7, int32(42))}},
		{"description type", []any{replaceCacheField(8, int32(1))}},
		{"states type", []any{replaceCacheField(9, []int{1, 2})}},
		{"wrapped malformed", []any{[]any{replaceCacheField(0, "bad")}}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			items, err := DecodeCacheItems(testCase.raw)
			if err == nil {
				t.Fatalf("DecodeCacheItems succeeded with %#v, want error", items)
			}
			if !errors.Is(err, ErrInvalidCacheItem) {
				t.Fatalf("error = %v, want ErrInvalidCacheItem", err)
			}
		})
	}
}

func replaceCacheField(index int, value any) []any {
	fields := validCacheItemTuple()
	fields[index] = value
	return fields
}

func replaceLegacyCacheField(index int, value any) []any {
	fields := []any{
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[]any{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		[][]any{{":1.18", dbus.ObjectPath("/org/a11y/atspi/accessible/child")}},
		[]string{"org.a11y.atspi.Accessible"},
		"Legacy",
		uint32(75),
		"Legacy item",
		[]uint32{1},
	}
	fields[index] = value
	return fields
}

func TestDialP2PRejectsEmptyAddress(t *testing.T) {
	for _, address := range []string{"", "   "} {
		conn, err := DialP2P(context.Background(), address)
		if err == nil {
			if conn != nil {
				_ = conn.Close()
			}
			t.Fatalf("DialP2P(%q) succeeded, want error", address)
		}
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("DialP2P(%q) returned connection with error %v", address, err)
		}
	}
}

func TestDialP2PHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	conn, err := DialP2P(ctx, "unix:path=/nonexistent/cthulhu-dbus-test")
	if conn != nil {
		_ = conn.Close()
		t.Fatal("DialP2P returned a connection for a canceled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("DialP2P error = %v, want context.Canceled", err)
	}
}

func TestDialP2PConnectionSurvivesContextCancel(t *testing.T) {
	address := startTestDBusDaemon(t)
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	conn, err := DialP2P(dialCtx, address)
	if err != nil {
		cancelDial()
		t.Fatalf("DialP2P failed: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Cancel the dial context immediately as discoverRoute does after dialing.
	cancelDial()
	time.Sleep(25 * time.Millisecond)

	if !conn.Connected() {
		t.Fatal("DialP2P connection closed after dial context was canceled")
	}
	if err := conn.Hello(); err != nil {
		t.Fatalf("Hello failed after dial context cancellation: %v", err)
	}
	callCtx, cancelCall := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCall()
	var names []string
	if err := conn.BusObject().CallWithContext(callCtx, "org.freedesktop.DBus.ListNames", 0).Store(&names); err != nil {
		t.Fatalf("ListNames failed after dial context cancellation: %v", err)
	}
	if len(names) == 0 {
		t.Fatal("ListNames returned empty list")
	}
}

func TestDialP2PParseUnixAddress(t *testing.T) {
	cases := []struct {
		name    string
		address string
		want    string
		wantOK  bool
	}{
		{"path", "unix:path=/run/user/1000/at-spi/bus_0", "/run/user/1000/at-spi/bus_0", true},
		{"path with guid", "unix:guid=deadbeef,path=/tmp/cthulhu%20bus.sock", "/tmp/cthulhu bus.sock", true},
		{"abstract", "unix:abstract=/tmp/dbus-xyz,guid=abc123", "@/tmp/dbus-xyz", true},
		{"empty path", "unix:path=", "", false},
		{"empty abstract", "unix:abstract=", "", false},
		{"multi address fallback", "unix:path=/tmp/a;unix:path=/tmp/b", "", false},
		{"tcp fallback", "tcp:host=127.0.0.1,port=1234", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseUnixDBusAddress(tc.address)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseUnixDBusAddress(%q) = (%q, %v), want (%q, %v)", tc.address, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestDialP2PStalledUnixSocketNoGoroutineLeak(t *testing.T) {
	socketPath := filepath.Join(t.TempDir(), "stalled.sock")
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })

	acceptedDone := make(chan struct{})
	var conns []net.Conn
	stopAccept := make(chan struct{})
	go func() {
		defer close(acceptedDone)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			conns = append(conns, conn)
			select {
			case <-stopAccept:
				return
			default:
			}
		}
	}()
	t.Cleanup(func() {
		close(stopAccept)
		_ = listener.Close()
		<-acceptedDone
		for _, conn := range conns {
			_ = conn.Close()
		}
	})

	// Allow runtime goroutines to settle before measuring baseline.
	runtime.Gosched()
	baseline := runtime.NumGoroutine()

	address := "unix:path=" + socketPath
	const attempts = 5
	for i := range attempts {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		start := time.Now()
		conn, err := DialP2P(ctx, address)
		elapsed := time.Since(start)
		cancel()
		if conn != nil {
			_ = conn.Close()
			t.Fatalf("attempt %d: DialP2P returned conn on stalled socket", i)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("attempt %d: DialP2P err = %v, want context.DeadlineExceeded", i, err)
		}
		if elapsed > time.Second {
			t.Fatalf("attempt %d: DialP2P took %v, want prompt cancellation", i, elapsed)
		}
	}

	// Give closed conn teardown a brief moment to settle.
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if runtime.NumGoroutine() <= baseline {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("goroutine count after %d stalled DialP2P attempts = %d, want <= %d", attempts, runtime.NumGoroutine(), baseline)
}
