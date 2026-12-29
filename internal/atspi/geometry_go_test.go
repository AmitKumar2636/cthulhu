// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"image"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

type fakeGeometryCaller struct {
	mu      sync.Mutex
	handler func(ctx context.Context, call DBusCall) ([]any, error)
	calls   []DBusCall
}

func (f *fakeGeometryCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	handler := f.handler
	f.mu.Unlock()
	if handler == nil {
		return nil, ErrDBusUnsupported
	}
	return handler(ctx, call)
}

func (f *fakeGeometryCaller) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func objRefTuple(bus, path string) []any {
	return []any{bus, dbus.ObjectPath(path)}
}

func TestGoGeometryExtentsContainsAndNullHitTest(t *testing.T) {
	target := ObjectID{BusName: ":1.10", Path: "/org/a11y/atspi/accessible/1"}
	child := ObjectID{BusName: ":1.10", Path: "/org/a11y/atspi/accessible/2"}

	caller := &fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIComponentGetExtents:
				if call.Path == dbus.ObjectPath(target.Path) {
					return []any{[]any{int32(10), int32(20), int32(300), int32(200)}}, nil
				}
				// Flat 4-int32 reply path.
				return []any{int32(-50), int32(0), int32(100), int32(40)}, nil
			case ATSPIComponentContains:
				x := call.Args[0].(int32)
				y := call.Args[1].(int32)
				return []any{x >= 10 && x < 310 && y >= 20 && y < 220}, nil
			case ATSPIComponentGetAtPoint:
				x := call.Args[0].(int32)
				switch x {
				case 50:
					return []any{objRefTuple(child.BusName, child.Path)}, nil
				case 999:
					return []any{objRefTuple(":1.10", ATSPINullPath)}, nil
				case 888:
					return []any{objRefTuple("", "")}, nil
				default:
					return []any{objRefTuple("", ATSPINullPath)}, nil
				}
			default:
				return nil, ErrDBusUnsupported
			}
		},
	}

	client := NewGoGeometryClient(caller)
	ctx := context.Background()

	rect, err := client.GetExtents(ctx, target, ATSPICoordScreen)
	if err != nil {
		t.Fatalf("GetExtents(tuple) error = %v", err)
	}
	want := Rectangle{X: 10, Y: 20, Width: 300, Height: 200}
	if rect != want {
		t.Fatalf("GetExtents(tuple) = %+v, want %+v", rect, want)
	}

	flatRect, err := client.GetExtents(ctx, child, ATSPICoordScreen)
	if err != nil {
		t.Fatalf("GetExtents(flat) error = %v", err)
	}
	wantFlat := Rectangle{X: -50, Y: 0, Width: 100, Height: 40}
	if flatRect != wantFlat {
		t.Fatalf("GetExtents(flat) = %+v, want %+v", flatRect, wantFlat)
	}

	inside, err := client.Contains(ctx, target, 15, 25, ATSPICoordScreen)
	if err != nil || !inside {
		t.Fatalf("Contains(inside) = (%v, %v), want (true, nil)", inside, err)
	}
	outside, err := client.Contains(ctx, target, 500, 25, ATSPICoordScreen)
	if err != nil || outside {
		t.Fatalf("Contains(outside) = (%v, %v), want (false, nil)", outside, err)
	}

	hit, err := client.GetAccessibleAtPoint(ctx, target, 50, 50, ATSPICoordScreen)
	if err != nil || hit != child {
		t.Fatalf("GetAccessibleAtPoint(hit) = (%+v, %v), want (%+v, nil)", hit, err, child)
	}

	nullHit, err := client.GetAccessibleAtPoint(ctx, target, 999, 50, ATSPICoordScreen)
	if err != nil || nullHit != (ObjectID{}) {
		t.Fatalf("GetAccessibleAtPoint(null path) = (%+v, %v), want zero ObjectID", nullHit, err)
	}

	emptyHit, err := client.GetAccessibleAtPoint(ctx, target, 888, 50, ATSPICoordScreen)
	if err != nil || emptyHit != (ObjectID{}) {
		t.Fatalf("GetAccessibleAtPoint(empty ref) = (%+v, %v), want zero ObjectID", emptyHit, err)
	}
}

