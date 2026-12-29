// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"testing"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

func TestGoEventDispatcherStampsForegroundWhenZero(t *testing.T) {
	fg := ForegroundState{
		Client: xorg.Foreground{Known: true, Window: 4242, PID: 1234},
		Epoch:  7,
	}

	var d *GoEventDispatcher
	var fgCalls int
	var filterSawForeground ForegroundState

	d = NewGoEventDispatcher(GoEventDispatcherConfig{
		Foreground: func() ForegroundState {
			fgCalls++
			// Re-entering dispatcher methods proves no lock is held.
			_ = d.SecureEpoch()
			_ = d.HasPendingSelection()
			return fg
		},
		Enrich: func(raw ATSPIEvent, ev *Event) {
			if ev.Foreground != fg {
				t.Errorf("Enrich saw Foreground=%+v, want %+v", ev.Foreground, fg)
			}
		},
		Filter: func(ev Event) bool {
			filterSawForeground = ev.Foreground
			return true
		},
	})

	raw := ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.10", Path: "/obj/1"},
	}
	enqueued, _, err := d.Dispatch(raw, d.SecureEpoch())
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if !enqueued {
		t.Fatal("expected event to be enqueued")
	}
	if fgCalls != 1 {
		t.Fatalf("Foreground callback called %d times, want 1", fgCalls)
	}
	if filterSawForeground != fg {
		t.Fatalf("Filter saw Foreground=%+v, want %+v", filterSawForeground, fg)
	}
	ev := <-d.Events()
	if ev.Foreground != fg {
		t.Fatalf("queued Foreground=%+v, want %+v", ev.Foreground, fg)
	}
}

func TestGoEventDispatcherPreservesNonZeroForeground(t *testing.T) {
	callerFG := ForegroundState{
		Client: xorg.Foreground{Known: true, Window: 1111, PID: 2222},
		Epoch:  3,
	}
	dispatcherFG := ForegroundState{
		Client: xorg.Foreground{Known: true, Window: 9999, PID: 8888},
		Epoch:  9,
	}

	var fgCalls int
	d := NewGoEventDispatcher(GoEventDispatcherConfig{
		Foreground: func() ForegroundState {
			fgCalls++
			return dispatcherFG
		},
		Enrich: func(raw ATSPIEvent, ev *Event) {
			// Verify non-zero foreground stamped prior to Enrich is preserved
			// when DecodeGoEvent leaves Epoch zero? Simulate caller already
			// stamping via an earlier Foreground call returning callerFG.
			if ev.Foreground.Epoch == 0 {
				ev.Foreground = callerFG
			}
		},
	})

	// Case 1: Dispatcher stamps dispatcherFG once (Epoch was 0 after decode).
	raw := ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.10", Path: "/obj/1"},
	}
	if _, _, err := d.Dispatch(raw, d.SecureEpoch()); err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	ev := <-d.Events()
	if ev.Foreground != dispatcherFG {
		t.Fatalf("got Foreground=%+v, want %+v", ev.Foreground, dispatcherFG)
	}
	if fgCalls != 1 {
		t.Fatalf("Foreground calls=%d, want 1", fgCalls)
	}

	// Case 2: Swap Foreground to return callerFG, then verify SetForeground works
	// and preserves the returned value.
	d.SetForeground(func() ForegroundState {
		return callerFG
	})
	if _, _, err := d.Dispatch(raw, d.SecureEpoch()); err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	ev = <-d.Events()
	if ev.Foreground != callerFG {
		t.Fatalf("got Foreground=%+v, want %+v", ev.Foreground, callerFG)
	}
}

func TestGoEventDispatcherClassifySetsMismatchAndCheck(t *testing.T) {
	check := ForegroundCheck{
		Reason:        "background window",
		AccessiblePID: 5555,
		Showing:       true,
	}
	var seenMismatch bool
	var seenCheck ForegroundCheck

	d := NewGoEventDispatcher(GoEventDispatcherConfig{
		Classify: func(ev Event) GoEventFilterDecision {
			return GoEventFilterDecision{
				Allow:    false,
				Reason:   "background window",
				Mismatch: true,
				Check:    check,
			}
		},
		Enrich: func(raw ATSPIEvent, ev *Event) {
			seenMismatch = ev.ForegroundMismatch
			seenCheck = ev.ForegroundCheck
		},
	})

	// Rejected event is dropped.
	raw := ATSPIEvent{
		Type:   WindowActivatedEvent,
		Source: ATSPIObjectReference{BusName: ":1.20", Path: "/win/bg"},
	}
	enqueued, _, err := d.Dispatch(raw, d.SecureEpoch())
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if enqueued {
		t.Fatal("disallowed event should be dropped")
	}
	if seenMismatch || seenCheck != (ForegroundCheck{}) {
		t.Fatalf("Enrich ran before Classify unexpectedly: mismatch=%v check=%+v", seenMismatch, seenCheck)
	}

	// When a classifier opts in to Allow=true with Mismatch=true, Dispatch
	// preserves ForegroundMismatch and sets ForegroundCheck for WindowActivatedEvent.
	d.SetClassify(func(ev Event) GoEventFilterDecision {
		return GoEventFilterDecision{
			Allow:    true,
			Reason:   "background window",
			Mismatch: true,
			Check:    check,
		}
	})
	enqueued, _, err = d.Dispatch(raw, d.SecureEpoch())
	if err != nil || !enqueued {
		t.Fatalf("Dispatch(allow+mismatch) = (%v, %v), want (true, nil)", enqueued, err)
	}
	activated := <-d.Events()
	if !activated.ForegroundMismatch {
		t.Fatal("expected ForegroundMismatch=true on window activation")
	}
	if activated.ForegroundCheck != check {
		t.Fatalf("ForegroundCheck = %+v, want %+v", activated.ForegroundCheck, check)
	}

	// Non-activation event gets ForegroundMismatch=true but empty ForegroundCheck.
	focusRaw := ATSPIEvent{
		Type:   FocusEvent,
		Source: ATSPIObjectReference{BusName: ":1.20", Path: "/obj/1"},
	}
	enqueued, _, err = d.Dispatch(focusRaw, d.SecureEpoch())
	if err != nil || !enqueued {
		t.Fatalf("Dispatch(focus allow+mismatch) = (%v, %v), want (true, nil)", enqueued, err)
	}
	focused := <-d.Events()
	if !focused.ForegroundMismatch {
		t.Fatal("expected ForegroundMismatch=true on focus event")
	}
	if focused.ForegroundCheck != (ForegroundCheck{}) {
		t.Fatalf("non-activation ForegroundCheck = %+v, want empty", focused.ForegroundCheck)
	}
}
