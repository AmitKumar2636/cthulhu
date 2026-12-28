// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"os"
	"runtime"
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/session"
	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

const defaultGoForegroundPollInterval = 50 * time.Millisecond

// GoForegroundMonitorConfig configures pure-Go foreground window and title
// monitoring for GoAdapter. All hooks are optional.
type GoForegroundMonitorConfig struct {
	// WatchForeground streams foreground client updates until ctx is cancelled
	// or the returned channel closes. When both WatchForeground and
	// ReadForeground are nil, GoAdapter falls back to the xorg platform reader
	// on non-Wayland sessions with DISPLAY set, or a no-op otherwise.
	WatchForeground func(ctx context.Context) (<-chan ForegroundState, error)

	// ReadForeground optionally seeds the initial foreground snapshot before
	// entering the watch loop. When WatchForeground is nil and PollInterval > 0,
	// it is also polled at PollInterval.
	ReadForeground func(ctx context.Context) ForegroundState

	// WatchTitle optionally streams foreground window title updates until ctx
	// is cancelled or the returned channel closes. Nil is a safe no-op.
	WatchTitle func(ctx context.Context) (<-chan ForegroundTitle, error)

	// PollInterval optionally enables polling of ReadForeground when
	// WatchForeground is nil. Zero (the default) disables polling.
	PollInterval time.Duration
}

// defaultWatchForeground returns a platform foreground watch backed by xorg on
// non-Wayland sessions when DISPLAY is set, or (nil, nil) otherwise.
func defaultWatchForeground(ctx context.Context) (<-chan ForegroundState, error) {
	if !xorgForegroundAvailable() {
		return nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ch := make(chan ForegroundState, 1)
	go func() {
		defer close(ch)
		runXOrgForegroundReader(ctx, defaultGoForegroundPollInterval, func(client xorg.Foreground) {
			state := ForegroundState{Client: client}
			select {
			case ch <- state:
			default:
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- state:
				default:
				}
			}
		})
	}()
	return ch, nil
}

func xorgForegroundAvailable() bool {
	return !session.Wayland() && os.Getenv("DISPLAY") != ""
}

// runXOrgForegroundReader opens, reads, and closes xorg.ForegroundReader on a
// single OS thread until ctx is cancelled.
func runXOrgForegroundReader(ctx context.Context, interval time.Duration, emit func(xorg.Foreground)) {
	if ctx.Err() != nil {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	reader := xorg.OpenForegroundReader()
	if reader == nil {
		return
	}
	defer reader.Close()

	var last xorg.Foreground
	hasLast := false
	publish := func(client xorg.Foreground) {
		if hasLast && client == last {
			return
		}
		last = client
		hasLast = true
		emit(client)
	}

	publish(reader.Read())
	if interval <= 0 {
		interval = defaultGoForegroundPollInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			publish(reader.Read())
		}
	}
}

func (a *GoAdapter) seedForegroundMonitor(ctx context.Context) {
	readFn := a.cfg.ForegroundMonitor.ReadForeground
	if readFn == nil {
		return
	}
	state := readFn(ctx)
	if ctx.Err() != nil {
		return
	}
	a.applyForeground(state.Client)
}

func (a *GoAdapter) startForegroundMonitor(run *goAdapterRun) {
	cfg := a.cfg.ForegroundMonitor

	switch {
	case cfg.WatchForeground != nil:
		run.fgDone = make(chan struct{})
		run.wg.Add(1)
		go a.runForegroundWatch(run, cfg.WatchForeground)
	case cfg.ReadForeground != nil:
		if cfg.PollInterval > 0 {
			run.fgDone = make(chan struct{})
			run.wg.Add(1)
			go a.runForegroundPoll(run, cfg.ReadForeground, cfg.PollInterval)
		}
	case xorgForegroundAvailable():
		run.fgDone = make(chan struct{})
		run.wg.Add(1)
		go a.runForegroundXOrg(run)
	}

	if cfg.WatchTitle != nil {
		run.titleDone = make(chan struct{})
		run.wg.Add(1)
		go a.runTitleWatch(run, cfg.WatchTitle)
	}
}

func (a *GoAdapter) runForegroundWatch(run *goAdapterRun, watch func(context.Context) (<-chan ForegroundState, error)) {
	defer close(run.fgDone)
	defer run.wg.Done()

	ch, err := watch(run.ctx)
	if err != nil {
		if logger := a.CaptureLogger(); logger != nil {
			logger.Warn("foreground watch failed", "err", err)
		}
		return
	}
	if ch == nil {
		return
	}
	for {
		select {
		case <-run.ctx.Done():
			return
		case state, ok := <-ch:
			if !ok {
				return
			}
			a.applyForeground(state.Client)
		}
	}
}

func (a *GoAdapter) runForegroundPoll(run *goAdapterRun, read func(context.Context) ForegroundState, interval time.Duration) {
	defer close(run.fgDone)
	defer run.wg.Done()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-run.ctx.Done():
			return
		case <-ticker.C:
			if run.ctx.Err() != nil {
				return
			}
			state := read(run.ctx)
			if run.ctx.Err() != nil {
				return
			}
			a.applyForeground(state.Client)
		}
	}
}

func (a *GoAdapter) runForegroundXOrg(run *goAdapterRun) {
	defer close(run.fgDone)
	defer run.wg.Done()

	runXOrgForegroundReader(run.ctx, defaultGoForegroundPollInterval, a.applyForeground)
}

func (a *GoAdapter) runTitleWatch(run *goAdapterRun, watch func(context.Context) (<-chan ForegroundTitle, error)) {
	defer close(run.titleDone)
	defer run.wg.Done()

	ch, err := watch(run.ctx)
	if err != nil {
		if logger := a.CaptureLogger(); logger != nil {
			logger.Warn("window title watch failed", "err", err)
		}
		return
	}
	if ch == nil {
		return
	}
	for {
		select {
		case <-run.ctx.Done():
			return
		case title, ok := <-ch:
			if !ok {
				return
			}
			a.SetForegroundTitle(title.Title)
		}
	}
}

// applyForeground publishes client changes to both GoAdapter and its live
// GoEventFilter without holding internal locks across calls.
func (a *GoAdapter) applyForeground(client xorg.Foreground) {
	if a == nil {
		return
	}
	prev := a.Foreground()
	if client == prev.Client {
		return
	}
	a.SetForeground(client)
	fg := a.Foreground()
	if a.filter == nil {
		return
	}
	a.stateMu.Lock()
	window := a.foregroundWindow
	a.stateMu.Unlock()
	prefsPID := a.preferencesPID.Load()
	a.filter.SetForeground(GoForegroundState{
		Foreground:     fg,
		Window:         window,
		PreferencesPID: prefsPID,
	})
}
