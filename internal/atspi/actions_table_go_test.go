// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type fakeControlsCaller struct {
	mu      sync.Mutex
	calls   []DBusCall
	handler func(ctx context.Context, call DBusCall) ([]any, error)
}

func (f *fakeControlsCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	}
	return handler(ctx, call)
}

func (f *fakeControlsCaller) callCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.Method == method {
			n++
		}
	}
	return n
}

func TestGoActionListActionsBoundsAndSanitizes(t *testing.T) {
	id := NewObjectID(":1.42", "/org/a11y/atspi/accessible/btn")
	caller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				if call.Args[0] == ATSPIActionIface && call.Args[1] == "NActions" {
					return []any{dbus.MakeVariant(int32(10))}, nil
				}
			case atspiActionGetNameMethod:
				idx := call.Args[0].(int32)
				switch idx {
				case 0:
					return []any{"  click\n\tnow  "}, nil
				case 1:
					return []any{"   "}, nil // skipped, preserves index 2
				case 2:
					return []any{"open"}, nil
				default:
					return []any{"extra"}, nil
				}
			case atspiActionGetDescriptionMethod:
				idx := call.Args[0].(int32)
				if idx == 0 {
					return []any{"Activate\tbutton\n"}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NotSupported"}
			case atspiActionGetKeyBindMethod:
				idx := call.Args[0].(int32)
				if idx == 0 {
					return []any{"  Enter  "}, nil
				}
				return []any{""}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	client := NewGoActionClient(caller)
	client.MaxActions = 3
	actions, err := client.ListActions(context.Background(), id)
	if err != nil {
		t.Fatalf("ListActions failed: %v", err)
	}
	want := []GoActionInfo{
		{Index: 0, Name: "click now", Description: "Activate button", KeyBinding: "Enter"},
		{Index: 2, Name: "open", Description: "", KeyBinding: ""},
	}
	if !reflect.DeepEqual(actions, want) {
		t.Fatalf("ListActions = %+v, want %+v", actions, want)
	}
	if got := caller.callCount(atspiActionGetNameMethod); got != 3 {
		t.Fatalf("GetName calls = %d, want capped at 3", got)
	}
}

func TestGoActionDoActionAndErrors(t *testing.T) {
	id := NewObjectID(":1.42", "/org/a11y/atspi/accessible/btn")
	t.Run("accepted", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if call.Method != atspiActionDoActionMethod {
					t.Fatalf("unexpected method %s", call.Method)
				}
				if got := call.Args[0].(int32); got != 2 {
					t.Fatalf("index = %d, want 2", got)
				}
				return []any{true}, nil
			},
		}
		if err := NewGoActionClient(caller).DoAction(context.Background(), id, 2); err != nil {
			t.Fatalf("DoAction failed: %v", err)
		}
	})

	t.Run("refused", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{false}, nil
			},
		}
		err := NewGoActionClient(caller).DoAction(context.Background(), id, 0)
		if !errors.Is(err, ErrActionRefused) {
			t.Fatalf("err = %v, want ErrActionRefused", err)
		}
	})

	t.Run("malformed count and negative index", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{dbus.MakeVariant(int32(-1))}, nil
			},
		}
		if _, err := NewGoActionClient(caller).ListActions(context.Background(), id); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("negative NActions err = %v, want ErrWireMalformed", err)
		}
		if err := NewGoActionClient(caller).DoAction(context.Background(), id, -1); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("negative index err = %v, want ErrWireMalformed", err)
		}
	})

	t.Run("malformed DoAction reply", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{"yes"}, nil
			},
		}
		if err := NewGoActionClient(caller).DoAction(context.Background(), id, 0); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("malformed DoAction err = %v, want ErrWireMalformed", err)
		}
	})

	t.Run("unsupported interface", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
			},
		}
		if _, err := NewGoActionClient(caller).ListActions(context.Background(), id); !errors.Is(err, ErrDBusUnsupported) {
			t.Fatalf("unsupported err = %v, want ErrDBusUnsupported", err)
		}
	})
}

func TestGoActionDoPreferredActionPriorityAndFallback(t *testing.T) {
	id := NewObjectID(":1.42", "/org/a11y/atspi/accessible/btn")
	actions := []string{"activate", "open", "jump", "press", "click-ancestor", "click"}
	var executed []int32
	caller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				return []any{dbus.MakeVariant(int32(len(actions)))}, nil
			case atspiActionGetNameMethod:
				return []any{actions[call.Args[0].(int32)]}, nil
			case atspiActionGetDescriptionMethod, atspiActionGetKeyBindMethod:
				return []any{""}, nil
			case atspiActionDoActionMethod:
				idx := call.Args[0].(int32)
				executed = append(executed, idx)
				// Refuse click (5) and click-ancestor (4), accept press (3).
				return []any{idx == 3}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	got, err := NewGoActionClient(caller).DoPreferredAction(context.Background(), id, Snapshot{Role: "button"})
	if err != nil {
		t.Fatalf("DoPreferredAction failed: %v", err)
	}
	if got.Name != "press" || got.Index != 3 {
		t.Fatalf("DoPreferredAction = %+v, want press at index 3", got)
	}
	if !reflect.DeepEqual(executed, []int32{5, 4, 3}) {
		t.Fatalf("executed order = %v, want [5 4 3]", executed)
	}
}

