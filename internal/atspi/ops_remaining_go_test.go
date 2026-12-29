// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

type fakeOpsCaller struct {
	mu      sync.Mutex
	calls   []DBusCall
	handler func(ctx context.Context, call DBusCall) ([]any, error)
}

func (f *fakeOpsCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	}
	return handler(ctx, call)
}

func (f *fakeOpsCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeOpsCaller) methodCalls(method string) []DBusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []DBusCall
	for _, c := range f.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeOpsCaller) calledMethod(method string) bool {
	return len(f.methodCalls(method)) > 0
}

func TestGoKeyboardTypeTextUnicodeAndZWJ(t *testing.T) {
	// Include ASCII, accented Latin, and a ZWJ emoji sequence with variation selector.
	input := "Hi é \U0001F469\u200D\U0001F680\uFE0F"
	wantRunes := []rune(input)

	caller := &fakeOpsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			if call.BusName != ATSPIRegistryBusName {
				t.Errorf("bus = %q, want %q", call.BusName, ATSPIRegistryBusName)
			}
			if call.Path != dbus.ObjectPath(ATSPIDeviceEventControllerPath) {
				t.Errorf("path = %q, want %q", call.Path, ATSPIDeviceEventControllerPath)
			}
			if call.Method != ATSPIGenerateKeyboardEventMethod {
				t.Errorf("method = %q, want %q", call.Method, ATSPIGenerateKeyboardEventMethod)
			}
			// Real AT-SPI2 GenerateKeyboardEvent returns void.
			return []any{}, nil
		},
	}

	client := NewGoKeyboardClient(caller)
	client.PaceDelay = -1
	if err := client.TypeText(context.Background(), input); err != nil {
		t.Fatalf("TypeText failed: %v", err)
	}

	calls := caller.methodCalls(ATSPIGenerateKeyboardEventMethod)
	if len(calls) != len(wantRunes) {
		t.Fatalf("got %d GenerateKeyboardEvent calls, want %d", len(calls), len(wantRunes))
	}
	for i, r := range wantRunes {
		wantArgs := []any{int32(0), string(r), ATSPIKeyString}
		if !reflect.DeepEqual(calls[i].Args, wantArgs) {
			t.Fatalf("call[%d].Args = %#v, want %#v", i, calls[i].Args, wantArgs)
		}
	}
}

func TestGoKeyboardTypeTextRejectsInvalidInputs(t *testing.T) {
	oversized := strings.Repeat("a", DefaultMaxTypeTextRunes+1)
	cases := []struct {
		name string
		text string
	}{
		{name: "empty", text: ""},
		{name: "newline", text: "hello\nworld"},
		{name: "carriage return", text: "hello\rworld"},
		{name: "tab", text: "hello\tworld"},
		{name: "nul", text: "hello\x00world"},
		{name: "escape", text: "\x1b[A"},
		{name: "del", text: "abc\x7f"},
		{name: "c1 control", text: "abc\u0085def"},
		{name: "invalid utf8", text: string([]byte{0xff, 0xfe})},
		{name: "oversized 33 runes", text: oversized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			caller := &fakeOpsCaller{}
			client := NewGoKeyboardClient(caller)
			client.PaceDelay = -1
			err := client.TypeText(context.Background(), tc.text)
			if !errors.Is(err, ErrInvalidTypingText) {
				t.Fatalf("TypeText(%q) err = %v, want ErrInvalidTypingText", tc.text, err)
			}
			if caller.callCount() != 0 {
				t.Fatalf("expected 0 D-Bus calls for invalid input, got %d", caller.callCount())
			}
		})
	}

	t.Run("custom MaxTextRunes", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{}, nil
			},
		}
		client := NewGoKeyboardClient(caller)
		client.MaxTextRunes = 4
		client.PaceDelay = -1
		if err := client.TypeText(context.Background(), "12345"); !errors.Is(err, ErrInvalidTypingText) {
			t.Fatalf("err = %v, want ErrInvalidTypingText", err)
		}
		if err := client.TypeText(context.Background(), "1234"); err != nil {
			t.Fatalf("4-rune string should succeed, got %v", err)
		}
	})
}

