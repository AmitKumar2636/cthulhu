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
				States:      encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive, ATSPIStateFocusable),
			},
			Fields: CacheFieldsAll,
		}, true
	}

	res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
		SkipApplicationMetadata: true,
	})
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
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing)}, nil // Sensitive absent -> disabled!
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
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPITextIface && (prop == atspiTextCharacterCount || prop == atspiTextCaretOffset) {
					t.Fatalf("must not query text content on password field: %s.%s", iface, prop)
				}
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
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateEditable, ATSPIStateSensitive)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPITextIface, ATSPIValueIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset, ATSPITextGetText:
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
					return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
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
						return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive, ATSPIStateFocusable)}, nil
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
						return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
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
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPITextIface && prop == atspiTextCharacterCount {
					return []any{dbus.MakeVariant(int32(utf8.RuneCountInString(headingText)))}, nil
				}
				if iface == ATSPIAccessibleIface {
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
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleHeading}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"heading"}, nil
			case ATSPIAccessibleGetState:
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{"level": "2"}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPITextIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
				t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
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
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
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
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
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
		res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
			SkipApplicationMetadata: true,
		})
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
					return []any{encodeTestStateWords(ATSPIStateDefunct)}, nil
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
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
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

func TestGoSnapshotApplicationMetadataCached(t *testing.T) {
	bus := ":1.85"
	node1 := NewObjectID(bus, "/org/a11y/atspi/accessible/n1")
	node2 := NewObjectID(bus, "/org/a11y/atspi/accessible/n2")
	node3 := NewObjectID(bus, "/org/a11y/atspi/accessible/n3")
	appObj := NewObjectID(bus, "/org/a11y/atspi/accessible/app")

	var (
		mu         sync.Mutex
		appName    = "  Example\tBrowser  "
		toolkit    = "Chromium"
		appVersion = "124.0.1"
		getAppErr  error
	)

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			mu.Lock()
			curName, curToolkit, curVersion, curGetAppErr := appName, toolkit, appVersion, getAppErr
			mu.Unlock()

			switch call.Method {
			case ATSPIAccessibleGetApplication:
				if curGetAppErr != nil {
					return nil, curGetAppErr
				}
				return []any{[]any{appObj.BusName, dbus.ObjectPath(appObj.Path)}}, nil
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if string(call.Path) == appObj.Path || string(call.Path) == ATSPIRootPath {
					if iface == ATSPIAccessibleIface && prop == "Name" {
						return []any{dbus.MakeVariant(curName)}, nil
					}
					if iface == ATSPIApplicationIface && prop == "ToolkitName" {
						return []any{dbus.MakeVariant(curToolkit)}, nil
					}
					if iface == ATSPIApplicationIface && prop == "Version" {
						return []any{dbus.MakeVariant(curVersion)}, nil
					}
				}
				if iface == ATSPIAccessibleIface {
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
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRolePanel}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"panel"}, nil
			case ATSPIAccessibleGetState:
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, reg := newSnapshotTestFetcher(t, caller)
	reg.ApplyNameOwnerChanged(bus, "", ":1.85")

	// First fetch populates and caches application metadata for generation 1.
	res1, err := fetcher.FetchNode(context.Background(), node1, GoSnapshotOptions{})
	if err != nil {
		t.Fatalf("node1 FetchNode failed: %v", err)
	}
	if res1.Snapshot.ApplicationName != "Example Browser" {
		t.Fatalf("node1 ApplicationName = %q, want %q", res1.Snapshot.ApplicationName, "Example Browser")
	}
	if res1.Snapshot.ToolkitName != "Chromium" {
		t.Fatalf("node1 ToolkitName = %q, want %q", res1.Snapshot.ToolkitName, "Chromium")
	}
	if res1.ApplicationVersion != "124.0.1" {
		t.Fatalf("node1 ApplicationVersion = %q, want %q", res1.ApplicationVersion, "124.0.1")
	}
	if got := caller.countMethod(ATSPIAccessibleGetApplication, ""); got != 1 {
		t.Fatalf("after node1 GetApplication calls = %d, want 1", got)
	}
	if got := caller.countMethod(dbusPropertiesGetMethod, "ToolkitName"); got != 1 {
		t.Fatalf("after node1 ToolkitName calls = %d, want 1", got)
	}

	// Second fetch on another node reuses cached metadata with zero extra calls.
	res2, err := fetcher.FetchNode(context.Background(), node2, GoSnapshotOptions{})
	if err != nil {
		t.Fatalf("node2 FetchNode failed: %v", err)
	}
	if res2.Snapshot.ApplicationName != "Example Browser" || res2.Snapshot.ToolkitName != "Chromium" || res2.ApplicationVersion != "124.0.1" {
		t.Fatalf("node2 metadata mismatch: name=%q toolkit=%q ver=%q",
			res2.Snapshot.ApplicationName, res2.Snapshot.ToolkitName, res2.ApplicationVersion)
	}
	if got := caller.countMethod(ATSPIAccessibleGetApplication, ""); got != 1 {
		t.Fatalf("after node2 GetApplication calls = %d, want 1 (cached)", got)
	}
	if got := caller.countMethod(dbusPropertiesGetMethod, "ToolkitName"); got != 1 {
		t.Fatalf("after node2 ToolkitName calls = %d, want 1 (cached)", got)
	}
	if got := caller.countMethod(dbusPropertiesGetMethod, "Version"); got != 1 {
		t.Fatalf("after node2 Version calls = %d, want 1 (cached)", got)
	}

	// Bumping the provider generation invalidates the cache and refreshes metadata.
	mu.Lock()
	appName = strings.Repeat("a", 19) + "é" + "tail"
	toolkit = strings.Repeat("k", 19) + "é" + "tail"
	appVersion = "125.0.0"
	getAppErr = dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	mu.Unlock()
	reg.ApplyNameOwnerChanged(bus, ":1.85", ":1.99")

	fetcher.MaxFieldLength = 20 // Splits 2-byte 'é' if truncation is not UTF-8-aware.
	res3, err := fetcher.FetchNode(context.Background(), node3, GoSnapshotOptions{})
	if err != nil {
		t.Fatalf("node3 FetchNode failed: %v", err)
	}
	if res3.Generation != 2 {
		t.Fatalf("node3 generation = %d, want 2", res3.Generation)
	}
	if got := caller.countMethod(ATSPIAccessibleGetApplication, ""); got != 2 {
		t.Fatalf("after gen bump GetApplication calls = %d, want 2", got)
	}
	if got := caller.countMethod(dbusPropertiesGetMethod, "ToolkitName"); got != 2 {
		t.Fatalf("after gen bump ToolkitName calls = %d, want 2", got)
	}
	if len(res3.Snapshot.ApplicationName) > 20 || !utf8.ValidString(res3.Snapshot.ApplicationName) || res3.Snapshot.ApplicationName != strings.Repeat("a", 19) {
		t.Fatalf("unexpected truncated ApplicationName: %q", res3.Snapshot.ApplicationName)
	}
	if len(res3.Snapshot.ToolkitName) > 20 || !utf8.ValidString(res3.Snapshot.ToolkitName) || res3.Snapshot.ToolkitName != strings.Repeat("k", 19) {
		t.Fatalf("unexpected truncated ToolkitName: %q", res3.Snapshot.ToolkitName)
	}
	if res3.ApplicationVersion != "125.0.0" {
		t.Fatalf("node3 ApplicationVersion = %q, want %q", res3.ApplicationVersion, "125.0.0")
	}

	// Unsupported provider metadata is negatively cached per generation.
	unsupportedBus := ":1.86"
	unsupported1 := NewObjectID(unsupportedBus, "/org/a11y/atspi/accessible/u1")
	unsupported2 := NewObjectID(unsupportedBus, "/org/a11y/atspi/accessible/u2")
	unsupportedCaller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRolePanel}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"panel"}, nil
			case ATSPIAccessibleGetState:
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			default:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			}
		},
	}
	uFetcher, _ := newSnapshotTestFetcher(t, unsupportedCaller)
	if _, err := uFetcher.FetchNode(context.Background(), unsupported1, GoSnapshotOptions{}); err != nil {
		t.Fatalf("unsupported1 FetchNode failed: %v", err)
	}
	if _, err := uFetcher.FetchNode(context.Background(), unsupported2, GoSnapshotOptions{}); err != nil {
		t.Fatalf("unsupported2 FetchNode failed: %v", err)
	}
	if got := unsupportedCaller.countMethod(ATSPIAccessibleGetApplication, ""); got != 1 {
		t.Fatalf("negative-cached GetApplication calls = %d, want 1", got)
	}
	if got := unsupportedCaller.countMethod(dbusPropertiesGetMethod, "ToolkitName"); got != 1 {
		t.Fatalf("negative-cached ToolkitName calls = %d, want 1", got)
	}
}

