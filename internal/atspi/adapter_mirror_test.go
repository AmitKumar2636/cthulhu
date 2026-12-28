// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

import (
	"context"
	"testing"
	"time"
)

func TestAdapterMirrorWiringSeedsAndTracksEvents(t *testing.T) {
	rootID := NewObjectID(":1.9", "/doc")
	listID := NewObjectID(":1.9", "/doc/list")
	item1ID := NewObjectID(":1.9", "/doc/item1")
	item2ID := NewObjectID(":1.9", "/doc/item2")

	tree, err := NewAccessibleTree(rootID, []TreeNode{
		{Snapshot: Snapshot{BusName: ":1.9", Path: "/doc", Role: "document web"}, Children: []ObjectID{listID}},
		{Snapshot: Snapshot{BusName: ":1.9", Path: "/doc/list", Role: "list"}, Children: []ObjectID{item1ID, item2ID}},
		{Snapshot: Snapshot{BusName: ":1.9", Path: "/doc/item1", Role: "list item", PositionInSet: 1, SetSize: 2}},
		{Snapshot: Snapshot{BusName: ":1.9", Path: "/doc/item2", Role: "list item", PositionInSet: 2, SetSize: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}

	adapter := &Adapter{}
	if seeded := adapter.SeedMirrorFromTree(tree); seeded != 4 {
		t.Fatalf("SeedMirrorFromTree = %d, want 4", seeded)
	}
	repairs := adapter.recordMirrorEvent(ChildrenAddedEvent, 2, listID, NewObjectID(":1.9", "/doc/item3"))
	want := map[Repair]bool{
		{Kind: RepairFetchSubtree, Path: "/doc/item3"}:      true,
		{Kind: RepairRefetchAttributes, Path: "/doc/item1"}: true,
		{Kind: RepairRefetchAttributes, Path: "/doc/item2"}: true,
	}
	if len(repairs) != len(want) {
		t.Fatalf("repairs = %#v, want %#v", repairs, want)
	}
	for _, repair := range repairs {
		if !want[repair] {
			t.Fatalf("unexpected repair %#v", repair)
		}
		adapter.RecordMirrorRepairFailure(repair)
	}
	if got := adapter.PendingMirrorRepairs(); len(got) != len(want) {
		t.Fatalf("PendingMirrorRepairs = %d, want %d", len(got), len(want))
	}
	adapter.ClearMirrorRepairFailure(Repair{Kind: RepairFetchSubtree, Path: "/doc/item3"})
	if got := adapter.PendingMirrorRepairs(); len(got) != len(want)-1 {
		t.Fatalf("PendingMirrorRepairs after clear = %d, want %d", len(got), len(want)-1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := adapter.DialAppP2P(ctx, ""); err == nil {
		t.Fatal("DialAppP2P accepted empty address")
	}
	empty, err := adapter.BatchFetchDBus(ctx, nil, 0, 0)
	if err != nil || len(empty) != 0 {
		t.Fatalf("BatchFetchDBus(nil) = %v, %v", empty, err)
	}
}