func TestGoActionDoPreferredActionChromiumLabelledAnchorRule(t *testing.T) {
	bus := ":1.55"
	parentPath := "/org/a11y/atspi/accessible/el"
	childPath := "/org/a11y/atspi/accessible/child"
	id := NewObjectID(bus, parentPath)

	makeCaller := func(childRole uint32, childStates []uint32, childAction string) *fakeControlsCaller {
		return &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Path {
				case dbus.ObjectPath(parentPath):
					switch call.Method {
					case dbusPropertiesGetMethod:
						switch call.Args[1] {
						case "NActions":
							return []any{dbus.MakeVariant(int32(1))}, nil
						case "ChildCount":
							return []any{dbus.MakeVariant(int32(1))}, nil
						}
					case atspiActionGetNameMethod:
						return []any{"doDefault"}, nil
					case atspiActionGetDescriptionMethod, atspiActionGetKeyBindMethod:
						return []any{""}, nil
					case ATSPIAccessibleGetChildAtIndex:
						return []any{[]any{bus, dbus.ObjectPath(childPath)}}, nil
					case atspiActionDoActionMethod:
						return []any{true}, nil
					}
				case dbus.ObjectPath(childPath):
					switch call.Method {
					case ATSPIAccessibleGetRole:
						return []any{childRole}, nil
					case ATSPIAccessibleGetState:
						return []any{childStates}, nil
					case dbusPropertiesGetMethod:
						if call.Args[0] == ATSPIActionIface && call.Args[1] == "NActions" {
							return []any{dbus.MakeVariant(int32(1))}, nil
						}
					case atspiActionGetNameMethod:
						return []any{childAction}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
	}

	t.Run("inert text with doDefault is never activated", func(t *testing.T) {
		caller := makeCaller(ATSPIRoleStatic, nil, "clickAncestor")
		_, err := NewGoActionClient(caller).DoPreferredAction(context.Background(), id, Snapshot{Role: "static"})
		if !errors.Is(err, ErrNoPreferredAction) {
			t.Fatalf("err = %v, want ErrNoPreferredAction", err)
		}
		if caller.callCount(atspiActionDoActionMethod) != 0 {
			t.Fatalf("DoAction must not be called for inert text with doDefault")
		}
	})

	t.Run("anchor without passive clickAncestor child is not activated", func(t *testing.T) {
		caller := makeCaller(ATSPIRoleStatic, encodeTestStateWords(ATSPIStateFocusable), "clickAncestor")
		_, err := NewGoActionClient(caller).DoPreferredAction(context.Background(), id, Snapshot{Role: "link", HTMLTag: "a"})
		if !errors.Is(err, ErrNoPreferredAction) {
			t.Fatalf("err = %v, want ErrNoPreferredAction", err)
		}
		if caller.callCount(atspiActionDoActionMethod) != 0 {
			t.Fatalf("DoAction must not be called when anchor child is focusable")
		}
	})

	t.Run("labelled anchor with passive clickAncestor child activates doDefault", func(t *testing.T) {
		caller := makeCaller(ATSPIRoleStatic, encodeTestStateWords(ATSPIStateShowing), "clickAncestor")
		got, err := NewGoActionClient(caller).DoPreferredAction(context.Background(), id, Snapshot{Role: "link", HTMLTag: "a"})
		if err != nil {
			t.Fatalf("DoPreferredAction failed: %v", err)
		}
		if got.Name != "doDefault" {
			t.Fatalf("activated action = %q, want doDefault", got.Name)
		}
		if caller.callCount(atspiActionDoActionMethod) != 1 {
			t.Fatalf("DoAction calls = %d, want 1", caller.callCount(atspiActionDoActionMethod))
		}
	})

	t.Run("defunct snapshot returns ErrStaleObject", func(t *testing.T) {
		caller := makeCaller(ATSPIRoleStatic, nil, "clickAncestor")
		_, err := NewGoActionClient(caller).DoPreferredAction(context.Background(), id, Snapshot{Role: "button", Defunct: true})
		if !errors.Is(err, ErrStaleObject) {
			t.Fatalf("err = %v, want ErrStaleObject", err)
		}
	})
}

func TestGoSelectionClientOperationsAndErrors(t *testing.T) {
	bus := ":1.60"
	listID := NewObjectID(bus, "/org/a11y/atspi/accessible/list")
	childPath := dbus.ObjectPath("/org/a11y/atspi/accessible/item1")
	selected := map[int32]bool{1: true}

	caller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case dbusPropertiesGetMethod:
				if call.Args[0] == ATSPISelectionIface && call.Args[1] == "NSelectedChildren" {
					return []any{dbus.MakeVariant(int32(len(selected)))}, nil
				}
			case atspiSelectionGetSelectedChild:
				if call.Args[0].(int32) == 0 {
					return []any{[]any{bus, childPath}}, nil
				}
				return []any{[]any{"", dbus.ObjectPath(atspiNullObjectPath)}}, nil
			case atspiSelectionIsChildSelected:
				return []any{selected[call.Args[0].(int32)]}, nil
			case atspiSelectionSelectChild:
				idx := call.Args[0].(int32)
				selected[idx] = true
				return []any{true}, nil
			case atspiSelectionDeselectChild:
				idx := call.Args[0].(int32)
				delete(selected, idx)
				return []any{true}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	client := NewGoSelectionClient(caller)
	ctx := context.Background()

	n, err := client.GetNSelectedChildren(ctx, listID)
	if err != nil || n != 1 {
		t.Fatalf("GetNSelectedChildren = (%d, %v), want (1, nil)", n, err)
	}
	child, err := client.GetSelectedChild(ctx, listID, 0)
	if err != nil || child != NewObjectID(bus, string(childPath)) {
		t.Fatalf("GetSelectedChild(0) = (%+v, %v)", child, err)
	}
	if _, err := client.GetSelectedChild(ctx, listID, 9); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("GetSelectedChild(9) err = %v, want ErrObjectNotFound", err)
	}
	ok, err := client.IsChildSelected(ctx, listID, 1)
	if err != nil || !ok {
		t.Fatalf("IsChildSelected(1) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = client.SelectChild(ctx, listID, 2)
	if err != nil || !ok {
		t.Fatalf("SelectChild(2) = (%v, %v), want (true, nil)", ok, err)
	}
	ok, err = client.DeselectChild(ctx, listID, 1)
	if err != nil || !ok {
		t.Fatalf("DeselectChild(1) = (%v, %v), want (true, nil)", ok, err)
	}
	if isSel, err := client.IsChildSelected(ctx, listID, 1); err != nil || isSel {
		t.Fatalf("after deselect, IsChildSelected(1) = (%v, %v), want (false, nil)", isSel, err)
	}
	if _, err := client.SelectChild(ctx, listID, -1); !errors.Is(err, ErrWireMalformed) {
		t.Fatalf("negative index err = %v, want ErrWireMalformed", err)
	}
}

func TestGoValueClientReadValue(t *testing.T) {
	id := NewObjectID(":1.70", "/org/a11y/atspi/accessible/slider")
	t.Run("with increment", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Args[1] {
				case "CurrentValue":
					return []any{dbus.MakeVariant(float64(42.5))}, nil
				case "MinimumValue":
					return []any{dbus.MakeVariant(float64(0))}, nil
				case "MaximumValue":
					return []any{dbus.MakeVariant(float64(100))}, nil
				case "MinimumIncrement":
					return []any{dbus.MakeVariant(float64(0.5))}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
			},
		}
		got, err := NewGoValueClient(caller).ReadValue(context.Background(), id)
		if err != nil {
			t.Fatalf("ReadValue failed: %v", err)
		}
		want := GoValueInfo{Current: 42.5, Min: 0, Max: 100, MinIncrement: 0.5, HasIncrement: true}
		if got != want {
			t.Fatalf("ReadValue = %+v, want %+v", got, want)
		}
	})

	t.Run("missing optional increment", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Args[1] {
				case "CurrentValue":
					return []any{dbus.MakeVariant(int32(5))}, nil
				case "MinimumValue":
					return []any{dbus.MakeVariant(int32(0))}, nil
				case "MaximumValue":
					return []any{dbus.MakeVariant(int32(10))}, nil
				default:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
				}
			},
		}
		got, err := NewGoValueClient(caller).ReadValue(context.Background(), id)
		if err != nil {
			t.Fatalf("ReadValue failed: %v", err)
		}
		if got.HasIncrement || got.Current != 5 || got.Min != 0 || got.Max != 10 {
			t.Fatalf("ReadValue = %+v, want HasIncrement=false and 5 in [0,10]", got)
		}
	})

	t.Run("rejects NaN and malformed value", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if call.Args[1] == "CurrentValue" {
					return []any{dbus.MakeVariant(math.NaN())}, nil
				}
				return []any{dbus.MakeVariant(float64(0))}, nil
			},
		}
		if _, err := NewGoValueClient(caller).ReadValue(context.Background(), id); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("NaN err = %v, want ErrWireMalformed", err)
		}
	})
}

