// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

func TestGoEventDecodeBasicAndFields(t *testing.T) {
	captured := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	raw := ATSPIEvent{
		Type:               TextInsertedEvent + ":system",
		Detail1:            4,
		Detail2:            1,
		AnyData:            dbus.MakeVariant(" "),
		Source:             ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/7"},
		HasSource:          true,
		AppBusName:         ":1.99",
		TopLevelObjectPath: "/org/a11y/atspi/accessible/1",
		PID:                1234,
		HasPID:             true,
	}

	ev, err := DecodeGoEvent(raw, captured)
	if err != nil {
		t.Fatalf("DecodeGoEvent: %v", err)
	}
	if ev.Type != TextInsertedEvent {
		t.Fatalf("Type = %q, want %q", ev.Type, TextInsertedEvent)
	}
	if ev.NativeType != TextInsertedEvent+":system" {
		t.Fatalf("NativeType = %q, want %q", ev.NativeType, TextInsertedEvent+":system")
	}
	if ev.Payload != " " || ev.TextChangeLength != 1 || ev.TextChangeEndsLine {
		t.Fatalf("unexpected text payload metadata: payload=%q len=%d endsLine=%v", ev.Payload, ev.TextChangeLength, ev.TextChangeEndsLine)
	}
	if ev.Detail1 != 4 {
		t.Fatalf("Detail1 = %d, want 4", ev.Detail1)
	}
	if !ev.Captured.Equal(captured) {
		t.Fatalf("Captured = %v, want %v", ev.Captured, captured)
	}
	if ev.Source.ID() != (ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/7"}) {
		t.Fatalf("Source ID = %#v", ev.Source.ID())
	}
	if ev.OriginPath != "/org/a11y/atspi/accessible/7" {
		t.Fatalf("OriginPath = %q", ev.OriginPath)
	}
	if ev.Window != (ObjectID{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/1"}) {
		t.Fatalf("Window = %#v", ev.Window)
	}
	if ev.Source.ApplicationPID != 1234 {
		t.Fatalf("ApplicationPID = %d, want 1234", ev.Source.ApplicationPID)
	}
}

func TestGoEventDecodeTextWhitespaceAndNonStringVariants(t *testing.T) {
	source := ATSPIObjectReference{BusName: ":1.10", Path: "/org/a11y/atspi/accessible/2"}
	for input, want := range map[string]struct {
		payload  string
		length   int
		endsLine bool
	}{
		" ":           {payload: " ", length: 1, endsLine: false},
		"\t":          {payload: "\t", length: 1, endsLine: false},
		"\n":          {payload: "\n", length: 1, endsLine: true},
		"\r":          {payload: "\n", length: 1, endsLine: false},
		"\r\n":        {payload: "\n", length: 2, endsLine: true},
		"":            {payload: "", length: 0, endsLine: false},
		"猫  word\r\n": {payload: "猫 word", length: 9, endsLine: true},
	} {
		ev, err := DecodeGoEvent(ATSPIEvent{
			Type:    TextDeletedEvent,
			AnyData: input,
			Source:  source,
		}, time.Time{})
		if err != nil {
			t.Fatalf("input %q: %v", input, err)
		}
		if ev.Payload != want.payload || ev.TextChangeLength != want.length || ev.TextChangeEndsLine != want.endsLine {
			t.Fatalf("input %q: got (%q, %d, %v), want (%q, %d, %v)",
				input, ev.Payload, ev.TextChangeLength, ev.TextChangeEndsLine,
				want.payload, want.length, want.endsLine)
		}
	}

	nonStrings := []any{nil, int32(42), true, []any{":1.10", dbus.ObjectPath("/x")}, dbus.MakeVariant(uint32(7))}
	for _, value := range nonStrings {
		ev, err := DecodeGoEvent(ATSPIEvent{
			Type:    FocusEvent,
			AnyData: value,
			Source:  source,
		}, time.Time{})
		if err != nil {
			t.Fatalf("non-string %T: %v", value, err)
		}
		if ev.Payload != "" {
			t.Fatalf("non-string %T produced payload %q", value, ev.Payload)
		}
	}
}

func TestGoEventDecodeFallbackAndBounds(t *testing.T) {
	ev, err := DecodeGoEvent(ATSPIEvent{
		Interface:  ATSPIEventInterfaceBase + "Focus",
		Member:     "Focus",
		AppBusName: ":1.77",
		Source:     ATSPIObjectReference{Path: "/org/a11y/atspi/accessible/5"},
		Properties: map[string]any{"toplevel-object-path": "/org/a11y/atspi/accessible/1"},
	}, time.Time{})
	if err != nil {
		t.Fatalf("DecodeGoEvent fallback: %v", err)
	}
	if ev.Type != FocusEvent {
		t.Fatalf("Type = %q, want %q", ev.Type, FocusEvent)
	}
	if ev.Source.BusName != ":1.77" {
		t.Fatalf("Source.BusName = %q, want :1.77", ev.Source.BusName)
	}
	if ev.Window != (ObjectID{BusName: ":1.77", Path: "/org/a11y/atspi/accessible/1"}) {
		t.Fatalf("Window = %#v", ev.Window)
	}

	longPayload := strings.Repeat("é", maxSnapshotFieldLength)
	ev, err = DecodeGoEvent(ATSPIEvent{
		Type:    AnnouncementEvent,
		AnyData: longPayload,
		Source:  ATSPIObjectReference{BusName: ":1.77", Path: "/org/a11y/atspi/accessible/5"},
	}, time.Time{})
	if err != nil {
		t.Fatalf("DecodeGoEvent truncation: %v", err)
	}
	if len(ev.Payload) > maxSnapshotFieldLength || !utf8.ValidString(ev.Payload) {
		t.Fatalf("payload not safely truncated: len=%d validUTF8=%v", len(ev.Payload), utf8.ValidString(ev.Payload))
	}

	if _, err := DecodeGoEvent(ATSPIEvent{}, time.Time{}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty event error = %v, want ErrWireMalformed", err)
	}
}

func TestGoEventDefaultEventTypesMatchesLegacy(t *testing.T) {
	got := DefaultEventTypes()
	if len(got) != len(eventTypes) {
		t.Fatalf("len(DefaultEventTypes()) = %d, want %d", len(got), len(eventTypes))
	}
	for i := range eventTypes {
		if got[i] != eventTypes[i] {
			t.Fatalf("event type[%d] = %q, want %q", i, got[i], eventTypes[i])
		}
	}
	// Mutating returned slice must not affect subsequent calls or legacy list.
	got[0] = "mutated:event"
	if DefaultEventTypes()[0] != eventTypes[0] {
		t.Fatal("DefaultEventTypes did not return a defensive copy")
	}
}

func TestGoEventMirrorEventFromATSPI(t *testing.T) {
	childRef := []any{":1.1", dbus.ObjectPath("/doc/child")}
	tests := []struct {
		name   string
		raw    ATSPIEvent
		wantOK bool
		want   MirrorEvent
	}{
		{
			name:   "children add",
			raw:    ATSPIEvent{Type: ChildrenAddedEvent + ":system", Detail1: 2, AnyData: childRef, Source: ATSPIObjectReference{Path: "/doc"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventChildrenAdd, Path: "/doc", ChildPath: "/doc/child", Index: 2},
		},
		{
			name:   "children remove",
			raw:    ATSPIEvent{Type: ChildrenRemovedEvent, Detail1: 1, AnyData: ATSPIObjectReference{BusName: ":1.1", Path: "/doc/child"}, Source: ATSPIObjectReference{Path: "/doc"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventChildrenRemove, Path: "/doc", ChildPath: "/doc/child", Index: 1},
		},
		{
			name:   "children additional ignored",
			raw:    ATSPIEvent{Type: "object:children-changed:additional", Source: ATSPIObjectReference{Path: "/doc"}},
			wantOK: false,
		},
		{
			name:   "defunct true",
			raw:    ATSPIEvent{Type: DefunctStateEvent, Detail1: 1, Source: ATSPIObjectReference{Path: "/doc/item"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventStateDefunct, Path: "/doc/item"},
		},
		{
			name:   "defunct false ignored",
			raw:    ATSPIEvent{Type: DefunctStateEvent, Detail1: 0, Source: ATSPIObjectReference{Path: "/doc/item"}},
			wantOK: false,
		},
		{
			name:   "document load complete",
			raw:    ATSPIEvent{Type: DocumentLoadCompleteEvent, Source: ATSPIObjectReference{Path: "/doc"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventDocumentLoadComplete, Path: "/doc"},
		},
		{
			name:   "text inserted",
			raw:    ATSPIEvent{Type: TextInsertedEvent + ":system", Source: ATSPIObjectReference{Path: "/doc/text"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventTextChanged, Path: "/doc/text"},
		},
		{
			name:   "text attributes changed",
			raw:    ATSPIEvent{Type: TextAttributesChangedEvent, Source: ATSPIObjectReference{Path: "/doc/text"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventTextChanged, Path: "/doc/text"},
		},
		{
			name:   "property change",
			raw:    ATSPIEvent{Type: AccessibleNameEvent, Source: ATSPIObjectReference{Path: "/doc/btn"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventPropertyChanged, Path: "/doc/btn"},
		},
		{
			name:   "accessible value property change",
			raw:    ATSPIEvent{Type: AccessibleValueEvent, Source: ATSPIObjectReference{Path: "/doc/slider"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventPropertyChanged, Path: "/doc/slider"},
		},
		{
			name:   "value changed",
			raw:    ATSPIEvent{Type: ValueChangedEvent, Source: ATSPIObjectReference{Path: "/doc/slider"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventPropertyChanged, Path: "/doc/slider"},
		},
		{
			name:   "non-semantic widget property change ignored",
			raw:    ATSPIEvent{Type: "object:property-change:widget", Source: ATSPIObjectReference{Path: "/doc/btn"}},
			wantOK: false,
		},
		{
			name:   "non-semantic renderer property change ignored",
			raw:    ATSPIEvent{Type: "object:property-change:renderer", Source: ATSPIObjectReference{Path: "/doc/cell"}},
			wantOK: false,
		},
		{
			name:   "non-semantic accessible-parent property change ignored",
			raw:    ATSPIEvent{Type: "object:property-change:accessible-parent", Source: ATSPIObjectReference{Path: "/doc/btn"}},
			wantOK: false,
		},
		{
			name:   "semantic state change",
			raw:    ATSPIEvent{Type: "object:state-changed:checked", Detail1: 1, Source: ATSPIObjectReference{Path: "/doc/cb"}},
			wantOK: true,
			want:   MirrorEvent{Kind: EventStateChanged, Path: "/doc/cb"},
		},
		{
			name:   "focused state ignored",
			raw:    ATSPIEvent{Type: FocusedStateEvent, Detail1: 1, Source: ATSPIObjectReference{Path: "/doc/btn"}},
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := MirrorEventFromATSPI(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Fatalf("got %#v, want %#v", got, tc.want)
			}
		})
	}
}

func TestGoEventDispatcherDeferredSelectionOrdering(t *testing.T) {
	now := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	tick := func() time.Time {
		now = now.Add(time.Millisecond)
		return now
	}
	d := NewGoEventDispatcher(GoEventDispatcherConfig{Now: tick})
	epoch := d.SecureEpoch()

	selA1 := ATSPIEvent{Type: SelectionChangedEvent, Detail1: 1, Source: ATSPIObjectReference{BusName: ":1.1", Path: "/table/a"}}
	selA2 := ATSPIEvent{Type: SelectionChangedEvent, Detail1: 2, Source: ATSPIObjectReference{BusName: ":1.1", Path: "/table/a"}}
	selB1 := ATSPIEvent{Type: SelectionChangedEvent, Detail1: 3, Source: ATSPIObjectReference{BusName: ":1.1", Path: "/table/b"}}
	focus := ATSPIEvent{Type: FocusEvent, Detail1: 0, Source: ATSPIObjectReference{BusName: ":1.1", Path: "/button"}}

	// Coalesce same source.
	if enq, _, err := d.Dispatch(selA1, epoch); err != nil || enq {
		t.Fatalf("selA1: enq=%v err=%v", enq, err)
	}
	if enq, _, err := d.Dispatch(selA2, epoch); err != nil || enq {
		t.Fatalf("selA2: enq=%v err=%v", enq, err)
	}
	if !d.HasPendingSelection() {
		t.Fatal("expected pending selection")
	}

	// Different source flushes selA2 first and defers selB1.
	if enq, _, err := d.Dispatch(selB1, epoch); err != nil || enq {
		t.Fatalf("selB1: enq=%v err=%v", enq, err)
	}
	ev := <-d.Events()
	if ev.Source.Path != "/table/a" || ev.Detail1 != 2 {
		t.Fatalf("first flushed = (%q, %d), want (/table/a, 2)", ev.Source.Path, ev.Detail1)
	}

	// Any other live event flushes selB1 before itself.
	if enq, _, err := d.Dispatch(focus, epoch); err != nil || !enq {
		t.Fatalf("focus: enq=%v err=%v", enq, err)
	}
	ev = <-d.Events()
	if ev.Type != SelectionChangedEvent || ev.Source.Path != "/table/b" || ev.Detail1 != 3 {
		t.Fatalf("flushed before focus = %#v", ev)
	}
	ev = <-d.Events()
	if ev.Type != FocusEvent || ev.Source.Path != "/button" {
		t.Fatalf("focus event = %#v", ev)
	}

	// FlushPendingSelection flushes the last deferred selection.
	if _, _, err := d.Dispatch(selA1, epoch); err != nil {
		t.Fatalf("selA1 again: %v", err)
	}
	if !d.FlushPendingSelection() {
		t.Fatal("FlushPendingSelection returned false")
	}
	ev = <-d.Events()
	if ev.Source.Path != "/table/a" || ev.Detail1 != 1 {
		t.Fatalf("idle flushed = (%q, %d)", ev.Source.Path, ev.Detail1)
	}
	if d.FlushPendingSelection() {
		t.Fatal("second FlushPendingSelection should return false")
	}
}

func TestGoEventDispatcherQueueOverflowNeverBlocks(t *testing.T) {
	d := NewGoEventDispatcher(GoEventDispatcherConfig{})
	epoch := d.SecureEpoch()

	if cap(d.Events()) != eventQueueCapacity {
		t.Fatalf("cap(Events()) = %d, want %d", cap(d.Events()), eventQueueCapacity)
	}

	total := eventQueueCapacity + 15
	enqueuedCount := 0
	for i := 0; i < total; i++ {
		enq, _, err := d.Dispatch(ATSPIEvent{
			Type:    FocusEvent,
			Detail1: int32(i),
			Source:  ATSPIObjectReference{BusName: ":1.1", Path: "/item"},
		}, epoch)
		if err != nil {
			t.Fatalf("Dispatch(%d): %v", i, err)
		}
		if enq {
			enqueuedCount++
		}
	}
	if enqueuedCount != eventQueueCapacity {
		t.Fatalf("enqueuedCount = %d, want %d", enqueuedCount, eventQueueCapacity)
	}
	if got := d.Overflow(); got != 15 {
		t.Fatalf("Overflow() = %d, want 15", got)
	}
}

func TestGoEventDispatcherSecureEpochDropsStaleAndClearsPending(t *testing.T) {
	var resetEpoch atomic.Uint64
	var d *GoEventDispatcher
	d = NewGoEventDispatcher(GoEventDispatcherConfig{
		OnSecureReset: func(newEpoch uint64) {
			// Must be called with no lock held: calling SecureEpoch/HasPendingSelection
			// inside the callback would deadlock if a mutex were held.
			if d.SecureEpoch() != newEpoch || d.HasPendingSelection() {
				t.Errorf("unexpected state during OnSecureReset(%d)", newEpoch)
			}
			resetEpoch.Store(newEpoch)
		},
	})
	oldEpoch := d.SecureEpoch()

	_, _, _ = d.Dispatch(ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.1", Path: "/pre"},
	}, oldEpoch)
	_, _, _ = d.Dispatch(ATSPIEvent{
		Type:   SelectionChangedEvent,
		Source: ATSPIObjectReference{BusName: ":1.1", Path: "/table"},
	}, oldEpoch)

	newEpoch := d.AdvanceSecureEpoch()
	if newEpoch != oldEpoch+1 || resetEpoch.Load() != newEpoch {
		t.Fatalf("newEpoch=%d resetEpoch=%d", newEpoch, resetEpoch.Load())
	}
	if d.HasPendingSelection() {
		t.Fatal("pending selection was not cleared on secure reset")
	}
	select {
	case ev := <-d.Events():
		t.Fatalf("stale queued event survived secure reset: %#v", ev)
	default:
	}

	enq, _, err := d.Dispatch(ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.1", Path: "/stale"},
	}, oldEpoch)
	if err != nil || enq {
		t.Fatalf("stale event accepted: enq=%v err=%v", enq, err)
	}

	enq, _, err = d.Dispatch(ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.1", Path: "/fresh"},
	}, newEpoch)
	if err != nil || !enq {
		t.Fatalf("fresh event rejected: enq=%v err=%v", enq, err)
	}
	ev := <-d.Events()
	if ev.Source.Path != "/fresh" {
		t.Fatalf("received %q, want /fresh", ev.Source.Path)
	}
}

func TestGoEventDispatcherInvalidationBeforeQueue(t *testing.T) {
	bus := ":1.55"
	rootID := ObjectID{BusName: bus, Path: "/doc"}
	childID := ObjectID{BusName: bus, Path: "/doc/item"}
	tree, err := NewAccessibleTree(rootID, []TreeNode{
		{Snapshot: Snapshot{BusName: bus, Path: rootID.Path, Role: "document web", Name: "Doc"}, Children: []ObjectID{childID}},
		{Snapshot: Snapshot{BusName: bus, Path: childID.Path, Role: "list item", Name: "Item", PositionInSet: 1, SetSize: 1}},
	})
	if err != nil {
		t.Fatalf("NewAccessibleTree: %v", err)
	}

	var order []string
	var d *GoEventDispatcher
	d = NewGoEventDispatcher(GoEventDispatcherConfig{
		Invalidate: func(raw ATSPIEvent) []Repair {
			// Verify no lock is held by calling into dispatcher.
			_ = d.SecureEpoch()
			order = append(order, "invalidate")
			me, ok := MirrorEventFromATSPI(raw)
			if !ok {
				return nil
			}
			return tree.ApplyMirrorEvent(raw.Source.BusName, me)
		},
		Filter: func(ev Event) bool {
			_ = d.SecureEpoch()
			order = append(order, "filter")
			return true
		},
	})

	raw := ATSPIEvent{
		Type:   TextInsertedEvent + ":system",
		Source: ATSPIObjectReference{BusName: bus, Path: dbus.ObjectPath(childID.Path)},
	}
	enq, repairs, err := d.Dispatch(raw, d.SecureEpoch())
	if err != nil || !enq {
		t.Fatalf("Dispatch: enq=%v err=%v", enq, err)
	}
	if len(repairs) != 1 || repairs[0] != (Repair{Kind: RepairRefetchText, Path: childID.Path}) {
		t.Fatalf("repairs = %#v", repairs)
	}
	if len(order) != 2 || order[0] != "invalidate" || order[1] != "filter" {
		t.Fatalf("callback order = %v, want [invalidate filter]", order)
	}
	if ev := <-d.Events(); ev.Type != TextInsertedEvent {
		t.Fatalf("queued event type = %q, want %q", ev.Type, TextInsertedEvent)
	}
}

func TestGoEventDispatcherEnrichOrderAndPreservesFields(t *testing.T) {
	captured := time.Date(2026, 12, 28, 10, 30, 0, 0, time.UTC)
	var order []string
	var filterSawRole, filterSawName string
	var filterSawFocused bool

	var d *GoEventDispatcher
	d = NewGoEventDispatcher(GoEventDispatcherConfig{
		Now: func() time.Time { return captured },
		Invalidate: func(raw ATSPIEvent) []Repair {
			_ = d.SecureEpoch()
			order = append(order, "invalidate")
			return nil
		},
		Enrich: func(raw ATSPIEvent, ev *Event) {
			// Verify no lock is held while invoking Enrich.
			_ = d.SecureEpoch()
			_ = d.HasPendingSelection()
			order = append(order, "enrich")
			ev.Source.Role = "push button"
			ev.Source.Name = "Save"
			ev.Source.Focused = true
			ev.Source.Text = "existing text"
		},
		Filter: func(ev Event) bool {
			_ = d.SecureEpoch()
			order = append(order, "filter")
			filterSawRole = ev.Source.Role
			filterSawName = ev.Source.Name
			filterSawFocused = ev.Source.Focused
			return ev.Source.Role == "push button"
		},
	})

	raw := ATSPIEvent{
		Type:    TextInsertedEvent + ":system",
		Detail1: 2,
		AnyData: dbus.MakeVariant("hi\r\n"),
		Source:  ATSPIObjectReference{BusName: ":1.88", Path: "/org/a11y/atspi/accessible/btn"},
	}
	enq, _, err := d.Dispatch(raw, d.SecureEpoch())
	if err != nil || !enq {
		t.Fatalf("Dispatch: enq=%v err=%v", enq, err)
	}
	if len(order) != 3 || order[0] != "invalidate" || order[1] != "enrich" || order[2] != "filter" {
		t.Fatalf("callback order = %v, want [invalidate enrich filter]", order)
	}
	if filterSawRole != "push button" || filterSawName != "Save" || !filterSawFocused {
		t.Fatalf("Filter saw role=%q name=%q focused=%v", filterSawRole, filterSawName, filterSawFocused)
	}
	ev := <-d.Events()
	if !ev.Captured.Equal(captured) {
		t.Fatalf("Captured = %v, want %v", ev.Captured, captured)
	}
	if ev.Payload != "hi" || ev.TextChangeLength != 4 || !ev.TextChangeEndsLine {
		t.Fatalf("decoded text metadata lost: payload=%q len=%d endsLine=%v", ev.Payload, ev.TextChangeLength, ev.TextChangeEndsLine)
	}
	if ev.Source.Text != "existing text" || ev.Source.Role != "push button" || ev.Source.Name != "Save" {
		t.Fatalf("unexpected enriched source: %#v", ev.Source)
	}

	// SetEnrich replacing hook and secure epoch bump during Enrich drops stale event.
	filterCalled := false
	d.SetFilter(func(ev Event) bool {
		filterCalled = true
		return true
	})
	d.SetEnrich(func(raw ATSPIEvent, ev *Event) {
		d.AdvanceSecureEpoch()
	})
	enq, _, err = d.Dispatch(raw, d.SecureEpoch())
	if err != nil || enq {
		t.Fatalf("stale-after-enrich Dispatch: enq=%v err=%v, want false, nil", enq, err)
	}
	if filterCalled {
		t.Fatal("Filter should not run when secure epoch advanced during Enrich")
	}
}

func TestGoEventDispatcherFilterPreservesDeferredSelection(t *testing.T) {
	d := NewGoEventDispatcher(GoEventDispatcherConfig{
		Filter: func(ev Event) bool {
			return ev.Source.BusName == ":1.fg"
		},
	})
	epoch := d.SecureEpoch()

	fgSel := ATSPIEvent{Type: SelectionChangedEvent, Detail1: 10, Source: ATSPIObjectReference{BusName: ":1.fg", Path: "/table"}}
	bgSel := ATSPIEvent{Type: SelectionChangedEvent, Detail1: 99, Source: ATSPIObjectReference{BusName: ":1.bg", Path: "/other"}}
	bgFocus := ATSPIEvent{Type: FocusEvent, Detail1: 1, Source: ATSPIObjectReference{BusName: ":1.bg", Path: "/noise"}}

	_, _, _ = d.Dispatch(fgSel, epoch)
	if enq, _, err := d.Dispatch(bgSel, epoch); err != nil || enq {
		t.Fatalf("bgSel: enq=%v err=%v", enq, err)
	}
	if enq, _, err := d.Dispatch(bgFocus, epoch); err != nil || enq {
		t.Fatalf("bgFocus: enq=%v err=%v", enq, err)
	}

	if !d.HasPendingSelection() {
		t.Fatal("background events disrupted pending foreground selection")
	}
	select {
	case ev := <-d.Events():
		t.Fatalf("unexpected premature flush: %#v", ev)
	default:
	}

	if !d.FlushPendingSelection() {
		t.Fatal("expected foreground selection to flush")
	}
	ev := <-d.Events()
	if ev.Source.BusName != ":1.fg" || ev.Detail1 != 10 {
		t.Fatalf("flushed = %#v, want fg selection detail1=10", ev)
	}
}

func TestGoEventDispatcherDispatchSignalAndRace(t *testing.T) {
	d := NewGoEventDispatcher(GoEventDispatcherConfig{})
	sig := &dbus.Signal{
		Sender: ":1.22",
		Path:   "/org/a11y/atspi/accessible/3",
		Name:   ATSPIEventInterfaceBase + "Object.TextChanged",
		Body: []any{
			"insert",
			int32(0),
			int32(1),
			dbus.MakeVariant("x"),
			map[string]dbus.Variant{
				"app-dbus-name": dbus.MakeVariant(":1.22"),
			},
		},
	}

	enq, _, err := d.DispatchSignal(sig, d.SecureEpoch())
	if err != nil || !enq {
		t.Fatalf("DispatchSignal: enq=%v err=%v", enq, err)
	}
	ev := <-d.Events()
	if ev.Type != TextInsertedEvent || ev.Payload != "x" || ev.Source.BusName != ":1.22" {
		t.Fatalf("signal event = %#v", ev)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-d.Events():
			case <-stop:
				return
			}
		}
	}()

	var producers sync.WaitGroup
	for p := 0; p < 4; p++ {
		producers.Add(1)
		go func(id int) {
			defer producers.Done()
			for i := 0; i < 50; i++ {
				ep := d.SecureEpoch()
				if i%17 == 0 {
					d.AdvanceSecureEpoch()
					ep = d.SecureEpoch()
				}
				kind := FocusEvent
				if i%2 == 0 {
					kind = SelectionChangedEvent
				}
				_, _, _ = d.Dispatch(ATSPIEvent{
					Type:    kind,
					Detail1: int32(i),
					Source:  ATSPIObjectReference{BusName: ":1.1", Path: dbus.ObjectPath("/item")},
				}, ep)
				if i%5 == 0 {
					d.FlushPendingSelection()
				}
			}
		}(p)
	}
	producers.Wait()
	close(stop)
	wg.Wait()
}

func TestGoEventDispatcherDropsPropertyChangeFloodAndDeliversFocus(t *testing.T) {
	var invalidated atomic.Int64
	var enriched atomic.Int64
	var filtered atomic.Int64

	d := NewGoEventDispatcher(GoEventDispatcherConfig{
		Invalidate: func(raw ATSPIEvent) []Repair {
			invalidated.Add(1)
			return nil
		},
		Enrich: func(raw ATSPIEvent, ev *Event) {
			enriched.Add(1)
		},
		Filter: func(ev Event) bool {
			filtered.Add(1)
			return true
		},
	})
	epoch := d.SecureEpoch()

	noiseTypes := []string{
		"object:property-change:accessible-parent",
		"object:property-change:widget",
		"object:property-change:renderer",
		"object:property-change:accessible-description",
	}
	for i := 0; i < 200; i++ {
		raw := ATSPIEvent{
			Type:   noiseTypes[i%len(noiseTypes)],
			Source: ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
		}
		if enq, _, err := d.Dispatch(raw, epoch); err != nil || enq {
			t.Fatalf("noise %d (%s): enq=%v err=%v, want false, nil", i, raw.Type, enq, err)
		}
	}

	focus := ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
	}
	focused := ATSPIEvent{
		Type:    FocusedStateEvent,
		Detail1: 1,
		Source:  ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
	}
	nameChange := ATSPIEvent{
		Type:   AccessibleNameEvent,
		Source: ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
	}
	valueChange := ATSPIEvent{
		Type:   AccessibleValueEvent,
		Source: ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
	}
	for _, raw := range []ATSPIEvent{focus, focused, nameChange, valueChange} {
		if enq, _, err := d.Dispatch(raw, epoch); err != nil || !enq {
			t.Fatalf("%s: enq=%v err=%v, want true, nil", raw.Type, enq, err)
		}
	}

	if d.Overflow() != 0 {
		t.Fatalf("Overflow() = %d, want 0", d.Overflow())
	}
	if invalidated.Load() != 204 {
		t.Fatalf("Invalidate calls = %d, want 204", invalidated.Load())
	}
	if enriched.Load() != 4 || filtered.Load() != 4 {
		t.Fatalf("Enrich=%d Filter=%d, want 4/4", enriched.Load(), filtered.Load())
	}

	wantTypes := []string{FocusEvent, FocusedStateEvent, AccessibleNameEvent, AccessibleValueEvent}
	for _, want := range wantTypes {
		ev := <-d.Events()
		if ev.Type != want || ev.Source.Path != "/org/a11y/atspi/accessible/67" {
			t.Fatalf("got (%q, %q), want (%q, accessible/67)", ev.Type, ev.Source.Path, want)
		}
	}
}

func TestGoEventDispatcherFirefoxChromeAutocomplete(t *testing.T) {
	inDoc := false
	d := NewGoEventDispatcher(GoEventDispatcherConfig{
		Enrich: func(raw ATSPIEvent, ev *Event) {
			ev.Source.ApplicationProcess = "firefox"
			ev.Source.Role = "combo box"
			ev.Source.Editable = true
			ev.Source.ReadOnly = false
			ev.Source.HasPopup = true
			ev.Source.Autocomplete = false
			if inDoc {
				ev.Source.BrailleContext = []Snapshot{
					{Role: "document web", Path: "/doc"},
				}
			}
		},
	})
	epoch := d.SecureEpoch()

	urlBar := ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"},
	}
	if enq, _, err := d.Dispatch(urlBar, epoch); err != nil || !enq {
		t.Fatalf("urlBar Dispatch: enq=%v err=%v", enq, err)
	}
	ev := <-d.Events()
	if !ev.Source.Autocomplete {
		t.Fatal("Firefox chrome URL-bar combo box did not set Autocomplete=true")
	}

	inDoc = true
	if enq, _, err := d.Dispatch(urlBar, epoch); err != nil || !enq {
		t.Fatalf("page combo Dispatch: enq=%v err=%v", enq, err)
	}
	ev = <-d.Events()
	if ev.Source.Autocomplete {
		t.Fatal("Firefox in-document combo box unexpectedly set Autocomplete=true")
	}
}