func TestGoGeometryHitTestDeepestCycleAndDepthCap(t *testing.T) {
	ctx := context.Background()
	bus := ":1.20"
	root := ObjectID{BusName: bus, Path: "/node/0"}
	n1 := ObjectID{BusName: bus, Path: "/node/1"}
	n2 := ObjectID{BusName: bus, Path: "/node/2"}

	t.Run("normal descent to null", func(t *testing.T) {
		graph := map[string]ObjectID{
			root.Path: n1,
			n1.Path:   n2,
			n2.Path:   {BusName: bus, Path: ATSPINullPath},
		}
		client := NewGoGeometryClient(&fakeGeometryCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				next := graph[string(call.Path)]
				return []any{objRefTuple(next.BusName, next.Path)}, nil
			},
		})
		got, err := client.HitTestDeepest(ctx, root, 10, 10, ATSPICoordScreen, 10)
		if err != nil || got != n2 {
			t.Fatalf("HitTestDeepest = (%+v, %v), want (%+v, nil)", got, err, n2)
		}
	})

	t.Run("self-returning provider terminates", func(t *testing.T) {
		caller := &fakeGeometryCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				return []any{objRefTuple(call.BusName, string(call.Path))}, nil
			},
		}
		client := NewGoGeometryClient(caller)
		got, err := client.HitTestDeepest(ctx, root, 10, 10, ATSPICoordScreen, 16)
		if err != nil || got != root {
			t.Fatalf("HitTestDeepest(self) = (%+v, %v), want (%+v, nil)", got, err, root)
		}
		if caller.callCount() != 1 {
			t.Fatalf("expected 1 call on self-returning provider, got %d", caller.callCount())
		}
	})

	t.Run("cycle terminates", func(t *testing.T) {
		graph := map[string]ObjectID{
			root.Path: n1,
			n1.Path:   n2,
			n2.Path:   root,
		}
		caller := &fakeGeometryCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				next := graph[string(call.Path)]
				return []any{objRefTuple(next.BusName, next.Path)}, nil
			},
		}
		client := NewGoGeometryClient(caller)
		got, err := client.HitTestDeepest(ctx, root, 10, 10, ATSPICoordScreen, 16)
		if err != nil || got != n2 {
			t.Fatalf("HitTestDeepest(cycle) = (%+v, %v), want (%+v, nil)", got, err, n2)
		}
		if caller.callCount() != 3 {
			t.Fatalf("expected 3 calls to detect cycle, got %d", caller.callCount())
		}
	})

	t.Run("depth cap stops descent", func(t *testing.T) {
		step := 0
		caller := &fakeGeometryCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				step++
				nextPath := "/node/" + string(rune('a'+step))
				return []any{objRefTuple(bus, nextPath)}, nil
			},
		}
		client := NewGoGeometryClient(caller)
		got, err := client.HitTestDeepest(ctx, root, 10, 10, ATSPICoordScreen, 4)
		if err != nil {
			t.Fatalf("HitTestDeepest(cap) error = %v", err)
		}
		want := ObjectID{BusName: bus, Path: "/node/e"}
		if got != want {
			t.Fatalf("HitTestDeepest(cap) = %+v, want %+v", got, want)
		}
		if caller.callCount() != 4 {
			t.Fatalf("expected exactly 4 calls at maxDepth=4, got %d", caller.callCount())
		}
	})

	t.Run("unsupported child component stops cleanly", func(t *testing.T) {
		caller := &fakeGeometryCaller{
			handler: func(_ context.Context, call DBusCall) ([]any, error) {
				if string(call.Path) == root.Path {
					return []any{objRefTuple(n1.BusName, n1.Path)}, nil
				}
				return nil, dbus.MakeFailedError(errors.New("unknown interface org.a11y.atspi.Component"))
			},
		}
		client := NewGoGeometryClient(caller)
		got, err := client.HitTestDeepest(ctx, root, 10, 10, ATSPICoordScreen, 8)
		if err != nil || got != n1 {
			t.Fatalf("HitTestDeepest(unsupported child) = (%+v, %v), want (%+v, nil)", got, err, n1)
		}
	})
}

