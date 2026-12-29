// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"
)

type fakeDocNode struct {
	role       string
	name       string
	parent     ObjectID
	states     []uint32
	children   []ObjectID
	attrs      map[string]string
	locale     string
	actions    []string
	extents    ATSPIRect
	selections int32
}

type fakeDocCaller struct {
	mu      sync.Mutex
	nodes   map[ObjectID]*fakeDocNode
	calls   []DBusCall
	handler func(ctx context.Context, call DBusCall) ([]any, error, bool)
}

func newFakeDocCaller() *fakeDocCaller {
	return &fakeDocCaller{
		nodes: make(map[ObjectID]*fakeDocNode),
	}
}

func (f *fakeDocCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	node := f.nodes[ObjectID{BusName: call.BusName, Path: string(call.Path)}]
	f.mu.Unlock()

	if handler != nil {
		vals, err, handled := handler(ctx, call)
		if handled {
			return vals, err
		}
	}
	if node == nil {
		return nil, dbus.Error{
			Name: "org.freedesktop.DBus.Error.UnknownObject",
			Body: []any{fmt.Sprintf("Object %s does not exist", call.Path)},
		}
	}

	switch call.Method {
	case ATSPIAccessibleGetRoleName:
		return []any{node.role}, nil
	case ATSPIAccessibleGetState:
		return encodeTestStateSet(node.states...), nil
	case goDBusPropertiesGetMethod:
		if len(call.Args) != 2 {
			return nil, errors.New("bad Properties.Get args")
		}
		iface, _ := call.Args[0].(string)
		prop, _ := call.Args[1].(string)
		switch {
		case iface == ATSPIAccessibleIface && prop == "Name":
			return []any{dbus.MakeVariant(node.name)}, nil
		case iface == ATSPIAccessibleIface && prop == "Parent":
			if !node.parent.Valid() {
				return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath("/")})}, nil
			}
			return []any{dbus.MakeVariant([]any{node.parent.BusName, dbus.ObjectPath(node.parent.Path)})}, nil
		case iface == ATSPIAccessibleIface && prop == goATSPIChildCountProperty:
			return []any{dbus.MakeVariant(int32(len(node.children)))}, nil
		case iface == ATSPIActionIface && prop == "NActions":
			return []any{dbus.MakeVariant(int32(len(node.actions)))}, nil
		default:
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
		}
	case ATSPIAccessibleGetChildAtIndex:
		slot := int(call.Args[0].(int32))
		if slot < 0 || slot >= len(node.children) {
			return nil, errors.New("slot out of range")
		}
		kid := node.children[slot]
		return []any{[]any{kid.BusName, dbus.ObjectPath(kid.Path)}}, nil
	case ATSPIDocumentGetAttributes:
		return []any{node.attrs}, nil
	case ATSPIDocumentGetLocale:
		return []any{node.locale}, nil
	case ATSPIDocumentGetAttributeValue:
		key, _ := call.Args[0].(string)
		return []any{node.attrs[key]}, nil
	case ATSPIComponentGrabFocus:
		return []any{true}, nil
	case ATSPIComponentScrollTo:
		return nil, nil
	case ATSPIComponentGetExtents:
		return []any{[]any{node.extents.X, node.extents.Y, node.extents.Width, node.extents.Height}}, nil
	case goATSPITextGetNSelectionsMethod:
		return []any{node.selections}, nil
	case goATSPITextRemoveSelectionMethod:
		return []any{true}, nil
	case ATSPITextSetCaretOffset:
		return []any{true}, nil
	case goATSPIActionGetNameMethod:
		idx := int(call.Args[0].(int32))
		if idx < 0 || idx >= len(node.actions) {
			return nil, errors.New("action index out of range")
		}
		return []any{node.actions[idx]}, nil
	case goATSPIActionDoActionMethod:
		return []any{true}, nil
	default:
		return nil, fmt.Errorf("unexpected method %s", call.Method)
	}
}

func (f *fakeDocCaller) methodCalls(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	count := 0
	for _, call := range f.calls {
		if call.Method == method {
			count++
		}
	}
	return count
}

