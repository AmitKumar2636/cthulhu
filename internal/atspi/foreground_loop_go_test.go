// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

func newTestForegroundAdapter(monitor GoForegroundMonitorConfig) *GoAdapter {
	caller := &fakeOpsCaller{handler: func(ctx context.Context, call DBusCall) ([]any, error) {
		switch call.Method {
		case ATSPIRegistryRegisterEvent, ATSPIRegistryDeregisterEvent, DBusAddMatchMethod, DBusRemoveMatch:
			return nil, nil
		}
		return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
	}}
	return NewGoAdapter(GoAdapterConfig{
		Transport: GoBackendTransport{
			Shared: caller,
			DialProvider: func(ctx context.Context, address string) (DBusCaller, func() error, error) {
				return caller, nil, nil
			},
		},
		EventTypes:        []string{},
		CaptureTimeout:    250 * time.Millisecond,
		ForegroundMonitor: monitor,
	})
}

func waitForSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", label)
	}
}

func TestGoForegroundLoopSeedFromReadForeground(t *testing.T) {
	seed := xorg.Foreground{Known: true, Window: 101, PID: 1111, X: 10, Y: 20, Width: 800, Height: 600}
	var reads atomic.Int32
	adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{
		ReadForeground: func(ctx context.Context) ForegroundState {
			reads.Add(1)
			return ForegroundState{Client: seed}
		},
	})
	adapter.SetPreferencesProcess(777)

	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := adapter.Stop(ctx); err != nil {
			t.Fatalf("Stop failed: %v", err)
		}
	}()

	if got := adapter.Foreground(); got.Client != seed || got.Epoch != 1 {
		t.Fatalf("Foreground = %+v, want client %+v epoch 1", got, seed)
	}
	filterFG := adapter.Filter().Foreground()
	if filterFG.Foreground.Client != seed || filterFG.Foreground.Epoch != 1 || filterFG.PreferencesPID != 777 {
		t.Fatalf("Filter.Foreground = %+v, want client %+v epoch 1 prefs 777", filterFG, seed)
	}
	waitForSignal(t, adapter.ForegroundChanges(), "initial seed ForegroundChanges")

	// Seed-only mode (PollInterval == 0) must not spawn a foreground polling loop.
	if run := adapter.currentRun(); run == nil || run.fgDone != nil || run.titleDone != nil {
		t.Fatalf("unexpected background monitor goroutine in seed-only mode: run=%+v", run)
	}
	time.Sleep(40 * time.Millisecond)
	if got := reads.Load(); got != 1 {
		t.Fatalf("ReadForeground called %d times, want 1", got)
	}
}

