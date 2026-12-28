// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"reflect"
	"testing"
)

func assertRepairs(t *testing.T, got []Repair, want ...Repair) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("repairs = %#v, want %#v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("repair[%d] = %#v, want %#v (all repairs %#v)", index, got[index], want[index], got)
		}
	}
}

func mustNode(t *testing.T, state *MirrorState, path string) MirrorNode {
	t.Helper()
	node, ok := state.Node(path)
	if !ok {
		t.Fatalf("node %q not found", path)
	}
	return node
}

func TestRepairKindStringAndLimits(t *testing.T) {
	kinds := []RepairKind{
		RepairRefetchChildren,
		RepairFetchSubtree,
		RepairRefetchText,
		RepairRefetchAttributes,
	}
	for _, kind := range kinds {
		if kind.String() == "" || kind.String() == "RepairUnknown" {
			t.Fatalf("kind %d has invalid string %q", kind, kind.String())
		}
	}
	if RepairKind(99).String() != "RepairUnknown" {
		t.Fatalf("unknown kind string = %q", RepairKind(99).String())
	}
	limits := DefaultRepairLimits()
	if limits.MaxNodes <= 0 || limits.MaxPool <= 0 || limits.MaxChildren <= 0 {
		t.Fatalf("default limits = %#v", limits)
	}
	state := NewMirrorState(RepairLimits{})
	if state.limits != limits {
		t.Fatalf("zero limits normalized to %#v, want %#v", state.limits, limits)
	}
}

func TestMirrorSeedTracksDerivedPositionAndReturnsCopies(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	attributes := map[string]string{"posinset": "1", "name": "first"}
	children := []string{"a", "b"}
	if !state.Seed(CacheEntry{Path: "root", Role: "panel", Children: children, Attributes: attributes}) {
		t.Fatal("Seed rejected root")
	}
	attributes["posinset"] = "9"
	children[0] = "changed"

	node := mustNode(t, state, "root")
	if !node.HasDerivedPosition {
		t.Fatal("root should have derived position")
	}
	if node.Attributes["posinset"] != "1" || node.Children[0] != "a" {
		t.Fatalf("Seed aliased caller data: %#v", node)
	}
	node.Children[1] = "external"
	node.Attributes["name"] = "external"
	again := mustNode(t, state, "root")
	if again.Children[1] != "b" || again.Attributes["name"] != "first" {
		t.Fatalf("Node exposed internal state: %#v", again)
	}

	for _, key := range []string{"posinset", "setsize", "child-item-count", "table-cell-index"} {
		t.Run(key, func(t *testing.T) {
			state := NewMirrorState(RepairLimits{})
			if !state.Seed(CacheEntry{Path: "node", Attributes: map[string]string{key: "3"}}) {
				t.Fatal("Seed rejected node")
			}
			if !mustNode(t, state, "node").HasDerivedPosition {
				t.Fatalf("%s did not set HasDerivedPosition", key)
			}
		})
	}
	state.Seed(CacheEntry{Path: "plain", Attributes: map[string]string{"name": "value"}})
	if mustNode(t, state, "plain").HasDerivedPosition {
		t.Fatal("plain attributes set HasDerivedPosition")
	}
	if !state.Seed(CacheEntry{Path: "plain", Role: "updated"}) || mustNode(t, state, "plain").Role != "updated" {
		t.Fatal("Seed failed to update existing node")
	}
	if _, ok := state.Node("missing"); ok {
		t.Fatal("unknown node was returned")
	}
}

func TestMirrorAddAccessiblePoolsWithoutStructure(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root", Role: "frame"})

	repairs := state.ApplyEvent(MirrorEvent{
		Kind: EventAddAccessible,
		Entry: &CacheEntry{
			Path:       "child",
			Role:       "label",
			Attributes: map[string]string{"child-item-count": "4"},
		},
	})
	assertRepairs(t, repairs)
	if state.PoolSize() != 1 {
		t.Fatalf("PoolSize = %d, want 1", state.PoolSize())
	}
	if state.NodeCount() != 1 {
		t.Fatalf("NodeCount = %d, want 1", state.NodeCount())
	}
	if _, ok := state.Node("child"); ok {
		t.Fatal("AddAccessible added a node to the tree")
	}
	if got := mustNode(t, state, "root").Children; len(got) != 0 {
		t.Fatalf("root children mutated by AddAccessible: %#v", got)
	}

	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "child", Role: "button"}})
	if state.PoolSize() != 1 {
		t.Fatalf("duplicate AddAccessible grew pool to %d", state.PoolSize())
	}
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible})
	if state.PoolSize() != 1 {
		t.Fatalf("nil AddAccessible changed pool size to %d", state.PoolSize())
	}
}