func (f *fakeDocCaller) totalCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeDocCaller) recordedCalls() []DBusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]DBusCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func TestGoDocumentOpsResolveDocumentContextWebAndNonWeb(t *testing.T) {
	const bus = ":1.91"
	appID := NewObjectID(bus, "/app")
	winID := NewObjectID(bus, "/win")
	outerDocID := NewObjectID(bus, "/doc/outer")
	innerDocID := NewObjectID(bus, "/doc/inner")
	paraID := NewObjectID(bus, "/doc/inner/p")
	chromeBtnID := NewObjectID(bus, "/win/btn")

	fake := newFakeDocCaller()
	fake.nodes[appID] = &fakeDocNode{role: "application", name: "Browser"}
	fake.nodes[winID] = &fakeDocNode{role: "frame", name: "Page - Browser", parent: appID}
	fake.nodes[outerDocID] = &fakeDocNode{role: "document web", name: "Outer", parent: winID}
	fake.nodes[innerDocID] = &fakeDocNode{role: "embedded", name: "Frame", parent: outerDocID}
	fake.nodes[paraID] = &fakeDocNode{role: "paragraph", name: "Body", parent: innerDocID}
	fake.nodes[chromeBtnID] = &fakeDocNode{role: "button", name: "Back", parent: winID}

	ops := NewGoDocumentOps(fake, nil)

	// Cache paragraph and inner doc; outer doc, frame, and app fetched over D-Bus.
	cache := map[ObjectID]struct {
		snap   Snapshot
		parent ObjectID
	}{
		paraID: {
			snap:   Snapshot{Role: "paragraph", Name: "Body"},
			parent: innerDocID,
		},
		innerDocID: {
			snap:   Snapshot{Role: "embedded", Name: "Frame"},
			parent: ObjectID{}, // Force fallback D-Bus Parent lookup.
		},
	}
	got, err := ops.ResolveDocumentContext(context.Background(), paraID, func(id ObjectID) (Snapshot, ObjectID, bool) {
		entry, ok := cache[id]
		return entry.snap, entry.parent, ok
	})
	if err != nil {
		t.Fatalf("ResolveDocumentContext(web) failed: %v", err)
	}
	if !got.InDocument() {
		t.Fatalf("expected InDocument() == true")
	}
	if got.Document != innerDocID {
		t.Fatalf("Document = %v, want %v", got.Document, innerDocID)
	}
	if got.TopLevel != outerDocID {
		t.Fatalf("TopLevel = %v, want %v", got.TopLevel, outerDocID)
	}
	if got.Window != winID {
		t.Fatalf("Window = %v, want %v", got.Window, winID)
	}
	if len(got.Ancestors) != 5 {
		t.Fatalf("len(Ancestors) = %d, want 5", len(got.Ancestors))
	}
	// Cached paragraph must not trigger GetRoleName over D-Bus.
	for _, call := range fake.recordedCalls() {
		if call.Method == ATSPIAccessibleGetRoleName && string(call.Path) == paraID.Path {
			t.Fatalf("expected cached paragraph to skip D-Bus GetRoleName")
		}
	}

	// Non-web hierarchy succeeds with empty Document and populated Window.
	nonWeb, err := ops.ResolveDocumentContext(context.Background(), chromeBtnID, nil)
	if err != nil {
		t.Fatalf("ResolveDocumentContext(non-web) failed: %v", err)
	}
	if nonWeb.InDocument() {
		t.Fatalf("expected non-web InDocument() == false, got doc %v", nonWeb.Document)
	}
	if nonWeb.Window != winID {
		t.Fatalf("non-web Window = %v, want %v", nonWeb.Window, winID)
	}
	if len(nonWeb.Ancestors) != 3 {
		t.Fatalf("non-web len(Ancestors) = %d, want 3", len(nonWeb.Ancestors))
	}
}

