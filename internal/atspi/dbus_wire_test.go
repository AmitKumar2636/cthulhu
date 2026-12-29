// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestWireConstantsAndEnumTables(t *testing.T) {
	if ATSPIRoleCount != 132 || int(ATSPIRoleLastDefined) != 131 {
		t.Fatalf("role constants = count %d last %d, want 132/131", ATSPIRoleCount, ATSPIRoleLastDefined)
	}
	if len(ATSPIRoleNames) != int(ATSPIRoleCount) {
		t.Fatalf("len(ATSPIRoleNames) = %d, want %d", len(ATSPIRoleNames), ATSPIRoleCount)
	}
	if ATSPIRoleButton != 43 || ATSPIRolePushButton != ATSPIRoleButton {
		t.Fatalf("button role = %d alias %d, want 43", ATSPIRoleButton, ATSPIRolePushButton)
	}
	if ATSPIRoleName(ATSPIRoleButton) != "button" {
		t.Fatalf("ATSPIRoleName(button) = %q, want button", ATSPIRoleName(ATSPIRoleButton))
	}
	if ATSPIRoleName(ATSPIRoleCount) != "unknown" {
		t.Fatalf("unknown role name = %q, want unknown", ATSPIRoleName(ATSPIRoleCount))
	}
	if ATSPIRoleName(9999) != "unknown" {
		t.Fatalf("huge role name = %q, want unknown", ATSPIRoleName(9999))
	}

	if ATSPIStateCount != 45 || int(ATSPIStateLastDefined) != 44 {
		t.Fatalf("state constants = count %d last %d, want 45/44", ATSPIStateCount, ATSPIStateLastDefined)
	}
	if len(ATSPIStateNickNames) != int(ATSPIStateValidCount) ||
		len(ATSPIStateNames) != int(ATSPIStateValidCount) {
		t.Fatalf("state name tables = %d/%d, want %d", len(ATSPIStateNickNames), len(ATSPIStateNames), ATSPIStateValidCount)
	}
	if ATSPIStateDefault != ATSPIStateIsDefault || ATSPIStateIsDefault != 39 {
		t.Fatalf("default state = %d alias %d, want 39", ATSPIStateIsDefault, ATSPIStateDefault)
	}
	if ATSPIStateNickName(ATSPIStateFocused) != "focused" ||
		ATSPIStateName(ATSPIStateFocused) != "focused" {
		t.Fatalf("focused state names = %q/%q", ATSPIStateNickName(ATSPIStateFocused), ATSPIStateName(ATSPIStateFocused))
	}
	if ATSPIStateNickName(ATSPIStateHasPopup) != "has-popup" ||
		ATSPIStateName(ATSPIStateHasPopup) != "has popup" {
		t.Fatalf("has popup state names = %q/%q", ATSPIStateNickName(ATSPIStateHasPopup), ATSPIStateName(ATSPIStateHasPopup))
	}
	if ATSPIStateNickName(999) != "invalid" || ATSPIStateName(999) != "invalid" {
		t.Fatal("unknown state names did not degrade to invalid")
	}
	if value, ok := ParseATSPIState("FOCUSED"); !ok || value != ATSPIStateFocused {
		t.Fatalf("ParseATSPIState(FOCUSED) = %d, %v", value, ok)
	}
	if value, ok := ParseATSPIState("has tooltip"); !ok || value != ATSPIStateHasTooltip {
		t.Fatalf("ParseATSPIState(has tooltip) = %d, %v", value, ok)
	}
	if _, ok := ParseATSPIState("not-a-state"); ok {
		t.Fatal("ParseATSPIState accepted an unknown name")
	}

	if ATSPIRelationCount != 24 || ATSPIRelationValidCount != 23 ||
		len(ATSPIRelationNames) != int(ATSPIRelationValidCount) {
		t.Fatalf("relation constants = %d/%d/%d", ATSPIRelationCount, ATSPIRelationValidCount, len(ATSPIRelationNames))
	}
	if ATSPIRelationName(ATSPIRelationLabelFor) != "label for" {
		t.Fatalf("label relation name = %q", ATSPIRelationName(ATSPIRelationLabelFor))
	}
	if ATSPIRelationName(999) != "" {
		t.Fatalf("unknown relation name = %q, want empty", ATSPIRelationName(999))
	}
}

