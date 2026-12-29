// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

var (
	benchCacheItemsSink    []CacheItem
	benchCaptureResultSink GoCaptureResult
	benchSnapshotSink      GoNodeCaptureResult
	benchEventSink         Event
	benchBoolSink          bool
	benchIntSink           int
)

func benchCacheRawItems(count int) []any {
	const bus = ":1.42"
	rootPath := dbus.ObjectPath(ATSPIRootPath)
	parentPath := dbus.ObjectPath("/org/a11y/atspi/accessible/1")
	ifaces := []string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPIActionIface}
	states := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive, ATSPIStateFocusable)

	raw := make([]any, count)
	for i := range count {
		path := dbus.ObjectPath(fmt.Sprintf("/org/a11y/atspi/accessible/%d", i+1))
		parent := parentPath
		if i == 0 {
			parent = rootPath
		}
		raw[i] = []any{
			[]any{bus, path},
			[]any{bus, rootPath},
			[]any{bus, parent},
			int32(i),
			int32(i % 5),
			ifaces,
			fmt.Sprintf("Item %d", i),
			ATSPIRoleButton,
			fmt.Sprintf("Description for item %d", i),
			states,
		}
	}
	return raw
}

func BenchmarkGoCacheDecodeItems(b *testing.B) {
	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			raw := benchCacheRawItems(count)
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				items, err := DecodeCacheItems(raw)
				if err != nil {
					b.Fatalf("DecodeCacheItems failed: %v", err)
				}
				if len(items) != count {
					b.Fatalf("decoded %d items, want %d", len(items), count)
				}
				benchCacheItemsSink = items
			}
		})
	}
}

type benchGoNodeFetcher struct {
	nodes   map[ObjectID]GoNodeData
	gen     uint64
	fetches int
}

func (f *benchGoNodeFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error) {
	f.fetches++
	node, ok := f.nodes[id]
	if !ok {
		return GoNodeData{}, ErrObjectNotFound
	}
	return cloneGoNodeData(node), nil
}

func (f *benchGoNodeFetcher) ProviderGeneration(string) uint64 {
	return f.gen
}

func buildBenchTreeFetcher(count int) (*benchGoNodeFetcher, []ObjectID) {
	const bus = ":1.10"
	const branchFactor = 4

	ids := make([]ObjectID, count)
	for i := range count {
		ids[i] = NewObjectID(bus, fmt.Sprintf("/doc/n/%d", i))
	}
	nodes := make(map[ObjectID]GoNodeData, count)
	for i := range count {
		firstChild := i*branchFactor + 1
		var children []ObjectID
		if firstChild < count {
			lastChild := min(firstChild+branchFactor, count)
			children = make([]ObjectID, 0, lastChild-firstChild)
			for c := firstChild; c < lastChild; c++ {
				children = append(children, ids[c])
			}
		}
		role := "paragraph"
		if i == 0 {
			role = "document web"
		} else if len(children) > 0 {
			role = "section"
		}
		nodes[ids[i]] = GoNodeData{
			ID:         ids[i],
			Generation: 1,
			Snapshot: Snapshot{
				BusName:     bus,
				Path:        ids[i].Path,
				Role:        role,
				Name:        fmt.Sprintf("Node %d", i),
				StatesKnown: true,
				Visible:     true,
				Showing:     true,
				Sensitive:   true,
			},
			Children: children,
		}
	}
	return &benchGoNodeFetcher{nodes: nodes, gen: 1}, ids
}