func TestGoDocumentOpsResolveDocumentContextCycleDepthAndDefunct(t *testing.T) {
	const bus = ":1.92"
	a := NewObjectID(bus, "/a")
	b := NewObjectID(bus, "/b")
	fake := newFakeDocCaller()
	fake.nodes[a] = &fakeDocNode{role: "paragraph", parent: b}
	fake.nodes[b] = &fakeDocNode{role: "section", parent: a}

	ops := NewGoDocumentOps(fake, nil)
	if _, err := ops.ResolveDocumentContext(context.Background(), a, nil); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("cycle err = %v, want ErrStaleObject", err)
	}

	// Depth cap enforced.
	n0 := NewObjectID(bus, "/n0")
	n1 := NewObjectID(bus, "/n1")
	n2 := NewObjectID(bus, "/n2")
	n3 := NewObjectID(bus, "/n3")
	fake.nodes[n0] = &fakeDocNode{role: "paragraph", parent: n1}
	fake.nodes[n1] = &fakeDocNode{role: "section", parent: n2}
	fake.nodes[n2] = &fakeDocNode{role: "document web", parent: n3}
	fake.nodes[n3] = &fakeDocNode{role: "application"}

	ops.MaxDepth = 3
	if _, err := ops.ResolveDocumentContext(context.Background(), n0, nil); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("depth cap err = %v, want ErrStaleObject", err)
	}
	ops.MaxDepth = 4
	res, err := ops.ResolveDocumentContext(context.Background(), n0, nil)
	if err != nil {
		t.Fatalf("depth 4 walk failed: %v", err)
	}
	if len(res.Ancestors) != 4 || res.Document != n2 {
		t.Fatalf("unexpected depth 4 result: %+v", res)
	}

	// Defunct ancestor wraps ErrDocumentRetired.
	defunctID := NewObjectID(bus, "/defunct")
	fake.nodes[defunctID] = &fakeDocNode{role: "document web", states: []uint32{ATSPIStateDefunct}}
	if _, err := ops.ResolveDocumentContext(context.Background(), defunctID, nil); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("defunct err = %v, want ErrDocumentRetired", err)
	}
}

func TestGoDocumentOpsAttributesLocaleAndURIHash(t *testing.T) {
	const bus = ":1.93"
	docURI := NewObjectID(bus, "/doc/uri")
	docURL := NewObjectID(bus, "/doc/docurl")
	docFallback := NewObjectID(bus, "/doc/fallback")
	docEmpty := NewObjectID(bus, "/doc/empty")
	missing := NewObjectID(bus, "/doc/missing")

	fake := newFakeDocCaller()
	fake.nodes[docURI] = &fakeDocNode{
		role:   "document web",
		locale: "en-US",
		attrs:  map[string]string{"URI": "https://example.test/one", "engine": "chromium"},
	}
	fake.nodes[docURL] = &fakeDocNode{
		role:   "document web",
		locale: "fr-FR",
		attrs:  map[string]string{"DocURL": "https://example.test/two"},
	}
	fake.nodes[docFallback] = &fakeDocNode{
		role:  "document web",
		attrs: map[string]string{"DocURL": "https://example.test/three"},
	}
	fake.nodes[docEmpty] = &fakeDocNode{
		role:  "document web",
		attrs: map[string]string{},
	}
	fake.handler = func(ctx context.Context, call DBusCall) ([]any, error, bool) {
		if string(call.Path) == docFallback.Path && call.Method == ATSPIDocumentGetAttributeValue {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, true
		}
		return nil, nil, false
	}

	ops := NewGoDocumentOps(fake, nil)

	attrs, err := ops.GetDocumentAttributes(context.Background(), docURI)
	if err != nil {
		t.Fatalf("GetDocumentAttributes failed: %v", err)
	}
	if attrs["engine"] != "chromium" {
		t.Fatalf("attrs[engine] = %q, want chromium", attrs["engine"])
	}

	locale, err := ops.GetDocumentLocale(context.Background(), docURI)
	if err != nil {
		t.Fatalf("GetDocumentLocale failed: %v", err)
	}
	if locale != "en-US" {
		t.Fatalf("locale = %q, want en-US", locale)
	}

	cases := []struct {
		name string
		id   ObjectID
		want [32]byte
	}{
		{"URI attribute", docURI, sha256.Sum256([]byte("https://example.test/one"))},
		{"DocURL attribute", docURL, sha256.Sum256([]byte("https://example.test/two"))},
		{"fallback GetAttributes", docFallback, sha256.Sum256([]byte("https://example.test/three"))},
		{"empty returns zero digest", docEmpty, [32]byte{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ops.GetDocumentURIHash(context.Background(), tc.id)
			if err != nil {
				t.Fatalf("GetDocumentURIHash failed: %v", err)
			}
			if got != tc.want {
				t.Fatalf("hash = %x, want %x", got, tc.want)
			}
		})
	}

	// Retired/missing errors wrap ErrDocumentRetired.
	if _, err := ops.GetDocumentAttributes(context.Background(), missing); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing GetDocumentAttributes err = %v, want ErrDocumentRetired", err)
	}
	if _, err := ops.GetDocumentLocale(context.Background(), missing); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing GetDocumentLocale err = %v, want ErrDocumentRetired", err)
	}
	if _, err := ops.GetDocumentURIHash(context.Background(), missing); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing GetDocumentURIHash err = %v, want ErrDocumentRetired", err)
	}
}