func TestNormalizeMenuRadioState(t *testing.T) {
	tests := []struct {
		name string
		in   Snapshot
		want bool
		role string
	}{
		{
			name: "menu item with checked promotes checkable",
			in:   Snapshot{Role: "menu item", StatesKnown: true, Checked: true},
			want: true,
			role: "check menu item",
		},
		{
			name: "menu item with indeterminate promotes checkable",
			in:   Snapshot{Role: "menu item", StatesKnown: true, Indeterminate: true},
			want: true,
			role: "check menu item",
		},
		{
			name: "ordinary menu item stays uncheckable",
			in:   Snapshot{Role: "menu item", StatesKnown: true},
			want: false,
			role: "menu item",
		},
		{
			name: "missing StatesKnown does not infer checkable",
			in:   Snapshot{Role: "menu item", StatesKnown: false, Checked: true},
			want: false,
			role: "check menu item",
		},
		{
			name: "defunct menu item does not infer checkable",
			in:   Snapshot{Role: "menu item", StatesKnown: true, Checked: true, Defunct: true},
			want: false,
			role: "check menu item",
		},
		{
			name: "radio menu item with StatesKnown sets checkable and sanitizes group",
			in:   Snapshot{Role: "radio menu item", StatesKnown: true, RadioGroupName: "  align\tgroup  "},
			want: true,
			role: "radio menu item",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeMenuRadioState(tc.in)
			if got.Checkable != tc.want {
				t.Fatalf("Checkable = %v, want %v", got.Checkable, tc.want)
			}
			if got.ControlRole() != tc.role {
				t.Fatalf("ControlRole = %q, want %q", got.ControlRole(), tc.role)
			}
			if tc.in.RadioGroupName != "" && got.RadioGroupName != "align group" {
				t.Fatalf("RadioGroupName = %q, want %q", got.RadioGroupName, "align group")
			}
		})
	}
}

