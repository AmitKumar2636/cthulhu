// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

type fakeGoTextCaller struct {
	mu      sync.Mutex
	calls   []DBusCall
	handler func(ctx context.Context, call DBusCall) ([]any, error)
}

func (f *fakeGoTextCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return nil, fmt.Errorf("unexpected call %s on %s", call.Method, call.Path)
	}
	return handler(ctx, call)
}

func (f *fakeGoTextCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeGoTextCaller) snapshotCalls() []DBusCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]DBusCall, len(f.calls))
	copy(out, f.calls)
	return out
}

func TestGoTextCoreMethods(t *testing.T) {
	id := NewObjectID(":1.42", "/node/1")
	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
				t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
				return nil, fmt.Errorf("legacy method %s", call.Method)
			case dbusPropertiesGetMethod:
				if len(call.Args) != 2 || call.Args[0] != ATSPITextIface {
					return nil, fmt.Errorf("unexpected Properties.Get args %v", call.Args)
				}
				switch call.Args[1] {
				case atspiTextCharacterCount:
					return []any{dbus.MakeVariant(int32(12))}, nil
				case atspiTextCaretOffset:
					return []any{dbus.MakeVariant(int32(5))}, nil
				default:
					return nil, fmt.Errorf("unexpected Text property %v", call.Args[1])
				}
			case ATSPITextSetCaretOffset:
				if call.Args[0].(int32) != 7 {
					return nil, fmt.Errorf("unexpected caret %v", call.Args[0])
				}
				return []any{true}, nil
			case ATSPITextGetText:
				return []any{"hello world!"}, nil
			case ATSPITextGetTextBeforeOffset:
				return []any{"hello ", int32(0), int32(6)}, nil
			case ATSPITextGetTextAfterOffset:
				return []any{"world!", int32(6), int32(12)}, nil
			case ATSPITextGetCharacterExtents:
				return []any{int32(10), int32(20), int32(8), int32(16)}, nil
			case ATSPITextGetRangeExtents:
				return []any{int32(10), int32(20), int32(96), int32(16)}, nil
			case ATSPITextGetNSelections:
				return []any{int32(1)}, nil
			case ATSPITextGetSelection:
				return []any{int32(2), int32(7)}, nil
			case ATSPITextGetAttributeRun:
				return []any{map[string]string{"weight": "700"}, int32(0), int32(5)}, nil
			case ATSPITextGetDefaultAttributes:
				return []any{map[string]string{"family": "sans"}}, nil
			default:
				return nil, fmt.Errorf("unexpected method %s", call.Method)
			}
		},
	}
	client := NewGoTextClientWithCaller(caller)
	ctx := context.Background()

	count, err := client.GetCharacterCount(ctx, id)
	if err != nil || count != 12 {
		t.Fatalf("GetCharacterCount = (%d, %v), want (12, nil)", count, err)
	}
	caret, err := client.GetCaretOffset(ctx, id)
	if err != nil || caret != 5 {
		t.Fatalf("GetCaretOffset = (%d, %v), want (5, nil)", caret, err)
	}
	ok, err := client.SetCaretOffset(ctx, id, 7)
	if err != nil || !ok {
		t.Fatalf("SetCaretOffset = (%v, %v), want (true, nil)", ok, err)
	}
	text, err := client.GetText(ctx, id, 0, 12)
	if err != nil || text != "hello world!" {
		t.Fatalf("GetText = (%q, %v)", text, err)
	}
	before, err := client.GetTextBeforeOffset(ctx, id, 6, ATSPITextBoundaryWordStart)
	if err != nil || before.Text != "hello " || before.Start != 0 || before.End != 6 {
		t.Fatalf("GetTextBeforeOffset = (%+v, %v)", before, err)
	}
	after, err := client.GetTextAfterOffset(ctx, id, 5, ATSPITextBoundaryWordEnd)
	if err != nil || after.Text != "world!" || after.Start != 6 || after.End != 12 {
		t.Fatalf("GetTextAfterOffset = (%+v, %v)", after, err)
	}
	charRect, err := client.GetCharacterExtents(ctx, id, 1, ATSPICoordScreen)
	if err != nil || charRect != (ATSPIRect{10, 20, 8, 16}) {
		t.Fatalf("GetCharacterExtents = (%+v, %v)", charRect, err)
	}
	rangeRect, err := client.GetRangeExtents(ctx, id, 0, 12, ATSPICoordScreen)
	if err != nil || rangeRect != (ATSPIRect{10, 20, 96, 16}) {
		t.Fatalf("GetRangeExtents = (%+v, %v)", rangeRect, err)
	}
	nSel, err := client.GetNSelections(ctx, id)
	if err != nil || nSel != 1 {
		t.Fatalf("GetNSelections = (%d, %v)", nSel, err)
	}
	selStart, selEnd, err := client.GetSelection(ctx, id, 0)
	if err != nil || selStart != 2 || selEnd != 7 {
		t.Fatalf("GetSelection = (%d, %d, %v)", selStart, selEnd, err)
	}
	run, err := client.GetAttributeRun(ctx, id, 1, true)
	if err != nil || run.StartOffset != 0 || run.EndOffset != 5 || run.Attributes["weight"] != "700" {
		t.Fatalf("GetAttributeRun = (%+v, %v)", run, err)
	}
	defaults, err := client.GetDefaultAttributes(ctx, id)
	if err != nil || defaults["family"] != "sans" {
		t.Fatalf("GetDefaultAttributes = (%+v, %v)", defaults, err)
	}
}