func TestGoDocumentOpsPlaceDocumentCaretGuardsAndPlacement(t *testing.T) {
	const bus = ":1.94"
	disabledID := NewObjectID(bus, "/disabled")
	enabledID := NewObjectID(bus, "/enabled")
	retiredID := NewObjectID(bus, "/retired")

	fake := newFakeDocCaller()
	fake.nodes[disabledID] = &fakeDocNode{role: "entry"}
	fake.nodes[enabledID] = &fakeDocNode{role: "paragraph", selections: 2}
	ops := NewGoDocumentOps(fake, nil)

	// Disabled control MUST NOT call SetCaretOffset or GrabFocus.
	disabledSnap := Snapshot{
		Role:           "entry",
		Focusable:      true,
		SensitiveKnown: true,
		Sensitive:      false,
	}
	res, err := ops.PlaceDocumentCaret(context.Background(), disabledID, disabledSnap, 4)
	if err != nil {
		t.Fatalf("disabled PlaceDocumentCaret returned error: %v", err)
	}
	if res.CaretPlaced || res.FocusGrabbed {
		t.Fatalf("disabled result = %+v, want CaretPlaced=false FocusGrabbed=false", res)
	}
	if got := fake.methodCalls(ATSPITextSetCaretOffset); got != 0 {
		t.Fatalf("SetCaretOffset called %d times on disabled control, want 0", got)
	}
	if got := fake.methodCalls(ATSPIComponentGrabFocus); got != 0 {
		t.Fatalf("GrabFocus called %d times on disabled control, want 0", got)
	}

	// Enabled focusable non-entry control clears selections, grabs focus, and sets caret.
	enabledSnap := Snapshot{
		Role:           "link",
		Focusable:      true,
		SensitiveKnown: true,
		Sensitive:      true,
	}
	res, err = ops.PlaceDocumentCaret(context.Background(), enabledID, enabledSnap, 7)
	if err != nil {
		t.Fatalf("enabled PlaceDocumentCaret failed: %v", err)
	}
	if !res.CaretPlaced || !res.FocusGrabbed {
		t.Fatalf("enabled result = %+v, want CaretPlaced=true FocusGrabbed=true", res)
	}
	if got := fake.methodCalls(goATSPITextRemoveSelectionMethod); got != 2 {
		t.Fatalf("RemoveSelection called %d times, want 2", got)
	}
	if got := fake.methodCalls(ATSPITextSetCaretOffset); got != 1 {
		t.Fatalf("SetCaretOffset called %d times, want 1", got)
	}

	// Defunct snapshot returns ErrDocumentRetired without D-Bus traffic.
	before := fake.totalCalls()
	if _, err := ops.PlaceDocumentCaret(context.Background(), enabledID, Snapshot{Defunct: true}, 0); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("defunct caret err = %v, want ErrDocumentRetired", err)
	}
	if fake.totalCalls() != before {
		t.Fatalf("defunct snapshot triggered D-Bus calls")
	}

	// Missing object wraps ErrDocumentRetired.
	if _, err := ops.PlaceDocumentCaret(context.Background(), retiredID, Snapshot{Role: "paragraph"}, 0); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("retired caret err = %v, want ErrDocumentRetired", err)
	}
}