func TestGoTableSummaryCellInfoAndQuirks(t *testing.T) {
	bus := ":1.80"
	tableID := NewObjectID(bus, "/org/a11y/atspi/accessible/table")
	cellID := NewObjectID(bus, "/org/a11y/atspi/accessible/cell")
	rowHdrPath := dbus.ObjectPath("/org/a11y/atspi/accessible/rhdr")
	colHdrPath := dbus.ObjectPath("/org/a11y/atspi/accessible/chdr")

	t.Run("summary reads GTK TreeView list role via GetSelectedRows", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case dbusPropertiesGetMethod:
					if call.Args[0] == ATSPITableIface && call.Args[1] == "NRows" {
						return []any{dbus.MakeVariant(int32(5))}, nil
					}
					if call.Args[0] == ATSPITableIface && call.Args[1] == "NColumns" {
						return []any{dbus.MakeVariant(int32(3))}, nil
					}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleList}, nil
				case ATSPITableGetSelectedRows:
					return []any{[]int32{3, 1, 3, 9}}, nil // dedup, sort, drop >= rows
				case ATSPITableGetSelectedColumns:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NotSupported"}
				case ATSPISelectionIface + ".GetSelectedChild", ATSPITableGetAccessibleAt:
					t.Fatalf("GTK TreeView quirk must use GetSelectedRows, not %s", call.Method)
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		summary, err := NewGoTableClient(caller).ReadTableSummary(context.Background(), tableID)
		if err != nil {
			t.Fatalf("ReadTableSummary failed: %v", err)
		}
		want := GoTableSummary{Rows: 5, Columns: 3, SelectedRows: []int{1, 3}}
		if !reflect.DeepEqual(summary, want) {
			t.Fatalf("summary = %+v, want %+v", summary, want)
		}
		if caller.callCount(ATSPITableGetSelectedRows) != 1 {
			t.Fatalf("expected Table.GetSelectedRows to be called once")
		}
	})

	t.Run("GetCellAt, ReadCellInfo with TableCell span and headers, selection checks", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Path {
				case dbus.ObjectPath(tableID.Path):
					switch call.Method {
					case ATSPITableGetAccessibleAt:
						if call.Args[0].(int32) == 1 && call.Args[1].(int32) == 2 {
							return []any{[]any{bus, dbus.ObjectPath(cellID.Path)}}, nil
						}
						return []any{[]any{"", dbus.ObjectPath(atspiNullObjectPath)}}, nil
					case ATSPITableGetRowHeader:
						return []any{[]any{bus, rowHdrPath}}, nil
					case ATSPITableGetColumnHeader:
						return []any{[]any{bus, colHdrPath}}, nil
					case ATSPITableIsRowSelected:
						return []any{call.Args[0].(int32) == 1}, nil
					case ATSPITableIsColumnSelected:
						return []any{call.Args[0].(int32) == 2}, nil
					}
				case dbus.ObjectPath(cellID.Path):
					if call.Method == atspiTableCellRowColSpanMeth {
						return []any{true, int32(1), int32(2), int32(2), int32(3)}, nil
					}
				case rowHdrPath:
					if call.Method == dbusPropertiesGetMethod && call.Args[1] == "Name" {
						return []any{dbus.MakeVariant("  Row\tOne  ")}, nil
					}
				case colHdrPath:
					if call.Method == dbusPropertiesGetMethod && call.Args[1] == "Name" {
						return []any{dbus.MakeVariant("Amount\nUSD")}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}

		client := NewGoTableClient(caller)
		ctx := context.Background()

		gotCell, err := client.GetCellAt(ctx, tableID, 1, 2)
		if err != nil || gotCell != cellID {
			t.Fatalf("GetCellAt = (%+v, %v), want %+v", gotCell, err, cellID)
		}
		if _, err := client.GetCellAt(ctx, tableID, 9, 9); !errors.Is(err, ErrObjectNotFound) {
			t.Fatalf("null cell err = %v, want ErrObjectNotFound", err)
		}

		info, err := client.ReadCellInfo(ctx, tableID, cellID, 1, 2)
		if err != nil {
			t.Fatalf("ReadCellInfo failed: %v", err)
		}
		want := GoTableCellInfo{
			Row: 1, Column: 2, RowSpan: 2, ColumnSpan: 3,
			RowHeader: "Row One", ColumnHeader: "Amount USD",
		}
		if info != want {
			t.Fatalf("ReadCellInfo = %+v, want %+v", info, want)
		}

		rowSel, err := client.IsRowSelected(ctx, tableID, 1)
		if err != nil || !rowSel {
			t.Fatalf("IsRowSelected(1) = (%v, %v), want (true, nil)", rowSel, err)
		}
		colSel, err := client.IsColumnSelected(ctx, tableID, 2)
		if err != nil || !colSel {
			t.Fatalf("IsColumnSelected(2) = (%v, %v), want (true, nil)", colSel, err)
		}
	})

	t.Run("ReadCellInfo falls back to Table extents when TableCell unsupported", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case atspiTableCellRowColSpanMeth:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
				case ATSPITableGetRowExtentAt:
					return []any{int32(4)}, nil
				case ATSPITableGetColumnExtentAt:
					return []any{int32(2)}, nil
				case ATSPITableGetRowHeader, ATSPITableGetColumnHeader:
					return []any{[]any{"", dbus.ObjectPath(atspiNullObjectPath)}}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		info, err := NewGoTableClient(caller).ReadCellInfo(context.Background(), tableID, cellID, 0, 1)
		if err != nil {
			t.Fatalf("ReadCellInfo fallback failed: %v", err)
		}
		if info.RowSpan != 4 || info.ColumnSpan != 2 {
			t.Fatalf("spans = (%d, %d), want (4, 2)", info.RowSpan, info.ColumnSpan)
		}
	})

	t.Run("malformed table replies return ErrWireMalformed", func(t *testing.T) {
		caller := &fakeControlsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if call.Method == dbusPropertiesGetMethod && call.Args[1] == "NRows" {
					return []any{dbus.MakeVariant(int32(-2))}, nil
				}
				return []any{dbus.MakeVariant(int32(1))}, nil
			},
		}
		if _, err := NewGoTableClient(caller).ReadTableSummary(context.Background(), tableID); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("negative NRows err = %v, want ErrWireMalformed", err)
		}
	})

	t.Run("Qt hidden-column filtering", func(t *testing.T) {
		if got := FilterVisibleTableColumns([]bool{true, true, true, false}, []bool{true, false, true, true}); !reflect.DeepEqual(got, []int{0, 2}) {
			t.Fatalf("FilterVisibleTableColumns = %v, want [0 2]", got)
		}
		if got := FilterVisibleTableColumns(nil, []bool{false, true, false, true}); !reflect.DeepEqual(got, []int{1, 3}) {
			t.Fatalf("FilterVisibleTableColumns(nil headers) = %v, want [1 3]", got)
		}
		if got := FilterVisibleTableColumns([]bool{true, true}, []bool{true, true, true}); !reflect.DeepEqual(got, []int{0, 1}) {
			t.Fatalf("FilterVisibleTableColumns(short headers) = %v, want [0 1]", got)
		}
		if got := FilterVisibleTableColumns([]bool{true, true}, nil); got != nil {
			t.Fatalf("FilterVisibleTableColumns(nil showing) = %v, want nil", got)
		}
	})
}