func TestGoTextRegistryRouting(t *testing.T) {
	id := NewObjectID(":1.43", "/node/r")
	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIApplicationBusAddress:
				return []any{""}, nil
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
				t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
				return nil, fmt.Errorf("legacy method %s", call.Method)
			case dbusPropertiesGetMethod:
				if len(call.Args) == 2 && call.Args[0] == ATSPITextIface && call.Args[1] == atspiTextCharacterCount {
					return []any{dbus.MakeVariant(int32(3))}, nil
				}
				return nil, fmt.Errorf("unexpected Properties.Get args %v", call.Args)
			case ATSPITextGetText:
				return []any{"abc"}, nil
			default:
				return nil, fmt.Errorf("unexpected method %s", call.Method)
			}
		},
	}
	reg := NewProviderRegistry(caller)
	client := NewGoTextClient(reg)

	text, err := client.GetText(context.Background(), id, 0, -1)
	if err != nil || text != "abc" {
		t.Fatalf("GetText via registry = (%q, %v), want (\"abc\", nil)", text, err)
	}
}

func TestGoTextChromiumEndOfTextRetry(t *testing.T) {
	id := NewObjectID(":1.50", "/chromium/p")

	cases := []struct {
		name      string
		offset    int
		count     int32
		first     ATSPITextRange
		second    ATSPITextRange
		wantRetry bool
		want      ATSPITextRange
	}{
		{
			name:      "start greater than offset retries",
			offset:    5,
			count:     5,
			first:     ATSPITextRange{Text: "", Start: 6, End: 6},
			second:    ATSPITextRange{Text: "hello", Start: 0, End: 5},
			wantRetry: true,
			want:      ATSPITextRange{Text: "hello", Start: 0, End: 5},
		},
		{
			name:      "minus-one bounds at charCount retries",
			offset:    5,
			count:     5,
			first:     ATSPITextRange{Text: "", Start: -1, End: -1},
			second:    ATSPITextRange{Text: "hello", Start: 0, End: 5},
			wantRetry: true,
			want:      ATSPITextRange{Text: "hello", Start: 0, End: 5},
		},
		{
			name:      "empty zero range at charCount retries",
			offset:    5,
			count:     5,
			first:     ATSPITextRange{Text: "", Start: 0, End: 0},
			second:    ATSPITextRange{Text: "hello", Start: 0, End: 5},
			wantRetry: true,
			want:      ATSPITextRange{Text: "hello", Start: 0, End: 5},
		},
		{
			name:      "valid blank line does not retry",
			offset:    5,
			count:     10,
			first:     ATSPITextRange{Text: "", Start: 5, End: 5},
			wantRetry: false,
			want:      ATSPITextRange{Text: "", Start: 5, End: 5},
		},
		{
			name:      "minus-one bounds before charCount does not retry",
			offset:    3,
			count:     10,
			first:     ATSPITextRange{Text: "", Start: -1, End: -1},
			wantRetry: false,
			want:      ATSPITextRange{Text: "", Start: -1, End: -1},
		},
	}

	for _, tc := range cases {
		for _, method := range []string{ATSPITextGetStringAtOffset, ATSPITextGetTextAtOffset} {
			t.Run(tc.name+"/"+method, func(t *testing.T) {
				var queryOffsets []int32
				caller := &fakeGoTextCaller{
					handler: func(ctx context.Context, call DBusCall) ([]any, error) {
						switch call.Method {
						case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
							t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
							return nil, fmt.Errorf("legacy method %s", call.Method)
						case dbusPropertiesGetMethod:
							if len(call.Args) == 2 && call.Args[0] == ATSPITextIface && call.Args[1] == atspiTextCharacterCount {
								return []any{dbus.MakeVariant(tc.count)}, nil
							}
							return nil, fmt.Errorf("unexpected Properties.Get args %v", call.Args)
						case method:
							off := call.Args[0].(int32)
							queryOffsets = append(queryOffsets, off)
							if len(queryOffsets) == 1 {
								return []any{tc.first.Text, tc.first.Start, tc.first.End}, nil
							}
							return []any{tc.second.Text, tc.second.Start, tc.second.End}, nil
						default:
							return nil, fmt.Errorf("unexpected method %s", call.Method)
						}
					},
				}
				client := NewGoTextClientWithCaller(caller)
				var got ATSPITextRange
				var err error
				if method == ATSPITextGetStringAtOffset {
					got, err = client.GetStringAtOffset(context.Background(), id, tc.offset, ATSPITextGranularityLine)
				} else {
					got, err = client.GetTextAtOffset(context.Background(), id, tc.offset, ATSPITextBoundaryLineStart)
				}
				if err != nil {
					t.Fatalf("err = %v", err)
				}
				if got != tc.want {
					t.Fatalf("got %+v, want %+v", got, tc.want)
				}
				wantQueries := 1
				if tc.wantRetry {
					wantQueries = 2
				}
				if len(queryOffsets) != wantQueries {
					t.Fatalf("queryOffsets = %v, want %d calls", queryOffsets, wantQueries)
				}
				if tc.wantRetry && queryOffsets[1] != int32(tc.offset-1) {
					t.Fatalf("retry offset = %d, want %d", queryOffsets[1], tc.offset-1)
				}
			})
		}
	}
}