func TestWireObjectReferences(t *testing.T) {
	reference := ATSPIObjectReference{
		BusName: ":1.42",
		Path:    dbus.ObjectPath("/org/a11y/atspi/accessible/root"),
	}
	if reference.IsZero() || !reference.Valid() {
		t.Fatalf("reference validity = zero %v valid %v", reference.IsZero(), reference.Valid())
	}
	if (ATSPIObjectReference{}).IsZero() != true || (ATSPIObjectReference{}).Valid() {
		t.Fatal("zero reference validity mismatch")
	}
	id := reference.ObjectID()
	if id.BusName != reference.BusName || id.Path != string(reference.Path) {
		t.Fatalf("ObjectID = %#v", id)
	}
	if got := objectReferenceFromID(id); got != reference {
		t.Fatalf("objectReferenceFromID = %#v, want %#v", got, reference)
	}

	tuple := []any{":1.7", dbus.ObjectPath("/org/a11y/atspi/accessible/1")}
	decoded, err := DecodeObjectReference(tuple)
	if err != nil {
		t.Fatal(err)
	}
	if decoded.BusName != ":1.7" || decoded.Path != "/org/a11y/atspi/accessible/1" {
		t.Fatalf("decoded reference = %#v", decoded)
	}
	fromStringPath, err := DecodeObjectReference([]any{":1.7", "/org/a11y/atspi/accessible/2"})
	if err != nil || fromStringPath.Path != "/org/a11y/atspi/accessible/2" {
		t.Fatalf("string path decode = %#v, %v", fromStringPath, err)
	}
	for name, raw := range map[string]any{
		"not tuple": "bad",
		"too short": []any{":1.7"},
		"bus type":  []any{int32(1), dbus.ObjectPath("/x")},
		"path type": []any{":1.7", int32(1)},
		"nil":       nil,
		"too many":  []any{":1.7", dbus.ObjectPath("/x"), "extra"},
	} {
		if _, err := DecodeObjectReference(raw); !errors.Is(err, ErrWireMalformed) {
			t.Errorf("%s: error = %v, want ErrWireMalformed", name, err)
		}
	}

	references, err := DecodeObjectReferences([][]any{
		{":1.1", dbus.ObjectPath("/a")},
		{":1.2", dbus.ObjectPath("/b")},
	})
	if err != nil || len(references) != 2 || references[1].BusName != ":1.2" {
		t.Fatalf("DecodeObjectReferences [][]any = %#v, %v", references, err)
	}
	references, err = DecodeObjectReferences([]any{
		[]any{":1.1", dbus.ObjectPath("/a")},
	})
	if err != nil || len(references) != 1 {
		t.Fatalf("DecodeObjectReferences []any = %#v, %v", references, err)
	}
	if _, err := DecodeObjectReferences(42); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("DecodeObjectReferences wrong type error = %v", err)
	}
	if values, err := DecodeObjectReferenceValues([]any{tuple}); err != nil || values != decoded {
		t.Fatalf("DecodeObjectReferenceValues = %#v, %v", values, err)
	}
	if _, err := DecodeObjectReferenceValues(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty reference values error = %v", err)
	}
}