func TestGoOCRGeometryScalingMatchAndMismatch(t *testing.T) {
	ctx := context.Background()
	window := ObjectID{BusName: ":1.30", Path: "/win/1"}
	target := ObjectID{BusName: ":1.30", Path: "/win/1/btn"}

	extents := map[string]Rectangle{
		window.Path: {X: 50, Y: 100, Width: 500, Height: 400},
		target.Path: {X: 100, Y: 150, Width: 100, Height: 50},
	}
	client := NewGoGeometryClient(&fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			if call.Method != ATSPIComponentGetExtents {
				return nil, ErrDBusUnsupported
			}
			r := extents[string(call.Path)]
			return []any{[]any{r.X, r.Y, r.Width, r.Height}}, nil
		},
	})

	t.Run("2x HiDPI scaled match", func(t *testing.T) {
		fg := xorg.Foreground{
			Known:  true,
			Window: 0x1234,
			PID:    4242,
			X:      100,
			Y:      200,
			Width:  1000,
			Height: 800,
		}
		got, err := client.ResolveOCRGeometry(ctx, target, window, fg)
		if err != nil {
			t.Fatalf("ResolveOCRGeometry(2x) error = %v", err)
		}
		wantScreen := image.Rect(200, 300, 400, 400)
		if got.ScreenBounds != wantScreen {
			t.Fatalf("ScreenBounds = %v, want %v", got.ScreenBounds, wantScreen)
		}
		if got.Object != target || got.ProviderBounds != extents[target.Path] || got.WindowBounds != extents[window.Path] {
			t.Fatalf("unexpected OCRGeometry metadata: %+v", got)
		}
	})

	t.Run("mismatched X11 window rejected", func(t *testing.T) {
		fg := xorg.Foreground{
			Known:  true,
			Window: 0x1234,
			PID:    4242,
			X:      700,
			Y:      700,
			Width:  640,
			Height: 480,
		}
		_, err := client.ResolveOCRGeometry(ctx, target, window, fg)
		if !errors.Is(err, ErrOCRGeometry) {
			t.Fatalf("ResolveOCRGeometry(mismatch) error = %v, want ErrOCRGeometry", err)
		}
	})

	t.Run("unknown foreground rejected", func(t *testing.T) {
		_, err := client.ResolveOCRGeometry(ctx, target, window, xorg.Foreground{})
		if !errors.Is(err, ErrOCRGeometry) {
			t.Fatalf("ResolveOCRGeometry(unknown) error = %v, want ErrOCRGeometry", err)
		}
	})
}

func TestGoWindowSwitcherSkipsBrokenApps(t *testing.T) {
	ctx := context.Background()
	desktop := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	goodApp := ObjectID{BusName: ":1.100", Path: ATSPIRootPath}
	hungApp := ObjectID{BusName: ":1.101", Path: ATSPIRootPath}
	goneApp := ObjectID{BusName: ":1.102", Path: ATSPIRootPath}
	frame := ObjectID{BusName: ":1.100", Path: "/win/frame"}
	dialog := ObjectID{BusName: ":1.100", Path: "/win/dialog"}
	panel := ObjectID{BusName: ":1.100", Path: "/win/panel"}
	defunctWin := ObjectID{BusName: ":1.100", Path: "/win/defunct"}

	caller := &fakeGeometryCaller{
		handler: func(callCtx context.Context, call DBusCall) ([]any, error) {
			switch call.BusName {
			case ATSPIRegistryBusName:
				if call.Method == ATSPIAccessibleGetChildren {
					return []any{[]any{
						objRefTuple(hungApp.BusName, hungApp.Path),
						objRefTuple(goneApp.BusName, goneApp.Path),
						objRefTuple(goodApp.BusName, goodApp.Path),
					}}, nil
				}
			case hungApp.BusName:
				<-callCtx.Done()
				return nil, callCtx.Err()
			case goneApp.BusName:
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner", Body: []any{"gone"}}
			case goodApp.BusName:
				switch call.Method {
				case ATSPIAccessibleGetChildren:
					return []any{[]any{
						objRefTuple(frame.BusName, frame.Path),
						objRefTuple(panel.BusName, panel.Path),
						objRefTuple(defunctWin.BusName, defunctWin.Path),
						objRefTuple(dialog.BusName, dialog.Path),
					}}, nil
				case ATSPIAccessibleGetRole:
					switch string(call.Path) {
					case frame.Path:
						return []any{ATSPIRoleFrame}, nil
					case dialog.Path:
						return []any{ATSPIRoleDialog}, nil
					case defunctWin.Path:
						return []any{ATSPIRoleWindow}, nil
					default:
						return []any{ATSPIRolePanel}, nil
					}
				case ATSPIAccessibleGetState:
					switch string(call.Path) {
					case frame.Path:
						return []any{encodeTestStateWords(ATSPIStateActive, ATSPIStateShowing, ATSPIStateVisible)}, nil
					case dialog.Path:
						return []any{encodeTestStateWords(ATSPIStateShowing, ATSPIStateIconified)}, nil
					case defunctWin.Path:
						return []any{encodeTestStateWords(ATSPIStateDefunct)}, nil
					}
				case dbusPropertiesGetMethod:
					switch string(call.Path) {
					case frame.Path:
						return []any{dbus.MakeVariant("Editor")}, nil
					case dialog.Path:
						return []any{dbus.MakeVariant("Find")}, nil
					}
				case ATSPIComponentGetExtents:
					if string(call.Path) == frame.Path {
						return []any{[]any{int32(0), int32(0), int32(800), int32(600)}}, nil
					}
					return nil, ErrDBusUnsupported
				}
			}
			return nil, ErrDBusUnsupported
		},
	}

	switcher := &GoWindowSwitcher{
		Caller:      caller,
		CallTimeout: 30 * time.Millisecond,
	}
	windows, err := switcher.ListTopLevelWindows(ctx, desktop, 10, 10)
	if err != nil {
		t.Fatalf("ListTopLevelWindows error = %v", err)
	}
	if len(windows) != 2 {
		t.Fatalf("got %d windows, want 2: %+v", len(windows), windows)
	}
	if windows[0].ID != frame || windows[0].Name != "Editor" || !windows[0].Active || !windows[0].Showing || !windows[0].Visible {
		t.Fatalf("unexpected frame entry: %+v", windows[0])
	}
	if windows[0].Bounds != (Rectangle{X: 0, Y: 0, Width: 800, Height: 600}) {
		t.Fatalf("unexpected frame bounds: %+v", windows[0].Bounds)
	}
	if windows[1].ID != dialog || windows[1].Name != "Find" || !windows[1].Iconified {
		t.Fatalf("unexpected dialog entry: %+v", windows[1])
	}
}