func BenchmarkGoCaptureTree(b *testing.B) {
	ctx := context.Background()
	settled := func(ObjectID) bool { return true }

	for _, count := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("%d", count), func(b *testing.B) {
			fetcher, ids := buildBenchTreeFetcher(count)
			capturer := NewGoTreeCapturer(fetcher)
			opts := GoCaptureOptions{
				Root:              ids[0],
				Document:          true,
				MaxNodes:          maxTreeNodes,
				IsChildrenSettled: settled,
			}

			b.Run("cold", func(b *testing.B) {
				fetcher.fetches = 0
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					res, err := capturer.Capture(ctx, opts, nil)
					if err != nil {
						b.Fatalf("cold Capture failed: %v", err)
					}
					if len(res.Nodes) != count {
						b.Fatalf("captured %d nodes, want %d", len(res.Nodes), count)
					}
					benchCaptureResultSink = res
				}
				b.StopTimer()
				if fetcher.fetches != b.N*count {
					b.Fatalf("cold fetches = %d, want %d", fetcher.fetches, b.N*count)
				}
			})

			baseline, err := capturer.Capture(ctx, opts, nil)
			if err != nil {
				b.Fatalf("baseline Capture failed: %v", err)
			}

			b.Run("incremental_reuse", func(b *testing.B) {
				fetcher.fetches = 0
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					res, err := capturer.Capture(ctx, opts, baseline.Cached)
					if err != nil {
						b.Fatalf("incremental Capture failed: %v", err)
					}
					if len(res.Nodes) != count {
						b.Fatalf("captured %d nodes, want %d", len(res.Nodes), count)
					}
					benchCaptureResultSink = res
				}
				b.StopTimer()
				if fetcher.fetches != 0 {
					b.Fatalf("incremental fetches = %d, want 0", fetcher.fetches)
				}
			})

			trimmedPrev := make(map[ObjectID]GoCachedNode, len(baseline.Cached))
			for id, entry := range baseline.Cached {
				trimmedPrev[id] = cloneGoCachedNode(entry)
			}
			trimmedID := ids[1]
			trimmedEntry := trimmedPrev[trimmedID]
			trimmedEntry.ChildrenTrimmed = true
			trimmedPrev[trimmedID] = trimmedEntry

			b.Run("trimmed_parent", func(b *testing.B) {
				fetcher.fetches = 0
				b.ReportAllocs()
				b.ResetTimer()
				for range b.N {
					res, err := capturer.Capture(ctx, opts, trimmedPrev)
					if err != nil {
						b.Fatalf("trimmed Capture failed: %v", err)
					}
					if len(res.Nodes) != count {
						b.Fatalf("captured %d nodes, want %d", len(res.Nodes), count)
					}
					benchCaptureResultSink = res
				}
				b.StopTimer()
				if fetcher.fetches != b.N {
					b.Fatalf("trimmed fetches = %d, want %d", fetcher.fetches, b.N)
				}
			})
		})
	}
}

type benchSnapshotCaller struct {
	calls atomic.Int64

	emptyAddr  []any
	name       []any
	desc       []any
	childCount []any
	parent     []any
	role       []any
	roleName   []any
	state      []any
	attrs      []any
	ifaces     []any
	children   []any
	appRef     []any
	toolkit    []any
	version    []any
	extents    []any
	nActions   []any
	valCur     []any
	valMin     []any
	valMax     []any
	valMinInc  []any
	valText    []any
	tableRows  []any
	tableCols  []any
	actionName []any
	actionKey  []any
}