func TestGoDocumentOpsScrollAndActivateGuards(t *testing.T) {
	const bus = ":1.95"
	btnID := NewObjectID(bus, "/btn")
	missingID := NewObjectID(bus, "/missing")

	fake := newFakeDocCaller()
	fake.nodes[btnID] = &fakeDocNode{
		role:    "button",
		actions: []string{"showMenu", "press", "click"},
	}
	ops := NewGoDocumentOps(fake, nil)

	// ScrollDocumentTarget invokes Component.ScrollTo with scrollType.
	if err := ops.ScrollDocumentTarget(context.Background(), btnID, ATSPIScrollAnywhere); err != nil {
		t.Fatalf("ScrollDocumentTarget failed: %v", err)
	}
	if got := fake.methodCalls(ATSPIComponentScrollTo); got != 1 {
		t.Fatalf("ScrollTo calls = %d, want 1", got)
	}
	if err := ops.ScrollDocumentTarget(context.Background(), missingID, ATSPIScrollAnywhere); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing ScrollDocumentTarget err = %v, want ErrDocumentRetired", err)
	}

	// Activation refuses non-link objects without SupportsClick.
	before := fake.totalCalls()
	if err := ops.ActivateDocumentTarget(context.Background(), btnID, Snapshot{Role: "paragraph"}); err == nil {
		t.Fatalf("expected non-activatable error")
	}
	if fake.totalCalls() != before {
		t.Fatalf("non-activatable object triggered D-Bus calls")
	}

	// Activation refuses defunct snapshots with ErrDocumentRetired.
	if err := ops.ActivateDocumentTarget(context.Background(), btnID, Snapshot{Role: "button", SupportsClick: true, Defunct: true}); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("defunct activate err = %v, want ErrDocumentRetired", err)
	}

	// Activation selects "click" (index 2, priority 1) over "press" (index 1, priority 3).
	if err := ops.ActivateDocumentTarget(context.Background(), btnID, Snapshot{Role: "button", SupportsClick: true}); err != nil {
		t.Fatalf("ActivateDocumentTarget failed: %v", err)
	}
	foundDoAction := false
	for _, call := range fake.recordedCalls() {
		if call.Method == goATSPIActionDoActionMethod {
			foundDoAction = true
			if call.Args[0] != int32(2) {
				t.Fatalf("DoAction index = %v, want 2 (click)", call.Args[0])
			}
		}
	}
	if !foundDoAction {
		t.Fatalf("expected DoAction to be invoked")
	}

	// Missing object wraps ErrDocumentRetired.
	if err := ops.ActivateDocumentTarget(context.Background(), missingID, Snapshot{Role: "link"}); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing activate err = %v, want ErrDocumentRetired", err)
	}
}