type p2pTestHarness struct {
	registry *ProviderRegistry
	shared   *fakeControlsCaller
	direct   *fakeControlsCaller
	dials    atomic.Int32
	closes   atomic.Int32
	nowMu    sync.Mutex
	nowTime  time.Time
}

func newP2PTestHarness(t *testing.T, bus, addr string, p2pHandler func(context.Context, DBusCall) ([]any, error)) *p2pTestHarness {
	t.Helper()
	h := &p2pTestHarness{
		nowTime: time.Unix(1000, 0),
	}
	h.shared = &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPIApplicationBusAddress && call.BusName == bus {
				return []any{addr}, nil
			}
			t.Errorf("unexpected shared-bus call %s on %s%s (expected P2P routing)", call.Method, call.BusName, call.Path)
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}
	h.direct = &fakeControlsCaller{
		handler: p2pHandler,
	}
	h.registry = NewProviderRegistry(h.shared)
	h.registry.now = func() time.Time {
		h.nowMu.Lock()
		defer h.nowMu.Unlock()
		return h.nowTime
	}
	h.registry.dialProvider = func(_ context.Context, gotAddr string) (DBusCaller, func() error, error) {
		if gotAddr != addr {
			t.Errorf("dialProvider address = %q, want %q", gotAddr, addr)
		}
		h.dials.Add(1)
		return h.direct, func() error {
			h.closes.Add(1)
			return nil
		}, nil
	}
	t.Cleanup(func() { _ = h.registry.Close() })
	return h
}

func (h *p2pTestHarness) totalCalls(c *fakeControlsCaller) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