func TestWireAttributesStatesAndGeometry(t *testing.T) {
	attributes, err := DecodeAttributes(map[string]string{"tag": "push button", "empty": ""})
	if err != nil || attributes["tag"] != "push button" || attributes["empty"] != "" {
		t.Fatalf("DecodeAttributes map = %#v, %v", attributes, err)
	}
	if _, present := attributes["missing"]; present {
		t.Fatal("absent attribute reported present")
	}
	attributes, err = DecodeAttributes(map[string]any{"id": "save", "nested": "value"})
	if err != nil || attributes["id"] != "save" {
		t.Fatalf("DecodeAttributes any map = %#v, %v", attributes, err)
	}
	if _, err := DecodeAttributes(map[string]any{"bad": int32(1)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("malformed attributes error = %v", err)
	}
	if _, err := DecodeAttributes([]string{"bad"}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("wrong attribute map error = %v", err)
	}

	stateSet, err := DecodeStateSet([]uint32{(1 << ATSPIStateFocused) | (1 << ATSPIStateShowing), 0})
	if err != nil {
		t.Fatal(err)
	}
	if !stateSet.Has(ATSPIStateFocused) || !stateSet.HasState(ATSPIStateShowing) {
		t.Fatal("decoded state bits missing")
	}
	if stateSet.Has(ATSPIStateInvalid) || stateSet.Has(ATSPIStateSelected) || stateSet.Has(ATSPIStateLastDefined) || stateSet.Has(1000) {
		t.Fatal("state set reported unset, invalid, sentinel, or out-of-range state")
	}
	if stateSet.Empty() || !(ATSPIStateSet{}).Empty() {
		t.Fatal("state set Empty mismatch")
	}
	stateSet, err = DecodeStateSet([]any{uint32(1 << ATSPIStateVisible), uint32(1 << (ATSPIStateReadOnly - 32))})
	if err != nil || !stateSet.Has(ATSPIStateVisible) || !stateSet.Has(ATSPIStateReadOnly) {
		t.Fatalf("DecodeStateSet any = %#v, %v", stateSet, err)
	}
	if _, err := DecodeStateSet([]any{int32(1)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("malformed state set error = %v", err)
	}
	if values, err := DecodeStateSetValues([]any{[]uint32{1 << ATSPIStateEnabled, 0}}); err != nil || !values.Has(ATSPIStateEnabled) {
		t.Fatalf("DecodeStateSetValues = %#v, %v", values, err)
	}
	if _, err := DecodeStateSetValues(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty state values error = %v", err)
	}

	rect, err := DecodeExtents([]any{int32(-5), int32(10), int32(200), int32(40)})
	if err != nil || rect != (ATSPIRect{X: -5, Y: 10, Width: 200, Height: 40}) {
		t.Fatalf("DecodeExtents = %#v, %v", rect, err)
	}
	if !rect.Valid() || rect.Rectangle() != (Rectangle{X: -5, Y: 10, Width: 200, Height: 40}) {
		t.Fatalf("extents conversion = %#v valid %v", rect.Rectangle(), rect.Valid())
	}
	rect, err = DecodeExtents([4]int32{1, 2, 3, 4})
	if err != nil || rect.X != 1 || rect.Height != 4 {
		t.Fatalf("DecodeExtents array = %#v, %v", rect, err)
	}
	rect, err = DecodeExtentsValues([]any{int32(1), int32(2), int32(3), int32(4)})
	if err != nil || rect != (ATSPIRect{X: 1, Y: 2, Width: 3, Height: 4}) {
		t.Fatalf("DecodeExtentsValues flat = %#v, %v", rect, err)
	}
	rect, err = DecodeExtentsValues([]any{[]any{int32(1), int32(2), int32(3), int32(4)}})
	if err != nil || rect != (ATSPIRect{X: 1, Y: 2, Width: 3, Height: 4}) {
		t.Fatalf("DecodeExtentsValues tuple = %#v, %v", rect, err)
	}
	for name, values := range map[string][]any{
		"short":    {int32(1), int32(2), int32(3)},
		"type":     {int32(1), int32(2), int32(3), "bad"},
		"too long": {int32(1), int32(2), int32(3), int32(4), int32(5)},
	} {
		if _, err := DecodeExtentsValues(values); !errors.Is(err, ErrWireMalformed) {
			t.Errorf("extents %s error = %v", name, err)
		}
	}
	x, y, err := DecodePositionValues([]any{int32(-1), int32(2)})
	if err != nil || x != -1 || y != 2 {
		t.Fatalf("DecodePositionValues = %d,%d %v", x, y, err)
	}
	width, height, err := DecodeSizeValues([]any{int32(30), int32(40)})
	if err != nil || width != 30 || height != 40 {
		t.Fatalf("DecodeSizeValues = %d,%d %v", width, height, err)
	}
	if _, _, err := DecodePositionValues([]any{int32(1)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("short position error = %v", err)
	}
}

func TestWireRelationsAndText(t *testing.T) {
	relationRaw := []any{
		uint32(ATSPIRelationLabelledBy),
		[]any{
			[]any{":1.7", dbus.ObjectPath("/label")},
			[]any{":1.7", dbus.ObjectPath("/label-2")},
		},
	}
	relation, err := DecodeRelation(relationRaw)
	if err != nil || relation.Type != ATSPIRelationLabelledBy || len(relation.Targets) != 2 {
		t.Fatalf("DecodeRelation = %#v, %v", relation, err)
	}
	if relation.Name() != "labelled by" {
		t.Fatalf("relation name = %q", relation.Name())
	}
	relations, err := DecodeRelationSet([][]any{relationRaw})
	if err != nil || len(relations) != 1 || relations[0].Targets[1].Path != "/label-2" {
		t.Fatalf("DecodeRelationSet [][]any = %#v, %v", relations, err)
	}
	relations, err = DecodeRelationSet([]any{relationRaw})
	if err != nil || len(relations) != 1 {
		t.Fatalf("DecodeRelationSet []any = %#v, %v", relations, err)
	}
	if _, err := DecodeRelation([]any{uint32(1)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("short relation error = %v", err)
	}
	if _, err := DecodeRelation([]any{"bad", []any{}}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad relation type error = %v", err)
	}
	if _, err := DecodeRelationSet("bad"); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad relation set error = %v", err)
	}

	textRange, err := DecodeTextRange([]any{"hello", int32(0), int32(5)})
	if err != nil || textRange != (ATSPITextRange{Text: "hello", Start: 0, End: 5}) {
		t.Fatalf("DecodeTextRange = %#v, %v", textRange, err)
	}
	textRange, err = DecodeTextRange([]any{[]any{"hello", int32(1), int32(4)}})
	if err != nil || textRange.Start != 1 || textRange.End != 4 {
		t.Fatalf("DecodeTextRange tuple = %#v, %v", textRange, err)
	}
	if _, err := DecodeTextRange([]any{"hello", int32(0)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("short text range error = %v", err)
	}

	selectionRaw := []any{
		[]any{":1.7", dbus.ObjectPath("/text")},
		int32(2),
		[]any{":1.7", dbus.ObjectPath("/text")},
		int32(8),
		true,
	}
	selection, err := DecodeTextSelection(selectionRaw)
	if err != nil || selection.StartOffset != 2 || selection.EndOffset != 8 || !selection.StartIsActive {
		t.Fatalf("DecodeTextSelection = %#v, %v", selection, err)
	}
	selections, err := DecodeTextSelections([][]any{selectionRaw})
	if err != nil || len(selections) != 1 || selections[0].EndOffset != 8 {
		t.Fatalf("DecodeTextSelections [][]any = %#v, %v", selections, err)
	}
	selections, err = DecodeTextSelections([]any{selectionRaw})
	if err != nil || len(selections) != 1 {
		t.Fatalf("DecodeTextSelections []any = %#v, %v", selections, err)
	}
	badSelection := append([]any(nil), selectionRaw...)
	badSelection[4] = "true"
	if _, err := DecodeTextSelection(badSelection); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad selection flag error = %v", err)
	}
	if _, err := DecodeTextSelections("bad"); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad text selections error = %v", err)
	}

	run, err := DecodeTextAttributeRun([]any{
		map[string]string{"weight": "bold"},
		int32(0),
		int32(4),
	})
	if err != nil || run.Attributes["weight"] != "bold" || run.EndOffset != 4 {
		t.Fatalf("DecodeTextAttributeRun = %#v, %v", run, err)
	}
	if _, err := DecodeTextAttributeRun([]any{map[string]string{}, int32(0)}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("short attribute run error = %v", err)
	}
}

func TestWireEvents(t *testing.T) {
	cases := []struct {
		interfaceName string
		member        string
		detail        string
		want          string
	}{
		{"org.a11y.atspi.Event.Object", "StateChanged", "focused", "object:state-changed:focused"},
		{"org.a11y.atspi.Event.Object", "TextCaretMoved", "", "object:text-caret-moved"},
		{"org.a11y.atspi.Event.Focus", "Focus", "", "focus:"},
		{"org.a11y.atspi.Event.Focus", "Focus", "entry", "focus:entry"},
		{"org.a11y.atspi.Event.Object", "StateChanged", "foo/bar", "object:state-changed:foo:bar"},
	}
	for _, testCase := range cases {
		if got := ATSPIEventType(testCase.interfaceName, testCase.member, testCase.detail); got != testCase.want {
			t.Errorf("ATSPIEventType(%q,%q,%q) = %q, want %q",
				testCase.interfaceName, testCase.member, testCase.detail, got, testCase.want)
		}
	}
	iface, err := EventInterfaceName(FocusedStateEvent)
	if err != nil || iface != "org.a11y.atspi.Event.Object" {
		t.Fatalf("EventInterfaceName = %q, %v", iface, err)
	}
	iface, err = EventInterfaceName("focus:")
	if err != nil || iface != "org.a11y.atspi.Event.Focus" {
		t.Fatalf("EventInterfaceName(focus) = %q, %v", iface, err)
	}
	if _, err := EventInterfaceName(":"); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("empty category error = %v", err)
	}
	rule, err := ATSPIEventMatchRule(FocusedStateEvent)
	if err != nil || rule != "type='signal',interface='org.a11y.atspi.Event.Object'" {
		t.Fatalf("ATSPIEventMatchRule = %q, %v", rule, err)
	}

	properties := map[string]dbus.Variant{
		"app-dbus-name":        dbus.MakeVariant(":1.42"),
		"toplevel-object-path": dbus.MakeVariant("/window/1"),
		"pid":                  dbus.MakeVariant(int32(77)),
	}
	event, err := DecodeEvent(
		"org.a11y.atspi.Event.Object",
		"StateChanged",
		":1.42",
		dbus.ObjectPath("/org/a11y/atspi/accessible/root"),
		[]any{
			"focused",
			int32(1),
			int32(0),
			dbus.MakeVariant("payload"),
			properties,
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if event.Type != "object:state-changed:focused" || event.Detail1 != 1 ||
		event.AnyData != "payload" || event.AppBusName != ":1.42" {
		t.Fatalf("decoded event = %#v", event)
	}
	if event.Source.BusName != ":1.42" || event.Source.Path != "/org/a11y/atspi/accessible/root" {
		t.Fatalf("event source = %#v", event.Source)
	}
	if event.TopLevelObjectPath != "/window/1" || event.PID != 77 || !event.HasPID || !event.HasSource {
		t.Fatalf("event properties = top %q pid %d known %v/%v", event.TopLevelObjectPath, event.PID, event.HasPID, event.HasSource)
	}
	if value, ok := event.Property("app-dbus-name"); !ok || value != ":1.42" {
		t.Fatalf("event property = %#v, %v", value, ok)
	}

	oldEvent, err := DecodeEvent(
		"org.a11y.atspi.Event.Object",
		"PropertyChange",
		":1.9",
		dbus.ObjectPath("/sender/object"),
		[]any{
			"accessible-name",
			int32(0),
			int32(0),
			"New name",
			[]any{":1.7", dbus.ObjectPath("/source/object")},
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if oldEvent.Type != "object:property-change:accessible-name" ||
		oldEvent.Source.BusName != ":1.7" || oldEvent.Source.Path != "/source/object" ||
		oldEvent.AppBusName != ":1.7" || oldEvent.AnyData != "New name" || len(oldEvent.Properties) != 0 {
		t.Fatalf("old event = %#v", oldEvent)
	}

	signal := &dbus.Signal{
		Sender: ":1.42",
		Path:   dbus.ObjectPath("/org/a11y/atspi/accessible/root"),
		Name:   "org.a11y.atspi.Event.Object.StateChanged",
		Body:   []any{"focused", int32(1), int32(0), dbus.MakeVariant(""), map[string]dbus.Variant{}},
	}
	signalEvent, err := DecodeEventSignal(signal)
	if err != nil || signalEvent.Type != "object:state-changed:focused" {
		t.Fatalf("DecodeEventSignal = %#v, %v", signalEvent, err)
	}
	if _, err := DecodeEventSignal(nil); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("nil signal error = %v", err)
	}
	if _, err := DecodeEventSignal(&dbus.Signal{Name: "unqualified"}); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("unqualified signal error = %v", err)
	}

	malformedEvents := []struct {
		name   string
		iface  string
		member string
		body   []any
	}{
		{"bad interface", "org.example.Event.Object", "StateChanged", signal.Body},
		{"empty member", "org.a11y.atspi.Event.Object", "", signal.Body},
		{"short body", "org.a11y.atspi.Event.Object", "StateChanged", signal.Body[:4]},
		{"detail type", "org.a11y.atspi.Event.Object", "StateChanged", []any{int32(1), int32(0), int32(0), dbus.MakeVariant(""), map[string]dbus.Variant{}}},
		{"detail1 type", "org.a11y.atspi.Event.Object", "StateChanged", []any{"focused", "bad", int32(0), dbus.MakeVariant(""), map[string]dbus.Variant{}}},
		{"fifth type", "org.a11y.atspi.Event.Object", "StateChanged", []any{"focused", int32(0), int32(0), dbus.MakeVariant(""), 42}},
	}
	for _, testCase := range malformedEvents {
		t.Run(testCase.name, func(t *testing.T) {
			if _, err := DecodeEvent(testCase.iface, testCase.member, ":1.2", "/x", testCase.body); !errors.Is(err, ErrWireMalformed) {
				t.Fatalf("error = %v, want ErrWireMalformed", err)
			}
		})
	}
}

func TestWireErrorClassification(t *testing.T) {
	if got := ClassifyDBusError(nil); got != DBusErrorOther {
		t.Fatalf("nil classification = %v", got)
	}
	cases := []struct {
		name string
		err  error
		want DBusErrorKind
	}{
		{"unanswered sentinel", ErrDBusUnanswered, DBusErrorUnanswered},
		{"deadline", context.DeadlineExceeded, DBusErrorUnanswered},
		{"canceled", context.Canceled, DBusErrorUnanswered},
		{"invalid cache", ErrInvalidCacheItem, DBusErrorMalformed},
		{"wire malformed", ErrWireMalformed, DBusErrorMalformed},
		{"unknown method", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, DBusErrorUnsupported},
		{"unknown interface", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}, DBusErrorUnsupported},
		{"invalid args sentinel", ErrDBusInvalidArgs, DBusErrorInvalidArgs},
		{"invalid args", dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs"}, DBusErrorInvalidArgs},
		{"unknown property", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}, DBusErrorInvalidArgs},
		{"property read only", dbus.Error{Name: "org.freedesktop.DBus.Error.PropertyReadOnly"}, DBusErrorInvalidArgs},
		{"property write only", dbus.Error{Name: "org.freedesktop.DBus.Error.PropertyWriteOnly"}, DBusErrorInvalidArgs},
		{"not supported", dbus.Error{Name: "org.a11y.atspi.Error.NotSupported"}, DBusErrorUnsupported},
		{"unknown object", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}, DBusErrorObjectMissing},
		{"no such object", dbus.Error{Name: "org.freedesktop.DBus.Error.NoSuchObject"}, DBusErrorObjectMissing},
		{"service unknown", dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, DBusErrorServiceGone},
		{"name has no owner", dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, DBusErrorServiceGone},
		{"no reply", dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, DBusErrorUnanswered},
		{"closed", dbus.ErrClosed, DBusErrorServiceGone},
		{"missing object text", errors.New("could not be processed as object /x does not exist"), DBusErrorObjectMissing},
		{"invalid args text", errors.New("invalid signature"), DBusErrorInvalidArgs},
		{"timeout text", errors.New("did not receive a reply"), DBusErrorUnanswered},
		{"malformed text", errors.New("invalid cache item"), DBusErrorMalformed},
		{"other", errors.New("application failed"), DBusErrorOther},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := ClassifyDBusError(testCase.err); got != testCase.want {
				t.Fatalf("ClassifyDBusError(%v) = %v, want %v", testCase.err, got, testCase.want)
			}
		})
	}
	if DBusErrorUnanswered.String() != "unanswered" || DBusErrorObjectMissing.String() != "object-missing" ||
		DBusErrorInvalidArgs.String() != "invalid-args" {
		t.Fatal("DBusErrorKind.String mismatch")
	}
	if IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs"}) ||
		IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}) ||
		IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.PropertyReadOnly"}) ||
		IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.PropertyWriteOnly"}) {
		t.Fatal("IsInterfaceUnsupportedError returned true for invalid-args/property error")
	}
	if !IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}) ||
		!IsInterfaceUnsupportedError(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}) ||
		!IsInterfaceUnsupportedError(dbus.Error{Name: "org.a11y.atspi.Error.NotSupported"}) {
		t.Fatal("IsInterfaceUnsupportedError returned false for interface/method absence")
	}
	invalidArgsErr := dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"bad args"}}
	wrappedInvalidArgs := WrapDBusError(invalidArgsErr)
	if !errors.Is(wrappedInvalidArgs, ErrDBusInvalidArgs) || errors.Is(wrappedInvalidArgs, ErrDBusUnsupported) {
		t.Fatalf("wrapped InvalidArgs error = %v", wrappedInvalidArgs)
	}

	original := dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"no method"}}
	wrapped := WrapDBusError(original)
	if wrapped == nil || wrapped.Error() != original.Error() {
		t.Fatalf("WrapDBusError changed text: %q vs %q", wrapped, original.Error())
	}
	var preserved dbus.Error
	if !errors.Is(wrapped, ErrDBusUnsupported) || !errors.As(wrapped, &preserved) ||
		preserved.Name != original.Name {
		t.Fatalf("wrapped error does not preserve sentinel and original: %v", wrapped)
	}
	plain := errors.New("plain failure")
	if got := WrapDBusError(plain); got != plain {
		t.Fatalf("unclassified error was wrapped: %v", got)
	}
	if WrapDBusError(nil) != nil {
		t.Fatal("WrapDBusError(nil) != nil")
	}

	// The document retirement classifier must still recognize the provider
	// error phrasing even when wrapped.
	documentError := WrapDBusError(errors.New("could not be processed as object /doc does not exist"))
	if !errors.Is(documentError, ErrDBusObjectMissing) {
		t.Fatalf("document missing object error = %v", documentError)
	}
	if strings.TrimSpace(documentError.Error()) == "" {
		t.Fatal("document error text lost")
	}
}