func TestGoSnapshotConcurrentFetch(t *testing.T) {
	const workers = 16
	bus := ":1.90"
	appObj := NewObjectID(bus, "/org/a11y/atspi/accessible/app")

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIAccessibleGetApplication:
				return []any{[]any{appObj.BusName, dbus.ObjectPath(appObj.Path)}}, nil
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if string(call.Path) == appObj.Path {
					switch {
					case iface == ATSPIAccessibleIface && prop == "Name":
						return []any{dbus.MakeVariant("Firefox")}, nil
					case iface == ATSPIApplicationIface && prop == "ToolkitName":
						return []any{dbus.MakeVariant("Gecko")}, nil
					case iface == ATSPIApplicationIface && prop == "Version":
						return []any{dbus.MakeVariant("130.0")}, nil
					}
				}
				if iface == ATSPIAccessibleIface {
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant(string(call.Path))}, nil
					case "Description":
						return []any{dbus.MakeVariant("")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(0))}, nil
					case "Parent":
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
					}
				}
				if iface == ATSPIActionIface && prop == "NActions" {
					// Exercises pooled DBusCall slice in fetchFollowUp (> 4 actions).
					return []any{dbus.MakeVariant(int32(6))}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleButton}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{"button"}, nil
			case ATSPIAccessibleGetState:
				return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateSensitive, ATSPIStateFocusable)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{[]string{ATSPIAccessibleIface, ATSPIActionIface}}, nil
			case ATSPIAccessibleGetChildren:
				return []any{[]any{}}, nil
			case atspiActionGetNameMethod:
				if idx, ok := call.Args[0].(int32); ok && idx == 5 {
					return []any{"click"}, nil
				}
				return []any{"noop"}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, reg := newSnapshotTestFetcher(t, caller)
	reg.ApplyNameOwnerChanged(bus, "", bus)

	// Wave 1: 16 goroutines concurrently fetch distinct nodes on a cold appCache.
	runWave := func(prefix string) {
		t.Helper()
		start := make(chan struct{})
		errCh := make(chan error, workers)
		var wg sync.WaitGroup
		wg.Add(workers)
		for i := 0; i < workers; i++ {
			go func(idx int) {
				defer wg.Done()
				<-start
				id := NewObjectID(bus, fmt.Sprintf("/org/a11y/atspi/accessible/%s_%d", prefix, idx))
				res, err := fetcher.FetchNode(context.Background(), id, GoSnapshotOptions{
					IncludeActions: true,
				})
				if err != nil {
					errCh <- fmt.Errorf("worker %d: %w", idx, err)
					return
				}
				if res.Generation != 1 {
					errCh <- fmt.Errorf("worker %d: generation = %d, want 1", idx, res.Generation)
					return
				}
				if res.Snapshot.Name != id.Path {
					errCh <- fmt.Errorf("worker %d: Name = %q, want %q", idx, res.Snapshot.Name, id.Path)
					return
				}
				if res.Snapshot.Role != "button" {
					errCh <- fmt.Errorf("worker %d: Role = %q, want button", idx, res.Snapshot.Role)
					return
				}
				if !res.Snapshot.SupportsClick {
					errCh <- fmt.Errorf("worker %d: expected SupportsClick=true", idx)
					return
				}
				if res.Snapshot.ApplicationName != "Firefox" || res.Snapshot.ToolkitName != "Gecko" || res.ApplicationVersion != "130.0" {
					errCh <- fmt.Errorf("worker %d: unexpected app metadata name=%q toolkit=%q ver=%q",
						idx, res.Snapshot.ApplicationName, res.Snapshot.ToolkitName, res.ApplicationVersion)
					return
				}
				if len(res.Children) != 0 || res.Children != nil {
					errCh <- fmt.Errorf("worker %d: expected nil Children for empty node, got %#v", idx, res.Children)
					return
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errCh)
		for err := range errCh {
			t.Error(err)
		}
	}

	runWave("cold")
	coldGetAppCalls := caller.countMethod(ATSPIAccessibleGetApplication, "")
	coldToolkitCalls := caller.countMethod(dbusPropertiesGetMethod, "ToolkitName")
	if coldGetAppCalls == 0 {
		t.Fatalf("expected at least 1 GetApplication call on cold wave, got 0")
	}

	// Wave 2: 16 goroutines concurrently fetch with a warm appCache; must hit
	// cache with zero additional GetApplication or ToolkitName calls.
	runWave("warm")
	if got := caller.countMethod(ATSPIAccessibleGetApplication, ""); got != coldGetAppCalls {
		t.Fatalf("warm wave made extra GetApplication calls: got %d, want %d", got, coldGetAppCalls)
	}
	if got := caller.countMethod(dbusPropertiesGetMethod, "ToolkitName"); got != coldToolkitCalls {
		t.Fatalf("warm wave made extra ToolkitName calls: got %d, want %d", got, coldToolkitCalls)
	}
}

func TestGoSnapshotSetPositionFallbackAndExplicitGuard(t *testing.T) {
	const bus = ":1.42"
	tests := []struct {
		name         string
		roleCode     uint32
		roleName     string
		parentRole   uint32
		parentCount  int32
		indexInPar   int32
		attrs        map[string]string
		wantPosition int
		wantSize     int
	}{
		{
			name:         "list item in list derives position",
			roleCode:     ATSPIRoleListItem,
			roleName:     "list item",
			parentRole:   ATSPIRoleList,
			parentCount:  7,
			indexInPar:   0,
			wantPosition: 1,
			wantSize:     7,
		},
		{
			name:         "list item in list box derives position",
			roleCode:     ATSPIRoleListItem,
			roleName:     "list item",
			parentRole:   ATSPIRoleListBox,
			parentCount:  7,
			indexInPar:   1,
			wantPosition: 2,
			wantSize:     7,
		},
		{
			name:         "page tab in page tab list derives position",
			roleCode:     ATSPIRolePageTab,
			roleName:     "page tab",
			parentRole:   ATSPIRolePageTabList,
			parentCount:  5,
			indexInPar:   2,
			wantPosition: 3,
			wantSize:     5,
		},
		{
			name:         "explicit invalid posinset prevents fallback",
			roleCode:     ATSPIRoleListItem,
			roleName:     "list item",
			parentRole:   ATSPIRoleList,
			parentCount:  7,
			indexInPar:   0,
			attrs:        map[string]string{"posinset": "-1"},
			wantPosition: 0,
			wantSize:     0,
		},
		{
			name:         "explicit partial setsize prevents fallback",
			roleCode:     ATSPIRoleListItem,
			roleName:     "list item",
			parentRole:   ATSPIRoleList,
			parentCount:  7,
			indexInPar:   0,
			attrs:        map[string]string{"setsize": "7"},
			wantPosition: 0,
			wantSize:     0,
		},
		{
			name:         "list item in non-list parent stays unknown",
			roleCode:     ATSPIRoleListItem,
			roleName:     "list item",
			parentRole:   ATSPIRolePanel,
			parentCount:  7,
			indexInPar:   0,
			wantPosition: 0,
			wantSize:     0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parentID := NewObjectID(bus, "/org/a11y/atspi/accessible/parent")
			itemID := NewObjectID(bus, "/org/a11y/atspi/accessible/item")
			caller := &snapshotFakeCaller{
				handle: func(ctx context.Context, call DBusCall) ([]any, error) {
					switch call.Path {
					case dbus.ObjectPath(parentID.Path):
						switch call.Method {
						case ATSPIAccessibleGetRole:
							return []any{tc.parentRole}, nil
						case dbusPropertiesGetMethod:
							if len(call.Args) == 2 && call.Args[1] == "ChildCount" {
								return []any{dbus.MakeVariant(tc.parentCount)}, nil
							}
						}
					case dbus.ObjectPath(itemID.Path):
						switch call.Method {
						case dbusPropertiesGetMethod:
							if len(call.Args) == 2 {
								switch call.Args[1] {
								case "Name":
									return []any{dbus.MakeVariant("Persistent control")}, nil
								case "Description":
									return []any{dbus.MakeVariant("")}, nil
								case "ChildCount":
									return []any{dbus.MakeVariant(int32(0))}, nil
								case "Parent":
									return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(parentID.Path)})}, nil
								}
							}
						case ATSPIAccessibleGetRole:
							return []any{tc.roleCode}, nil
						case ATSPIAccessibleGetRoleName:
							return []any{tc.roleName}, nil
						case ATSPIAccessibleGetState:
							return []any{encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing)}, nil
						case ATSPIAccessibleGetAttributes:
							return []any{tc.attrs}, nil
						case ATSPIAccessibleGetInterfaces:
							return []any{[]string{ATSPIAccessibleIface}}, nil
						case ATSPIAccessibleGetIndexInParent:
							return []any{tc.indexInPar}, nil
						}
					}
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod", Body: []any{"unhandled"}}
				},
			}

			fetcher, _ := newSnapshotTestFetcher(t, caller)
			res, err := fetcher.FetchNode(context.Background(), itemID, GoSnapshotOptions{
				SkipChildren:            true,
				SkipApplicationMetadata: true,
			})
			if err != nil {
				t.Fatalf("FetchNode failed: %v", err)
			}
			if res.Snapshot.PositionInSet != tc.wantPosition || res.Snapshot.SetSize != tc.wantSize {
				t.Fatalf("PositionInSet=%d SetSize=%d, want %d of %d",
					res.Snapshot.PositionInSet, res.Snapshot.SetSize, tc.wantPosition, tc.wantSize)
			}
		})
	}
}