func TestGoForegroundLoopWatchUpdatesAndFilterPropagation(t *testing.T) {
	fgCh := make(chan ForegroundState, 4)
	titleCh := make(chan ForegroundTitle, 4)
	defer close(fgCh)
	defer close(titleCh)

	adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{
		WatchForeground: func(ctx context.Context) (<-chan ForegroundState, error) {
			return fgCh, nil
		},
		WatchTitle: func(ctx context.Context) (<-chan ForegroundTitle, error) {
			return titleCh, nil
		},
	})
	adapter.SetPreferencesProcess(555)

	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = adapter.Stop(ctx)
	}()

	winA := xorg.Foreground{Known: true, Window: 200, PID: 20, X: 0, Y: 0, Width: 800, Height: 600}
	winAMoved := xorg.Foreground{Known: true, Window: 200, PID: 20, X: 40, Y: 60, Width: 900, Height: 700}
	winB := xorg.Foreground{Known: true, Window: 300, PID: 30, X: 0, Y: 0, Width: 1024, Height: 768}

	// Window A -> epoch 1.
	fgCh <- ForegroundState{Client: winA}
	waitForSignal(t, adapter.ForegroundChanges(), "winA change")
	waitForCondition(t, 2*time.Second, "filter winA sync", func() bool {
		return adapter.Filter().Foreground().Foreground.Client == winA
	})
	if fg := adapter.Foreground(); fg.Epoch != 1 {
		t.Fatalf("winA epoch = %d, want 1", fg.Epoch)
	}
	if ffg := adapter.Filter().Foreground(); ffg.Foreground.Epoch != 1 || ffg.PreferencesPID != 555 {
		t.Fatalf("filter winA = %+v, want epoch 1 prefs 555", ffg)
	}

	// Move window A -> same epoch 1, updated geometry on both adapter and filter.
	fgCh <- ForegroundState{Client: winAMoved}
	waitForSignal(t, adapter.ForegroundChanges(), "winAMoved change")
	waitForCondition(t, 2*time.Second, "filter winAMoved sync", func() bool {
		return adapter.Filter().Foreground().Foreground.Client == winAMoved
	})
	if fg := adapter.Foreground(); fg.Epoch != 1 {
		t.Fatalf("winAMoved epoch = %d, want 1", fg.Epoch)
	}

	// Switch to window B -> epoch 2 on both adapter and filter.
	fgCh <- ForegroundState{Client: winB}
	waitForSignal(t, adapter.ForegroundChanges(), "winB change")
	waitForCondition(t, 2*time.Second, "filter winB sync", func() bool {
		return adapter.Filter().Foreground().Foreground.Client == winB &&
			adapter.Filter().Foreground().Foreground.Epoch == 2
	})
	if fg := adapter.Foreground(); fg.Epoch != 2 {
		t.Fatalf("winB epoch = %d, want 2", fg.Epoch)
	}

	// Duplicate window B produces no extra notification.
	fgCh <- ForegroundState{Client: winB}
	time.Sleep(25 * time.Millisecond)
	select {
	case <-adapter.ForegroundChanges():
		t.Fatal("unexpected duplicate ForegroundChanges notification")
	default:
	}

	// Title updates bind to current foreground epoch.
	t1 := xorg.WindowTitle{Window: 300, Title: "Inbox"}
	t2 := xorg.WindowTitle{Window: 300, Title: "Compose"}
	titleCh <- ForegroundTitle{Title: t1}
	waitForSignal(t, adapter.TitleChanges(), "title 1")
	if got := adapter.ForegroundTitle(); got.Title != t1 || got.Epoch != 2 {
		t.Fatalf("ForegroundTitle = %+v, want (%+v, epoch 2)", got, t1)
	}
	titleCh <- ForegroundTitle{Title: t2}
	waitForSignal(t, adapter.TitleChanges(), "title 2")
	if got := adapter.ForegroundTitle(); got.Title != t2 || got.Epoch != 2 {
		t.Fatalf("ForegroundTitle = %+v, want (%+v, epoch 2)", got, t2)
	}

	// Duplicate title produces no extra notification.
	titleCh <- ForegroundTitle{Title: t2}
	time.Sleep(25 * time.Millisecond)
	select {
	case <-adapter.TitleChanges():
		t.Fatal("unexpected duplicate TitleChanges notification")
	default:
	}

	// Empty workspace propagates to filter and rejects background events.
	empty := xorg.Foreground{Known: true, Window: 0}
	fgCh <- ForegroundState{Client: empty}
	waitForSignal(t, adapter.ForegroundChanges(), "empty workspace")
	waitForCondition(t, 2*time.Second, "filter empty workspace", func() bool {
		ffg := adapter.Filter().Foreground().Foreground
		return ffg.Client == empty && ffg.Epoch == 3
	})
	bgEvent := Event{
		Type: FocusEvent,
		Source: Snapshot{
			BusName:            ":1.99",
			Path:               "/org/a11y/atspi/accessible/1",
			Role:               "push button",
			ApplicationName:    "other-app",
			ApplicationProcess: "other-app",
		},
	}
	if adapter.Filter().AllowEvent(bgEvent) {
		t.Fatal("expected background event rejected when foreground is empty workspace")
	}
}

