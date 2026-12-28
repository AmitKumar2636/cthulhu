// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

type snapshotFakeCaller struct {
	mu     sync.Mutex
	calls  []DBusCall
	handle func(ctx context.Context, call DBusCall) ([]any, error)
}

func (f *snapshotFakeCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, DBusCall{
		BusName: call.BusName,
		Path:    call.Path,
		Method:  call.Method,
		Args:    append([]any(nil), call.Args...),
	})
	h := f.handle
	f.mu.Unlock()
	if call.Method == ATSPIApplicationBusAddress {
		return []any{""}, nil
	}
	if h == nil {
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"unhandled"}}
	}
	return h(ctx, call)
}

func (f *snapshotFakeCaller) recorded() []DBusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]DBusCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func (f *snapshotFakeCaller) countMethod(method string, argSub string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Method != method {
			continue
		}
		if argSub == "" {
			n++
			continue
		}
		for _, a := range c.Args {
			if s, ok := a.(string); ok && s == argSub {
				n++
				break
			}
		}
	}
	return n
}

func newSnapshotTestFetcher(t *testing.T, caller DBusCaller) (*GoSnapshotFetcher, *ProviderRegistry) {
	t.Helper()
	reg := NewProviderRegistry(caller)
	t.Cleanup(func() { _ = reg.Close() })
	return NewGoSnapshotFetcher(reg), reg
}

func TestGoSnapshotCacheHitSkipsRedundantCalls(t *testing.T) {
	bus := ":1.10"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/1")
	childID := NewObjectID(bus, "/org/a11y/atspi/accessible/2")

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{"tag": "button", "id": "submit-btn"}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{[]any{childID.BusName, dbus.ObjectPath(childID.Path)}}}, nil
			default:
				return nil, fmt.Errorf("unexpected D-Bus call %s args=%v", call.Method, call.Args)
			}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	fetcher.LookupCache = func(got ObjectID) (CachedCacheItem, bool) {
		if got != id {
			return CachedCacheItem{}, false
		}
		return CachedCacheItem{
			Item: CacheItem{
				Object:      DBusObjRef{BusName: bus, Path: dbus.ObjectPath(id.Path)},
				Parent:      DBusObjRef{BusName: bus, Path: dbus.ObjectPath(ATSPIRootPath)},
				ChildCount:  1,
				Interfaces:  []string{ATSPIAccessibleIface, ATSPIComponentIface},
				Name:        "Submit",
				Role:        ATSPIRoleButton,
				Description: "Submit form",
				States:      []uint32{ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive, ATSPIStateFocusable},
			},
			Fields: CacheFieldsAll,
		}, true
	}

	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{})
	if err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if res.Snapshot.Name != "Submit" || res.Snapshot.Description != "Submit form" || res.Snapshot.Role != "button" {
		t.Fatalf("unexpected snapshot identity fields: %+v", res.Snapshot)
	}
	if !res.Snapshot.StatesKnown || !res.Snapshot.SensitiveKnown || !res.Snapshot.Sensitive || !res.Snapshot.Focusable {
		t.Fatalf("unexpected snapshot states: %+v", res.Snapshot)
	}
	if !res.Snapshot.ChildCountKnown || res.Snapshot.ChildCount != 1 {
		t.Fatalf("unexpected child count: %d known=%v", res.Snapshot.ChildCount, res.Snapshot.ChildCountKnown)
	}
	if len(res.Children) != 1 || res.Children[0] != childID {
		t.Fatalf("unexpected children: %+v", res.Children)
	}
	if res.Snapshot.HTMLTag != "button" || res.Snapshot.ElementID != "submit-btn" {
		t.Fatalf("unexpected attributes: tag=%q id=%q", res.Snapshot.HTMLTag, res.Snapshot.ElementID)
	}
	if caller.countMethod(dbusPropertiesGetMethod, "") != 0 {
		t.Fatalf("expected zero Properties.Get calls on cache hit, got %d", caller.countMethod(dbusPropertiesGetMethod, ""))
	}
	if caller.countMethod(ATSPIAccessibleGetRole, "") != 0 || caller.countMethod(ATSPIAccessibleGetRoleName, "") != 0 {
		t.Fatalf("expected role calls skipped on cache hit")
	}
	if caller.countMethod(ATSPIAccessibleGetState, "") != 0 {
		t.Fatalf("expected GetState skipped on cache hit")
	}
	if caller.countMethod(ATSPIAccessibleGetInterfaces, "") != 0 {
		t.Fatalf("expected GetInterfaces skipped on cache hit")
	}
	if caller.countMethod(ATSPIAccessibleGetAttributes, "") != 1 {
		t.Fatalf("expected exactly one GetAttributes call, got %d", caller.countMethod(ATSPIAccessibleGetAttributes, ""))
	}
}

