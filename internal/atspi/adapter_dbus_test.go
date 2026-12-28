// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

import (
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

func TestBuildDBusCacheIndex(t *testing.T) {
	root := CacheItem{
		Object: DBusObjRef{BusName: ":1.42", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/root")},
		Name:   "Root",
	}
	button := CacheItem{
		Object: DBusObjRef{BusName: ":1.42", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/button")},
		Name:   "Button",
	}
	items := []CacheItem{
		root,
		{Object: DBusObjRef{Path: dbus.ObjectPath("/missing/bus")}},
		{Object: DBusObjRef{BusName: ":1.42"}},
		button,
	}
	index := BuildDBusCacheIndex(items)
	if len(index) != 2 {
		t.Fatalf("len(BuildDBusCacheIndex) = %d, want 2", len(index))
	}
	rootID := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	buttonID := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/button"}
	if got, ok := index[rootID]; !ok || !reflect.DeepEqual(got, root) {
		t.Fatalf("root entry = %#v, %v; want %#v, true", got, ok, root)
	}
	if got, ok := index[buttonID]; !ok || !reflect.DeepEqual(got, button) {
		t.Fatalf("button entry = %#v, %v; want %#v, true", got, ok, button)
	}
}

func TestDBusCacheItem(t *testing.T) {
	adapter := &Adapter{}
	id := ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/root"}
	want := CacheItem{
		Object: DBusObjRef{BusName: id.BusName, Path: dbus.ObjectPath(id.Path)},
		Name:   "Root",
	}
	adapter.dbusCache = map[string]map[ObjectID]CacheItem{
		id.BusName: {id: want},
	}
	got, ok := adapter.DBusCacheItem(id)
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("DBusCacheItem(%v) = %#v, %v; want %#v, true", id, got, ok, want)
	}
	if got, ok := adapter.DBusCacheItem(ObjectID{BusName: ":1.99", Path: id.Path}); ok || !reflect.DeepEqual(got, CacheItem{}) {
		t.Fatalf("missing bus item = %#v, %v; want zero, false", got, ok)
	}
	if got, ok := adapter.DBusCacheItem(ObjectID{BusName: id.BusName, Path: "/missing"}); ok || !reflect.DeepEqual(got, CacheItem{}) {
		t.Fatalf("missing object item = %#v, %v; want zero, false", got, ok)
	}
	var zero Adapter
	if got, ok := zero.DBusCacheItem(id); ok || !reflect.DeepEqual(got, CacheItem{}) {
		t.Fatalf("zero adapter item = %#v, %v; want zero, false", got, ok)
	}
}

func TestPrefetchChildrenBatch(t *testing.T) {
	pathOne := dbus.ObjectPath("/org/a11y/atspi/accessible/one")
	pathTwo := dbus.ObjectPath("/org/a11y/atspi/accessible/two")
	pathThree := dbus.ObjectPath("/org/a11y/atspi/accessible/three")
	pathFail := dbus.ObjectPath("/org/a11y/atspi/accessible/fail")
	pathMalformed := dbus.ObjectPath("/org/a11y/atspi/accessible/malformed")
	pathTimeout := dbus.ObjectPath("/org/a11y/atspi/accessible/timeout")
	childA := dbus.ObjectPath("/org/a11y/atspi/accessible/a")
	childB := dbus.ObjectPath("/org/a11y/atspi/accessible/b")
	childC := dbus.ObjectPath("/org/a11y/atspi/accessible/c")
	childD := dbus.ObjectPath("/org/a11y/atspi/accessible/d")
	caller := dbusFetchTestCaller{
		call: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.BusName != ":1.42" {
				return nil, errors.New("unexpected bus")
			}
			if call.Method != accessibleGetChildrenMethod {
				return nil, errors.New("unexpected method")
			}
			switch call.Path {
			case pathOne:
				return []any{[]any{
					[]any{":1.42", childA},
					"malformed",
					[]any{":1.42"},
					[]any{int32(1), childB},
					[]any{":1.42", childB},
				}}, nil
			case pathTwo:
				return []any{[][]any{{":1.42", childC}}}, nil
			case pathThree:
				return []any{[]DBusObjRef{{BusName: ":1.42", Path: childD}}}, nil
			case pathFail:
				return nil, errors.New("remote failure")
			case pathMalformed:
				return []any{[]any{
					[]any{int32(1), nil},
					[]any{":1.42"},
					[]any{"", childA},
				}}, nil
			case pathTimeout:
				<-ctx.Done()
				return nil, ctx.Err()
			default:
				return nil, errors.New("unexpected path")
			}
		},
	}
	paths := []dbus.ObjectPath{pathOne, pathTwo, pathThree, pathFail, pathMalformed, pathTimeout}
	adapter := &Adapter{}
	results := adapter.PrefetchChildrenBatch(context.Background(), caller, ":1.42", paths, 3, 30*time.Millisecond)
	want := map[dbus.ObjectPath][]dbus.ObjectPath{
		pathOne:       {childA, childB},
		pathTwo:       {childC},
		pathThree:     {childD},
		pathMalformed: {},
	}
	if !reflect.DeepEqual(results, want) {
		t.Fatalf("PrefetchChildrenBatch = %#v, want %#v", results, want)
	}
	if _, ok := results[pathFail]; ok {
		t.Fatalf("failed path present in results: %#v", results[pathFail])
	}
	if _, ok := results[pathTimeout]; ok {
		t.Fatalf("timed-out path present in results: %#v", results[pathTimeout])
	}
}

func TestScheduleBusCacheWarm(t *testing.T) {
	if dbusWarmCooldown != 5*time.Second {
		t.Fatalf("dbusWarmCooldown = %v, want 5s", dbusWarmCooldown)
	}
	if dbusWarmTimeout != 500*time.Millisecond {
		t.Fatalf("dbusWarmTimeout = %v, want 500ms", dbusWarmTimeout)
	}

	t.Run("empty and secure", func(t *testing.T) {
		var calls atomic.Int64
		adapter := &Adapter{warmBusFunc: func(ctx context.Context, busName string) (int, error) {
			calls.Add(1)
			return 0, nil
		}}
		if adapter.scheduleBusCacheWarm("") {
			t.Fatal("scheduleBusCacheWarm(\"\") = true, want false")
		}
		adapter.secure.Store(true)
		if adapter.scheduleBusCacheWarm(":1.42") {
			t.Fatal("scheduleBusCacheWarm with secure adapter = true, want false")
		}
		if got := calls.Load(); got != 0 {
			t.Fatalf("warm runner calls = %d, want 0", got)
		}
	})

	t.Run("single flight and cooldown", func(t *testing.T) {
		var calls atomic.Int64
		started := make(chan string, 8)
		release := make(chan struct{})
		adapter := &Adapter{}
		adapter.warmBusFunc = func(ctx context.Context, busName string) (int, error) {
			calls.Add(1)
			started <- busName
			<-release
			return 1, nil
		}
		if !adapter.scheduleBusCacheWarm(":1.42") {
			t.Fatal("first schedule = false, want true")
		}
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("warm runner did not start")
		}
		if adapter.scheduleBusCacheWarm(":1.42") {
			t.Fatal("concurrent schedule for same bus = true, want false")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("runner calls while in flight = %d, want 1", got)
		}
		close(release)
		waitForWarmIdle(t, adapter, ":1.42")
		if adapter.scheduleBusCacheWarm(":1.42") {
			t.Fatal("schedule during cooldown = true, want false")
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("runner calls during cooldown = %d, want 1", got)
		}
		if !adapter.scheduleBusCacheWarm(":1.99") {
			t.Fatal("schedule for different bus = false, want true")
		}
		waitForWarmIdle(t, adapter, ":1.99")
		if got := calls.Load(); got != 2 {
			t.Fatalf("runner calls after second bus = %d, want 2", got)
		}
		adapter.dbusMutex.Lock()
		adapter.dbusWarmLast[":1.42"] = time.Now().Add(-dbusWarmCooldown - time.Second)
		adapter.dbusMutex.Unlock()
		if !adapter.scheduleBusCacheWarm(":1.42") {
			t.Fatal("schedule after cooldown expiry = false, want true")
		}
		waitForWarmIdle(t, adapter, ":1.42")
		if got := calls.Load(); got != 3 {
			t.Fatalf("runner calls after cooldown expiry = %d, want 3", got)
		}
	})
}

func waitForWarmIdle(t *testing.T, adapter *Adapter, busName string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		adapter.dbusMutex.Lock()
		busy := adapter.dbusWarmInFlight[busName]
		adapter.dbusMutex.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("warm for %q did not finish", busName)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestCloseDBusConnZeroValue(t *testing.T) {
	var adapter Adapter
	adapter.closeDBusConn()
	adapter.closeDBusConn()
	var nilAdapter *Adapter
	nilAdapter.closeDBusConn()
}