func newBenchSnapshotCaller(bus string, child1, child2 ObjectID) *benchSnapshotCaller {
	return &benchSnapshotCaller{
		emptyAddr:  []any{""},
		name:       []any{dbus.MakeVariant("Data Grid")},
		desc:       []any{dbus.MakeVariant("Primary results table")},
		childCount: []any{dbus.MakeVariant(int32(2))},
		parent:     []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})},
		role:       []any{ATSPIRoleTable},
		roleName:   []any{"table"},
		state:      []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)},
		attrs:      []any{map[string]string{"tag": "table", "id": "data-grid", "display": "table"}},
		ifaces:     []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPIValueIface, ATSPITableIface, ATSPIActionIface}},
		children: []any{[]any{
			[]any{child1.BusName, dbus.ObjectPath(child1.Path)},
			[]any{child2.BusName, dbus.ObjectPath(child2.Path)},
		}},
		appRef:     []any{[]any{bus, dbus.ObjectPath(ATSPIRootPath)}},
		toolkit:    []any{dbus.MakeVariant("Gecko")},
		version:    []any{dbus.MakeVariant("1.0")},
		extents:    []any{[]any{int32(10), int32(20), int32(640), int32(480)}},
		nActions:   []any{dbus.MakeVariant(int32(1))},
		valCur:     []any{dbus.MakeVariant(float64(42))},
		valMin:     []any{dbus.MakeVariant(float64(0))},
		valMax:     []any{dbus.MakeVariant(float64(100))},
		valMinInc:  []any{dbus.MakeVariant(float64(1))},
		valText:    []any{dbus.MakeVariant("42%")},
		tableRows:  []any{dbus.MakeVariant(int32(4))},
		tableCols:  []any{dbus.MakeVariant(int32(3))},
		actionName: []any{"click"},
		actionKey:  []any{"<Control>t"},
	}
}

func (c *benchSnapshotCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	if call.Method == ATSPIApplicationBusAddress {
		return c.emptyAddr, nil
	}
	c.calls.Add(1)
	switch call.Method {
	case dbusPropertiesGetMethod:
		iface, _ := call.Args[0].(string)
		prop, _ := call.Args[1].(string)
		switch iface {
		case ATSPIAccessibleIface:
			switch prop {
			case "Name":
				return c.name, nil
			case "Description":
				return c.desc, nil
			case "ChildCount":
				return c.childCount, nil
			case "Parent":
				return c.parent, nil
			}
		case ATSPIApplicationIface:
			switch prop {
			case "ToolkitName":
				return c.toolkit, nil
			case "Version":
				return c.version, nil
			}
		case ATSPIValueIface:
			switch prop {
			case "CurrentValue":
				return c.valCur, nil
			case "MinimumValue":
				return c.valMin, nil
			case "MaximumValue":
				return c.valMax, nil
			case "MinimumIncrement":
				return c.valMinInc, nil
			case "Text":
				return c.valText, nil
			}
		case ATSPITableIface:
			switch prop {
			case "NRows":
				return c.tableRows, nil
			case "NColumns":
				return c.tableCols, nil
			}
		case ATSPIActionIface:
			if prop == "NActions" {
				return c.nActions, nil
			}
		}
	case ATSPIAccessibleGetRole:
		return c.role, nil
	case ATSPIAccessibleGetRoleName:
		return c.roleName, nil
	case ATSPIAccessibleGetState:
		return c.state, nil
	case ATSPIAccessibleGetAttributes:
		return c.attrs, nil
	case ATSPIAccessibleGetInterfaces:
		return c.ifaces, nil
	case ATSPIAccessibleGetChildren:
		return c.children, nil
	case ATSPIAccessibleGetApplication:
		return c.appRef, nil
	case ATSPIComponentGetExtents:
		return c.extents, nil
	case atspiActionGetNameMethod:
		return c.actionName, nil
	case atspiActionGetKeyBindMethod:
		return c.actionKey, nil
	}
	return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
}