func TestGoDocumentOpsSoundGeometryAndBranchOrder(t *testing.T) {
	const bus = ":1.96"
	parent := NewObjectID(bus, "/parent")
	c0 := NewObjectID(bus, "/c0")
	c1 := NewObjectID(bus, "/c1")
	missing := NewObjectID(bus, "/missing")

	fake := newFakeDocCaller()
	fake.handler = func(ctx context.Context, call DBusCall) ([]any, error, bool) {
		if call.Method == ATSPIApplicationBusAddress {
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, true
		}
		return nil, nil, false
	}
	fake.nodes[parent] = &fakeDocNode{
		role:     "document web",
		children: []ObjectID{c0, c1},
		states:   []uint32{ATSPIStateVisible, ATSPIStateShowing},
		extents:  ATSPIRect{X: 10, Y: 20, Width: 300, Height: 200},
	}

	registry := NewProviderRegistry(fake)
	t.Cleanup(func() { _ = registry.Close() })
	ops := NewGoDocumentOps(fake, registry)

	// Disabled sound geometry MUST skip D-Bus completely.
	geom, err := ops.GetSoundGeometry(context.Background(), parent, false)
	if err != nil {
		t.Fatalf("disabled GetSoundGeometry failed: %v", err)
	}
	if geom.ObjectKnown || fake.totalCalls() != 0 {
		t.Fatalf("disabled GetSoundGeometry returned %+v with %d calls, want zero", geom, fake.totalCalls())
	}

	// Enabled sound geometry queries Component.GetExtents(ATSPICoordScreen).
	geom, err = ops.GetSoundGeometry(context.Background(), parent, true)
	if err != nil {
		t.Fatalf("enabled GetSoundGeometry failed: %v", err)
	}
	if !geom.ObjectKnown || geom.Object != (Rectangle{X: 10, Y: 20, Width: 300, Height: 200}) {
		t.Fatalf("unexpected sound geometry: %+v", geom)
	}
	foundScreenCoord := false
	for _, call := range fake.recordedCalls() {
		if call.Method == ATSPIComponentGetExtents {
			if len(call.Args) != 1 || call.Args[0] != ATSPICoordScreen {
				t.Fatalf("GetExtents args = %v, want [%d]", call.Args, ATSPICoordScreen)
			}
			foundScreenCoord = true
		}
	}
	if !foundScreenCoord {
		t.Fatalf("expected Component.GetExtents call")
	}

	// Missing sound geometry target wraps ErrDocumentRetired.
	if _, err := ops.GetSoundGeometry(context.Background(), missing, true); !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("missing GetSoundGeometry err = %v, want ErrDocumentRetired", err)
	}

	// Branch order delegates to ValidateDocumentBranchOrder via Registry route.
	if err := ops.CheckBranchOrder(context.Background(), parent, []ObjectID{c0, c1}); err != nil {
		t.Fatalf("CheckBranchOrder matching failed: %v", err)
	}
	if err := ops.CheckBranchOrder(context.Background(), parent, []ObjectID{c1, c0}); !errors.Is(err, ErrIncompleteTree) {
		t.Fatalf("CheckBranchOrder mismatch err = %v, want ErrIncompleteTree", err)
	}
}