func TestGoActionRegistryP2PRoutingAndErrors(t *testing.T) {
	bus := ":1.201"
	addr := "unix:path=/tmp/cthulhu-action-p2p.sock"
	id := NewObjectID(bus, "/org/a11y/atspi/accessible/btn")
	var failErr error
	var failMu sync.Mutex
	setErr := func(e error) {
		failMu.Lock()
		failErr = e
		failMu.Unlock()
	}

	h := newP2PTestHarness(t, bus, addr, func(_ context.Context, call DBusCall) ([]any, error) {
		failMu.Lock()
		e := failErr
		failMu.Unlock()
		if e != nil {
			return nil, e
		}
		switch call.Method {
		case dbusPropertiesGetMethod:
			if call.Args[0] == ATSPIActionIface && call.Args[1] == "NActions" {
				return []any{dbus.MakeVariant(int32(1))}, nil
			}
		case atspiActionGetNameMethod:
			return []any{"click"}, nil
		case atspiActionGetDescriptionMethod, atspiActionGetKeyBindMethod:
			return []any{""}, nil
		case atspiActionDoActionMethod:
			return []any{true}, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	fallbackCaller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			t.Fatalf("fallback Caller must not be used when Registry is set (saw %s)", call.Method)
			return nil, nil
		},
	}
	client := NewGoActionClientWithRegistry(h.registry)
	client.Caller = fallbackCaller
	ctx := context.Background()

	actions, err := client.ListActions(ctx, id)
	if err != nil || len(actions) != 1 || actions[0].Name != "click" {
		t.Fatalf("ListActions via P2P = (%+v, %v), want single click action", actions, err)
	}
	if err := client.DoAction(ctx, id, 0); err != nil {
		t.Fatalf("DoAction via P2P failed: %v", err)
	}
	if h.dials.Load() != 1 {
		t.Fatalf("P2P dials = %d, want 1", h.dials.Load())
	}
	if got := h.shared.callCount(ATSPIApplicationBusAddress); got != 1 {
		t.Fatalf("GetApplicationBusAddress calls = %d, want 1", got)
	}
	if got := h.totalCalls(fallbackCaller); got != 0 {
		t.Fatalf("fallback caller calls = %d, want 0", got)
	}
	gen1, ok := h.registry.Generation(bus)
	if !ok || gen1 != 1 {
		t.Fatalf("initial generation = (%d, %v), want (1, true)", gen1, ok)
	}

	// Unsupported error caches capability on the current generation.
	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"})
	if _, err := client.ListActions(ctx, id); !errors.Is(err, ErrDBusUnsupported) {
		t.Fatalf("unsupported err = %v, want ErrDBusUnsupported", err)
	}
	if capState := h.registry.InterfaceCapability(bus, ATSPIActionIface); capState != InterfaceCapabilityUnsupported {
		t.Fatalf("cached Action capability = %v, want unsupported", capState)
	}

	// Service-gone invalidates provider, closes P2P route, and bumps generation.
	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	if err := client.DoAction(ctx, id, 0); !errors.Is(err, ErrDBusServiceGone) {
		t.Fatalf("service gone err = %v, want ErrDBusServiceGone", err)
	}
	gen2, ok := h.registry.Generation(bus)
	if !ok || gen2 <= gen1 {
		t.Fatalf("generation after ServiceUnknown = (%d, %v), want > %d", gen2, ok, gen1)
	}
	if h.closes.Load() != 1 {
		t.Fatalf("P2P route closes = %d, want 1", h.closes.Load())
	}
	if capState := h.registry.InterfaceCapability(bus, ATSPIActionIface); capState != InterfaceCapabilityUnknown {
		t.Fatalf("Action capability after invalidation = %v, want unknown", capState)
	}

	// Hung cooldown short-circuits without dialing or invoking P2P caller.
	h.registry.MarkProviderHung(bus, h.nowTime)
	callsBefore := h.totalCalls(h.direct)
	if err := client.DoAction(ctx, id, 0); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("hung err = %v, want ErrProviderHung", err)
	}
	if h.totalCalls(h.direct) != callsBefore || h.dials.Load() != 1 {
		t.Fatalf("hung provider must not be dialed or called")
	}
}

func TestGoSelectionRegistryP2PRoutingAndErrors(t *testing.T) {
	bus := ":1.202"
	addr := "unix:path=/tmp/cthulhu-selection-p2p.sock"
	listID := NewObjectID(bus, "/org/a11y/atspi/accessible/list")
	childPath := dbus.ObjectPath("/org/a11y/atspi/accessible/item0")
	var failErr error
	var failMu sync.Mutex
	setErr := func(e error) {
		failMu.Lock()
		failErr = e
		failMu.Unlock()
	}

	h := newP2PTestHarness(t, bus, addr, func(_ context.Context, call DBusCall) ([]any, error) {
		failMu.Lock()
		e := failErr
		failMu.Unlock()
		if e != nil {
			return nil, e
		}
		switch call.Method {
		case dbusPropertiesGetMethod:
			if call.Args[0] == ATSPISelectionIface && call.Args[1] == "NSelectedChildren" {
				return []any{dbus.MakeVariant(int32(1))}, nil
			}
		case atspiSelectionGetSelectedChild:
			return []any{[]any{bus, childPath}}, nil
		case atspiSelectionIsChildSelected, atspiSelectionSelectChild, atspiSelectionDeselectChild:
			return []any{true}, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	fallbackCaller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			t.Fatalf("fallback Caller must not be used when Registry is set (saw %s)", call.Method)
			return nil, nil
		},
	}
	client := NewGoSelectionClientWithRegistry(h.registry)
	client.Caller = fallbackCaller
	ctx := context.Background()

	n, err := client.GetNSelectedChildren(ctx, listID)
	if err != nil || n != 1 {
		t.Fatalf("GetNSelectedChildren via P2P = (%d, %v), want (1, nil)", n, err)
	}
	child, err := client.GetSelectedChild(ctx, listID, 0)
	if err != nil || child != NewObjectID(bus, string(childPath)) {
		t.Fatalf("GetSelectedChild via P2P = (%+v, %v)", child, err)
	}
	if ok, err := client.IsChildSelected(ctx, listID, 0); err != nil || !ok {
		t.Fatalf("IsChildSelected via P2P = (%v, %v)", ok, err)
	}
	if ok, err := client.SelectChild(ctx, listID, 1); err != nil || !ok {
		t.Fatalf("SelectChild via P2P = (%v, %v)", ok, err)
	}
	if ok, err := client.DeselectChild(ctx, listID, 1); err != nil || !ok {
		t.Fatalf("DeselectChild via P2P = (%v, %v)", ok, err)
	}
	if h.dials.Load() != 1 || h.totalCalls(fallbackCaller) != 0 {
		t.Fatalf("expected 1 P2P dial and 0 fallback calls, got dials=%d fallback=%d", h.dials.Load(), h.totalCalls(fallbackCaller))
	}

	gen1, _ := h.registry.Generation(bus)
	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"})
	if _, err := client.SelectChild(ctx, listID, 0); !errors.Is(err, ErrDBusUnanswered) {
		t.Fatalf("NoReply err = %v, want ErrDBusUnanswered", err)
	}
	if _, err := client.GetNSelectedChildren(ctx, listID); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("cooldown err = %v, want ErrProviderHung", err)
	}

	// Advance past cooldown and trigger ServiceUnknown -> generation bump.
	h.nowMu.Lock()
	h.nowTime = h.nowTime.Add(providerHungCooldown + time.Second)
	h.nowMu.Unlock()
	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"})
	if _, err := client.GetNSelectedChildren(ctx, listID); !errors.Is(err, ErrDBusServiceGone) {
		t.Fatalf("NameHasNoOwner err = %v, want ErrDBusServiceGone", err)
	}
	if gen2, _ := h.registry.Generation(bus); gen2 <= gen1 {
		t.Fatalf("generation = %d, want > %d", gen2, gen1)
	}
}