func BenchmarkGoSnapshotFetch(b *testing.B) {
	const bus = ":1.20"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/grid")
	child1 := NewObjectID(bus, "/org/a11y/atspi/accessible/c1")
	child2 := NewObjectID(bus, "/org/a11y/atspi/accessible/c2")
	ctx := context.Background()

	b.Run("cache_hit", func(b *testing.B) {
		caller := newBenchSnapshotCaller(bus, child1, child2)
		reg := NewProviderRegistry(caller)
		b.Cleanup(func() { _ = reg.Close() })
		err := reg.Cache(bus).CompleteGetItems([]CacheItem{{
			Object:      DBusObjRef{BusName: bus, Path: dbus.ObjectPath(id.Path)},
			Application: DBusObjRef{BusName: bus, Path: dbus.ObjectPath(ATSPIRootPath)},
			Parent:      DBusObjRef{BusName: bus, Path: dbus.ObjectPath(ATSPIRootPath)},
			ChildCount:  2,
			Interfaces:  []string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPIValueIface, ATSPITableIface, ATSPIActionIface},
			Name:        "Data Grid",
			Role:        ATSPIRoleTable,
			Description: "Primary results table",
			States:      encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive),
		}})
		if err != nil {
			b.Fatalf("CompleteGetItems failed: %v", err)
		}
		fetcher := NewGoSnapshotFetcher(reg)
		opts := GoSnapshotOptions{SkipApplicationMetadata: true}
		if _, err := fetcher.FetchNode(ctx, id, opts); err != nil {
			b.Fatalf("warm cache_hit FetchNode failed: %v", err)
		}
		caller.calls.Store(0)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := fetcher.FetchNode(ctx, id, opts)
			if err != nil {
				b.Fatalf("cache_hit FetchNode failed: %v", err)
			}
			if res.Snapshot.Name != "Data Grid" || len(res.Children) != 2 {
				b.Fatalf("unexpected cache_hit result: name=%q children=%d", res.Snapshot.Name, len(res.Children))
			}
			benchSnapshotSink = res
		}
		b.StopTimer()
		if got := caller.calls.Load(); got != int64(2*b.N) {
			b.Fatalf("cache_hit D-Bus calls = %d, want %d (GetAttributes + GetChildren)", got, 2*b.N)
		}
	})

	b.Run("cache_miss_batched", func(b *testing.B) {
		caller := newBenchSnapshotCaller(bus, child1, child2)
		reg := NewProviderRegistry(caller)
		b.Cleanup(func() { _ = reg.Close() })
		fetcher := NewGoSnapshotFetcher(reg)
		opts := GoSnapshotOptions{
			IncludeBounds:           true,
			IncludeDocumentMetadata: true,
			IncludeValue:            true,
		}
		if _, err := fetcher.FetchNode(ctx, id, opts); err != nil {
			b.Fatalf("warm cache_miss_batched FetchNode failed: %v", err)
		}
		caller.calls.Store(0)

		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res, err := fetcher.FetchNode(ctx, id, opts)
			if err != nil {
				b.Fatalf("cache_miss_batched FetchNode failed: %v", err)
			}
			if res.Snapshot.Name != "Data Grid" || !res.BoundsValid || !res.Snapshot.ValueKnown || res.Snapshot.TableRowCount != 4 || !res.Snapshot.SupportsClick {
				b.Fatalf("unexpected cache_miss_batched result: %+v bounds=%v", res.Snapshot, res.BoundsValid)
			}
			benchSnapshotSink = res
		}
		b.StopTimer()
		if got := caller.calls.Load(); got <= int64(2*b.N) {
			b.Fatalf("expected batched cache_miss calls > %d, got %d", 2*b.N, got)
		}
	})
}