func TestGoSnapshotCacheMissFullBatchedFetch(t *testing.T) {
	bus := ":1.20"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/root")
	child1 := NewObjectID(bus, "/org/a11y/atspi/accessible/c1")
	child2 := NewObjectID(bus, "/org/a11y/atspi/accessible/c2")

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPIAccessibleIface {
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant("Main Window")}, nil
					case "Description":
						return []any{dbus.MakeVariant("App frame")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(2))}, nil
					case "Parent":
						return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath("/")})}, nil
					}
				}
				if iface == ATSPIValueIface {
					switch prop {
					case "CurrentValue":
						return []any{dbus.MakeVariant(float64(42))}, nil
					case "MinimumValue":
						return []any{dbus.MakeVariant(float64(0))}, nil
					case "MaximumValue":
						return []any{dbus.MakeVariant(float64(100))}, nil
					case "MinimumIncrement":
						return []any{dbus.MakeVariant(float64(1))}, nil
					case "Text":
						return []any{dbus.MakeVariant("42%")}, nil
					}
				}
				if iface == ATSPITableIface {
					switch prop {
					case "NRows":
						return []any{dbus.MakeVariant(int32(4))}, nil
					case "NColumns":
						return []any{dbus.MakeVariant(int32(3))}, nil
					}
				}
				if iface == ATSPIActionIface && prop == "NActions" {
					return []any{dbus.MakeVariant(int32(1))}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleTable}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"table"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateShowing}}, nil // Sensitive absent -> disabled!
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{
					"tag":          "table",
					"layout-guess": "true",
					"xml-roles":    "grid",
					"display":      "table",
				}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface, ATSPIValueIface, ATSPITableIface, ATSPIActionIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{
					[]any{child1.BusName, dbus.ObjectPath(child1.Path)},
					[]any{child2.BusName, dbus.ObjectPath(child2.Path)},
				}}, nil
			case ATSPIComponentGetExtents:
				return []any{[]any{int32(10), int32(20), int32(300), int32(200)}}, nil
			case atspiActionGetNameMethod:
				return []any{"click"}, nil
			case atspiActionGetKeyBindMethod:
				return []any{"<Control>t"}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
		IncludeBounds:           true,
		IncludeDocumentMetadata: true,
		IncludeValue:            true,
	})
	if err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if res.Generation != 1 {
		t.Fatalf("generation = %d, want 1", res.Generation)
	}
	if res.Snapshot.Name != "Main Window" || res.Snapshot.Description != "App frame" || res.Snapshot.Role != "table" {
		t.Fatalf("unexpected core snapshot: %+v", res.Snapshot)
	}
	if !res.Snapshot.SensitiveKnown || res.Snapshot.Sensitive {
		t.Fatalf("expected disabled mapping (SensitiveKnown=true, Sensitive=false), got known=%v sensitive=%v",
			res.Snapshot.SensitiveKnown, res.Snapshot.Sensitive)
	}
	if len(res.Children) != 2 || res.Children[0] != child1 || res.Children[1] != child2 {
		t.Fatalf("unexpected children: %+v", res.Children)
	}
	if !res.BoundsValid || res.Bounds != (Rectangle{X: 10, Y: 20, Width: 300, Height: 200}) {
		t.Fatalf("unexpected bounds: valid=%v rect=%+v", res.BoundsValid, res.Bounds)
	}
	if !res.Snapshot.ValueKnown || res.Snapshot.CurrentValue != 42 || res.Snapshot.MaximumValue != 100 || res.Snapshot.ValueText != "42%" {
		t.Fatalf("unexpected value metadata: %+v", res.Snapshot)
	}
	if res.Snapshot.TableRowCount != 4 || res.Snapshot.TableColumnCount != 3 || !res.Snapshot.LayoutTable {
		t.Fatalf("unexpected table metadata: rows=%d cols=%d layout=%v",
			res.Snapshot.TableRowCount, res.Snapshot.TableColumnCount, res.Snapshot.LayoutTable)
	}
	if !res.Snapshot.SupportsClick {
		t.Fatalf("expected SupportsClick=true for click action")
	}
}

