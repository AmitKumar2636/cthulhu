// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

type fakeGoNodeFetcher struct {
	mu    sync.Mutex
	nodes map[ObjectID]GoNodeData
	errs  map[ObjectID]error
	gen   atomic.Uint64
	calls map[ObjectID]int
	hook  func(id ObjectID, callCount int)
}

func newFakeGoNodeFetcher() *fakeGoNodeFetcher {
	f := &fakeGoNodeFetcher{
		nodes: make(map[ObjectID]GoNodeData),
		errs:  make(map[ObjectID]error),
		calls: make(map[ObjectID]int),
	}
	f.gen.Store(1)
	return f
}

func (f *fakeGoNodeFetcher) put(id ObjectID, role string, children ...ObjectID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[id] = GoNodeData{
		ID:         id,
		Generation: f.gen.Load(),
		Snapshot:   Snapshot{BusName: id.BusName, Path: id.Path, Role: role},
		Children:   append([]ObjectID(nil), children...),
	}
}

func (f *fakeGoNodeFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error) {
	if err := ctx.Err(); err != nil {
		return GoNodeData{}, err
	}
	f.mu.Lock()
	f.calls[id]++
	callCount := f.calls[id]
	hook := f.hook
	errVal, hasErr := f.errs[id]
	node, hasNode := f.nodes[id]
	f.mu.Unlock()
	if hook != nil {
		hook(id, callCount)
	}
	if err := ctx.Err(); err != nil {
		return GoNodeData{}, err
	}
	if hasErr {
		return GoNodeData{}, errVal
	}
	if !hasNode {
		return GoNodeData{}, ErrObjectNotFound
	}
	return cloneGoNodeData(node), nil
}

func (f *fakeGoNodeFetcher) ProviderGeneration(string) uint64 {
	return f.gen.Load()
}

func TestGoCaptureCycleGuardFirstEdgeWins(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	a := NewObjectID(":1.10", "/a")
	b := NewObjectID(":1.10", "/b")
	shared := NewObjectID(":1.10", "/shared")

	f.put(root, "document web", a, b, root)
	f.put(a, "section", shared)
	f.put(b, "section", shared, a)
	f.put(shared, "paragraph")

	capturer := NewGoTreeCapturer(f)
	res, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true}, nil)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if _, err := validateTree(root, res.Nodes); err != nil {
		t.Fatalf("captured tree is invalid: %v", err)
	}
	byID := make(map[ObjectID]TreeNode, len(res.Nodes))
	for _, n := range res.Nodes {
		byID[n.Snapshot.ID()] = n
	}
	if !slices.Equal(byID[root].Children, []ObjectID{a, b}) {
		t.Fatalf("root children = %v, want [%v %v]", byID[root].Children, a, b)
	}
	if !slices.Equal(byID[a].Children, []ObjectID{shared}) {
		t.Fatalf("a children = %v, want [%v]", byID[a].Children, shared)
	}
	if len(byID[b].Children) != 0 {
		t.Fatalf("b children = %v, want empty (shared and a already owned)", byID[b].Children)
	}
}

func TestGoCaptureDeepLinearTreeBoundedIterativeDFS(t *testing.T) {
	f := newFakeGoNodeFetcher()
	const depth = 5000
	ids := make([]ObjectID, depth)
	for i := range depth {
		ids[i] = NewObjectID(":1.10", fmt.Sprintf("/n/%d", i))
	}
	for i := range depth {
		if i+1 < depth {
			f.put(ids[i], "section", ids[i+1])
		} else {
			f.put(ids[i], "paragraph")
		}
	}
	capturer := NewGoTreeCapturer(f)
	res, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: ids[0], Document: true}, nil)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if len(res.Nodes) != depth {
		t.Fatalf("captured %d nodes, want %d", len(res.Nodes), depth)
	}
}

func TestGoCaptureMaxNodesLimit(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	c1 := NewObjectID(":1.10", "/c1")
	c2 := NewObjectID(":1.10", "/c2")
	f.put(root, "document web", c1, c2)
	f.put(c1, "paragraph")
	f.put(c2, "paragraph")

	capturer := NewGoTreeCapturer(f)
	_, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true, MaxNodes: 2}, nil)
	if !errors.Is(err, ErrInvalidTree) {
		t.Fatalf("err = %v, want ErrInvalidTree", err)
	}
}

func TestGoCaptureIncrementalReuseAndUnsettledParent(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	keep := NewObjectID(":1.10", "/keep")
	dirty := NewObjectID(":1.10", "/dirty")
	trimmed := NewObjectID(":1.10", "/trimmed")
	newChild := NewObjectID(":1.10", "/new")

	f.put(root, "document web", keep, dirty, trimmed)
	f.put(keep, "paragraph")
	f.put(dirty, "paragraph")
	f.put(trimmed, "section", newChild)
	f.put(newChild, "paragraph")

	capturer := NewGoTreeCapturer(f)
	first, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true}, nil)
	if err != nil {
		t.Fatalf("initial capture failed: %v", err)
	}

	prev := first.Cached
	entry := prev[dirty]
	entry.SnapshotInvalid = true
	prev[dirty] = entry
	trimmedEntry := prev[trimmed]
	trimmedEntry.ChildrenTrimmed = true
	prev[trimmed] = trimmedEntry

	// Add a new sibling under trimmed to verify trimmed parents are never reused.
	added := NewObjectID(":1.10", "/added")
	f.put(trimmed, "section", newChild, added)
	f.put(added, "paragraph")

	clear(f.calls)
	second, err := capturer.Capture(context.Background(), GoCaptureOptions{
		Root:     root,
		Document: true,
		IsChildrenSettled: func(id ObjectID) bool {
			return id != keep
		},
	}, prev)
	if err != nil {
		t.Fatalf("incremental capture failed: %v", err)
	}
	if f.calls[root] != 0 {
		t.Fatalf("clean settled root fetched %d times, want 0", f.calls[root])
	}
	if f.calls[keep] != 1 {
		t.Fatalf("unsettled node keep fetched %d times, want 1", f.calls[keep])
	}
	if f.calls[dirty] != 1 {
		t.Fatalf("dirty node fetched %d times, want 1", f.calls[dirty])
	}
	if f.calls[trimmed] != 1 {
		t.Fatalf("trimmed parent fetched %d times, want 1", f.calls[trimmed])
	}
	if f.calls[added] != 1 {
		t.Fatalf("added child fetched %d times, want 1", f.calls[added])
	}
	if f.calls[newChild] != 0 {
		t.Fatalf("clean child of trimmed parent fetched %d times, want 0", f.calls[newChild])
	}
	if _, ok := second.Cached[added]; !ok {
		t.Fatalf("expected added child in second capture")
	}
}

