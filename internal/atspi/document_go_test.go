// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"
)

type fakeBranchCaller struct {
	children map[ObjectID][]ObjectID
	calls    int
	err      error
}

func (f *fakeBranchCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	id := ObjectID{BusName: call.BusName, Path: string(call.Path)}
	kids := f.children[id]
	switch call.Method {
	case goDBusPropertiesGetMethod:
		return []any{dbus.MakeVariant(int32(len(kids)))}, nil
	case ATSPIAccessibleGetChildAtIndex:
		slot := int(call.Args[0].(int32))
		if slot < 0 || slot >= len(kids) {
			return nil, errors.New("slot out of range")
		}
		kid := kids[slot]
		return []any{[]any{kid.BusName, dbus.ObjectPath(kid.Path)}}, nil
	default:
		return nil, fmt.Errorf("unexpected method %s", call.Method)
	}
}

func TestValidateDocumentBranchOrder(t *testing.T) {
	parent := NewObjectID(":1.70", "/parent")
	c0 := NewObjectID(":1.70", "/c0")
	c1 := NewObjectID(":1.70", "/c1")
	c2 := NewObjectID(":1.70", "/c2")

	caller := &fakeBranchCaller{
		children: map[ObjectID][]ObjectID{parent: {c0, c1, c2}},
	}
	if err := ValidateDocumentBranchOrder(context.Background(), caller, parent, []ObjectID{c0, c1, c2}); err != nil {
		t.Fatalf("matching order returned error: %v", err)
	}

	// Count mismatch.
	if err := ValidateDocumentBranchOrder(context.Background(), caller, parent, []ObjectID{c0, c1}); !errors.Is(err, ErrIncompleteTree) {
		t.Fatalf("count mismatch err = %v, want ErrIncompleteTree", err)
	}

	// Order mismatch.
	if err := ValidateDocumentBranchOrder(context.Background(), caller, parent, []ObjectID{c0, c2, c1}); !errors.Is(err, ErrIncompleteTree) {
		t.Fatalf("order mismatch err = %v, want ErrIncompleteTree", err)
	}

	// Adjacent sibling check only queries child +/- 1 slots.
	caller.calls = 0
	c3 := NewObjectID(":1.70", "/c3")
	caller.children[parent] = []ObjectID{c0, c1, c2, c3}
	if err := ValidateDocumentBranchOrderAt(context.Background(), caller, parent, c1, []ObjectID{c0, c1, c2, c3}); err != nil {
		t.Fatalf("ValidateDocumentBranchOrderAt failed: %v", err)
	}
	if caller.calls != 4 { // 1 ChildCount + slots 0, 1, 2
		t.Fatalf("calls = %d, want 4", caller.calls)
	}

	// Adjacent mismatch returns ErrIncompleteTree.
	if err := ValidateDocumentBranchOrderAt(context.Background(), caller, parent, c1, []ObjectID{c0, c1, c3, c2}); !errors.Is(err, ErrIncompleteTree) {
		t.Fatalf("adjacent mismatch err = %v, want ErrIncompleteTree", err)
	}
}

func TestDocumentTargetSetsCaretGo(t *testing.T) {
	cases := []struct {
		name string
		snap Snapshot
		want bool
	}{
		{"unknown sensitivity allows caret", Snapshot{SensitiveKnown: false, Sensitive: false}, true},
		{"sensitive control allows caret", Snapshot{SensitiveKnown: true, Sensitive: true}, true},
		{"disabled control blocks caret", Snapshot{SensitiveKnown: true, Sensitive: false}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DocumentTargetSetsCaretGo(tc.snap); got != tc.want {
				t.Fatalf("DocumentTargetSetsCaretGo() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestIsDocumentObjectRetired(t *testing.T) {
	if !IsDocumentObjectRetired(nil, Snapshot{Defunct: true}) {
		t.Fatalf("defunct snapshot must be retired")
	}
	retiredErrors := []error{
		ErrDeadObject,
		ErrDBusObjectMissing,
		ErrDBusServiceGone,
		dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"},
		dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"},
		errors.New(`Method "Get" with signature "ss" on interface "org.freedesktop.DBus.Properties" could not be processed as object /a/123 does not exist`),
	}
	for _, err := range retiredErrors {
		if !IsDocumentObjectRetired(err, Snapshot{}) {
			t.Fatalf("expected retired for error %v", err)
		}
	}

	liveErrors := []error{
		nil,
		context.DeadlineExceeded,
		ErrDBusUnsupported,
		ErrDBusInvalidArgs,
		errors.New("browser refused document caret"),
	}
	for _, err := range liveErrors {
		if IsDocumentObjectRetired(err, Snapshot{}) {
			t.Fatalf("unexpected retired for error %v", err)
		}
	}
}

func TestGoDocumentPageAndHash(t *testing.T) {
	tab := NewObjectID(":1.80", "/tab/1")
	const uri = "https://example.test/page"
	page := NewGoDocumentPage(tab, uri)
	if !page.Valid() {
		t.Fatalf("expected valid GoDocumentPage")
	}
	if got, want := HashDocumentURI(uri), sha256.Sum256([]byte(uri)); got != want {
		t.Fatalf("HashDocumentURI mismatch")
	}
	if got := HashDocumentURI(""); got != ([32]byte{}) {
		t.Fatalf("empty URI hash should be zero, got %x", got)
	}
	if NewGoDocumentPage(tab, "").Valid() || NewGoDocumentPage(ObjectID{}, uri).Valid() {
		t.Fatalf("incomplete page must be invalid")
	}
}