func BenchmarkGoEventDispatch(b *testing.B) {
	fixedTime := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	fixedNow := func() time.Time { return fixedTime }

	fgWin := NewObjectID(":1.10", "/win/main")
	fgBtn := NewObjectID(":1.10", "/btn/ok")
	fgItem := NewObjectID(":1.10", "/list/item")
	bgWin := NewObjectID(":1.99", "/win/bg")
	bgBtn := NewObjectID(":1.99", "/btn/bg")

	snapshots := map[ObjectID]Snapshot{
		fgWin: {
			BusName:            fgWin.BusName,
			Path:               fgWin.Path,
			Role:               "frame",
			Name:               "Editor",
			ApplicationName:    "editor",
			ApplicationProcess: "gedit",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			Visible:            true,
		},
		fgBtn: {
			BusName:            fgBtn.BusName,
			Path:               fgBtn.Path,
			Role:               "push button",
			Name:               "OK",
			ApplicationName:    "editor",
			ApplicationProcess: "gedit",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Showing:            true,
			Visible:            true,
			Focused:            true,
		},
		fgItem: {
			BusName:            fgItem.BusName,
			Path:               fgItem.Path,
			Role:               "list item",
			Name:               "Row 1",
			ApplicationName:    "editor",
			ApplicationProcess: "gedit",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Showing:            true,
			Visible:            true,
			Selected:           true,
		},
		bgWin: {
			BusName:            bgWin.BusName,
			Path:               bgWin.Path,
			Role:               "frame",
			Name:               "Background",
			ApplicationName:    "browser",
			ApplicationProcess: "firefox",
			ApplicationPID:     5300,
			StatesKnown:        true,
			Showing:            true,
			Visible:            true,
		},
		bgBtn: {
			BusName:            bgBtn.BusName,
			Path:               bgBtn.Path,
			Role:               "push button",
			Name:               "Reload",
			ApplicationName:    "browser",
			ApplicationProcess: "firefox",
			ApplicationPID:     5300,
			StatesKnown:        true,
			Showing:            true,
			Visible:            true,
		},
	}

	fgState := GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{
				Known:       true,
				Window:      1001,
				PID:         4200,
				X:           0,
				Y:           0,
				Width:       1280,
				Height:      800,
				OuterX:      0,
				OuterY:      0,
				OuterWidth:  1280,
				OuterHeight: 800,
			},
			Epoch: 1,
		},
		Window: fgWin,
	}

	fgRaw := ATSPIEvent{
		Type:               FocusEvent,
		Source:             ATSPIObjectReference{BusName: fgBtn.BusName, Path: dbus.ObjectPath(fgBtn.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(fgWin.Path),
		PID:                4200,
		HasPID:             true,
	}
	bgRaw := ATSPIEvent{
		Type:               FocusEvent,
		Source:             ATSPIObjectReference{BusName: bgBtn.BusName, Path: dbus.ObjectPath(bgBtn.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(bgWin.Path),
		PID:                5300,
		HasPID:             true,
	}
	selRaw := ATSPIEvent{
		Type:               SelectionChangedEvent,
		Source:             ATSPIObjectReference{BusName: fgItem.BusName, Path: dbus.ObjectPath(fgItem.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(fgWin.Path),
		PID:                4200,
		HasPID:             true,
	}

	newDispatcher := func() (*GoEventDispatcher, *GoEventFilter) {
		filter := NewGoEventFilter(GoEventFilterConfig{
			Foreground: fgState,
			LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
				snap, ok := snapshots[id]
				return snap, ok
			},
		})
		dispatcher := NewGoEventDispatcher(GoEventDispatcherConfig{
			Now:    fixedNow,
			Filter: filter.AllowEvent,
		})
		return dispatcher, filter
	}

	b.Run("foreground", func(b *testing.B) {
		dispatcher, filter := newDispatcher()
		events := dispatcher.Events()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			enqueued, _, err := dispatcher.Dispatch(fgRaw, 0)
			if err != nil || !enqueued {
				b.Fatalf("foreground Dispatch failed: enqueued=%v err=%v", enqueued, err)
			}
			benchEventSink = <-events
			benchBoolSink = enqueued
		}
		b.StopTimer()
		if filter.FilteredCount() != 0 || dispatcher.Overflow() != 0 {
			b.Fatalf("unexpected filtered=%d overflow=%d", filter.FilteredCount(), dispatcher.Overflow())
		}
	})

	b.Run("background_filtered", func(b *testing.B) {
		dispatcher, filter := newDispatcher()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			enqueued, _, err := dispatcher.Dispatch(bgRaw, 0)
			if err != nil || enqueued {
				b.Fatalf("background Dispatch unexpected: enqueued=%v err=%v", enqueued, err)
			}
			benchBoolSink = enqueued
		}
		b.StopTimer()
		if got := filter.FilteredCount(); got != uint64(b.N) {
			b.Fatalf("filtered count = %d, want %d", got, b.N)
		}
	})

	b.Run("deferred_selection", func(b *testing.B) {
		dispatcher, filter := newDispatcher()
		events := dispatcher.Events()
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			selEnq, _, err := dispatcher.Dispatch(selRaw, 0)
			if err != nil || selEnq {
				b.Fatalf("selection Dispatch unexpected: enqueued=%v err=%v", selEnq, err)
			}
			fgEnq, _, err := dispatcher.Dispatch(fgRaw, 0)
			if err != nil || !fgEnq {
				b.Fatalf("flush focus Dispatch failed: enqueued=%v err=%v", fgEnq, err)
			}
			ev1 := <-events
			ev2 := <-events
			if ev1.Type != SelectionChangedEvent || ev2.Type != FocusEvent {
				b.Fatalf("unexpected event order: %q then %q", ev1.Type, ev2.Type)
			}
			benchEventSink = ev2
			benchIntSink = len(ev1.Type) + len(ev2.Type)
		}
		b.StopTimer()
		if filter.FilteredCount() != 0 || dispatcher.Overflow() != 0 {
			b.Fatalf("unexpected filtered=%d overflow=%d", filter.FilteredCount(), dispatcher.Overflow())
		}
	})
}

type benchSimulatedRTTFetcher struct {
	delay time.Duration
	gen   uint64

	mu      sync.Mutex
	nodes   map[ObjectID]GoNodeData
	fetches int
}

func (f *benchSimulatedRTTFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error) {
	if err := ctx.Err(); err != nil {
		return GoNodeData{}, err
	}
	if f.delay > 0 {
		time.Sleep(f.delay)
	}
	f.mu.Lock()
	f.fetches++
	node, ok := f.nodes[id]
	f.mu.Unlock()
	if !ok {
		return GoNodeData{}, ErrObjectNotFound
	}
	return cloneGoNodeData(node), nil
}

func (f *benchSimulatedRTTFetcher) ProviderGeneration(string) uint64 {
	return f.gen
}

func (f *benchSimulatedRTTFetcher) resetFetches() {
	f.mu.Lock()
	f.fetches = 0
	f.mu.Unlock()
}

func (f *benchSimulatedRTTFetcher) fetchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fetches
}