func TestGoValueRegistryP2PRoutingAndErrors(t *testing.T) {
	bus := ":1.203"
	addr := "unix:path=/tmp/cthulhu-value-p2p.sock"
	sliderID := NewObjectID(bus, "/org/a11y/atspi/accessible/slider")
	var failErr error
	var failMu sync.Mutex
	setErr := func(e error) {
		failMu.Lock()
		failErr = e
		failMu.Unlock()
	}

	h := newP2PTestHarness(t, bus, addr, func(_ context.Context, call DBusCall) ([]any, error) {
		failMu.Lock()
		e := failErr
		failMu.Unlock()
		if e != nil {
			return nil, e
		}
		if call.Method == dbusPropertiesGetMethod && call.Args[0] == ATSPIValueIface {
			switch call.Args[1] {
			case "CurrentValue":
				return []any{dbus.MakeVariant(float64(25))}, nil
			case "MinimumValue":
				return []any{dbus.MakeVariant(float64(0))}, nil
			case "MaximumValue":
				return []any{dbus.MakeVariant(float64(100))}, nil
			case "MinimumIncrement":
				return []any{dbus.MakeVariant(float64(5))}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownProperty"}
	})

	fallbackCaller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			t.Fatalf("fallback Caller must not be used when Registry is set (saw %s)", call.Method)
			return nil, nil
		},
	}
	client := NewGoValueClientWithRegistry(h.registry)
	client.Caller = fallbackCaller
	ctx := context.Background()

	got, err := client.ReadValue(ctx, sliderID)
	want := GoValueInfo{Current: 25, Min: 0, Max: 100, MinIncrement: 5, HasIncrement: true}
	if err != nil || got != want {
		t.Fatalf("ReadValue via P2P = (%+v, %v), want %+v", got, err, want)
	}
	if h.dials.Load() != 1 || h.totalCalls(fallbackCaller) != 0 {
		t.Fatalf("expected 1 P2P dial and 0 fallback calls, got dials=%d fallback=%d", h.dials.Load(), h.totalCalls(fallbackCaller))
	}

	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"})
	if _, err := client.ReadValue(ctx, sliderID); !errors.Is(err, ErrDBusUnsupported) {
		t.Fatalf("unsupported err = %v, want ErrDBusUnsupported", err)
	}
	if capState := h.registry.InterfaceCapability(bus, ATSPIValueIface); capState != InterfaceCapabilityUnsupported {
		t.Fatalf("cached Value capability = %v, want unsupported", capState)
	}

	gen1, _ := h.registry.Generation(bus)
	setErr(dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"})
	if _, err := client.ReadValue(ctx, sliderID); !errors.Is(err, ErrDBusServiceGone) {
		t.Fatalf("ServiceUnknown err = %v, want ErrDBusServiceGone", err)
	}
	if gen2, _ := h.registry.Generation(bus); gen2 <= gen1 {
		t.Fatalf("generation = %d, want > %d", gen2, gen1)
	}
}

func TestGoTableRegistryP2PRoutingAndErrors(t *testing.T) {
	bus := ":1.204"
	addr := "unix:path=/tmp/cthulhu-table-p2p.sock"
	tableID := NewObjectID(bus, "/org/a11y/atspi/accessible/table")
	cellID := NewObjectID(bus, "/org/a11y/atspi/accessible/cell")
	rowHdrPath := dbus.ObjectPath("/org/a11y/atspi/accessible/rhdr")
	colHdrPath := dbus.ObjectPath("/org/a11y/atspi/accessible/chdr")
	var failErr error
	var tableCellUnsupported bool
	var mu sync.Mutex

	h := newP2PTestHarness(t, bus, addr, func(_ context.Context, call DBusCall) ([]any, error) {
		mu.Lock()
		e := failErr
		noCell := tableCellUnsupported
		mu.Unlock()
		if e != nil {
			return nil, e
		}
		switch call.Path {
		case dbus.ObjectPath(tableID.Path):
			switch call.Method {
			case dbusPropertiesGetMethod:
				switch call.Args[1] {
				case "NRows":
					return []any{dbus.MakeVariant(int32(4))}, nil
				case "NColumns":
					return []any{dbus.MakeVariant(int32(2))}, nil
				}
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleTable}, nil
			case ATSPITableGetSelectedRows:
				return []any{[]int32{1}}, nil
			case ATSPITableGetSelectedColumns:
				return []any{[]int32{0}}, nil
			case ATSPITableGetAccessibleAt:
				return []any{[]any{bus, dbus.ObjectPath(cellID.Path)}}, nil
			case ATSPITableGetRowExtentAt:
				return []any{int32(2)}, nil
			case ATSPITableGetColumnExtentAt:
				return []any{int32(1)}, nil
			case ATSPITableGetRowHeader:
				return []any{[]any{bus, rowHdrPath}}, nil
			case ATSPITableGetColumnHeader:
				return []any{[]any{bus, colHdrPath}}, nil
			case ATSPITableIsRowSelected:
				return []any{true}, nil
			case ATSPITableIsColumnSelected:
				return []any{false}, nil
			}
		case dbus.ObjectPath(cellID.Path):
			if call.Method == atspiTableCellRowColSpanMeth {
				if noCell {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}
				}
				return []any{true, int32(1), int32(0), int32(2), int32(1)}, nil
			}
		case rowHdrPath:
			if call.Method == dbusPropertiesGetMethod && call.Args[1] == "Name" {
				return []any{dbus.MakeVariant("Row 1")}, nil
			}
		case colHdrPath:
			if call.Method == dbusPropertiesGetMethod && call.Args[1] == "Name" {
				return []any{dbus.MakeVariant("Col 0")}, nil
			}
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	})

	fallbackCaller := &fakeControlsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			t.Fatalf("fallback Caller must not be used when Registry is set (saw %s)", call.Method)
			return nil, nil
		},
	}
	client := NewGoTableClientWithRegistry(h.registry)
	client.Caller = fallbackCaller
	ctx := context.Background()

	summary, err := client.ReadTableSummary(ctx, tableID)
	if err != nil || !reflect.DeepEqual(summary, GoTableSummary{Rows: 4, Columns: 2, SelectedRows: []int{1}, SelectedColumns: []int{0}}) {
		t.Fatalf("ReadTableSummary via P2P = (%+v, %v)", summary, err)
	}
	gotCell, err := client.GetCellAt(ctx, tableID, 1, 0)
	if err != nil || gotCell != cellID {
		t.Fatalf("GetCellAt via P2P = (%+v, %v)", gotCell, err)
	}
	info, err := client.ReadCellInfo(ctx, tableID, cellID, 1, 0)
	if err != nil || info != (GoTableCellInfo{Row: 1, Column: 0, RowSpan: 2, ColumnSpan: 1, RowHeader: "Row 1", ColumnHeader: "Col 0"}) {
		t.Fatalf("ReadCellInfo via P2P = (%+v, %v)", info, err)
	}
	if sel, err := client.IsRowSelected(ctx, tableID, 1); err != nil || !sel {
		t.Fatalf("IsRowSelected via P2P = (%v, %v)", sel, err)
	}
	if sel, err := client.IsColumnSelected(ctx, tableID, 0); err != nil || sel {
		t.Fatalf("IsColumnSelected via P2P = (%v, %v)", sel, err)
	}
	if h.dials.Load() != 1 || h.totalCalls(fallbackCaller) != 0 {
		t.Fatalf("expected 1 P2P dial and 0 fallback calls, got dials=%d fallback=%d", h.dials.Load(), h.totalCalls(fallbackCaller))
	}

	// TableCell unsupported error falls back to Table extents and caches capability.
	mu.Lock()
	tableCellUnsupported = true
	mu.Unlock()
	fallbackInfo, err := client.ReadCellInfo(ctx, tableID, cellID, 1, 0)
	if err != nil || fallbackInfo.RowSpan != 2 || fallbackInfo.ColumnSpan != 1 {
		t.Fatalf("ReadCellInfo fallback via P2P = (%+v, %v)", fallbackInfo, err)
	}
	if capState := h.registry.InterfaceCapability(bus, ATSPITableCellIface); capState != InterfaceCapabilityUnsupported {
		t.Fatalf("cached TableCell capability = %v, want unsupported", capState)
	}

	// ServiceUnknown invalidates provider, closes P2P route, and bumps generation.
	gen1, _ := h.registry.Generation(bus)
	mu.Lock()
	failErr = dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}
	mu.Unlock()
	if _, err := client.GetCellAt(ctx, tableID, 0, 0); !errors.Is(err, ErrDBusServiceGone) {
		t.Fatalf("ServiceUnknown err = %v, want ErrDBusServiceGone", err)
	}
	if gen2, _ := h.registry.Generation(bus); gen2 <= gen1 {
		t.Fatalf("generation = %d, want > %d", gen2, gen1)
	}
	if h.closes.Load() != 1 {
		t.Fatalf("P2P route closes = %d, want 1", h.closes.Load())
	}

	// Hung cooldown returns ErrProviderHung.
	h.registry.MarkProviderHung(bus, h.nowTime)
	if _, err := client.IsRowSelected(ctx, tableID, 0); !errors.Is(err, ErrProviderHung) {
		t.Fatalf("hung err = %v, want ErrProviderHung", err)
	}
}