func TestGoCaptureStaleParentSingleRetry(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	parent := NewObjectID(":1.10", "/parent")
	oldChild := NewObjectID(":1.10", "/old")
	newChild := NewObjectID(":1.10", "/new")

	f.put(root, "document web", parent)
	f.put(parent, "section", oldChild)
	f.put(oldChild, "paragraph")

	capturer := NewGoTreeCapturer(f)
	first, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true}, nil)
	if err != nil {
		t.Fatalf("first capture failed: %v", err)
	}

	// Provider replaces oldChild with newChild without sending children-changed
	// for parent; only oldChild itself is invalidated.
	f.put(parent, "section", newChild)
	f.put(newChild, "paragraph")
	delete(f.nodes, oldChild)
	f.nodes[oldChild] = GoNodeData{
		ID:         oldChild,
		Generation: f.gen.Load(),
		Snapshot:   Snapshot{BusName: oldChild.BusName, Path: oldChild.Path, Role: "paragraph", Defunct: true},
	}
	prev := first.Cached
	staleChild := prev[oldChild]
	staleChild.SnapshotInvalid = true
	prev[oldChild] = staleChild

	clear(f.calls)
	res, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true}, prev)
	if err != nil {
		t.Fatalf("retry capture failed: %v", err)
	}
	if !res.Retried {
		t.Fatalf("expected Retried=true")
	}
	if !slices.Equal(res.StaleParents, []ObjectID{parent}) {
		t.Fatalf("StaleParents = %v, want [%v]", res.StaleParents, parent)
	}
	if f.calls[parent] != 1 {
		t.Fatalf("parent fetched %d times, want 1 (single retry)", f.calls[parent])
	}
	if _, ok := res.Cached[newChild]; !ok {
		t.Fatalf("expected replacement child %v in result", newChild)
	}
	if _, ok := res.Cached[oldChild]; ok {
		t.Fatalf("defunct child %v should be dropped", oldChild)
	}
	if _, err := validateTree(root, res.Nodes); err != nil {
		t.Fatalf("retried tree is invalid: %v", err)
	}
}

func TestGoCapturePartialPrefixDocumentVsAtomicModes(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	c1 := NewObjectID(":1.10", "/c1")
	c2 := NewObjectID(":1.10", "/c2")
	f.put(root, "document web", c1, c2)
	f.put(c1, "paragraph")
	f.put(c2, "paragraph")

	// Semantic document capture returns partial prefix on cancellation.
	docCtx, docCancel := context.WithCancel(context.Background())
	f.hook = func(id ObjectID, _ int) {
		if id == c1 {
			docCancel()
		}
	}
	capturer := NewGoTreeCapturer(f)
	res, err := capturer.Capture(docCtx, GoCaptureOptions{Root: root, Document: true, DocumentText: false}, nil)
	if err != nil {
		t.Fatalf("document capture returned error instead of partial prefix: %v", err)
	}
	if !res.Partial {
		t.Fatalf("expected Partial=true")
	}
	if len(res.Nodes) != 1 || !res.Nodes[0].ChildrenUnavailable || len(res.Nodes[0].Children) != 0 {
		t.Fatalf("unexpected partial root: %+v", res.Nodes)
	}
	if _, err := validateTree(root, res.Nodes); err != nil {
		t.Fatalf("partial tree failed validateTree: %v", err)
	}

	// DocumentText capture stays atomic.
	textCtx, textCancel := context.WithCancel(context.Background())
	f.hook = func(id ObjectID, _ int) {
		if id == c1 {
			textCancel()
		}
	}
	if _, err := capturer.Capture(textCtx, GoCaptureOptions{Root: root, Document: true, DocumentText: true}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("DocumentText err = %v, want context.Canceled", err)
	}

	// Flat review capture stays atomic.
	revCtx, revCancel := context.WithCancel(context.Background())
	f.hook = func(id ObjectID, _ int) {
		if id == c1 {
			revCancel()
		}
	}
	if _, err := capturer.Capture(revCtx, GoCaptureOptions{Root: root, ReviewBusName: ":1.10"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("review err = %v, want context.Canceled", err)
	}
}

func TestGoCapturePrepareCacheOrderAndCancellation(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	f.put(root, "document web")

	var events []string
	capturer := NewGoTreeCapturer(f)
	_, err := capturer.Capture(context.Background(), GoCaptureOptions{
		Root:     root,
		Document: true,
		PrepareCache: func(ctx context.Context, r ObjectID) error {
			if r != root {
				t.Fatalf("PrepareCache root = %v, want %v", r, root)
			}
			events = append(events, "prepare")
			return nil
		},
		RecordStage: func(stage string, id ObjectID, duration time.Duration) {
			events = append(events, stage)
		},
	}, nil)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if len(events) < 2 || events[0] != "prepare" || events[1] != "cache-preparation" {
		t.Fatalf("events = %v, want prepare before walk", events)
	}

	clear(f.calls)
	ctx, cancel := context.WithCancel(context.Background())
	_, err = capturer.Capture(ctx, GoCaptureOptions{
		Root:     root,
		Document: true,
		PrepareCache: func(ctx context.Context, _ ObjectID) error {
			cancel()
			return ctx.Err()
		},
	}, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if f.calls[root] != 0 {
		t.Fatalf("walk executed after PrepareCache cancellation: %v", f.calls)
	}
}

func TestGoCaptureProviderGenerationChangeAborts(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.10", "/root")
	child := NewObjectID(":1.10", "/child")
	f.put(root, "document web", child)
	f.put(child, "paragraph")
	f.hook = func(id ObjectID, _ int) {
		if id == root {
			f.gen.Store(2)
		}
	}

	capturer := NewGoTreeCapturer(f)
	_, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, Document: true}, nil)
	if !errors.Is(err, ErrProviderGenerationChanged) {
		t.Fatalf("err = %v, want ErrProviderGenerationChanged", err)
	}
}