func TestGoForegroundLoopClosedAndNoopChannelsExitCleanly(t *testing.T) {
	cases := []struct {
		name       string
		watchFG    func(context.Context) (<-chan ForegroundState, error)
		watchTitle func(context.Context) (<-chan ForegroundTitle, error)
	}{
		{
			name: "closed channels",
			watchFG: func(context.Context) (<-chan ForegroundState, error) {
				ch := make(chan ForegroundState)
				close(ch)
				return ch, nil
			},
			watchTitle: func(context.Context) (<-chan ForegroundTitle, error) {
				ch := make(chan ForegroundTitle)
				close(ch)
				return ch, nil
			},
		},
		{
			name: "nil channels",
			watchFG: func(context.Context) (<-chan ForegroundState, error) {
				return nil, nil
			},
			watchTitle: func(context.Context) (<-chan ForegroundTitle, error) {
				return nil, nil
			},
		},
		{
			name: "watch errors",
			watchFG: func(context.Context) (<-chan ForegroundState, error) {
				return nil, errors.New("x11 unavailable")
			},
			watchTitle: func(context.Context) (<-chan ForegroundTitle, error) {
				return nil, errors.New("title unavailable")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			baseline := runtime.NumGoroutine()
			adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{
				WatchForeground: tc.watchFG,
				WatchTitle:      tc.watchTitle,
			})
			adapter.SetCaptureLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err := adapter.Start(context.Background()); err != nil {
				t.Fatalf("Start failed: %v", err)
			}
			run := adapter.currentRun()
			waitForSignal(t, run.fgDone, "fgDone exit")
			waitForSignal(t, run.titleDone, "titleDone exit")

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := adapter.Stop(ctx); err != nil {
				t.Fatalf("Stop failed: %v", err)
			}
			waitForGoroutinesAtMost(t, baseline, 0)
		})
	}
}

func TestGoForegroundLoopStopShutsDownWithoutLeakAndResetSafe(t *testing.T) {
	baseline := runtime.NumGoroutine()

	fgCtxCancelled := make(chan struct{}, 2)
	titleCtxCancelled := make(chan struct{}, 2)
	fgCh := make(chan ForegroundState, 16)
	titleCh := make(chan ForegroundTitle, 16)

	adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{
		WatchForeground: func(ctx context.Context) (<-chan ForegroundState, error) {
			go func() {
				<-ctx.Done()
				fgCtxCancelled <- struct{}{}
			}()
			return fgCh, nil
		},
		WatchTitle: func(ctx context.Context) (<-chan ForegroundTitle, error) {
			go func() {
				<-ctx.Done()
				titleCtxCancelled <- struct{}{}
			}()
			return titleCh, nil
		},
	})

	for cycle := 0; cycle < 2; cycle++ {
		if err := adapter.Start(context.Background()); err != nil {
			t.Fatalf("cycle %d Start failed: %v", cycle, err)
		}

		// Concurrent updates + ResetSecureState must not race or deadlock.
		var stressWG sync.WaitGroup
		stressWG.Add(2)
		go func() {
			defer stressWG.Done()
			for i := 1; i <= 25; i++ {
				fgCh <- ForegroundState{Client: xorg.Foreground{Known: true, Window: uint64(cycle*100 + i), PID: i}}
				titleCh <- ForegroundTitle{Title: xorg.WindowTitle{Window: uint64(cycle*100 + i), Title: "doc"}}
			}
		}()
		go func() {
			defer stressWG.Done()
			for i := 0; i < 25; i++ {
				adapter.ResetSecureState()
			}
		}()
		stressWG.Wait()

		stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
		if err := adapter.Stop(stopCtx); err != nil {
			stopCancel()
			t.Fatalf("cycle %d Stop failed: %v", cycle, err)
		}
		stopCancel()

		waitForSignal(t, fgCtxCancelled, "WatchForeground context cancel")
		waitForSignal(t, titleCtxCancelled, "WatchTitle context cancel")
		waitForGoroutinesAtMost(t, baseline, 0)
	}
}