func TestGoSnapshotPasswordRedactionAndTruncation(t *testing.T) {
	bus := ":1.30"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/pw")
	longDesc := strings.Repeat("a", 80) + "é" + strings.Repeat("b", 40)

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				prop, _ := call.Args[1].(string)
				switch prop {
				case "Name":
					return []any{dbus.MakeVariant("  Password\n\tField  ")}, nil
				case "Description":
					return []any{dbus.MakeVariant(longDesc)}, nil
				case "ChildCount":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case "Parent":
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRolePasswordText}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"password text"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateEditable, ATSPIStateSensitive}}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPITextIface, ATSPIValueIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPITextGetCharacterCount, ATSPITextGetText:
				t.Fatalf("must not query text content on password field: %s", call.Method)
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	fetcher.MaxFieldLength = 81 // Cuts right inside 2-byte UTF-8 'é'.
	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
		IncludeText:             true,
		IncludeDocumentMetadata: true,
		IncludeValue:            true,
	})
	if err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if res.Snapshot.Name != "Password Field" {
		t.Fatalf("sanitized Name = %q, want %q", res.Snapshot.Name, "Password Field")
	}
	if len(res.Snapshot.Description) > fetcher.MaxFieldLength || !utf8.ValidString(res.Snapshot.Description) {
		t.Fatalf("invalid truncated Description len=%d valid=%v", len(res.Snapshot.Description), utf8.ValidString(res.Snapshot.Description))
	}
	if res.Snapshot.Text != "" || res.Snapshot.ValueText != "" || res.DocumentTextDigest != ([32]byte{}) {
		t.Fatalf("password fields must redact text/value/digest, got text=%q val=%q digest=%x",
			res.Snapshot.Text, res.Snapshot.ValueText, res.DocumentTextDigest)
	}
}