func TestMirrorChildrenAddAdmitsPooledNodeAtIndex(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root", Children: []string{"a", "b"}})
	state.Seed(CacheEntry{Path: "a", Parent: "root"})
	state.Seed(CacheEntry{Path: "b", Parent: "root"})
	state.ApplyEvent(MirrorEvent{
		Kind: EventAddAccessible,
		Entry: &CacheEntry{
			Path:       "child",
			Role:       "list-item",
			Attributes: map[string]string{"setsize": "3"},
		},
	})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "child", Index: 1})
	assertRepairs(t, repairs)
	if state.PoolSize() != 0 {
		t.Fatalf("pool entry was not consumed: PoolSize = %d", state.PoolSize())
	}
	if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"a", "child", "b"}) {
		t.Fatalf("root children = %#v", got)
	}
	child := mustNode(t, state, "child")
	if child.Parent != "root" || child.Role != "list-item" || !child.HasDerivedPosition {
		t.Fatalf("admitted child = %#v", child)
	}
}

func TestMirrorChildrenAddWithoutPoolRequestsSubtree(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root"})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "child", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairFetchSubtree, Path: "child"})
	if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"child"}) {
		t.Fatalf("root children = %#v", got)
	}
	if _, ok := state.Node("child"); ok {
		t.Fatal("unknown child was inserted as a node")
	}
}

func TestMirrorChildrenAddOutOfRangeIndex(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root", Children: []string{"a"}})
	state.Seed(CacheEntry{Path: "a", Parent: "root"})
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "pooled"}})

	for _, index := range []int{-1, 2, 99} {
		repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "pooled", Index: index})
		assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "root"})
		if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"a"}) {
			t.Fatalf("index %d mutated children: %#v", index, got)
		}
		if state.PoolSize() != 1 {
			t.Fatalf("index %d consumed pool: PoolSize = %d", index, state.PoolSize())
		}
	}
}

func TestMirrorChildrenAddReparentingDetachesOldParent(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "old", Children: []string{"child", "old-sibling"}})
	state.Seed(CacheEntry{Path: "new", Children: []string{"new-sibling"}})
	state.Seed(CacheEntry{Path: "child", Parent: "old", Attributes: map[string]string{"posinset": "1"}})
	state.Seed(CacheEntry{Path: "old-sibling", Parent: "old", Attributes: map[string]string{"setsize": "2"}})
	state.Seed(CacheEntry{Path: "new-sibling", Parent: "new", Attributes: map[string]string{"table-cell-index": "0"}})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "new", ChildPath: "child", Index: 0})
	assertRepairs(t, repairs,
		Repair{Kind: RepairRefetchAttributes, Path: "old-sibling"},
		Repair{Kind: RepairRefetchAttributes, Path: "new-sibling"},
	)
	if got := mustNode(t, state, "old").Children; !reflect.DeepEqual(got, []string{"old-sibling"}) {
		t.Fatalf("old parent children = %#v", got)
	}
	if got := mustNode(t, state, "new").Children; !reflect.DeepEqual(got, []string{"child", "new-sibling"}) {
		t.Fatalf("new parent children = %#v", got)
	}
	if parent := mustNode(t, state, "child").Parent; parent != "new" {
		t.Fatalf("child parent = %q, want new", parent)
	}
}

func TestMirrorChildrenAddCycleGuard(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root", Children: []string{"a"}})
	state.Seed(CacheEntry{Path: "a", Parent: "root", Children: []string{"b"}})
	state.Seed(CacheEntry{Path: "b", Parent: "a"})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "a", ChildPath: "a", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "a"})

	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "b", ChildPath: "root", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "b"})

	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "b", ChildPath: "a", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "b"})

	if got := mustNode(t, state, "a").Children; !reflect.DeepEqual(got, []string{"b"}) {
		t.Fatalf("a children mutated by cycle attempt: %#v", got)
	}
	if got := mustNode(t, state, "b").Children; len(got) != 0 {
		t.Fatalf("b children mutated by cycle attempt: %#v", got)
	}
	if parent := mustNode(t, state, "root").Parent; parent != "" {
		t.Fatalf("root parent changed to %q", parent)
	}
}