type fakeVisibleTextNode struct {
	role      uint32
	roleName  string
	name      string
	states    []uint32
	ifaces    []string
	bounds    Rectangle
	text      string
	caret     int32
	charCount int32 // if > 0, overrides utf8.RuneCountInString(text)
	lines     []fakeTextLine
	lineErr   error
	extErr    error
	onTextOp  func(method string)
}

type fakeTextLine struct {
	text   string
	start  int32
	end    int32
	bounds Rectangle
}

func newFakeVisibleTextCaller(t *testing.T, id ObjectID, node fakeVisibleTextNode) *snapshotFakeCaller {
	t.Helper()
	return &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			if string(call.Path) == ATSPIRootPath {
				if call.Method == dbusPropertiesGetMethod {
					return []any{dbus.MakeVariant("fake-app")}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			}
			if string(call.Path) != id.Path {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}
			}
			switch call.Method {
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				switch {
				case iface == ATSPIAccessibleIface && prop == "Name":
					return []any{dbus.MakeVariant(node.name)}, nil
				case iface == ATSPIAccessibleIface && prop == "Description":
					return []any{dbus.MakeVariant("")}, nil
				case iface == ATSPIAccessibleIface && prop == "ChildCount":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case iface == ATSPIAccessibleIface && prop == "Parent":
					return []any{dbus.MakeVariant([]any{id.BusName, dbus.ObjectPath(ATSPIRootPath)})}, nil
				case iface == ATSPITextIface && prop == atspiTextCharacterCount:
					count := node.charCount
					if count == 0 {
						count = int32(utf8.RuneCountInString(node.text))
					}
					return []any{dbus.MakeVariant(count)}, nil
				case iface == ATSPITextIface && prop == atspiTextCaretOffset:
					if node.onTextOp != nil {
						node.onTextOp(call.Method)
					}
					return []any{dbus.MakeVariant(node.caret)}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{node.role}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{node.roleName}, nil
			case ATSPIAccessibleGetState:
				return []any{append([]uint32(nil), node.states...)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{append([]string(nil), node.ifaces...)}, nil
			case ATSPIAccessibleGetApplication:
				return []any{[]any{id.BusName, dbus.ObjectPath(ATSPIRootPath)}}, nil
			case ATSPIComponentGetExtents:
				b := node.bounds
				return []any{[]any{b.X, b.Y, b.Width, b.Height}}, nil
			case ATSPITextGetStringAtOffset:
				if node.onTextOp != nil {
					node.onTextOp(call.Method)
				}
				if node.lineErr != nil {
					return nil, node.lineErr
				}
				offset, _ := call.Args[0].(int32)
				for _, line := range node.lines {
					if offset >= line.start && offset < line.end {
						return []any{line.text, line.start, line.end}, nil
					}
				}
				return []any{"", int32(-1), int32(-1)}, nil
			case ATSPITextGetText:
				if node.onTextOp != nil {
					node.onTextOp(call.Method)
				}
				start, _ := call.Args[0].(int32)
				end, _ := call.Args[1].(int32)
				runes := []rune(node.text)
				if start < 0 || int(start) >= len(runes) {
					return []any{""}, nil
				}
				if int(end) > len(runes) {
					end = int32(len(runes))
				}
				return []any{string(runes[start:end])}, nil
			case ATSPITextGetRangeExtents:
				if node.onTextOp != nil {
					node.onTextOp(call.Method)
				}
				if node.extErr != nil {
					return nil, node.extErr
				}
				start, _ := call.Args[0].(int32)
				end, _ := call.Args[1].(int32)
				var union Rectangle
				for _, line := range node.lines {
					if line.end <= start || line.start >= end {
						continue
					}
					b := line.bounds
					if !b.Valid() {
						continue
					}
					if !union.Valid() {
						union = b
						continue
					}
					left := min(union.X, b.X)
					top := min(union.Y, b.Y)
					right := max(union.X+union.Width, b.X+b.Width)
					bottom := max(union.Y+union.Height, b.Y+b.Height)
					union = Rectangle{X: left, Y: top, Width: right - left, Height: bottom - top}
				}
				if !union.Valid() {
					return []any{[]any{int32(0), int32(0), int32(0), int32(0)}}, nil
				}
				return []any{[]any{union.X, union.Y, union.Width, union.Height}}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}
}

func TestGoCaptureVisibleTextGTKLabelAndVTETerminal(t *testing.T) {
	states := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)
	ifaces := []string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface}

	t.Run("GTK label review mode", func(t *testing.T) {
		id := NewObjectID(":1.40", "/org/gtk/label")
		const text = "Café 猫\nSecond line"
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleLabel,
			roleName: "label",
			name:     "Review text probe",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 10, Y: 20, Width: 200, Height: 40},
			text:     text,
			caret:    5,
			lines: []fakeTextLine{
				{text: "Café 猫\n", start: 0, end: 7, bounds: Rectangle{X: 10, Y: 20, Width: 120, Height: 20}},
				{text: "Second line", start: 7, end: 18, bounds: Rectangle{X: 10, Y: 40, Width: 160, Height: 20}},
			},
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if !data.Text.Known || data.Text.Limited || data.Text.Issue != "" {
			t.Fatalf("unexpected VisibleText state: %+v", data.Text)
		}
		if !data.Text.CaretKnown || data.Text.CaretOffset != 5 {
			t.Fatalf("caret = (%v, %d), want (true, 5)", data.Text.CaretKnown, data.Text.CaretOffset)
		}
		if len(data.Text.Ranges) != 2 {
			t.Fatalf("len(Ranges) = %d, want 2: %+v", len(data.Text.Ranges), data.Text.Ranges)
		}
		if data.Text.Ranges[0].Text != "Café 猫" || data.Text.Ranges[0].Start != 0 || data.Text.Ranges[0].End != 6 {
			t.Fatalf("range[0] = %+v", data.Text.Ranges[0])
		}
		if data.Text.Ranges[0].Bounds != (Rectangle{X: 10, Y: 20, Width: 120, Height: 20}) {
			t.Fatalf("range[0].Bounds = %+v", data.Text.Ranges[0].Bounds)
		}
		if data.Text.Ranges[1].Text != "Second line" || data.Text.Ranges[1].Start != 7 || data.Text.Ranges[1].End != 18 {
			t.Fatalf("range[1] = %+v", data.Text.Ranges[1])
		}
		if !data.Text.valid(data.Geometry) {
			t.Fatalf("VisibleText failed tree validation: text=%+v geom=%+v", data.Text, data.Geometry)
		}
	})

	t.Run("VTE terminal review mode", func(t *testing.T) {
		id := NewObjectID(":1.41", "/org/vte/term")
		const text = "Café 猫\n\nSecond line"
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleTerminal,
			roleName: "terminal",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 300, Height: 60},
			text:     text,
			caret:    8,
			lines: []fakeTextLine{
				{text: "Café 猫\n", start: 0, end: 7, bounds: Rectangle{X: 0, Y: 0, Width: 120, Height: 20}},
				{text: "\n", start: 7, end: 8, bounds: Rectangle{X: 0, Y: 20, Width: 10, Height: 20}},
				{text: "Second line", start: 8, end: 19, bounds: Rectangle{X: 0, Y: 40, Width: 180, Height: 20}},
			},
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if !data.Text.Known || data.Text.Limited {
			t.Fatalf("unexpected VisibleText state: %+v", data.Text)
		}
		if !data.Text.CaretKnown || data.Text.CaretOffset != 8 {
			t.Fatalf("caret = (%v, %d), want (true, 8)", data.Text.CaretKnown, data.Text.CaretOffset)
		}
		if len(data.Text.Ranges) != 3 {
			t.Fatalf("len(Ranges) = %d, want 3: %+v", len(data.Text.Ranges), data.Text.Ranges)
		}
		if data.Text.Ranges[1].Text != "\n" {
			t.Fatalf("blank terminal row = %+v, want newline range", data.Text.Ranges[1])
		}
		if !data.Text.valid(data.Geometry) {
			t.Fatalf("VisibleText failed tree validation: text=%+v geom=%+v", data.Text, data.Geometry)
		}
	})

	t.Run("DocumentText mode populates VisibleText", func(t *testing.T) {
		id := NewObjectID(":1.42", "/org/doc/p")
		const text = "Hello world"
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleParagraph,
			roleName: "paragraph",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 5, Y: 5, Width: 150, Height: 20},
			text:     text,
			caret:    3,
			lines: []fakeTextLine{
				{text: text, start: 0, end: int32(utf8.RuneCountInString(text)), bounds: Rectangle{X: 5, Y: 5, Width: 150, Height: 20}},
			},
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:         id,
			Document:     true,
			DocumentText: true,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if !data.Text.Known || len(data.Text.Ranges) != 1 || data.Text.Ranges[0].Text != text {
			t.Fatalf("unexpected DocumentText VisibleText: %+v", data.Text)
		}
		if !data.Text.CaretKnown || data.Text.CaretOffset != 3 {
			t.Fatalf("caret = (%v, %d), want (true, 3)", data.Text.CaretKnown, data.Text.CaretOffset)
		}
		if !data.Text.valid(data.Geometry) {
			t.Fatalf("DocumentText VisibleText failed validation: %+v", data.Text)
		}
	})
}