func TestGoForegroundLoopPollIntervalFallback(t *testing.T) {
	baseline := runtime.NumGoroutine()

	win1 := xorg.Foreground{Known: true, Window: 10, PID: 100}
	win2 := xorg.Foreground{Known: true, Window: 20, PID: 200}
	var current atomic.Pointer[xorg.Foreground]
	current.Store(&win1)
	var polls atomic.Int32

	adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{
		ReadForeground: func(ctx context.Context) ForegroundState {
			polls.Add(1)
			return ForegroundState{Client: *current.Load()}
		},
		PollInterval: 15 * time.Millisecond,
	})

	if err := adapter.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	if got := adapter.Foreground(); got.Client != win1 || got.Epoch != 1 {
		t.Fatalf("initial Foreground = %+v, want win1 epoch 1", got)
	}
	if got := adapter.Filter().Foreground().Foreground; got.Client != win1 || got.Epoch != 1 {
		t.Fatalf("initial Filter.Foreground = %+v, want win1 epoch 1", got)
	}

	current.Store(&win2)
	waitForCondition(t, 2*time.Second, "polled win2 on adapter and filter", func() bool {
		return adapter.Foreground().Client == win2 &&
			adapter.Foreground().Epoch == 2 &&
			adapter.Filter().Foreground().Foreground.Client == win2 &&
			adapter.Filter().Foreground().Foreground.Epoch == 2
	})

	stopCtx, stopCancel := context.WithTimeout(context.Background(), time.Second)
	defer stopCancel()
	if err := adapter.Stop(stopCtx); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	afterStop := polls.Load()
	time.Sleep(50 * time.Millisecond)
	if got := polls.Load(); got != afterStop {
		t.Fatalf("ReadForeground kept polling after Stop: before=%d after=%d", afterStop, got)
	}
	waitForGoroutinesAtMost(t, baseline, 0)
}

func TestGoForegroundLoopDefaultWaylandNoop(t *testing.T) {
	t.Run("wayland session", func(t *testing.T) {
		t.Setenv("XDG_SESSION_TYPE", "wayland")
		t.Setenv("WAYLAND_DISPLAY", "wayland-0")
		t.Setenv("DISPLAY", ":0")
		ch, err := defaultWatchForeground(context.Background())
		if err != nil || ch != nil {
			t.Fatalf("defaultWatchForeground on Wayland = (%v, %v), want (nil, nil)", ch, err)
		}
		adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{})
		if err := adapter.Start(context.Background()); err != nil {
			t.Fatalf("Start failed: %v", err)
		}
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			_ = adapter.Stop(ctx)
		}()
		if run := adapter.currentRun(); run == nil || run.fgDone != nil || run.titleDone != nil {
			t.Fatalf("expected no platform monitor goroutines on Wayland: run=%+v", run)
		}
	})

	t.Run("x11 without DISPLAY", func(t *testing.T) {
		t.Setenv("XDG_SESSION_TYPE", "x11")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("DISPLAY", "")
		ch, err := defaultWatchForeground(context.Background())
		if err != nil || ch != nil {
			t.Fatalf("defaultWatchForeground without DISPLAY = (%v, %v), want (nil, nil)", ch, err)
		}
	})
}

func TestGoForegroundLoopAtomicApplyForeground(t *testing.T) {
	adapter := newTestForegroundAdapter(GoForegroundMonitorConfig{})
	const workers = 6
	const iters = 100
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 1; i <= iters; i++ {
				adapter.applyForeground(xorg.Foreground{
					Known:  true,
					Window: uint64(id*1000 + i),
					PID:    id + 1,
				})
			}
		}(w)
	}
	wg.Wait()

	fg := adapter.Foreground()
	if fg.Epoch == 0 {
		t.Fatal("expected positive foreground epoch")
	}
	filterFG := adapter.Filter().Foreground()
	if filterFG.Foreground.Epoch == 0 || filterFG.Foreground.Epoch > fg.Epoch {
		t.Fatalf("filter foreground epoch %d out of range for adapter epoch %d", filterFG.Foreground.Epoch, fg.Epoch)
	}
}

func TestGoForegroundLoopZeroCgoImports(t *testing.T) {
	fset := token.NewFileSet()
	for _, path := range []string{"foreground_loop_go.go", "lifecycle_go.go"} {
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, imp := range file.Imports {
			if imp.Path.Value == `"C"` {
				t.Fatalf("%s must not import \"C\"", path)
			}
		}
	}
}