func TestGoDocumentOpsCaptureSoundGeometryParity(t *testing.T) {
	const bus = ":1.97"
	frameID := NewObjectID(bus, "/frame")
	panelID := NewObjectID(bus, "/frame/panel")
	btnID := NewObjectID(bus, "/frame/panel/btn")
	hiddenFrameID := NewObjectID(bus, "/hidden_frame")
	btnInHiddenID := NewObjectID(bus, "/hidden_frame/btn")

	visShow := []uint32{ATSPIStateVisible, ATSPIStateShowing}
	visOnly := []uint32{ATSPIStateVisible}
	showOnly := []uint32{ATSPIStateShowing}

	t.Run("visible and showing object inside frame", func(t *testing.T) {
		fake := newFakeDocCaller()
		fake.nodes[frameID] = &fakeDocNode{
			role:    "frame",
			states:  visShow,
			extents: ATSPIRect{X: 0, Y: 0, Width: 800, Height: 600},
		}
		fake.nodes[panelID] = &fakeDocNode{
			role:   "panel",
			parent: frameID,
			states: visShow,
		}
		fake.nodes[btnID] = &fakeDocNode{
			role:    "button",
			parent:  panelID,
			states:  visShow,
			extents: ATSPIRect{X: 100, Y: 50, Width: 80, Height: 24},
		}
		ops := NewGoDocumentOps(fake, nil)

		geom, err := ops.CaptureSoundGeometry(context.Background(), btnID, nil, nil)
		if err != nil {
			t.Fatalf("CaptureSoundGeometry failed: %v", err)
		}
		wantObj := Rectangle{X: 100, Y: 50, Width: 80, Height: 24}
		wantRef := Rectangle{X: 0, Y: 0, Width: 800, Height: 600}
		if !geom.ObjectKnown || geom.Object != wantObj {
			t.Fatalf("Object = (%+v, known=%v), want (%+v, true)", geom.Object, geom.ObjectKnown, wantObj)
		}
		if !geom.ReferenceKnown || geom.Reference != wantRef {
			t.Fatalf("Reference = (%+v, known=%v), want (%+v, true)", geom.Reference, geom.ReferenceKnown, wantRef)
		}
	})

	t.Run("knownStates and lookup avoid redundant D-Bus calls", func(t *testing.T) {
		fake := newFakeDocCaller()
		fake.nodes[frameID] = &fakeDocNode{
			role:    "dialog",
			states:  visShow,
			extents: ATSPIRect{X: 50, Y: 40, Width: 400, Height: 300},
		}
		fake.nodes[btnID] = &fakeDocNode{
			role:    "button",
			parent:  frameID,
			states:  visShow,
			extents: ATSPIRect{X: 70, Y: 90, Width: 60, Height: 20},
		}
		ops := NewGoDocumentOps(fake, nil)

		states := NewATSPIStateSet([]uint32{(1 << ATSPIStateVisible) | (1 << ATSPIStateShowing)})
		cache := map[ObjectID]struct {
			snap   Snapshot
			parent ObjectID
		}{
			btnID:   {snap: Snapshot{Role: "button", StatesKnown: true, Visible: true, Showing: true}, parent: frameID},
			frameID: {snap: Snapshot{Role: "dialog", StatesKnown: true, Visible: true, Showing: true}},
		}
		geom, err := ops.CaptureSoundGeometry(context.Background(), btnID, &states, func(id ObjectID) (Snapshot, ObjectID, bool) {
			entry, ok := cache[id]
			return entry.snap, entry.parent, ok
		})
		if err != nil {
			t.Fatalf("CaptureSoundGeometry failed: %v", err)
		}
		if !geom.ObjectKnown || !geom.ReferenceKnown {
			t.Fatalf("expected both known, got %+v", geom)
		}
		if got := fake.methodCalls(ATSPIAccessibleGetState); got != 0 {
			t.Fatalf("GetState calls = %d, want 0", got)
		}
		if got := fake.methodCalls(ATSPIAccessibleGetRoleName); got != 0 {
			t.Fatalf("GetRoleName calls = %d, want 0", got)
		}
		if got := fake.methodCalls(goDBusPropertiesGetMethod); got != 0 {
			t.Fatalf("Properties.Get calls = %d, want 0", got)
		}
	})

	t.Run("hidden or non-showing object returns ObjectKnown false", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			states []uint32
		}{
			{"neither", nil},
			{"visible only", visOnly},
			{"showing only", showOnly},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeDocCaller()
				fake.nodes[btnID] = &fakeDocNode{
					role:    "button",
					states:  tc.states,
					extents: ATSPIRect{X: 10, Y: 20, Width: 30, Height: 40},
				}
				ops := NewGoDocumentOps(fake, nil)
				geom, err := ops.CaptureSoundGeometry(context.Background(), btnID, nil, nil)
				if err != nil {
					t.Fatalf("CaptureSoundGeometry failed: %v", err)
				}
				if geom.ObjectKnown || geom.ReferenceKnown {
					t.Fatalf("got %+v, want zero geometry", geom)
				}
				if got := fake.methodCalls(ATSPIComponentGetExtents); got != 0 {
					t.Fatalf("GetExtents calls = %d, want 0 for non-visible/non-showing object", got)
				}
			})
		}
	})

	t.Run("visible object inside non-showing frame", func(t *testing.T) {
		fake := newFakeDocCaller()
		fake.nodes[hiddenFrameID] = &fakeDocNode{
			role:    "window",
			states:  visOnly,
			extents: ATSPIRect{X: 0, Y: 0, Width: 800, Height: 600},
		}
		fake.nodes[btnInHiddenID] = &fakeDocNode{
			role:    "button",
			parent:  hiddenFrameID,
			states:  visShow,
			extents: ATSPIRect{X: 12, Y: 34, Width: 56, Height: 22},
		}
		ops := NewGoDocumentOps(fake, nil)
		geom, err := ops.CaptureSoundGeometry(context.Background(), btnInHiddenID, nil, nil)
		if err != nil {
			t.Fatalf("CaptureSoundGeometry failed: %v", err)
		}
		if !geom.ObjectKnown || geom.ReferenceKnown {
			t.Fatalf("got %+v, want ObjectKnown=true ReferenceKnown=false", geom)
		}
	})

	t.Run("sentinel and zero-size extents rejected", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			extents ATSPIRect
		}{
			{"minInt32 X", ATSPIRect{X: math.MinInt32, Y: 10, Width: 20, Height: 30}},
			{"minInt32 Y", ATSPIRect{X: 10, Y: math.MinInt32, Width: 20, Height: 30}},
			{"zero width", ATSPIRect{X: 10, Y: 20, Width: 0, Height: 30}},
			{"zero height", ATSPIRect{X: 10, Y: 20, Width: 30, Height: 0}},
			{"negative width", ATSPIRect{X: 10, Y: 20, Width: -5, Height: 30}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fake := newFakeDocCaller()
				fake.nodes[btnID] = &fakeDocNode{
					role:    "button",
					states:  visShow,
					extents: tc.extents,
				}
				ops := NewGoDocumentOps(fake, nil)
				geom, err := ops.CaptureSoundGeometry(context.Background(), btnID, nil, nil)
				if err != nil {
					t.Fatalf("CaptureSoundGeometry failed: %v", err)
				}
				if geom.ObjectKnown || geom.ReferenceKnown {
					t.Fatalf("extents %+v should be rejected, got %+v", tc.extents, geom)
				}
			})
		}
	})

	t.Run("deep parent chain terminates safely", func(t *testing.T) {
		fake := newFakeDocCaller()
		const depth = 300
		for i := 0; i < depth; i++ {
			id := NewObjectID(bus, fmt.Sprintf("/n%d", i))
			var parent ObjectID
			if i+1 < depth {
				parent = NewObjectID(bus, fmt.Sprintf("/n%d", i+1))
			}
			fake.nodes[id] = &fakeDocNode{
				role:    "panel",
				parent:  parent,
				states:  visShow,
				extents: ATSPIRect{X: 1, Y: 2, Width: 3, Height: 4},
			}
		}
		// Put a frame beyond depth 256; it must not be reached.
		farFrame := NewObjectID(bus, fmt.Sprintf("/n%d", depth-1))
		fake.nodes[farFrame].role = "frame"

		ops := NewGoDocumentOps(fake, nil)
		ops.MaxDepth = 512 // CaptureSoundGeometry must still cap at 256.
		geom, err := ops.CaptureSoundGeometry(context.Background(), NewObjectID(bus, "/n0"), nil, nil)
		if err != nil {
			t.Fatalf("CaptureSoundGeometry failed: %v", err)
		}
		if !geom.ObjectKnown || geom.ReferenceKnown {
			t.Fatalf("got %+v, want ObjectKnown=true ReferenceKnown=false", geom)
		}
	})

	t.Run("cyclic parent chain terminates safely", func(t *testing.T) {
		fake := newFakeDocCaller()
		aID := NewObjectID(bus, "/cycle/a")
		bID := NewObjectID(bus, "/cycle/b")
		fake.nodes[aID] = &fakeDocNode{
			role:    "panel",
			parent:  bID,
			states:  visShow,
			extents: ATSPIRect{X: 5, Y: 6, Width: 7, Height: 8},
		}
		fake.nodes[bID] = &fakeDocNode{
			role:   "panel",
			parent: aID,
			states: visShow,
		}
		ops := NewGoDocumentOps(fake, nil)
		geom, err := ops.CaptureSoundGeometry(context.Background(), aID, nil, nil)
		if err != nil {
			t.Fatalf("CaptureSoundGeometry failed: %v", err)
		}
		if !geom.ObjectKnown || geom.ReferenceKnown {
			t.Fatalf("got %+v, want ObjectKnown=true ReferenceKnown=false", geom)
		}
	})

	t.Run("canceled context returns error", func(t *testing.T) {
		fake := newFakeDocCaller()
		ops := NewGoDocumentOps(fake, nil)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := ops.CaptureSoundGeometry(ctx, btnID, nil, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if fake.totalCalls() != 0 {
			t.Fatalf("expected 0 calls on canceled context, got %d", fake.totalCalls())
		}
	})
}