func BenchmarkGoCaptureTreeSimulatedRTT(b *testing.B) {
	const (
		nodeCount = 1000
		ipcDelay  = 100 * time.Microsecond
	)
	ctx := context.Background()
	settled := func(ObjectID) bool { return true }

	base, ids := buildBenchTreeFetcher(nodeCount)
	fetcher := &benchSimulatedRTTFetcher{
		delay: ipcDelay,
		gen:   base.gen,
		nodes: base.nodes,
	}
	capturer := NewGoTreeCapturer(fetcher)
	opts := GoCaptureOptions{
		Root:              ids[0],
		Document:          true,
		MaxNodes:          maxTreeNodes,
		IsChildrenSettled: settled,
	}

	fetcher.resetFetches()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		res, err := capturer.Capture(ctx, opts, nil)
		if err != nil {
			b.Fatalf("simulated RTT Capture failed: %v", err)
		}
		if len(res.Nodes) != nodeCount {
			b.Fatalf("captured %d nodes, want %d", len(res.Nodes), nodeCount)
		}
		benchCaptureResultSink = res
	}
	b.StopTimer()
	if got := fetcher.fetchCount(); got != b.N*nodeCount {
		b.Fatalf("simulated RTT fetches = %d, want %d", got, b.N*nodeCount)
	}
}