func TestWireVariantUnwrappingAndAttributesMatch(t *testing.T) {
	var nested any = dbus.MakeVariant("final")
	outer := dbus.MakeVariant(nested)
	if got := unwrapVariant(outer); got != "final" {
		t.Fatalf("unwrapVariant = %#v", got)
	}
	properties, err := DecodeEventProperties(map[string]any{"x": dbus.MakeVariant(int32(3))})
	if err != nil || !reflect.DeepEqual(properties, map[string]any{"x": int32(3)}) {
		t.Fatalf("DecodeEventProperties = %#v, %v", properties, err)
	}
	if _, err := DecodeEventProperties("bad"); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("bad event properties error = %v", err)
	}
	if attrs, err := DecodeAttributes(map[string]string{}); err != nil || len(attrs) != 0 {
		t.Fatalf("DecodeAttributes(empty map[string]string) = %#v, %v", attrs, err)
	}
	if attrs, err := DecodeAttributes(map[string]any{}); err != nil || len(attrs) != 0 {
		t.Fatalf("DecodeAttributes(empty map[string]any) = %#v, %v", attrs, err)
	}
	if attrs, err := DecodeAttributes(nil); err != nil || len(attrs) != 0 {
		t.Fatalf("DecodeAttributes(nil) = %#v, %v", attrs, err)
	}
	if props, err := DecodeEventProperties(map[string]dbus.Variant{}); err != nil || len(props) != 0 {
		t.Fatalf("DecodeEventProperties(empty) = %#v, %v", props, err)
	}
}