func TestGoCaptureVisibleTextSkipsPasswordAndIncludeTextFalseAndEmpty(t *testing.T) {
	states := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)
	ifaces := []string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface}

	t.Run("password node leaves VisibleText empty", func(t *testing.T) {
		id := NewObjectID(":1.50", "/org/gtk/password")
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRolePasswordText,
			roleName: "password text",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 120, Height: 20},
			text:     "super-secret",
			caret:    4,
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if data.Text.Known || data.Text.Limited || len(data.Text.Ranges) != 0 || data.Text.CaretKnown {
			t.Fatalf("password node leaked VisibleText: %+v", data.Text)
		}
		if caller.countMethod(ATSPITextGetStringAtOffset, "") != 0 ||
			caller.countMethod(ATSPITextGetText, "") != 0 ||
			caller.countMethod(ATSPITextGetRangeExtents, "") != 0 ||
			caller.countMethod(dbusPropertiesGetMethod, atspiTextCaretOffset) != 0 {
			t.Fatalf("password node issued forbidden text D-Bus calls: %+v", caller.recorded())
		}
	})

	t.Run("IncludeText false skips VisibleText D-Bus calls", func(t *testing.T) {
		id := NewObjectID(":1.51", "/org/doc/node")
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleParagraph,
			roleName: "paragraph",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 120, Height: 20},
			text:     "Hello world",
			caret:    2,
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:         id,
			Document:     true,
			DocumentText: false,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if data.Text.Known || len(data.Text.Ranges) != 0 || data.Text.CaretKnown {
			t.Fatalf("expected empty VisibleText when IncludeText=false, got %+v", data.Text)
		}
		if caller.countMethod(ATSPITextGetStringAtOffset, "") != 0 ||
			caller.countMethod(ATSPITextGetRangeExtents, "") != 0 ||
			caller.countMethod(dbusPropertiesGetMethod, atspiTextCaretOffset) != 0 {
			t.Fatalf("IncludeText=false issued VisibleText D-Bus calls: %+v", caller.recorded())
		}
	})

	t.Run("CharacterCount zero skips VisibleText D-Bus calls", func(t *testing.T) {
		id := NewObjectID(":1.52", "/org/gtk/empty")
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleLabel,
			roleName: "label",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 120, Height: 20},
			text:     "",
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if data.Text.Known || len(data.Text.Ranges) != 0 || data.Text.CaretKnown {
			t.Fatalf("expected empty VisibleText for empty node, got %+v", data.Text)
		}
		if caller.countMethod(ATSPITextGetStringAtOffset, "") != 0 ||
			caller.countMethod(ATSPITextGetRangeExtents, "") != 0 ||
			caller.countMethod(dbusPropertiesGetMethod, atspiTextCaretOffset) != 0 {
			t.Fatalf("empty text node issued VisibleText D-Bus calls: %+v", caller.recorded())
		}
	})
}