func TestGoWindowSwitcherCorrelateForegroundWindow(t *testing.T) {
	exactWin := GoWindowEntry{
		ID:      ObjectID{BusName: ":1.1", Path: "/win/exact"},
		Bounds:  Rectangle{X: 100, Y: 100, Width: 800, Height: 600},
		Active:  true,
		Showing: true,
	}
	scaledWin := GoWindowEntry{
		ID:      ObjectID{BusName: ":1.2", Path: "/win/scaled"},
		Bounds:  Rectangle{X: 50, Y: 50, Width: 400, Height: 300},
		Active:  true,
		Showing: true,
	}
	iconifiedExact := GoWindowEntry{
		ID:        ObjectID{BusName: ":1.3", Path: "/win/iconified"},
		Bounds:    Rectangle{X: 100, Y: 100, Width: 800, Height: 600},
		Iconified: true,
	}
	otherWin := GoWindowEntry{
		ID:      ObjectID{BusName: ":1.4", Path: "/win/other"},
		Bounds:  Rectangle{X: 0, Y: 0, Width: 300, Height: 200},
		Active:  true,
		Showing: true,
	}

	native := Rectangle{X: 100, Y: 100, Width: 800, Height: 600}

	// Scaled match succeeds when only scaled candidate matches.
	got, ok := CorrelateForegroundWindow([]GoWindowEntry{otherWin, iconifiedExact, scaledWin}, native)
	if !ok || got.ID != scaledWin.ID {
		t.Fatalf("CorrelateForegroundWindow(scaled) = (%+v, %v), want %+v", got, ok, scaledWin.ID)
	}

	// Exact match takes precedence over scaled match.
	got, ok = CorrelateForegroundWindow([]GoWindowEntry{scaledWin, iconifiedExact, exactWin}, native)
	if !ok || got.ID != exactWin.ID {
		t.Fatalf("CorrelateForegroundWindow(exact precedence) = (%+v, %v), want %+v", got, ok, exactWin.ID)
	}

	// No match returns false.
	if _, ok := CorrelateForegroundWindow([]GoWindowEntry{otherWin, iconifiedExact}, native); ok {
		t.Fatalf("CorrelateForegroundWindow(no match) = true, want false")
	}
}

