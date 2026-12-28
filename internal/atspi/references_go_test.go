// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

func TestGoReferenceTableLifecycleAndConcurrency(t *testing.T) {
	table := NewGoReferenceTable()
	a1 := GoObjectRef{ID: NewObjectID(":1.1", "/a"), Generation: 1}
	a2 := GoObjectRef{ID: NewObjectID(":1.1", "/a"), Generation: 2}
	b1 := GoObjectRef{ID: NewObjectID(":1.1", "/b"), Generation: 1}
	c1 := GoObjectRef{ID: NewObjectID(":1.2", "/c"), Generation: 1}

	if table.Retain(GoObjectRef{}) {
		t.Fatalf("invalid ref should not be retained")
	}
	table.Retain(a1)
	table.Retain(b1)
	table.Retain(c1)
	if table.Len() != 3 {
		t.Fatalf("Len = %d, want 3", table.Len())
	}

	// Update /a to gen 2; stale release for gen 1 must be ignored.
	table.Retain(a2)
	if table.Release(a1) {
		t.Fatalf("stale generation release removed newer ref")
	}
	if _, ok := table.Lookup(a2.ID); !ok {
		t.Fatalf("a2 should remain retained")
	}

	if removed := table.ReleaseGeneration(":1.1", 1); removed != 1 {
		t.Fatalf("ReleaseGeneration(:1.1, 1) = %d, want 1", removed)
	}
	if _, ok := table.Lookup(a2.ID); !ok {
		t.Fatalf("a2 (gen 2) should survive gen 1 release")
	}
	if removed := table.ReleaseBus(":1.1"); removed != 1 {
		t.Fatalf("ReleaseBus(:1.1) = %d, want 1", removed)
	}
	if table.Len() != 1 {
		t.Fatalf("Len = %d, want 1", table.Len())
	}
	if removed := table.Clear(); removed != 1 || table.Len() != 0 {
		t.Fatalf("Clear removed=%d len=%d, want 1, 0", removed, table.Len())
	}

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			bus := fmt.Sprintf(":1.%d", worker+10)
			for j := range 50 {
				ref := GoObjectRef{ID: NewObjectID(bus, fmt.Sprintf("/n/%d", j)), Generation: uint64(j%3 + 1)}
				table.Retain(ref)
				_, _ = table.Lookup(ref.ID)
				if j%2 == 0 {
					table.Release(ref)
				}
			}
			table.ReleaseBus(bus)
		}(i)
	}
	wg.Wait()
	if table.Len() != 0 {
		t.Fatalf("Len after concurrent test = %d, want 0", table.Len())
	}
}

func TestGoDocumentSlotsLRUAndReentrantRelease(t *testing.T) {
	var released []ObjectID
	var slots *GoDocumentSlots
	slots = NewGoDocumentSlots(maxStashedDocuments, func(slot GoDocumentSlot) {
		released = append(released, slot.Root)
		// Reentrant reads must not deadlock because release runs outside lock.
		_ = slots.ActiveRoot()
		_ = slots.StashedLen()
	})

	docs := make([]ObjectID, 5)
	for i := range docs {
		docs[i] = NewObjectID(":1.42", fmt.Sprintf("/doc%d", i))
	}
	makeRefs := func(i int) *GoReferenceTable {
		rt := NewGoReferenceTable()
		rt.Retain(GoObjectRef{ID: NewObjectID(":1.42", fmt.Sprintf("/node%d", i)), Generation: 1})
		return rt
	}

	for i := range 4 {
		page := NewGoDocumentPage(NewObjectID(":1.42", fmt.Sprintf("/tab%d", i)), fmt.Sprintf("https://example.test/%d", i))
		slots.Rotate(docs[i], page)
		slots.SetActive(nil, nil, makeRefs(i), page)
	}
	// Active is doc3; stashed should be [doc0, doc1, doc2] (oldest to newest).
	if slots.StashedLen() != maxStashedDocuments {
		t.Fatalf("StashedLen = %d, want %d", slots.StashedLen(), maxStashedDocuments)
	}
	if got := slots.StashedRoots(); !slices.Equal(got, []ObjectID{docs[0], docs[1], docs[2]}) {
		t.Fatalf("StashedRoots = %v, want %v", got, docs[:3])
	}

	// Returning to doc0 (at capacity) must restore doc0 without evicting it.
	restored := slots.Rotate(docs[0], GoDocumentPage{})
	if restored.Root != docs[0] || restored.Refs == nil {
		t.Fatalf("doc0 was not restored: %+v", restored)
	}
	if len(released) != 0 {
		t.Fatalf("unexpected eviction on restore at capacity: %v", released)
	}
	if got := slots.StashedRoots(); !slices.Equal(got, []ObjectID{docs[1], docs[2], docs[3]}) {
		t.Fatalf("StashedRoots after restoring doc0 = %v, want [doc1 doc2 doc3]", got)
	}

	// Rotating to doc4 stashes doc0 and evicts oldest (doc1).
	slots.Rotate(docs[4], GoDocumentPage{})
	if !slices.Equal(released, []ObjectID{docs[1]}) {
		t.Fatalf("released = %v, want [%v]", released, docs[1])
	}
	if got := slots.RetainedDocumentRoot(NewObjectID(":1.42", "/node2")); got != docs[2] {
		t.Fatalf("RetainedDocumentRoot(node2) = %v, want %v", got, docs[2])
	}

	// Reset releases all active and stashed slots outside lock.
	slots.SetActive(nil, nil, makeRefs(4), GoDocumentPage{})
	released = nil
	slots.Reset()
	if slots.StashedLen() != 0 || slots.ActiveRoot().Valid() {
		t.Fatalf("slots not empty after Reset")
	}
	if len(released) != 4 {
		t.Fatalf("Reset released %d slots, want 4 (%v)", len(released), released)
	}
}