func TestGoTextUTF8AndByteBounds(t *testing.T) {
	id := NewObjectID(":1.51", "/utf8")
	var requestedEnd int32
	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPITextGetText {
				requestedEnd = call.Args[1].(int32)
				// Two 4-byte runes = 8 bytes; invalid trailing byte at end.
				return []any{"😀😀\xff"}, nil
			}
			return nil, fmt.Errorf("unexpected method %s", call.Method)
		},
	}
	client := NewGoTextClientWithCaller(caller)
	client.MaxTextBytes = 6

	got, err := client.GetText(context.Background(), id, 0, 100)
	if err != nil {
		t.Fatalf("GetText err = %v", err)
	}
	if requestedEnd != 6 {
		t.Fatalf("requested end = %d, want 6 (clamped to MaxTextBytes)", requestedEnd)
	}
	if !utf8.ValidString(got) || len(got) > 6 || got != "😀" {
		t.Fatalf("got %q (len=%d, valid=%v), want single emoji", got, len(got), utf8.ValidString(got))
	}

	// Zero-length range makes no provider call.
	beforeCalls := caller.callCount()
	empty, err := client.GetText(context.Background(), id, 4, 4)
	if err != nil || empty != "" || caller.callCount() != beforeCalls {
		t.Fatalf("empty range = (%q, %v), calls delta = %d", empty, err, caller.callCount()-beforeCalls)
	}
}

func TestGoTextPasswordRedaction(t *testing.T) {
	id := NewObjectID(":1.52", "/password")
	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			if call.Method == ATSPITextGetText {
				return []any{"super-secret"}, nil
			}
			return nil, fmt.Errorf("unexpected method %s", call.Method)
		},
	}
	client := NewGoTextClientWithCaller(caller)

	redacted, err := client.ReadPasswordRedacted(context.Background(), id, true, 0, 12)
	if err != nil || redacted != "" {
		t.Fatalf("redacted = (%q, %v), want (\"\", nil)", redacted, err)
	}
	if caller.callCount() != 0 {
		t.Fatalf("password read invoked D-Bus %d times, want 0", caller.callCount())
	}

	visible, err := client.ReadPasswordRedacted(context.Background(), id, false, 0, 12)
	if err != nil || visible != "super-secret" {
		t.Fatalf("non-password = (%q, %v), want (\"super-secret\", nil)", visible, err)
	}
}