func TestGoCaptureVisibleTextLargeTerminalAndProviderErrorAndCancel(t *testing.T) {
	states := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)
	ifaces := []string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface}

	t.Run("large terminal caps cleanly with Limited true", func(t *testing.T) {
		id := NewObjectID(":1.60", "/org/vte/large")
		const bigCount = maxReviewCharacters + 10000
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:      ATSPIRoleTerminal,
			roleName:  "terminal",
			states:    states,
			ifaces:    ifaces,
			bounds:    Rectangle{X: 0, Y: 0, Width: 800, Height: 600},
			charCount: bigCount,
			text:      strings.Repeat("a", 16), // handled via special GetText below
			extErr:    dbus.Error{Name: "org.freedesktop.DBus.Error.NotSupported"},
			lineErr:   dbus.Error{Name: "org.freedesktop.DBus.Error.NotSupported"},
		})
		origHandle := caller.handle
		caller.handle = func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPITextGetText {
				return []any{"x"}, nil
			}
			return origHandle(ctx, call)
		}
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode failed on large terminal: %v", err)
		}
		if !data.Text.Limited || data.Text.Known || data.Text.Issue == "" {
			t.Fatalf("expected Limited=true with Issue, got %+v", data.Text)
		}
		if len(data.Text.Ranges) != 0 {
			t.Fatalf("expected no partial ranges on limited capture, got %+v", data.Text.Ranges)
		}
		if !data.Text.valid(data.Geometry) {
			t.Fatalf("limited VisibleText failed validation: %+v", data.Text)
		}
	})

	t.Run("optional text range error sets Limited without failing node capture", func(t *testing.T) {
		id := NewObjectID(":1.61", "/org/gtk/broken")
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleLabel,
			roleName: "label",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 100, Height: 20},
			text:     "Some text",
			lineErr:  dbus.Error{Name: "org.freedesktop.DBus.Error.Failed", Body: []any{"boom"}},
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		data, err := adapter.FetchNode(context.Background(), id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if err != nil {
			t.Fatalf("FetchNode must not fail on optional text error: %v", err)
		}
		if !data.Text.Limited || data.Text.Issue != TextProviderFailure || data.Text.Known {
			t.Fatalf("expected Limited=true Issue=TextProviderFailure, got %+v", data.Text)
		}
		if !data.Text.valid(data.Geometry) {
			t.Fatalf("failed VisibleText failed validation: %+v", data.Text)
		}
	})

	t.Run("context cancellation during text capture returns ctx error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		id := NewObjectID(":1.62", "/org/gtk/cancel")
		caller := newFakeVisibleTextCaller(t, id, fakeVisibleTextNode{
			role:     ATSPIRoleLabel,
			roleName: "label",
			states:   states,
			ifaces:   ifaces,
			bounds:   Rectangle{X: 0, Y: 0, Width: 100, Height: 20},
			text:     "Cancel me",
			onTextOp: func(string) {
				cancel()
			},
		})
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		adapter := NewGoSnapshotNodeFetcher(fetcher)

		_, err := adapter.FetchNode(ctx, id, GoCaptureOptions{
			Root:          id,
			ReviewBusName: id.BusName,
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestGoPipelineConcurrentPrefetchAndPeakConcurrency(t *testing.T) {
	f := newFakeGoNodeFetcher()
	root := NewObjectID(":1.70", "/root")
	const numChildren = 6
	children := make([]ObjectID, numChildren)
	for i := range numChildren {
		children[i] = NewObjectID(":1.70", fmt.Sprintf("/c/%d", i))
		f.put(children[i], "paragraph")
	}
	f.put(root, "document web", children...)

	var inFlight atomic.Int32
	var peak atomic.Int32
	entered := make(chan struct{}, numChildren)
	release := make(chan struct{})
	var releaseOnce sync.Once

	f.hook = func(id ObjectID, _ int) {
		if id == root {
			return
		}
		cur := inFlight.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		entered <- struct{}{}
		<-release
		inFlight.Add(-1)
	}

	go func() {
		// Wait until at least 3 children are concurrently inside FetchNode.
		for range 3 {
			<-entered
		}
		releaseOnce.Do(func() { close(release) })
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	capturer := NewGoTreeCapturer(f)
	res, err := capturer.Capture(ctx, GoCaptureOptions{
		Root:            root,
		Document:        true,
		PrefetchWorkers: 4,
	}, nil)
	releaseOnce.Do(func() { close(release) })
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if peak.Load() < 3 {
		t.Fatalf("peak concurrency = %d, want >= 3", peak.Load())
	}
	if inFlight.Load() != 0 {
		t.Fatalf("leaked %d in-flight FetchNode calls", inFlight.Load())
	}
	if len(res.Nodes) != 1+numChildren {
		t.Fatalf("len(Nodes) = %d, want %d", len(res.Nodes), 1+numChildren)
	}
	if _, err := validateTree(root, res.Nodes); err != nil {
		t.Fatalf("captured tree invalid: %v", err)
	}
}

func TestGoPipelineDeterministicDFSOrderMatchesSequential(t *testing.T) {
	build := func() (*fakeGoNodeFetcher, ObjectID) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.71", "/root")
		a := NewObjectID(":1.71", "/a")
		b := NewObjectID(":1.71", "/b")
		c := NewObjectID(":1.71", "/c")
		a1 := NewObjectID(":1.71", "/a/1")
		a2 := NewObjectID(":1.71", "/a/2")
		b1 := NewObjectID(":1.71", "/b/1")
		c1 := NewObjectID(":1.71", "/c/1")
		c2 := NewObjectID(":1.71", "/c/2")
		f.put(root, "document web", a, b, c)
		f.put(a, "section", a1, a2)
		f.put(b, "section", b1)
		f.put(c, "section", c1, c2)
		f.put(a1, "paragraph")
		f.put(a2, "paragraph")
		f.put(b1, "paragraph")
		f.put(c1, "paragraph")
		f.put(c2, "paragraph")
		return f, root
	}

	seqFetcher, root := build()
	seqRes, err := NewGoTreeCapturer(seqFetcher).Capture(context.Background(), GoCaptureOptions{
		Root:            root,
		Document:        true,
		PrefetchWorkers: 1,
	}, nil)
	if err != nil {
		t.Fatalf("sequential capture failed: %v", err)
	}

	parFetcher, _ := build()
	parFetcher.hook = func(id ObjectID, _ int) {
		// Delay earlier siblings longer so workers complete out of DFS order.
		if strings.HasPrefix(id.Path, "/a") {
			time.Sleep(15 * time.Millisecond)
		} else if strings.HasPrefix(id.Path, "/b") {
			time.Sleep(5 * time.Millisecond)
		}
	}
	parRes, err := NewGoTreeCapturer(parFetcher).Capture(context.Background(), GoCaptureOptions{
		Root:            root,
		Document:        true,
		PrefetchWorkers: 8,
	}, nil)
	if err != nil {
		t.Fatalf("pipelined capture failed: %v", err)
	}

	if len(parRes.Nodes) != len(seqRes.Nodes) {
		t.Fatalf("len(par) = %d, len(seq) = %d", len(parRes.Nodes), len(seqRes.Nodes))
	}
	for i := range seqRes.Nodes {
		if parRes.Nodes[i].Snapshot.ID() != seqRes.Nodes[i].Snapshot.ID() {
			t.Fatalf("node[%d] = %v, want %v", i, parRes.Nodes[i].Snapshot.ID(), seqRes.Nodes[i].Snapshot.ID())
		}
		if !slices.Equal(parRes.Nodes[i].Children, seqRes.Nodes[i].Children) {
			t.Fatalf("node[%d] children = %v, want %v", i, parRes.Nodes[i].Children, seqRes.Nodes[i].Children)
		}
	}
	if _, err := validateTree(root, parRes.Nodes); err != nil {
		t.Fatalf("pipelined tree invalid: %v", err)
	}
}

func TestGoPipelineCancelGenerationAndRetiredDrainWorkers(t *testing.T) {
	t.Run("generation change drains workers", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.72", "/root")
		children := make([]ObjectID, 8)
		for i := range children {
			children[i] = NewObjectID(":1.72", fmt.Sprintf("/c/%d", i))
			f.put(children[i], "paragraph")
		}
		f.put(root, "document web", children...)

		var active atomic.Int32
		f.hook = func(id ObjectID, _ int) {
			active.Add(1)
			defer active.Add(-1)
			if id == children[0] {
				f.gen.Store(2)
			}
			time.Sleep(5 * time.Millisecond)
		}

		_, err := NewGoTreeCapturer(f).Capture(context.Background(), GoCaptureOptions{
			Root:            root,
			Document:        true,
			PrefetchWorkers: 4,
		}, nil)
		if !errors.Is(err, ErrProviderGenerationChanged) {
			t.Fatalf("err = %v, want ErrProviderGenerationChanged", err)
		}
		if active.Load() != 0 {
			t.Fatalf("active workers after return = %d, want 0", active.Load())
		}
	})

	t.Run("document retired root returns ErrDocumentRetired", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.73", "/root")
		f.nodes[root] = GoNodeData{
			ID:         root,
			Generation: 1,
			Snapshot:   Snapshot{BusName: root.BusName, Path: root.Path, Role: "document web", Defunct: true},
		}
		_, err := NewGoTreeCapturer(f).Capture(context.Background(), GoCaptureOptions{
			Root:            root,
			Document:        true,
			PrefetchWorkers: 8,
		}, nil)
		if !errors.Is(err, ErrDocumentRetired) {
			t.Fatalf("err = %v, want ErrDocumentRetired", err)
		}
	})

	t.Run("context cancel drains workers cleanly", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.74", "/root")
		children := make([]ObjectID, 8)
		for i := range children {
			children[i] = NewObjectID(":1.74", fmt.Sprintf("/c/%d", i))
			f.put(children[i], "paragraph")
		}
		f.put(root, "document web", children...)

		ctx, cancel := context.WithCancel(context.Background())
		var active atomic.Int32
		f.hook = func(id ObjectID, _ int) {
			active.Add(1)
			defer active.Add(-1)
			if id == children[1] {
				cancel()
			}
			time.Sleep(5 * time.Millisecond)
		}

		_, err := NewGoTreeCapturer(f).Capture(ctx, GoCaptureOptions{
			Root:            root,
			Document:        true,
			DocumentText:    true,
			PrefetchWorkers: 4,
		}, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if active.Load() != 0 {
			t.Fatalf("active workers after cancel = %d, want 0", active.Load())
		}
	})
}

func TestGoPipelineCycleGuardPartialAndStaleRetry(t *testing.T) {
	t.Run("cycle guard first-edge-wins under prefetch", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.75", "/root")
		a := NewObjectID(":1.75", "/a")
		b := NewObjectID(":1.75", "/b")
		shared := NewObjectID(":1.75", "/shared")

		f.put(root, "document web", a, b, root)
		f.put(a, "section", shared)
		f.put(b, "section", shared, a)
		f.put(shared, "paragraph")

		res, err := NewGoTreeCapturer(f).Capture(context.Background(), GoCaptureOptions{
			Root:            root,
			Document:        true,
			PrefetchWorkers: 8,
		}, nil)
		if err != nil {
			t.Fatalf("Capture failed: %v", err)
		}
		if _, err := validateTree(root, res.Nodes); err != nil {
			t.Fatalf("captured tree invalid: %v", err)
		}
		byID := make(map[ObjectID]TreeNode, len(res.Nodes))
		for _, n := range res.Nodes {
			byID[n.Snapshot.ID()] = n
		}
		if !slices.Equal(byID[a].Children, []ObjectID{shared}) {
			t.Fatalf("a children = %v, want [%v]", byID[a].Children, shared)
		}
		if len(byID[b].Children) != 0 {
			t.Fatalf("b children = %v, want empty", byID[b].Children)
		}
	})

	t.Run("semantic document partial prefix under prefetch", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.76", "/root")
		c1 := NewObjectID(":1.76", "/c1")
		c2 := NewObjectID(":1.76", "/c2")
		f.put(root, "document web", c1, c2)
		f.put(c1, "paragraph")
		f.put(c2, "paragraph")

		ctx, cancel := context.WithCancel(context.Background())
		f.hook = func(id ObjectID, _ int) {
			if id == c1 {
				cancel()
			}
		}
		res, err := NewGoTreeCapturer(f).Capture(ctx, GoCaptureOptions{
			Root:            root,
			Document:        true,
			DocumentText:    false,
			PrefetchWorkers: 4,
		}, nil)
		if err != nil {
			t.Fatalf("expected partial prefix, got err: %v", err)
		}
		if !res.Partial {
			t.Fatalf("expected Partial=true")
		}
		if _, err := validateTree(root, res.Nodes); err != nil {
			t.Fatalf("partial tree invalid: %v", err)
		}
	})

	t.Run("stale parent single retry under prefetch", func(t *testing.T) {
		f := newFakeGoNodeFetcher()
		root := NewObjectID(":1.77", "/root")
		parent := NewObjectID(":1.77", "/parent")
		oldChild := NewObjectID(":1.77", "/old")
		newChild := NewObjectID(":1.77", "/new")

		f.put(root, "document web", parent)
		f.put(parent, "section", oldChild)
		f.put(oldChild, "paragraph")

		capturer := NewGoTreeCapturer(f)
		first, err := capturer.Capture(context.Background(), GoCaptureOptions{
			Root:            root,
			Document:        true,
			PrefetchWorkers: 4,
		}, nil)
		if err != nil {
			t.Fatalf("first capture failed: %v", err)
		}

		f.put(parent, "section", newChild)
		f.put(newChild, "paragraph")
		f.mu.Lock()
		f.nodes[oldChild] = GoNodeData{
			ID:         oldChild,
			Generation: f.gen.Load(),
			Snapshot:   Snapshot{BusName: oldChild.BusName, Path: oldChild.Path, Role: "paragraph", Defunct: true},
		}
		f.mu.Unlock()
		prev := first.Cached
		stale := prev[oldChild]
		stale.SnapshotInvalid = true
		prev[oldChild] = stale

		f.mu.Lock()
		clear(f.calls)
		f.mu.Unlock()

		res, err := capturer.Capture(context.Background(), GoCaptureOptions{
			Root:            root,
			Document:        true,
			PrefetchWorkers: 4,
		}, prev)
		if err != nil {
			t.Fatalf("retry capture failed: %v", err)
		}
		if !res.Retried || !slices.Equal(res.StaleParents, []ObjectID{parent}) {
			t.Fatalf("Retried=%v StaleParents=%v, want true [%v]", res.Retried, res.StaleParents, parent)
		}
		if _, ok := res.Cached[newChild]; !ok {
			t.Fatalf("missing replacement child %v", newChild)
		}
		if _, err := validateTree(root, res.Nodes); err != nil {
			t.Fatalf("retried tree invalid: %v", err)
		}
	})
}