func TestGoSelectedTabCapAndClear(t *testing.T) {
	tabs := NewGoSelectedBrowserTabs()
	for i := range MaxSelectedBrowserTabs {
		win := NewObjectID(":1.50", fmt.Sprintf("/win/%d", i))
		tab := NewObjectID(":1.50", fmt.Sprintf("/tab/%d", i))
		tabs.Remember(win, tab)
	}
	if tabs.Len() != MaxSelectedBrowserTabs {
		t.Fatalf("Len = %d, want %d", tabs.Len(), MaxSelectedBrowserTabs)
	}
	// Updating an existing window does not clear the map.
	win0 := NewObjectID(":1.50", "/win/0")
	newTab0 := NewObjectID(":1.50", "/tab/0_new")
	tabs.Remember(win0, newTab0)
	if tabs.Len() != MaxSelectedBrowserTabs {
		t.Fatalf("Len after update = %d, want %d", tabs.Len(), MaxSelectedBrowserTabs)
	}
	if got, ok := tabs.Lookup(win0); !ok || got != newTab0 {
		t.Fatalf("Lookup(win0) = (%v, %v), want (%v, true)", got, ok, newTab0)
	}

	// Adding a 33rd window clears old entries first.
	winExtra := NewObjectID(":1.50", "/win/extra")
	tabExtra := NewObjectID(":1.50", "/tab/extra")
	tabs.Remember(winExtra, tabExtra)
	if tabs.Len() != 1 {
		t.Fatalf("Len after cap overflow = %d, want 1", tabs.Len())
	}
	if got, ok := tabs.Lookup(winExtra); !ok || got != tabExtra {
		t.Fatalf("Lookup(winExtra) = (%v, %v), want (%v, true)", got, ok, tabExtra)
	}

	tabs.Clear()
	if tabs.Len() != 0 {
		t.Fatalf("Len after Clear = %d, want 0", tabs.Len())
	}
}

func TestFindSelectedBrowserTabSkipsDocumentsAndBounds(t *testing.T) {
	f := newFakeGoNodeFetcher()
	frame := NewObjectID(":1.60", "/frame")
	doc := NewObjectID(":1.60", "/doc")
	fakeTab := NewObjectID(":1.60", "/doc/tab")
	strip := NewObjectID(":1.60", "/strip")
	tab1 := NewObjectID(":1.60", "/tab1")
	tab2 := NewObjectID(":1.60", "/tab2")

	f.put(frame, "frame", doc, strip)
	f.put(doc, "document web", fakeTab)
	f.nodes[fakeTab] = GoNodeData{
		ID:       fakeTab,
		Snapshot: Snapshot{BusName: fakeTab.BusName, Path: fakeTab.Path, Role: "page tab", Selected: true},
	}
	f.put(strip, "page tab list", tab1, tab2)
	f.nodes[tab1] = GoNodeData{
		ID:       tab1,
		Snapshot: Snapshot{BusName: tab1.BusName, Path: tab1.Path, Role: "page tab", Selected: false},
	}
	f.nodes[tab2] = GoNodeData{
		ID:       tab2,
		Snapshot: Snapshot{BusName: tab2.BusName, Path: tab2.Path, Role: "page tab", Selected: true},
	}

	got := FindSelectedBrowserTab(context.Background(), f, frame)
	if got != tab2 {
		t.Fatalf("FindSelectedBrowserTab = %v, want %v", got, tab2)
	}
	if f.calls[fakeTab] != 0 {
		t.Fatalf("should not descend into document subtree to visit %v", fakeTab)
	}

	// Verify 256-node bound stops search before reaching node 260.
	bf := newFakeGoNodeFetcher()
	bfRoot := NewObjectID(":1.61", "/frame")
	var children []ObjectID
	for i := range 270 {
		id := NewObjectID(":1.61", fmt.Sprintf("/panel/%d", i))
		children = append(children, id)
		if i == 260 {
			bf.nodes[id] = GoNodeData{
				ID:       id,
				Snapshot: Snapshot{BusName: id.BusName, Path: id.Path, Role: "page tab", Selected: true},
			}
		} else {
			bf.put(id, "panel")
		}
	}
	bf.put(bfRoot, "frame", children...)
	if got := FindSelectedBrowserTab(context.Background(), bf, bfRoot); got.Valid() {
		t.Fatalf("expected empty result beyond 256-node bound, got %v", got)
	}

	// Verify 250ms timeout bound exits promptly.
	tf := newFakeGoNodeFetcher()
	tfRoot := NewObjectID(":1.62", "/frame")
	tfChild := NewObjectID(":1.62", "/child")
	tf.put(tfRoot, "frame", tfChild)
	tf.put(tfChild, "panel")
	tf.hook = func(id ObjectID, _ int) {
		if id == tfRoot {
			time.Sleep(300 * time.Millisecond)
		}
	}
	start := time.Now()
	if got := FindSelectedBrowserTab(context.Background(), tf, tfRoot); got.Valid() {
		t.Fatalf("expected empty result on timeout, got %v", got)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("timeout search took %v, expected bounded wait", elapsed)
	}
}