func BenchmarkGoEventFlood(b *testing.B) {
	const (
		noiseCount = 1000
		realCount  = 10
	)
	fixedTime := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	fixedNow := func() time.Time { return fixedTime }

	fgWin := NewObjectID(":1.10", "/win/main")
	fgBtn := NewObjectID(":1.10", "/btn/ok")
	snapshots := map[ObjectID]Snapshot{
		fgWin: {
			BusName:            fgWin.BusName,
			Path:               fgWin.Path,
			Role:               "frame",
			Name:               "Editor",
			ApplicationName:    "editor",
			ApplicationProcess: "gedit",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			Visible:            true,
		},
		fgBtn: {
			BusName:            fgBtn.BusName,
			Path:               fgBtn.Path,
			Role:               "push button",
			Name:               "OK",
			ApplicationName:    "editor",
			ApplicationProcess: "gedit",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Showing:            true,
			Visible:            true,
			Focused:            true,
		},
	}
	fgState := GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{
				Known:       true,
				Window:      1001,
				PID:         4200,
				Width:       1280,
				Height:      800,
				OuterWidth:  1280,
				OuterHeight: 800,
			},
			Epoch: 1,
		},
		Window: fgWin,
	}

	noiseRaw := ATSPIEvent{
		Type:               "object:property-change:accessible-parent",
		Source:             ATSPIObjectReference{BusName: fgBtn.BusName, Path: dbus.ObjectPath(fgBtn.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(fgWin.Path),
		PID:                4200,
		HasPID:             true,
	}
	focusRaw := ATSPIEvent{
		Type:               FocusEvent,
		Source:             ATSPIObjectReference{BusName: fgBtn.BusName, Path: dbus.ObjectPath(fgBtn.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(fgWin.Path),
		PID:                4200,
		HasPID:             true,
	}
	stateFocusedRaw := ATSPIEvent{
		Type:               FocusedStateEvent,
		Detail1:            1,
		Source:             ATSPIObjectReference{BusName: fgBtn.BusName, Path: dbus.ObjectPath(fgBtn.Path)},
		HasSource:          true,
		TopLevelObjectPath: dbus.ObjectPath(fgWin.Path),
		PID:                4200,
		HasPID:             true,
	}

	// Build flood stream: 1,000 non-semantic noise events + 10 real focus events.
	const realStride = noiseCount / realCount
	flood := make([]ATSPIEvent, 0, noiseCount+realCount)
	realInserted := 0
	for i := range noiseCount {
		flood = append(flood, noiseRaw)
		if (i+1)%realStride == 0 && realInserted < realCount {
			if realInserted%2 == 0 {
				flood = append(flood, focusRaw)
			} else {
				flood = append(flood, stateFocusedRaw)
			}
			realInserted++
		}
	}

	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: fgState,
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			snap, ok := snapshots[id]
			return snap, ok
		},
	})
	dispatcher := NewGoEventDispatcher(GoEventDispatcherConfig{
		Now:    fixedNow,
		Filter: filter.AllowEvent,
	})
	events := dispatcher.Events()

	var totalEnqueued, totalDropped int
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		enqueuedIter := 0
		droppedIter := 0
		for _, raw := range flood {
			enqueued, _, err := dispatcher.Dispatch(raw, 0)
			if err != nil {
				b.Fatalf("flood Dispatch failed: %v", err)
			}
			if enqueued {
				enqueuedIter++
				benchEventSink = <-events
			} else {
				droppedIter++
			}
			benchBoolSink = enqueued
		}
		if enqueuedIter != realCount || droppedIter != noiseCount {
			b.Fatalf("flood iteration enqueued=%d dropped=%d, want enqueued=%d dropped=%d", enqueuedIter, droppedIter, realCount, noiseCount)
		}
		totalEnqueued += enqueuedIter
		totalDropped += droppedIter
		benchIntSink = totalEnqueued + totalDropped
	}
	b.StopTimer()
	if got := dispatcher.Overflow(); got != 0 {
		b.Fatalf("flood overflow = %d, want 0", got)
	}
	if got := filter.FilteredCount(); got != 0 {
		b.Fatalf("flood filter.FilteredCount() = %d, want 0 (noise dropped before filter)", got)
	}
	if totalEnqueued != b.N*realCount || totalDropped != b.N*noiseCount {
		b.Fatalf("flood totals enqueued=%d dropped=%d, want %d/%d", totalEnqueued, totalDropped, b.N*realCount, b.N*noiseCount)
	}
}