func TestMirrorChildrenRemoveDropsSubtreeAndSchedulesDerivedSiblings(t *testing.T) {
	for _, key := range []string{"posinset", "setsize", "child-item-count", "table-cell-index"} {
		t.Run(key, func(t *testing.T) {
			state := NewMirrorState(RepairLimits{})
			state.Seed(CacheEntry{Path: "parent", Children: []string{"remove", "derived", "plain"}})
			state.Seed(CacheEntry{Path: "remove", Parent: "parent", Children: []string{"grandchild"}})
			state.Seed(CacheEntry{Path: "grandchild", Parent: "remove", Children: []string{"great-grandchild", "remove"}})
			state.Seed(CacheEntry{Path: "great-grandchild", Parent: "grandchild"})
			state.Seed(CacheEntry{Path: "derived", Parent: "parent", Attributes: map[string]string{key: "1"}})
			state.Seed(CacheEntry{Path: "plain", Parent: "parent"})

			repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenRemove, Path: "parent", ChildPath: "remove", Index: 0})
			assertRepairs(t, repairs, Repair{Kind: RepairRefetchAttributes, Path: "derived"})
			if got := mustNode(t, state, "parent").Children; !reflect.DeepEqual(got, []string{"derived", "plain"}) {
				t.Fatalf("parent children = %#v", got)
			}
			for _, path := range []string{"remove", "grandchild", "great-grandchild"} {
				if _, ok := state.Node(path); ok {
					t.Fatalf("subtree node %q survived removal", path)
				}
			}
			if state.NodeCount() != 3 {
				t.Fatalf("NodeCount = %d, want 3", state.NodeCount())
			}
		})
	}

	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "parent", Children: []string{"first", "second"}})
	state.Seed(CacheEntry{Path: "first", Parent: "parent"})
	state.Seed(CacheEntry{Path: "second", Parent: "parent"})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenRemove, Path: "parent", ChildPath: "second", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "parent"})
	if got := mustNode(t, state, "parent").Children; !reflect.DeepEqual(got, []string{"first", "second"}) {
		t.Fatalf("index mismatch mutated children: %#v", got)
	}
	if _, ok := state.Node("second"); !ok {
		t.Fatal("index mismatch dropped node")
	}

	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenRemove, Path: "parent", ChildPath: "missing"})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "parent"})
	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenRemove, Path: "unknown", ChildPath: "missing"})
	assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "unknown"})
}

func TestMirrorRemoveAccessibleAndDefunctPruneSubtree(t *testing.T) {
	for _, kind := range []MirrorEventKind{EventRemoveAccessible, EventStateDefunct} {
		t.Run(kindName(kind), func(t *testing.T) {
			state := NewMirrorState(RepairLimits{})
			state.Seed(CacheEntry{Path: "root", Children: []string{"a", "b"}})
			state.Seed(CacheEntry{Path: "a", Parent: "root", Children: []string{"c"}})
			state.Seed(CacheEntry{Path: "b", Parent: "root", Attributes: map[string]string{"posinset": "2"}})
			state.Seed(CacheEntry{Path: "c", Parent: "a", Children: []string{"d"}})
			state.Seed(CacheEntry{Path: "d", Parent: "c"})

			repairs := state.ApplyEvent(MirrorEvent{Kind: kind, Path: "a"})
			assertRepairs(t, repairs, Repair{Kind: RepairRefetchAttributes, Path: "b"})
			a := mustNode(t, state, "a")
			if !a.Defunct {
				t.Fatal("removed node not marked Defunct")
			}
			if len(a.Children) != 0 {
				t.Fatalf("defunct node kept children: %#v", a.Children)
			}
			for _, path := range []string{"c", "d"} {
				if _, ok := state.Node(path); ok {
					t.Fatalf("descendant %q survived pruning", path)
				}
			}
			if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"b"}) {
				t.Fatalf("root children = %#v", got)
			}
			if state.NodeCount() != 3 {
				t.Fatalf("NodeCount = %d, want 3", state.NodeCount())
			}
		})
	}

	state := NewMirrorState(RepairLimits{})
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "pooled"}})
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventRemoveAccessible, Path: "pooled"}))
	if state.PoolSize() != 0 {
		t.Fatalf("unknown removal hint left pool size %d", state.PoolSize())
	}
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "pooled"}})
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventStateDefunct, Path: "pooled"}))
	if state.PoolSize() != 0 {
		t.Fatalf("unknown defunct hint left pool size %d", state.PoolSize())
	}
}

func kindName(kind MirrorEventKind) string {
	switch kind {
	case EventRemoveAccessible:
		return "remove-accessible"
	case EventStateDefunct:
		return "state-defunct"
	default:
		return "event"
	}
}