func TestGoGeometryRegistryP2PRouting(t *testing.T) {
	ctx := context.Background()
	bus := ":1.210"
	p2pAddr := "unix:path=/tmp/fake-geom-p2p"
	window := ObjectID{BusName: bus, Path: "/win/1"}
	target := ObjectID{BusName: bus, Path: "/win/1/btn"}

	shared := &fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			if call.BusName == bus && call.Method == ATSPIApplicationBusAddress {
				return []any{p2pAddr}, nil
			}
			t.Errorf("unexpected call on shared bus: %+v", call)
			return nil, ErrDBusUnsupported
		},
	}

	p2p := &fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIComponentGetExtents:
				if string(call.Path) == window.Path {
					return []any{[]any{int32(10), int32(20), int32(400), int32(300)}}, nil
				}
				return []any{[]any{int32(30), int32(40), int32(100), int32(50)}}, nil
			case ATSPIComponentGetAtPoint:
				if string(call.Path) == window.Path {
					return []any{objRefTuple(target.BusName, target.Path)}, nil
				}
				return []any{objRefTuple(bus, ATSPINullPath)}, nil
			default:
				return nil, ErrDBusUnsupported
			}
		},
	}

	reg := NewProviderRegistry(shared)
	var dialedAddr string
	reg.dialProvider = func(_ context.Context, address string) (DBusCaller, func() error, error) {
		dialedAddr = address
		return p2p, func() error { return nil }, nil
	}

	// Verify Registry constructor works with Caller == nil.
	client := NewGoGeometryClientWithRegistry(reg)

	rect, err := client.GetExtents(ctx, target, ATSPICoordScreen)
	if err != nil {
		t.Fatalf("GetExtents via P2P registry error = %v", err)
	}
	if rect != (Rectangle{X: 30, Y: 40, Width: 100, Height: 50}) {
		t.Fatalf("GetExtents via P2P registry = %+v", rect)
	}

	hit, err := client.HitTestDeepest(ctx, window, 50, 50, ATSPICoordScreen, 8)
	if err != nil || hit != target {
		t.Fatalf("HitTestDeepest via P2P registry = (%+v, %v), want (%+v, nil)", hit, err, target)
	}

	fg := xorg.Foreground{Known: true, Window: 0x5555, PID: 100, X: 10, Y: 20, Width: 400, Height: 300}
	ocr, err := client.ResolveOCRGeometry(ctx, target, window, fg)
	if err != nil {
		t.Fatalf("ResolveOCRGeometry via P2P registry error = %v", err)
	}
	if ocr.ScreenBounds != image.Rect(30, 40, 130, 90) {
		t.Fatalf("ResolveOCRGeometry ScreenBounds = %v, want (30,40)-(130,90)", ocr.ScreenBounds)
	}

	if dialedAddr != p2pAddr {
		t.Fatalf("dialed address = %q, want %q", dialedAddr, p2pAddr)
	}
	if shared.callCount() != 1 {
		t.Fatalf("shared bus call count = %d, want 1 (GetApplicationBusAddress only)", shared.callCount())
	}
	if p2p.callCount() == 0 {
		t.Fatal("expected P2P caller to handle geometry calls")
	}

	// Verify Registry takes precedence even when Caller is also populated.
	fallback := &fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			t.Errorf("unexpected call on direct Caller when Registry is set: %+v", call)
			return nil, ErrDBusUnsupported
		},
	}
	bothClient := &GoGeometryClient{Registry: reg, Caller: fallback, CallTimeout: DefaultDBusCallTimeout}
	if _, err := bothClient.GetExtents(ctx, window, ATSPICoordScreen); err != nil {
		t.Fatalf("GetExtents with both Registry and Caller error = %v", err)
	}
	if fallback.callCount() != 0 {
		t.Fatalf("fallback caller count = %d, want 0", fallback.callCount())
	}

	// Verify hung provider cooldown skips provider calls immediately.
	p2pBefore := p2p.callCount()
	reg.MarkProviderHung(bus, time.Time{})
	_, err = client.GetExtents(ctx, target, ATSPICoordScreen)
	if !errors.Is(err, ErrProviderHung) {
		t.Fatalf("GetExtents on hung provider error = %v, want ErrProviderHung", err)
	}
	if p2p.callCount() != p2pBefore {
		t.Fatalf("expected 0 new P2P calls while provider is hung, got %d", p2p.callCount()-p2pBefore)
	}
}