func TestGoSnapshotChromiumSupportsClickAndLiveAtomic(t *testing.T) {
	bus := ":1.40"

	t.Run("inert text with doDefault is not clickable and ignores atomic=false", func(t *testing.T) {
		id := NewObjectID(bus, "/org/a11y/atspi/accessible/inert")
		caller := &snapshotFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case dbusPropertiesGetMethod:
					iface, _ := call.Args[0].(string)
					prop, _ := call.Args[1].(string)
					if iface == ATSPIAccessibleIface {
						switch prop {
						case "Name":
							return []any{dbus.MakeVariant("Just text")}, nil
						case "Description":
							return []any{dbus.MakeVariant("")}, nil
						case "ChildCount":
							return []any{dbus.MakeVariant(int32(0))}, nil
						case "Parent":
							return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
						}
					}
					if iface == ATSPIActionIface && prop == "NActions" {
						return []any{dbus.MakeVariant(int32(2))}, nil
					}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleStatic}, nil
				case ATSPIAccessibleGetRoleName:
					return []any{"static"}, nil
				case ATSPIAccessibleGetState:
					return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{
						"container-live":   "polite",
						"container-atomic": "true",
						"atomic":           "false",
					}}, nil
				case ATSPIAccessibleGetInterfaces:
					return []any{[]string{ATSPIAccessibleIface, ATSPIActionIface}}, nil
				case ATSPIAccessibleGetChildren:
					return []any{[]any{}}, nil
				case atspiActionGetNameMethod:
					idx := call.Args[0].(int32)
					if idx == 0 {
						return []any{"doDefault"}, nil
					}
					return []any{"clickAncestor"}, nil
				case atspiActionGetKeyBindMethod:
					return []any{""}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{IncludeDocumentMetadata: true})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if res.Snapshot.SupportsClick {
			t.Fatalf("inert static text with doDefault/clickAncestor must not set SupportsClick")
		}
		if !res.Snapshot.LiveRegion || res.Snapshot.LivePoliteness != "polite" {
			t.Fatalf("expected polite live region, got live=%v politeness=%q", res.Snapshot.LiveRegion, res.Snapshot.LivePoliteness)
		}
		if res.Snapshot.LiveAtomic {
			t.Fatalf("atomic=false must not mark LiveAtomic=true even with container-atomic=true")
		}
	})

	t.Run("anchor with labelled clickAncestor child is clickable and atomic=true marks LiveAtomic", func(t *testing.T) {
		anchorID := NewObjectID(bus, "/org/a11y/atspi/accessible/anchor")
		labelID := NewObjectID(bus, "/org/a11y/atspi/accessible/label")
		caller := &snapshotFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				if call.Path == dbus.ObjectPath(anchorID.Path) {
					switch call.Method {
					case dbusPropertiesGetMethod:
						iface, _ := call.Args[0].(string)
						prop, _ := call.Args[1].(string)
						if iface == ATSPIAccessibleIface {
							switch prop {
							case "Name":
								return []any{dbus.MakeVariant("Docs")}, nil
							case "Description":
								return []any{dbus.MakeVariant("")}, nil
							case "ChildCount":
								return []any{dbus.MakeVariant(int32(1))}, nil
							case "Parent":
								return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
							}
						}
						if iface == ATSPIActionIface && prop == "NActions" {
							return []any{dbus.MakeVariant(int32(1))}, nil
						}
					case ATSPIAccessibleGetRole:
						return []any{ATSPIRoleLink}, nil
					case ATSPIAccessibleGetRoleName:
						return []any{"link"}, nil
					case ATSPIAccessibleGetState:
						return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive, ATSPIStateFocusable}}, nil
					case ATSPIAccessibleGetAttributes:
						return []any{map[string]string{
							"tag":            "a",
							"container-live": "assertive",
							"atomic":         "true",
						}}, nil
					case ATSPIAccessibleGetInterfaces:
						return []any{[]string{ATSPIAccessibleIface, ATSPIActionIface}}, nil
					case ATSPIAccessibleGetChildren:
						return []any{[]any{[]any{labelID.BusName, dbus.ObjectPath(labelID.Path)}}}, nil
					case atspiActionGetNameMethod:
						return []any{"doDefault"}, nil
					case atspiActionGetKeyBindMethod:
						return []any{""}, nil
					}
				}
				if call.Path == dbus.ObjectPath(labelID.Path) {
					switch call.Method {
					case ATSPIAccessibleGetRole:
						return []any{ATSPIRoleStatic}, nil
					case ATSPIAccessibleGetState:
						return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
					case dbusPropertiesGetMethod:
						if call.Args[0] == ATSPIActionIface && call.Args[1] == "NActions" {
							return []any{dbus.MakeVariant(int32(1))}, nil
						}
					case atspiActionGetNameMethod:
						return []any{"clickAncestor"}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		res, err := fetcher.FetchNode(context.Background(), anchorID, GoSnapshotOptions{IncludeDocumentMetadata: true})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if !res.Snapshot.SupportsClick {
			t.Fatalf("labelled anchor offering doDefault with clickAncestor child must set SupportsClick=true")
		}
		if !res.Snapshot.LiveRegion || res.Snapshot.LivePoliteness != "assertive" || !res.Snapshot.LiveAtomic {
			t.Fatalf("expected assertive atomic live region, got live=%v politeness=%q atomic=%v",
				res.Snapshot.LiveRegion, res.Snapshot.LivePoliteness, res.Snapshot.LiveAtomic)
		}
	})
}