func TestGoKeyboardTypeTextViaRegistryAndErrors(t *testing.T) {
	t.Run("registry fallback to shared bus", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIApplicationBusAddress {
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				}
				if call.Method == ATSPIGenerateKeyboardEventMethod {
					return []any{true}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		client := NewGoKeyboardClientWithRegistry(reg)
		client.PaceDelay = -1
		if err := client.TypeText(context.Background(), "ok"); err != nil {
			t.Fatalf("TypeText via registry failed: %v", err)
		}
		if got := len(caller.methodCalls(ATSPIGenerateKeyboardEventMethod)); got != 2 {
			t.Fatalf("calls = %d, want 2", got)
		}
	})

	t.Run("secure initially and mid-stream", func(t *testing.T) {
		var lock atomic.Bool
		lock.Store(true)
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				lock.Store(true)
				return []any{}, nil
			},
		}
		client := NewGoKeyboardClient(caller)
		client.PaceDelay = -1
		client.Secure = lock.Load
		if err := client.TypeText(context.Background(), "ab"); !errors.Is(err, ErrScreenLockActive) {
			t.Fatalf("initial secure err = %v, want ErrScreenLockActive", err)
		}
		if caller.callCount() != 0 {
			t.Fatalf("expected 0 calls when initially secure, got %d", caller.callCount())
		}
		lock.Store(false)
		if err := client.TypeText(context.Background(), "ab"); !errors.Is(err, ErrScreenLockActive) {
			t.Fatalf("mid-stream secure err = %v, want ErrScreenLockActive", err)
		}
		if caller.callCount() != 1 {
			t.Fatalf("expected stop after 1st char on mid-stream lock, got %d", caller.callCount())
		}
	})

	t.Run("provider returns false or malformed", func(t *testing.T) {
		falseCaller := &fakeOpsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{false}, nil
			},
		}
		c1 := NewGoKeyboardClient(falseCaller)
		c1.PaceDelay = -1
		if err := c1.TypeText(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "text typing failed") {
			t.Fatalf("false reply err = %v, want text typing failed", err)
		}

		badCaller := &fakeOpsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{"nope"}, nil
			},
		}
		c2 := NewGoKeyboardClient(badCaller)
		c2.PaceDelay = -1
		if err := c2.TypeText(context.Background(), "x"); !errors.Is(err, ErrWireMalformed) {
			t.Fatalf("malformed reply err = %v, want ErrWireMalformed", err)
		}
	})

	t.Run("cancelled context and nil client", func(t *testing.T) {
		var nilClient *GoKeyboardClient
		if err := nilClient.TypeText(context.Background(), "a"); err == nil {
			t.Fatalf("expected error on nil client")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		caller := &fakeOpsCaller{}
		c := NewGoKeyboardClient(caller)
		c.PaceDelay = -1
		if err := c.TypeText(ctx, "a"); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled err = %v, want context.Canceled", err)
		}
		if caller.callCount() != 0 {
			t.Fatalf("expected 0 calls when cancelled, got %d", caller.callCount())
		}
	})

	t.Run("exact max 32 runes succeeds", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, _ DBusCall) ([]any, error) {
				return []any{}, nil
			},
		}
		c := NewGoKeyboardClient(caller)
		c.PaceDelay = -1
		text := strings.Repeat("é", DefaultMaxTypeTextRunes)
		if utf8.RuneCountInString(text) != 32 {
			t.Fatalf("test setup error")
		}
		if err := c.TypeText(context.Background(), text); err != nil {
			t.Fatalf("32-rune unicode TypeText failed: %v", err)
		}
		if got := caller.callCount(); got != 32 {
			t.Fatalf("got %d calls, want 32", got)
		}
	})
}