func TestGoCaptureIntersectsAncestorViewportClip(t *testing.T) {
	const (
		bus     = ":1.55"
		fullStr = "Clipped probe text OFFSCREEN"
	)
	containerID := NewObjectID(bus, "/org/a11y/atspi/accessible/box")
	labelID := NewObjectID(bus, "/org/a11y/atspi/accessible/label")
	visibleLen := len("Clipped probe") // chars 0..12 fit inside x < 100

	var seenMu sync.Mutex
	var maxPointX int32

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Path {
			case dbus.ObjectPath(containerID.Path):
				switch call.Method {
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 {
						switch call.Args[1] {
						case "Name":
							return []any{dbus.MakeVariant("Viewport")}, nil
						case "Description":
							return []any{dbus.MakeVariant("")}, nil
						case "ChildCount":
							return []any{dbus.MakeVariant(int32(1))}, nil
						case "Parent":
							return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath("/")})}, nil
						}
					}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRolePanel}, nil
				case ATSPIAccessibleGetRoleName:
					return []any{"panel"}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case ATSPIAccessibleGetInterfaces:
					return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface}}, nil
				case ATSPIAccessibleGetChildren:
					return []any{[]any{[]any{bus, dbus.ObjectPath(labelID.Path)}}}, nil
				case ATSPIComponentGetExtents:
					return []any{[]any{int32(0), int32(0), int32(100), int32(40)}}, nil
				}
			case dbus.ObjectPath(labelID.Path):
				switch call.Method {
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 {
						switch call.Args[1] {
						case "Name":
							return []any{dbus.MakeVariant("Clipped review probe")}, nil
						case "Description":
							return []any{dbus.MakeVariant("")}, nil
						case "ChildCount":
							return []any{dbus.MakeVariant(int32(0))}, nil
						case "Parent":
							return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(containerID.Path)})}, nil
						case atspiTextCharacterCount:
							return []any{dbus.MakeVariant(int32(utf8.RuneCountInString(fullStr)))}, nil
						}
					}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleLabel}, nil
				case ATSPIAccessibleGetRoleName:
					return []any{"label"}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case ATSPIAccessibleGetInterfaces:
					return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPITextIface}}, nil
				case ATSPIComponentGetExtents:
					// Label extends well past the parent viewport width of 100.
					return []any{[]any{int32(0), int32(0), int32(400), int32(40)}}, nil
				case ATSPITextGetStringAtOffset:
					return []any{fullStr, int32(0), int32(utf8.RuneCountInString(fullStr))}, nil
				case ATSPITextGetRangeExtents:
					start := call.Args[0].(int32)
					end := call.Args[1].(int32)
					// Each glyph is 10px wide, so offset 10+ exceeds the 100px viewport.
					return []any{start * 10, int32(0), (end - start) * 10, int32(20)}, nil
				case ATSPITextGetOffsetAtPoint:
					x := call.Args[0].(int32)
					seenMu.Lock()
					if x > maxPointX {
						maxPointX = x
					}
					seenMu.Unlock()
					off := int(x / 10)
					if off >= len(fullStr) {
						off = len(fullStr) - 1
					}
					return []any{int32(off)}, nil
				case ATSPITextGetText:
					start := int(call.Args[0].(int32))
					end := int(call.Args[1].(int32))
					if end > len(fullStr) {
						end = len(fullStr)
					}
					return []any{fullStr[start:end]}, nil
				case dbusPropertiesGetMethod + ".CaretOffset":
					return []any{dbus.MakeVariant(int32(0))}, nil
				}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"unhandled"}}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	capturer := NewGoTreeCapturer(NewGoSnapshotNodeFetcher(fetcher))
	res, err := capturer.Capture(context.Background(), GoCaptureOptions{
		Root:            containerID,
		ReviewBusName:   bus,
		PrefetchWorkers: 2,
	}, nil)
	if err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	var labelText VisibleText
	found := false
	for _, n := range res.Nodes {
		if n.Snapshot.ID() == labelID {
			labelText = n.Text
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("label node missing from capture")
	}
	var content strings.Builder
	for _, r := range labelText.Ranges {
		content.WriteString(r.Text)
	}
	if !labelText.Known {
		t.Fatalf("expected clipped text to be known, got issue=%q", labelText.Issue)
	}
	if strings.Contains(content.String(), "OFFSCREEN") {
		t.Fatalf("clipped text leaked offscreen content: %q", content.String())
	}
	if !strings.HasPrefix(content.String(), "Clipped ") {
		t.Fatalf("clipped text = %q, want prefix %q (expected around %d chars)", content.String(), "Clipped ", visibleLen)
	}
	seenMu.Lock()
	gotMaxX := maxPointX
	seenMu.Unlock()
	if gotMaxX >= 100 {
		t.Fatalf("GetOffsetAtPoint queried x=%d outside parent viewport width 100", gotMaxX)
	}
}