func TestGoSnapshotUnnamedDocumentTextDigest(t *testing.T) {
	bus := ":1.50"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/h2")
	headingText := "Section Title — Café"
	wantDigest := sha256.Sum256([]byte(headingText))

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				prop, _ := call.Args[1].(string)
				switch prop {
				case "Name":
					return []any{dbus.MakeVariant("")}, nil
				case "Description":
					return []any{dbus.MakeVariant("")}, nil
				case "ChildCount":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case "Parent":
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleHeading}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"heading"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{"level": "2"}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPITextIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPITextGetCharacterCount:
				return []any{int32(utf8.RuneCountInString(headingText))}, nil
			case ATSPITextGetText:
				return []any{headingText}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{IncludeDocumentMetadata: true})
	if err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if res.DocumentTextDigest != wantDigest {
		t.Fatalf("digest = %x, want %x", res.DocumentTextDigest, wantDigest)
	}
	if res.Snapshot.HeadingLevel != 2 {
		t.Fatalf("HeadingLevel = %d, want 2", res.Snapshot.HeadingLevel)
	}
	if res.Snapshot.Text != headingText {
		t.Fatalf("heading Text = %q, want %q", res.Snapshot.Text, headingText)
	}
	if got := computeUnnamedDocumentTextDigest(""); got != ([32]byte{}) {
		t.Fatalf("empty text digest must be zero, got %x", got)
	}
	if got := computeUnnamedDocumentTextDigest(string([]byte{0xff, 0xfe})); got != ([32]byte{}) {
		t.Fatalf("invalid UTF-8 digest must be zero, got %x", got)
	}
}

func TestGoSnapshotOptionalInterfaceAbsenceAndInvalidArgs(t *testing.T) {
	bus := ":1.60"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/cell")

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPIAccessibleIface {
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant("Cell A1")}, nil
					case "Description":
						return []any{dbus.MakeVariant("")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(0))}, nil
					case "Parent":
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"bad prop"}}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleTableCell}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"table cell"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				// Component is absent; TableCell is present but returns InvalidArgs.
				return []any{[]string{ATSPIAccessibleIface, ATSPITableCellIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case atspiTableCellRowColSpanMeth:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs", Body: []any{"not ready"}}
			case ATSPIComponentGetExtents:
				t.Fatalf("Component.GetExtents must not be called when Component is absent from GetInterfaces")
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
		},
	}

	fetcher, reg := newSnapshotTestFetcher(t, caller)
	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
		IncludeBounds:           true,
		IncludeDocumentMetadata: true,
	})
	if err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if res.BoundsValid {
		t.Fatalf("expected BoundsValid=false when Component absent")
	}
	if res.Snapshot.TablePositionKnown {
		t.Fatalf("expected TablePositionKnown=false after InvalidArgs")
	}
	if cap := reg.InterfaceCapability(bus, ATSPITableCellIface); cap == InterfaceCapabilityUnsupported {
		t.Fatalf("InvalidArgs must NEVER poison TableCell capability, got %v", cap)
	}

	// Also verify UnknownInterface marks Component unsupported when GetInterfaces is unavailable.
	id2 := NewObjectID(bus, "/org/a11y/atspi/accessible/noifaces")
	caller2 := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				prop, _ := call.Args[1].(string)
				switch prop {
				case "Name":
					return []any{dbus.MakeVariant("Node")}, nil
				case "Description":
					return []any{dbus.MakeVariant("")}, nil
				case "ChildCount":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case "Parent":
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRolePanel}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"panel"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPIComponentGetExtents:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}
	fetcher2, reg2 := newSnapshotTestFetcher(t, caller2)
	if _, err := fetcher2.FetchNode(context.Background(), id2, GoSnapshotOptions{IncludeBounds: true}); err != nil {
		t.Fatalf("FetchNode failed: %v", err)
	}
	if cap := reg2.InterfaceCapability(bus, ATSPIComponentIface); cap != InterfaceCapabilityUnsupported {
		t.Fatalf("UnknownInterface should mark Component unsupported, got %v", cap)
	}
}