func TestGoTransferReaderSecurityAndRedaction(t *testing.T) {
	id := NewObjectID(":1.88", "/org/a11y/atspi/accessible/secret")

	t.Run("refuses secure input with zero D-Bus calls", func(t *testing.T) {
		caller := &fakeOpsCaller{}
		reader := NewGoTransferReader(caller)
		_, err := reader.ReadTransferItem(context.Background(), id, true)
		if !errors.Is(err, ErrSecureInputActive) {
			t.Fatalf("err = %v, want ErrSecureInputActive", err)
		}
		if caller.callCount() != 0 {
			t.Fatalf("expected 0 calls when secure=true, got %d", caller.callCount())
		}
	})

	t.Run("redacts password text role via GetRole", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if call.Method == ATSPIAccessibleGetRole {
					return []any{ATSPIRolePasswordText}, nil
				}
				t.Errorf("unexpected method %s on password object", call.Method)
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		_, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if !errors.Is(err, ErrProtectedItem) {
			t.Fatalf("err = %v, want ErrProtectedItem", err)
		}
		if caller.calledMethod(ATSPITextGetText) || caller.calledMethod(ATSPITextGetStringAtOffset) || caller.calledMethod(dbusPropertiesGetMethod) {
			t.Fatalf("password contents must never be queried")
		}
	})

	t.Run("redacts password text role via GetRoleName fallback", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				case ATSPIAccessibleGetRoleName:
					return []any{"password text"}, nil
				default:
					t.Errorf("unexpected method %s on password object", call.Method)
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				}
			},
		}
		_, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if !errors.Is(err, ErrProtectedItem) {
			t.Fatalf("err = %v, want ErrProtectedItem", err)
		}
	})

	t.Run("redacts input-type password attribute", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleEntry}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{"input-type": "password"}}, nil
				default:
					t.Errorf("unexpected method %s on password entry", call.Method)
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				}
			},
		}
		_, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if !errors.Is(err, ErrProtectedItem) {
			t.Fatalf("err = %v, want ErrProtectedItem", err)
		}
	})

	t.Run("defunct and invalid objects return ErrStaleObject", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleText}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateDefunct)}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		if _, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false); !errors.Is(err, ErrStaleObject) {
			t.Fatalf("defunct err = %v, want ErrStaleObject", err)
		}
		if _, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), ObjectID{}, false); !errors.Is(err, ErrStaleObject) {
			t.Fatalf("invalid ID err = %v, want ErrStaleObject", err)
		}
	})
}