func TestMirrorUnknownEventsRecovery(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "missing", ChildPath: "child"}),
		Repair{Kind: RepairRefetchChildren, Path: "missing"},
	)
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventChildrenRemove, Path: "missing", ChildPath: "child"}),
		Repair{Kind: RepairRefetchChildren, Path: "missing"},
	)
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventTextChanged, Path: "missing"}),
		Repair{Kind: RepairRefetchChildren, Path: "missing"},
	)
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventPropertyChanged, Path: "missing"}),
		Repair{Kind: RepairFetchSubtree, Path: "missing"},
	)
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventStateChanged, Path: "missing"}),
		Repair{Kind: RepairFetchSubtree, Path: "missing"},
	)
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventRemoveAccessible, Path: "missing"}))
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventStateDefunct, Path: "missing"}))
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: MirrorEventKind(999), Path: "missing"}))
	if state.NodeCount() != 0 || state.PoolSize() != 0 {
		t.Fatalf("unknown events mutated state: nodes=%d pool=%d", state.NodeCount(), state.PoolSize())
	}
}

func TestMirrorDocumentLoadCompleteSchedulesFetchSubtree(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventDocumentLoadComplete, Path: "known"}),
		Repair{Kind: RepairFetchSubtree, Path: "known"},
	)
	state.Seed(CacheEntry{Path: "known"})
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventDocumentLoadComplete, Path: "known"}),
		Repair{Kind: RepairFetchSubtree, Path: "known"},
	)
}

func TestMirrorTextAndPropertyEvents(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "text"})
	state.Seed(CacheEntry{Path: "derived", Attributes: map[string]string{"posinset": "1"}})
	state.Seed(CacheEntry{Path: "plain", Attributes: map[string]string{"name": "plain"}})

	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventTextChanged, Path: "text"}),
		Repair{Kind: RepairRefetchText, Path: "text"},
	)
	if !mustNode(t, state, "text").TextStale {
		t.Fatal("TextChanged did not mark TextStale")
	}
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventPropertyChanged, Path: "derived"}),
		Repair{Kind: RepairRefetchAttributes, Path: "derived"},
	)
	assertRepairs(t,
		state.ApplyEvent(MirrorEvent{Kind: EventStateChanged, Path: "derived"}),
		Repair{Kind: RepairRefetchAttributes, Path: "derived"},
	)
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventPropertyChanged, Path: "plain"}))
	assertRepairs(t, state.ApplyEvent(MirrorEvent{Kind: EventStateChanged, Path: "plain"}))
}

func TestMirrorRepairDeduplication(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "parent", Children: []string{"derived", "derived"}})
	state.Seed(CacheEntry{Path: "derived", Parent: "parent", Attributes: map[string]string{"posinset": "1"}})

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "parent", ChildPath: "new", Index: 2})
	assertRepairs(t, repairs,
		Repair{Kind: RepairFetchSubtree, Path: "new"},
		Repair{Kind: RepairRefetchAttributes, Path: "derived"},
	)
}

func TestMirrorRecordRepairFailurePreservesStateAndQueuesRetry(t *testing.T) {
	state := NewMirrorState(RepairLimits{})
	state.Seed(CacheEntry{Path: "root", Role: "frame", Children: []string{"child"}})
	state.Seed(CacheEntry{Path: "child", Parent: "root", Attributes: map[string]string{"posinset": "1"}})

	first := Repair{Kind: RepairRefetchText, Path: "root"}
	second := Repair{Kind: RepairFetchSubtree, Path: "missing"}
	state.RecordRepairFailure(first)
	state.RecordRepairFailure(first)
	state.RecordRepairFailure(second)

	if got := state.PendingRepairs(); !reflect.DeepEqual(got, []Repair{first, second}) {
		t.Fatalf("PendingRepairs = %#v", got)
	}
	root := mustNode(t, state, "root")
	if root.Role != "frame" || !reflect.DeepEqual(root.Children, []string{"child"}) || root.Defunct {
		t.Fatalf("RecordRepairFailure modified node state: %#v", root)
	}
	if state.NodeCount() != 2 || state.PoolSize() != 0 {
		t.Fatalf("RecordRepairFailure changed counts: nodes=%d pool=%d", state.NodeCount(), state.PoolSize())
	}

	state.ClearRepairFailure(first)
	if got := state.PendingRepairs(); !reflect.DeepEqual(got, []Repair{second}) {
		t.Fatalf("PendingRepairs after clear = %#v", got)
	}
	state.ClearRepairFailure(Repair{Kind: RepairRefetchText, Path: "unknown"})
	state.ClearRepairFailure(second)
	if got := state.PendingRepairs(); len(got) != 0 {
		t.Fatalf("PendingRepairs after clearing all = %#v", got)
	}
	if !reflect.DeepEqual(mustNode(t, state, "root").Children, []string{"child"}) {
		t.Fatal("clearing repair failures modified node state")
	}
}