func TestGoTextHypertextAndTextChildren(t *testing.T) {
	parent := NewObjectID(":1.60", "/doc/p")
	link0 := NewObjectID(":1.60", "/link/0")
	link1 := NewObjectID(":1.60", "/link/1")
	child0 := NewObjectID(":1.60", "/child/0")
	child1 := NewObjectID(":1.60", "/child/1")

	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			id := ObjectID{BusName: call.BusName, Path: string(call.Path)}
			switch {
			case id == parent && call.Method == ATSPIHypertextGetNLinks:
				return []any{int32(5)}, nil // larger than MaxLinks=2 to verify bounding
			case id == parent && call.Method == ATSPIHypertextGetLink:
				idx := call.Args[0].(int32)
				if idx == 0 {
					return []any{[]any{link0.BusName, dbus.ObjectPath(link0.Path)}}, nil
				}
				return []any{[]any{link1.BusName, dbus.ObjectPath(link1.Path)}}, nil
			case id == link0 && call.Method == dbusPropertiesGetMethod:
				if call.Args[1].(string) == atspiHyperlinkStartIndex {
					return []any{dbus.MakeVariant(int32(2))}, nil
				}
				return []any{dbus.MakeVariant(int32(3))}, nil
			case id == link0 && call.Method == atspiHyperlinkGetObject:
				return []any{[]any{child0.BusName, dbus.ObjectPath(child0.Path)}}, nil
			case id == link1 && call.Method == dbusPropertiesGetMethod:
				if call.Args[1].(string) == atspiHyperlinkStartIndex {
					return []any{dbus.MakeVariant(int32(7))}, nil
				}
				return []any{dbus.MakeVariant(int32(8))}, nil
			case id == link1 && call.Method == atspiHyperlinkGetObject:
				return []any{[]any{child1.BusName, dbus.ObjectPath(child1.Path)}}, nil
			default:
				return nil, fmt.Errorf("unexpected call %s on %s", call.Method, id.Path)
			}
		},
	}
	client := NewGoTextClientWithCaller(caller)
	client.MaxLinks = 2

	links, err := client.FetchHypertextLinks(context.Background(), parent)
	if err != nil {
		t.Fatalf("FetchHypertextLinks err = %v", err)
	}
	if len(links) != 2 {
		t.Fatalf("len(links) = %d, want 2 (bounded by MaxLinks)", len(links))
	}
	children := BuildTextChildren(links)
	if len(children) != 2 ||
		children[0] != (TextChild{Offset: 2, Child: child0}) ||
		children[1] != (TextChild{Offset: 7, Child: child1}) {
		t.Fatalf("BuildTextChildren = %+v", children)
	}

	// Contract checks: nil, non-unit span, out-of-order, duplicate child.
	if BuildTextChildren(nil) != nil {
		t.Fatalf("expected nil for empty links")
	}
	if BuildTextChildren([]GoHypertextLink{{Index: 0, Start: 1, End: 3, Object: child0}}) != nil {
		t.Fatalf("expected nil for multi-character link")
	}
	if BuildTextChildren([]GoHypertextLink{
		{Index: 0, Start: 5, End: 6, Object: child0},
		{Index: 1, Start: 5, End: 6, Object: child1},
	}) != nil {
		t.Fatalf("expected nil for non-increasing offset")
	}
	if BuildTextChildren([]GoHypertextLink{
		{Index: 0, Start: 1, End: 2, Object: child0},
		{Index: 1, Start: 3, End: 4, Object: child0},
	}) != nil {
		t.Fatalf("expected nil for duplicate child ID")
	}
}