func TestGoTransferReaderPathsTextSelectionAndLimits(t *testing.T) {
	id := NewObjectID(":1.89", "/org/a11y/atspi/accessible/item")

	t.Run("explicit file path attribute", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleIcon}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{"file-uri": "file:///tmp/notes.txt"}}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		got, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if err != nil {
			t.Fatalf("ReadTransferItem failed: %v", err)
		}
		if got != (GoTransferItem{Path: "file:///tmp/notes.txt"}) {
			t.Fatalf("got %+v, want file path", got)
		}
	})

	t.Run("icon without path refused", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleIcon}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		_, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if err == nil || !strings.Contains(err.Error(), "reliable path") {
			t.Fatalf("err = %v, want reliable path error", err)
		}
	})

	t.Run("prefers active selection", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleText}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case ATSPITextGetNSelections:
					return []any{int32(1)}, nil
				case ATSPITextGetSelection:
					return []any{int32(2), int32(9)}, nil
				case ATSPITextGetText:
					return []any{"picked\ntext\r\n"}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		got, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if err != nil {
			t.Fatalf("ReadTransferItem failed: %v", err)
		}
		if got != (GoTransferItem{Text: "picked text"}) {
			t.Fatalf("got %+v, want {Text:\"picked text\"}", got)
		}
	})

	t.Run("reads caret line and preserves spacing", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleText}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case ATSPITextGetNSelections:
					return []any{int32(0)}, nil
				case ATSPITextGetCaretOffset, ATSPITextGetCharacterCount:
					t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 && call.Args[0] == ATSPITextIface && call.Args[1] == atspiTextCaretOffset {
						return []any{dbus.MakeVariant(int32(4))}, nil
					}
				case ATSPITextGetStringAtOffset:
					if call.Args[1].(uint32) != ATSPITextGranularityLine {
						t.Errorf("granularity = %v, want line", call.Args[1])
					}
					return []any{"two  spaces\r\n", int32(0), int32(13)}, nil
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		got, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if err != nil {
			t.Fatalf("ReadTransferItem failed: %v", err)
		}
		if got.Text != "two  spaces" {
			t.Fatalf("got %q, want %q", got.Text, "two  spaces")
		}
	})

	t.Run("falls back to Value.CurrentValue via registry", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIApplicationBusAddress:
					return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleSlider}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case dbusPropertiesGetMethod:
					if call.Args[0] == ATSPIAccessibleIface && call.Args[1] == "Name" {
						return []any{dbus.MakeVariant("")}, nil
					}
					if call.Args[0] == ATSPIValueIface && call.Args[1] == "CurrentValue" {
						return []any{dbus.MakeVariant(float64(75.5))}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		got, err := NewGoTransferReaderWithRegistry(reg).ReadTransferItem(context.Background(), id, false)
		if err != nil {
			t.Fatalf("ReadTransferItem failed: %v", err)
		}
		if got.Text != "75.5" {
			t.Fatalf("got %q, want 75.5", got.Text)
		}
	})

	t.Run("rejects oversized text >= 4096 bytes", func(t *testing.T) {
		caller := &fakeOpsCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				switch call.Method {
				case ATSPIAccessibleGetRole:
					return []any{ATSPIRoleLabel}, nil
				case ATSPIAccessibleGetState:
					return []any{encodeTestStateWords(ATSPIStateShowing)}, nil
				case ATSPIAccessibleGetAttributes:
					return []any{map[string]string{}}, nil
				case dbusPropertiesGetMethod:
					if call.Args[0] == ATSPIAccessibleIface && call.Args[1] == "Name" {
						return []any{dbus.MakeVariant(strings.Repeat("x", DefaultTransferMaxBytes))}, nil
					}
				}
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			},
		}
		_, err := NewGoTransferReader(caller).ReadTransferItem(context.Background(), id, false)
		if err == nil || !strings.Contains(err.Error(), "exceeds transfer limit") {
			t.Fatalf("err = %v, want transfer limit error", err)
		}
	})
}

type fakeSnapshotNode struct {
	name   string
	role   uint32
	roleN  string
	states []uint32
	parent ObjectID
	value  float64
	hasVal bool
}

func makeSnapshotFakeCaller(bus string, nodes map[string]fakeSnapshotNode) *fakeOpsCaller {
	return &fakeOpsCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPIApplicationBusAddress {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
			}
			node, ok := nodes[string(call.Path)]
			if !ok {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}
			}
			switch call.Method {
			case dbusPropertiesGetMethod:
				iface := call.Args[0].(string)
				prop := call.Args[1].(string)
				switch iface {
				case ATSPIAccessibleIface:
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant(node.name)}, nil
					case "Description":
						return []any{dbus.MakeVariant("")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(0))}, nil
					case "Parent":
						if !node.parent.Valid() {
							return []any{dbus.MakeVariant([]any{"", dbus.ObjectPath(atspiNullObjectPath)})}, nil
						}
						return []any{dbus.MakeVariant([]any{node.parent.BusName, dbus.ObjectPath(node.parent.Path)})}, nil
					}
				case ATSPIValueIface:
					if node.hasVal && prop == "CurrentValue" {
						return []any{dbus.MakeVariant(node.value)}, nil
					}
					if node.hasVal && prop == "MinimumValue" {
						return []any{dbus.MakeVariant(float64(0))}, nil
					}
					if node.hasVal && prop == "MaximumValue" {
						return []any{dbus.MakeVariant(float64(100))}, nil
					}
				}
			case ATSPIAccessibleGetRole:
				return []any{node.role}, nil
			case ATSPIAccessibleGetRoleName:
				if node.roleN != "" {
					return []any{node.roleN}, nil
				}
				return []any{ATSPIRoleName(node.role)}, nil
			case ATSPIAccessibleGetState:
				if node.states == nil {
					return encodeTestStateSet(ATSPIStateShowing), nil
				}
				return encodeTestStateSet(node.states...), nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				ifaces := []string{ATSPIAccessibleIface}
				if node.hasVal {
					ifaces = append(ifaces, ATSPIValueIface)
				}
				return []any{ifaces}, nil
			case ATSPIAccessibleGetApplication:
				return []any{[]any{bus, dbus.ObjectPath(ATSPIRootPath)}}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}
}