func TestMirrorBoundsMaxPoolFIFO(t *testing.T) {
	state := NewMirrorState(RepairLimits{MaxNodes: 100, MaxPool: 2, MaxChildren: 100})
	state.Seed(CacheEntry{Path: "root"})
	for _, path := range []string{"a", "b", "c"} {
		state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: path}})
	}
	if state.PoolSize() != 2 {
		t.Fatalf("PoolSize = %d, want 2", state.PoolSize())
	}
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "c", Role: "updated"}})
	if state.PoolSize() != 2 {
		t.Fatalf("updating pooled entry changed PoolSize to %d", state.PoolSize())
	}

	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "a", Index: 0})
	if len(repairs) != 1 || repairs[0] != (Repair{Kind: RepairFetchSubtree, Path: "a"}) {
		t.Fatalf("evicted oldest pool entry still admitted: %#v", repairs)
	}
	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "c", Index: 0})
	assertRepairs(t, repairs)
	if state.PoolSize() != 1 {
		t.Fatalf("PoolSize after consuming c = %d, want 1", state.PoolSize())
	}
	repairs = state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "b", Index: 0})
	assertRepairs(t, repairs)
	if state.PoolSize() != 0 {
		t.Fatalf("PoolSize after consuming b = %d, want 0", state.PoolSize())
	}
}

func TestMirrorBoundsMaxNodes(t *testing.T) {
	state := NewMirrorState(RepairLimits{MaxNodes: 2, MaxPool: 10, MaxChildren: 10})
	if !state.Seed(CacheEntry{Path: "first"}) || !state.Seed(CacheEntry{Path: "second"}) {
		t.Fatal("Seed rejected nodes below MaxNodes")
	}
	if state.Seed(CacheEntry{Path: "third"}) {
		t.Fatal("Seed exceeded MaxNodes")
	}
	if state.NodeCount() != 2 {
		t.Fatalf("NodeCount = %d, want 2", state.NodeCount())
	}
	if !state.Seed(CacheEntry{Path: "first", Role: "updated"}) {
		t.Fatal("Seed update failed at MaxNodes")
	}
	state.ApplyEvent(MirrorEvent{Kind: EventAddAccessible, Entry: &CacheEntry{Path: "pooled"}})
	repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "first", ChildPath: "pooled", Index: 0})
	assertRepairs(t, repairs, Repair{Kind: RepairFetchSubtree, Path: "pooled"})
	if state.NodeCount() != 2 {
		t.Fatalf("admission exceeded MaxNodes: NodeCount = %d", state.NodeCount())
	}
	if _, ok := state.Node("pooled"); ok {
		t.Fatal("pooled node was admitted beyond MaxNodes")
	}
}

func TestMirrorBoundsMaxChildren(t *testing.T) {
	state := NewMirrorState(RepairLimits{MaxNodes: 10, MaxPool: 10, MaxChildren: 2})
	state.Seed(CacheEntry{Path: "root", Children: []string{"a", "b", "c"}})
	if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("Seed did not cap MaxChildren: %#v", got)
	}
	state.Seed(CacheEntry{Path: "a", Parent: "root"})
	state.Seed(CacheEntry{Path: "b", Parent: "root"})

	for _, index := range []int{0, 2} {
		repairs := state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "root", ChildPath: "d", Index: index})
		assertRepairs(t, repairs, Repair{Kind: RepairRefetchChildren, Path: "root"})
		if got := mustNode(t, state, "root").Children; !reflect.DeepEqual(got, []string{"a", "b"}) {
			t.Fatalf("index %d exceeded MaxChildren: %#v", index, got)
		}
		if _, ok := state.Node("d"); ok {
			t.Fatal("child beyond MaxChildren was admitted")
		}
	}
}

func TestMirrorChildrenAddDoesNotDuplicateWhenParentCleared(t *testing.T) {
	state := NewMirrorState(DefaultRepairLimits())
	state.Seed(CacheEntry{Path: "/root", Role: "frame", Children: []string{"/a", "/b"}})
	state.Seed(CacheEntry{Path: "/a", Role: "label"})
	state.Seed(CacheEntry{Path: "/b", Role: "label"})

	state.ApplyEvent(MirrorEvent{Kind: EventChildrenAdd, Path: "/root", ChildPath: "/a", Index: 2})
	root := mustNode(t, state, "/root")
	if !reflect.DeepEqual(root.Children, []string{"/b", "/a"}) {
		t.Fatalf("root.Children = %v, want [/b /a]", root.Children)
	}
}