func TestGoWindowSwitcherRegistryP2PRoutingAndHungSkip(t *testing.T) {
	ctx := context.Background()
	desktop := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	p2pApp := ObjectID{BusName: ":1.300", Path: ATSPIRootPath}
	hungApp := ObjectID{BusName: ":1.301", Path: ATSPIRootPath}
	midHungApp := ObjectID{BusName: ":1.302", Path: ATSPIRootPath}
	frame := ObjectID{BusName: p2pApp.BusName, Path: "/win/p2p_frame"}
	midWin1 := ObjectID{BusName: midHungApp.BusName, Path: "/win/mid_1"}
	midWin2 := ObjectID{BusName: midHungApp.BusName, Path: "/win/mid_2"}
	p2pAddr := "unix:path=/tmp/fake-switcher-p2p"

	var midRoleCalls int
	var mu sync.Mutex
	shared := &fakeGeometryCaller{
		handler: func(callCtx context.Context, call DBusCall) ([]any, error) {
			switch call.BusName {
			case ATSPIRegistryBusName:
				if call.Method == ATSPIApplicationBusAddress {
					t.Errorf("desktop registry must not be probed for P2P bus address: %+v", call)
					return nil, ErrDBusUnsupported
				}
				if call.Method == ATSPIAccessibleGetChildren {
					return []any{[]any{
						objRefTuple(hungApp.BusName, hungApp.Path),
						objRefTuple(midHungApp.BusName, midHungApp.Path),
						objRefTuple(p2pApp.BusName, p2pApp.Path),
					}}, nil
				}
			case hungApp.BusName:
				t.Errorf("pre-marked hung app must be skipped without calling it: %+v", call)
				return nil, ErrDBusUnsupported
			case p2pApp.BusName:
				if call.Method == ATSPIApplicationBusAddress {
					return []any{p2pAddr}, nil
				}
				t.Errorf("unexpected shared-bus call to P2P app: %+v", call)
				return nil, ErrDBusUnsupported
			case midHungApp.BusName:
				switch call.Method {
				case ATSPIApplicationBusAddress:
					return []any{""}, nil
				case ATSPIAccessibleGetChildren:
					return []any{[]any{
						objRefTuple(midWin1.BusName, midWin1.Path),
						objRefTuple(midWin2.BusName, midWin2.Path),
					}}, nil
				case ATSPIAccessibleGetRole:
					mu.Lock()
					midRoleCalls++
					mu.Unlock()
					<-callCtx.Done()
					return nil, callCtx.Err()
				}
			}
			return nil, ErrDBusUnsupported
		},
	}

	p2p := &fakeGeometryCaller{
		handler: func(_ context.Context, call DBusCall) ([]any, error) {
			switch call.Method {
			case ATSPIAccessibleGetChildren:
				return []any{[]any{objRefTuple(frame.BusName, frame.Path)}}, nil
			case ATSPIAccessibleGetRole:
				return []any{ATSPIRoleFrame}, nil
			case ATSPIAccessibleGetState:
				return []any{encodeTestStateWords(ATSPIStateActive, ATSPIStateShowing, ATSPIStateVisible)}, nil
			case dbusPropertiesGetMethod:
				return []any{dbus.MakeVariant("P2P Window")}, nil
			case ATSPIComponentGetExtents:
				return []any{[]any{int32(5), int32(10), int32(640), int32(480)}}, nil
			default:
				return nil, ErrDBusUnsupported
			}
		},
	}

	reg := NewProviderRegistry(shared)
	reg.dialProvider = func(_ context.Context, address string) (DBusCaller, func() error, error) {
		if address != p2pAddr {
			return nil, nil, errors.New("unexpected P2P address")
		}
		return p2p, func() error { return nil }, nil
	}
	reg.MarkProviderHung(hungApp.BusName, time.Time{})

	switcher := NewGoWindowSwitcherWithRegistry(reg)
	switcher.CallTimeout = 30 * time.Millisecond

	windows, err := switcher.ListTopLevelWindows(ctx, desktop, 10, 10)
	if err != nil {
		t.Fatalf("ListTopLevelWindows via registry error = %v", err)
	}
	if len(windows) != 1 {
		t.Fatalf("got %d windows, want 1: %+v", len(windows), windows)
	}
	if windows[0].ID != frame || windows[0].Name != "P2P Window" {
		t.Fatalf("unexpected window entry: %+v", windows[0])
	}
	if windows[0].Bounds != (Rectangle{X: 5, Y: 10, Width: 640, Height: 480}) {
		t.Fatalf("unexpected window bounds: %+v", windows[0].Bounds)
	}
	if p2p.callCount() != 5 {
		t.Fatalf("expected 5 P2P calls (GetChildren, GetRole, GetState, Name, GetExtents), got %d", p2p.callCount())
	}
	mu.Lock()
	gotMidRoleCalls := midRoleCalls
	mu.Unlock()
	if gotMidRoleCalls != 1 {
		t.Fatalf("expected mid-scan hung app to break after 1 GetRole timeout, got %d calls", gotMidRoleCalls)
	}
	if !reg.IsProviderHung(midHungApp.BusName, time.Time{}) {
		t.Fatal("expected mid-scan timed-out app to be marked hung in registry")
	}
}