func TestGoFocusedSnapshotSecureAndBasicWalk(t *testing.T) {
	bus := ":1.95"
	focusPath := "/org/a11y/atspi/accessible/focus"
	panelPath := "/org/a11y/atspi/accessible/panel"
	appPath := "/org/a11y/atspi/accessible/app"
	focusID := NewObjectID(bus, focusPath)

	nodes := map[string]fakeSnapshotNode{
		focusPath: {name: "Search", role: ATSPIRoleEntry, parent: NewObjectID(bus, panelPath)},
		panelPath: {name: "Toolbar", role: ATSPIRolePanel, parent: NewObjectID(bus, appPath)},
		appPath:   {name: "Browser", role: ATSPIRoleApplication},
	}

	t.Run("refuses secure input with zero calls", func(t *testing.T) {
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		_, err := reader.ReadFocusedSnapshot(context.Background(), focusID, true)
		if !errors.Is(err, ErrSecureInputActive) {
			t.Fatalf("err = %v, want ErrSecureInputActive", err)
		}
		if caller.callCount() != 0 {
			t.Fatalf("expected 0 calls when secure=true, got %d", caller.callCount())
		}
	})

	t.Run("collects ancestors nearest-first up to application", func(t *testing.T) {
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), focusID, false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if snap.Name != "Search" || snap.Role != "entry" {
			t.Fatalf("unexpected snapshot: %+v", snap)
		}
		if len(snap.BrailleContext) != 2 {
			t.Fatalf("BrailleContext len = %d, want 2: %+v", len(snap.BrailleContext), snap.BrailleContext)
		}
		if snap.BrailleContext[0].Path != panelPath || snap.BrailleContext[0].Role != "panel" {
			t.Fatalf("BrailleContext[0] = %+v, want panel", snap.BrailleContext[0])
		}
		if snap.BrailleContext[1].Path != appPath || snap.BrailleContext[1].Role != "application" {
			t.Fatalf("BrailleContext[1] = %+v, want application", snap.BrailleContext[1])
		}
	})
}

func TestGoFocusedSnapshot64AncestorLimitAndCycleGuard(t *testing.T) {
	bus := ":1.96"

	t.Run("64 ancestors complete when application is node 64", func(t *testing.T) {
		nodes := make(map[string]fakeSnapshotNode, 64)
		for i := 0; i < 64; i++ {
			path := fmt.Sprintf("/org/a11y/atspi/accessible/n%d", i)
			node := fakeSnapshotNode{role: ATSPIRolePanel}
			if i == 63 {
				node.role = ATSPIRoleApplication
			} else {
				node.parent = NewObjectID(bus, fmt.Sprintf("/org/a11y/atspi/accessible/n%d", i+1))
			}
			nodes[path] = node
		}
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), NewObjectID(bus, "/org/a11y/atspi/accessible/n0"), false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if len(snap.BrailleContext) != 63 {
			t.Fatalf("BrailleContext len = %d, want 63", len(snap.BrailleContext))
		}
		if snap.BrailleContext[62].Role != "application" {
			t.Fatalf("last ancestor role = %q, want application", snap.BrailleContext[62].Role)
		}
	})

	t.Run("65 ancestors truncated cleanly without error", func(t *testing.T) {
		nodes := make(map[string]fakeSnapshotNode, 65)
		for i := 0; i < 65; i++ {
			path := fmt.Sprintf("/org/a11y/atspi/accessible/n%d", i)
			node := fakeSnapshotNode{role: ATSPIRolePanel}
			if i == 64 {
				node.role = ATSPIRoleApplication
			} else {
				node.parent = NewObjectID(bus, fmt.Sprintf("/org/a11y/atspi/accessible/n%d", i+1))
			}
			nodes[path] = node
		}
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), NewObjectID(bus, "/org/a11y/atspi/accessible/n0"), false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if snap.BrailleContext != nil {
			t.Fatalf("truncated walk should yield nil BrailleContext, got len=%d", len(snap.BrailleContext))
		}
	})

	t.Run("cycle guard stops without looping", func(t *testing.T) {
		pA := "/org/a11y/atspi/accessible/a"
		pB := "/org/a11y/atspi/accessible/b"
		nodes := map[string]fakeSnapshotNode{
			pA: {name: "A", role: ATSPIRoleText, parent: NewObjectID(bus, pB)},
			pB: {name: "B", role: ATSPIRolePanel, parent: NewObjectID(bus, pA)},
		}
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), NewObjectID(bus, pA), false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if snap.BrailleContext != nil {
			t.Fatalf("cyclic walk should yield nil BrailleContext, got %+v", snap.BrailleContext)
		}
	})
}