func TestGoCapturePageTabPreservesParentViewport(t *testing.T) {
	root := NewObjectID(":1.60", "/root")
	tab := NewObjectID(":1.60", "/tab")
	page := NewObjectID(":1.60", "/page")

	viewport := Rectangle{X: 0, Y: 0, Width: 200, Height: 100}
	tabHeader := Rectangle{X: 0, Y: 0, Width: 80, Height: 24}
	pageBounds := Rectangle{X: 0, Y: 24, Width: 200, Height: 76}

	f := newFakeGoNodeFetcher()
	f.nodes[root] = GoNodeData{
		ID:       root,
		Snapshot: Snapshot{BusName: root.BusName, Path: root.Path, Role: "panel"},
		Children: []ObjectID{tab},
		Geometry: Geometry{VisibilityKnown: true, Visible: true, Showing: true, BoundsKnown: true, Bounds: viewport},
	}
	f.nodes[tab] = GoNodeData{
		ID:       tab,
		Snapshot: Snapshot{BusName: tab.BusName, Path: tab.Path, Role: "page tab"},
		Children: []ObjectID{page},
		Geometry: Geometry{VisibilityKnown: true, Visible: true, Showing: true, BoundsKnown: true, Bounds: tabHeader},
	}
	f.nodes[page] = GoNodeData{
		ID:       page,
		Snapshot: Snapshot{BusName: page.BusName, Path: page.Path, Role: "panel"},
		Geometry: Geometry{VisibilityKnown: true, Visible: true, Showing: true, BoundsKnown: true, Bounds: pageBounds},
	}

	var gotPageClip Rectangle
	var gotPageClipped bool
	capturer := NewGoTreeCapturer(&clipRecordingFetcher{
		inner: f,
		onFetch: func(ctx context.Context, id ObjectID) {
			if id == page {
				gotPageClip, gotPageClipped = goCaptureClipFrom(ctx)
			}
		},
	})
	if _, err := capturer.Capture(context.Background(), GoCaptureOptions{Root: root, ReviewBusName: root.BusName}, nil); err != nil {
		t.Fatalf("Capture failed: %v", err)
	}
	if !gotPageClipped || gotPageClip != viewport {
		t.Fatalf("page child clip = (%v, clipped=%v), want (%v, clipped=true)", gotPageClip, gotPageClipped, viewport)
	}
}

type clipRecordingFetcher struct {
	inner   GoNodeFetcher
	onFetch func(ctx context.Context, id ObjectID)
}

func (f *clipRecordingFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error) {
	f.onFetch(ctx, id)
	return f.inner.FetchNode(ctx, id, opts)
}

func (f *clipRecordingFetcher) ProviderGeneration(busName string) uint64 {
	return f.inner.ProviderGeneration(busName)
}