func TestGoSnapshotDefunctAndMissingObject(t *testing.T) {
	bus := ":1.70"

	t.Run("UnknownObject maps to ErrDBusObjectMissing and Defunct=true", func(t *testing.T) {
		id := NewObjectID(bus, "/org/a11y/atspi/accessible/gone")
		caller := &snapshotFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject", Body: []any{"gone"}}
			},
		}
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{})
		if !errors.Is(err, ErrDBusObjectMissing) {
			t.Fatalf("expected ErrDBusObjectMissing, got %v", err)
		}
		if !res.Snapshot.Defunct || !res.ChildrenUnavailable {
			t.Fatalf("expected Defunct=true ChildrenUnavailable=true, got defunct=%v unavail=%v",
				res.Snapshot.Defunct, res.ChildrenUnavailable)
		}
	})

	t.Run("ATSPIStateDefunct skips children and optional calls", func(t *testing.T) {
		id := NewObjectID(bus, "/org/a11y/atspi/accessible/defunct")
		caller := &snapshotFakeCaller{
			handle: func(ctx context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case dbusPropertiesGetMethod:
					prop, _ := call.Args[1].(string)
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant("Old Doc")}, nil
					case "Description":
						return []any{dbus.MakeVariant("")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(3))}, nil
					case "Parent":
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
					}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleDocumentWeb}, nil
				case ATSPIAccessibleGetRoleName:
					return []any{"document web"}, nil
				case ATSPIAccessibleGetState:
					return []any{[]uint32{ATSPIStateDefunct}}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case ATSPIAccessibleGetInterfaces:
					return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface}}, nil
				case ATSPIAccessibleGetChildren:
					return []any{[]any{}}, nil
				case ATSPIComponentGetExtents:
					t.Fatalf("must not query Component on defunct node")
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		fetcher, _ := newSnapshotTestFetcher(t, caller)
		res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{IncludeBounds: true})
		if err != nil {
			t.Fatalf("FetchNode failed: %v", err)
		}
		if !res.Snapshot.Defunct || !res.ChildrenUnavailable {
			t.Fatalf("expected Defunct=true ChildrenUnavailable=true, got defunct=%v unavail=%v",
				res.Snapshot.Defunct, res.ChildrenUnavailable)
		}
	})
}

func TestGoSnapshotGenerationMismatchDetection(t *testing.T) {
	bus := ":1.80"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/gen")

	var reg *ProviderRegistry
	bumped := false
	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				prop, _ := call.Args[1].(string)
				switch prop {
				case "Name":
					return []any{dbus.MakeVariant("Live Node")}, nil
				case "Description":
					return []any{dbus.MakeVariant("")}, nil
				case "ChildCount":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case "Parent":
					return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRolePanel}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"panel"}, nil
			case ATSPIAccessibleGetState:
				return []any{[]uint32{ATSPIStateVisible, ATSPIStateSensitive}}, nil
			case ATSPIAccessibleGetAttributes:
				if !bumped && reg != nil {
					bumped = true
					reg.ApplyNameOwnerChanged(bus, ":1.80", ":1.99")
				}
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPIComponentIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPIComponentGetExtents:
				return []any{[]any{int32(0), int32(0), int32(10), int32(10)}}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, r := newSnapshotTestFetcher(t, caller)
	reg = r
	reg.ApplyNameOwnerChanged(bus, "", ":1.80")

	// Mid-flight owner change between core and optional batches.
	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{IncludeBounds: true})
	if !errors.Is(err, ErrSnapshotGenerationMismatch) {
		t.Fatalf("expected ErrSnapshotGenerationMismatch on mid-flight owner change, got %v", err)
	}
	if res.Generation != 2 {
		t.Fatalf("expected updated generation 2, got %d", res.Generation)
	}

	// Explicit ExpectedGeneration mismatch.
	_, err = fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{ExpectedGeneration: 1})
	if !errors.Is(err, ErrSnapshotGenerationMismatch) {
		t.Fatalf("expected ErrSnapshotGenerationMismatch for stale ExpectedGeneration, got %v", err)
	}
}