func TestGoSnapshotSingleCallBatchPropagatesErrors(t *testing.T) {
	const bus = ":1.91"
	singleCall := []DBusCall{{
		BusName: bus,
		Path:    dbus.ObjectPath("/org/a11y/atspi/accessible/1"),
		Method:  ATSPIAccessibleGetAttributes,
	}}

	t.Run("ErrProviderHung", func(t *testing.T) {
		fetcher, reg := newSnapshotTestFetcher(t, &snapshotFakeCaller{})
		info, err := reg.EnsureProvider(bus)
		if err != nil {
			t.Fatalf("EnsureProvider failed: %v", err)
		}
		if !reg.markProviderHungIfGeneration(bus, info.Generation, reg.nowTime()) {
			t.Fatalf("expected provider %s to be marked hung", bus)
		}
		var result GoNodeCaptureResult
		_, err = fetcher.batch(context.Background(), bus, singleCall, &result, 0)
		if !errors.Is(err, ErrProviderHung) {
			t.Fatalf("1-call batch err = %v, want ErrProviderHung", err)
		}
	})

	t.Run("closed registry", func(t *testing.T) {
		fetcher, reg := newSnapshotTestFetcher(t, &snapshotFakeCaller{})
		if err := reg.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
		var result GoNodeCaptureResult
		_, err := fetcher.batch(context.Background(), bus, singleCall, &result, 0)
		if err == nil || !strings.Contains(err.Error(), "registry is closed") {
			t.Fatalf("1-call batch err = %v, want closed registry error", err)
		}
	})

	t.Run("context canceled", func(t *testing.T) {
		fetcher, _ := newSnapshotTestFetcher(t, &snapshotFakeCaller{})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var result GoNodeCaptureResult
		_, err := fetcher.batch(ctx, bus, singleCall, &result, 0)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("1-call batch err = %v, want context.Canceled", err)
		}
	})
}