func TestGoTextLineAtCaretAndBatchCancellation(t *testing.T) {
	idTrailingNL := NewObjectID(":1.70", "/nl")
	idEllipsis := NewObjectID(":1.70", "/ellipsis")
	idNormal := NewObjectID(":1.70", "/normal")
	idSlow := NewObjectID(":1.70", "/slow")

	caller := &fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			id := ObjectID{BusName: call.BusName, Path: string(call.Path)}
			switch id {
			case idTrailingNL:
				switch call.Method {
				case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
					t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
					return nil, fmt.Errorf("legacy method %s", call.Method)
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 && call.Args[0] == ATSPITextIface {
						switch call.Args[1] {
						case atspiTextCharacterCount:
							return []any{dbus.MakeVariant(int32(6))}, nil
						case atspiTextCaretOffset:
							return []any{dbus.MakeVariant(int32(6))}, nil
						}
					}
				case ATSPITextGetText:
					return []any{"\n"}, nil
				}
			case idEllipsis:
				switch call.Method {
				case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
					t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
					return nil, fmt.Errorf("legacy method %s", call.Method)
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 && call.Args[0] == ATSPITextIface {
						switch call.Args[1] {
						case atspiTextCharacterCount:
							return []any{dbus.MakeVariant(int32(10))}, nil
						case atspiTextCaretOffset:
							return []any{dbus.MakeVariant(int32(9))}, nil
						}
					}
				case ATSPITextGetCharacterAtOffset:
					return []any{int32(goTextEllipsisRune)}, nil
				case ATSPITextGetText:
					return []any{"line1\nabc\u2026"}, nil
				case ATSPITextGetStringAtOffset:
					return nil, errors.New("must not call GetStringAtOffset on trailing ellipsis")
				}
			case idNormal:
				switch call.Method {
				case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
					t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
					return nil, fmt.Errorf("legacy method %s", call.Method)
				case dbusPropertiesGetMethod:
					if len(call.Args) == 2 && call.Args[0] == ATSPITextIface {
						switch call.Args[1] {
						case atspiTextCharacterCount:
							return []any{dbus.MakeVariant(int32(5))}, nil
						case atspiTextCaretOffset:
							return []any{dbus.MakeVariant(int32(2))}, nil
						}
					}
				case ATSPITextGetCharacterAtOffset:
					return []any{int32('o')}, nil
				case ATSPITextGetStringAtOffset:
					return []any{"hello", int32(0), int32(5)}, nil
				}
			case idSlow:
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, fmt.Errorf("unexpected call %s on %s", call.Method, id.Path)
		},
	}

	client := NewGoTextClientWithCaller(caller)
	client.CallTimeout = 50 * time.Millisecond

	// Trailing newline returns empty final line [6, 6].
	nlRange, err := client.ReadLineAtCaret(context.Background(), idTrailingNL, -1)
	if err != nil || nlRange != (ATSPITextRange{Start: 6, End: 6}) {
		t.Fatalf("trailing newline = (%+v, %v)", nlRange, err)
	}

	// Trailing ellipsis uses bounded GetText fallback without calling GetStringAtOffset.
	elRange, err := client.ReadLineAtCaret(context.Background(), idEllipsis, -1)
	if err != nil || elRange.Text != "abc\u2026" || elRange.Start != 6 || elRange.End != 10 {
		t.Fatalf("trailing ellipsis = (%+v, %v)", elRange, err)
	}

	// Batch obeys maxLines bound.
	batch, err := client.ReadLinesBatch(context.Background(), []ObjectID{idNormal, idEllipsis, idTrailingNL}, 2)
	if err != nil || len(batch) != 2 {
		t.Fatalf("ReadLinesBatch bounded = (len=%d, err=%v), want (2, nil)", len(batch), err)
	}
	if batch[0].Range.Text != "hello" || batch[1].Range.Text != "abc\u2026" {
		t.Fatalf("batch items = %+v", batch)
	}

	// Batch respects context cancellation.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelled, err := client.ReadLinesBatch(cancelCtx, []ObjectID{idNormal, idSlow}, 2)
	if !errors.Is(err, ErrDBusUnanswered) || len(cancelled) != 0 {
		t.Fatalf("cancelled batch = (len=%d, err=%v), want (0, ErrDBusUnanswered)", len(cancelled), err)
	}

	// Timeout on a slow provider classifies as unanswered.
	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer deadlineCancel()
	_, err = client.ReadLineAtCaret(deadlineCtx, idSlow, 0)
	if !errors.Is(err, ErrDBusUnanswered) {
		t.Fatalf("timeout err = %v, want ErrDBusUnanswered", err)
	}
}

func TestGoTextErrorClassificationAndRace(t *testing.T) {
	id := NewObjectID(":1.80", "/err")
	cases := []struct {
		name string
		err  error
		want error
	}{
		{"unsupported", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, ErrDBusUnsupported},
		{"invalid args", dbus.Error{Name: "org.freedesktop.DBus.Error.InvalidArgs"}, ErrDBusInvalidArgs},
		{"object missing", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}, ErrDBusObjectMissing},
		{"service gone", dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, ErrDBusServiceGone},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := NewGoTextClientWithCaller(&fakeGoTextCaller{
				handler: func(ctx context.Context, call DBusCall) ([]any, error) {
					return nil, tc.err
				},
			})
			_, err := client.GetCharacterCount(context.Background(), id)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}

	// Concurrent reads across goroutines under -race.
	client := NewGoTextClientWithCaller(&fakeGoTextCaller{
		handler: func(ctx context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
				t.Errorf("legacy method %s must not be called; use Properties.Get", call.Method)
				return nil, fmt.Errorf("legacy method %s", call.Method)
			case dbusPropertiesGetMethod:
				if len(call.Args) == 2 && call.Args[0] == ATSPITextIface && call.Args[1] == atspiTextCharacterCount {
					return []any{dbus.MakeVariant(int32(4))}, nil
				}
				return nil, fmt.Errorf("unexpected Properties.Get args %v", call.Args)
			case ATSPITextGetText:
				return []any{strings.Repeat("x", 4)}, nil
			default:
				return []any{int32(0)}, nil
			}
		},
	})
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				if _, err := client.GetText(context.Background(), id, 0, -1); err != nil {
					t.Errorf("concurrent GetText err = %v", err)
				}
			}
		}()
	}
	wg.Wait()
}