func TestWireStateSetBitmask(t *testing.T) {
	t.Run("caja live payload", func(t *testing.T) {
		set := NewATSPIStateSet([]uint32{0x43000100, 0})
		if set.Empty() {
			t.Fatal("expected non-empty state set for caja")
		}
		for _, want := range []uint32{ATSPIStateEnabled, ATSPIStateSensitive, ATSPIStateShowing, ATSPIStateVisible} {
			if !set.Has(want) {
				t.Errorf("missing expected state %d (%s)", want, ATSPIStateNickName(want))
			}
		}
		for _, unwanted := range []uint32{ATSPIStateInvalid, ATSPIStateFocusable, ATSPIStateFocused, ATSPIStateDefunct, ATSPIStateReadOnly} {
			if set.Has(unwanted) {
				t.Errorf("unexpected state %d (%s)", unwanted, ATSPIStateNickName(unwanted))
			}
		}
		var snap Snapshot
		applyStateSetToSnapshot(&snap, set)
		if !snap.StatesKnown || !snap.SensitiveKnown || !snap.Sensitive || !snap.Showing || !snap.Visible || snap.Focusable || snap.Invalid || snap.Defunct {
			t.Fatalf("unexpected snapshot from caja state mask: %+v", snap)
		}
	})

	t.Run("mate-terminal live payload", func(t *testing.T) {
		set, err := DecodeStateSetValues([]any{[]uint32{0x43000900, 0}})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []uint32{ATSPIStateEnabled, ATSPIStateFocusable, ATSPIStateSensitive, ATSPIStateShowing, ATSPIStateVisible} {
			if !set.Has(want) {
				t.Errorf("missing expected state %d (%s)", want, ATSPIStateNickName(want))
			}
		}
		for _, unwanted := range []uint32{ATSPIStateInvalid, ATSPIStateFocused, ATSPIStateDefunct} {
			if set.Has(unwanted) {
				t.Errorf("unexpected state %d (%s)", unwanted, ATSPIStateNickName(unwanted))
			}
		}
		var snap Snapshot
		applyStateSetToSnapshot(&snap, set)
		if !snap.StatesKnown || !snap.Sensitive || !snap.Focusable || !snap.Showing || !snap.Visible || snap.Invalid {
			t.Fatalf("unexpected snapshot from mate-terminal state mask: %+v", snap)
		}
	})

	t.Run("empty root payload", func(t *testing.T) {
		set := NewATSPIStateSet([]uint32{0, 0})
		if !set.Empty() {
			t.Fatalf("expected empty state set for [0, 0], got %#v", set)
		}
		if set.Has(ATSPIStateInvalid) {
			t.Fatal("[0, 0] must not set ATSPIStateInvalid")
		}
		var snap Snapshot
		applyStateSetToSnapshot(&snap, set)
		if !snap.StatesKnown || snap.Invalid || snap.Defunct || snap.Visible || snap.Showing || snap.Sensitive {
			t.Fatalf("unexpected snapshot from [0, 0]: %+v", snap)
		}
	})

	t.Run("high word bits 32..63", func(t *testing.T) {
		high := uint32(1<<(ATSPIStateIndeterminate-32)) |
			uint32(1<<(ATSPIStateHasPopup-32)) |
			uint32(1<<(ATSPIStateReadOnly-32)) |
			uint32(1<<(ATSPIStateLastDefined-32))
		set := NewATSPIStateSet([]uint32{0, high, 0, 0, 0xffffffff})
		if set.Empty() {
			t.Fatal("expected non-empty state set for high-word bits")
		}
		for _, want := range []uint32{ATSPIStateIndeterminate, ATSPIStateHasPopup, ATSPIStateReadOnly} {
			if !set.Has(want) {
				t.Errorf("missing expected high-word state %d (%s)", want, ATSPIStateNickName(want))
			}
		}
		if set.Has(ATSPIStateLastDefined) {
			t.Fatal("sentinel ATSPIStateLastDefined must report false from Has")
		}
		if set.Has(ATSPIStateInvalid) || set.Has(ATSPIStateEnabled) {
			t.Fatal("unexpected low-word state set from high-word input")
		}
		var snap Snapshot
		applyStateSetToSnapshot(&snap, set)
		if !snap.Indeterminate || !snap.HasPopup || !snap.ReadOnly || snap.Invalid {
			t.Fatalf("unexpected snapshot from high-word mask: %+v", snap)
		}
	})
}
