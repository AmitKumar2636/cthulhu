// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

type fakeGoNodeFetcher struct {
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
	f.calls[id]++
	if f.hook != nil {
		f.hook(id, f.calls[id])
	}
	if err := ctx.Err(); err != nil {
		return GoNodeData{}, err
	}
	if err, ok := f.errs[id]; ok {
		return GoNodeData{}, err
	}
	node, ok := f.nodes[id]
	if !ok {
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