func TestGoFocusedSnapshotPasswordBoundaryRedaction(t *testing.T) {
	bus := ":1.97"
	childPath := "/org/a11y/atspi/accessible/child"
	pwPath := "/org/a11y/atspi/accessible/pw"
	appPath := "/org/a11y/atspi/accessible/app"

	t.Run("password ancestor triggers redaction even if later cycle occurs", func(t *testing.T) {
		nodes := map[string]fakeSnapshotNode{
			childPath: {
				name:   "Inner",
				role:   ATSPIRoleText,
				parent: NewObjectID(bus, pwPath),
				value:  42,
				hasVal: true,
			},
			pwPath: {
				name:   "Password",
				role:   ATSPIRolePasswordText,
				parent: NewObjectID(bus, childPath), // cycle after password boundary
			},
			appPath: {role: ATSPIRoleApplication},
		}
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), NewObjectID(bus, childPath), false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if snap.Text != "" || snap.ValueText != "" || snap.SelectionText != "" || snap.ValueKnown || snap.CurrentValue != 0 {
			t.Fatalf("expected password ancestor to redact fields, got %+v", snap)
		}
		if snap.BrailleContext != nil {
			t.Fatalf("cyclic walk should yield nil BrailleContext, got %+v", snap.BrailleContext)
		}
	})

	t.Run("direct password focus redacts and keeps complete ancestors", func(t *testing.T) {
		nodes := map[string]fakeSnapshotNode{
			pwPath: {
				name:   "Secret",
				role:   ATSPIRolePasswordText,
				parent: NewObjectID(bus, appPath),
				value:  99,
				hasVal: true,
			},
			appPath: {role: ATSPIRoleApplication},
		}
		caller := makeSnapshotFakeCaller(bus, nodes)
		reg := NewProviderRegistry(caller)
		defer reg.Close()
		reader := NewGoFocusedSnapshotReaderWithRegistry(reg)
		snap, err := reader.ReadFocusedSnapshot(context.Background(), NewObjectID(bus, pwPath), false)
		if err != nil {
			t.Fatalf("ReadFocusedSnapshot failed: %v", err)
		}
		if snap.Text != "" || snap.ValueText != "" || snap.SelectionText != "" || snap.ValueKnown || snap.CurrentValue != 0 {
			t.Fatalf("expected redacted password snapshot, got %+v", snap)
		}
		if len(snap.BrailleContext) != 1 || snap.BrailleContext[0].Role != "application" {
			t.Fatalf("unexpected BrailleContext: %+v", snap.BrailleContext)
		}
	})
}

func TestGoFocusedSnapshotInvalidAndCancelled(t *testing.T) {
	caller := &fakeOpsCaller{}
	reader := NewGoFocusedSnapshotReader(caller, NewGoSnapshotFetcher(NewProviderRegistry(caller)))

	if _, err := reader.ReadFocusedSnapshot(context.Background(), ObjectID{}, false); !errors.Is(err, ErrStaleObject) {
		t.Fatalf("invalid focus err = %v, want ErrStaleObject", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.ReadFocusedSnapshot(ctx, NewObjectID(":1.1", "/org/a11y/atspi/accessible/a"), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled err = %v, want context.Canceled", err)
	}
}
