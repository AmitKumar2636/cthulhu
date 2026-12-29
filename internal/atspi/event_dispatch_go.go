// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

// GoEventDispatcherConfig configures a GoEventDispatcher.
type GoEventDispatcherConfig struct {
	// Now returns the timestamp assigned to Event.Captured. Defaults to time.Now.
	Now func() time.Time

	// Filter optionally drops events before deferred selection handling or
	// queueing. Returning false drops the event. Always called with no lock held.
	Filter func(Event) bool

	// Classify optionally evaluates events with full mismatch diagnostics
	// before deferred selection handling or queueing. When set, it takes
	// precedence over Filter. Always called with no lock held.
	Classify func(Event) GoEventFilterDecision

	// Foreground optionally returns the current foreground state to stamp onto
	// decoded events whose Foreground.Epoch is zero. Always called with no lock
	// held.
	Foreground func() ForegroundState

	// Invalidate optionally runs before enriching, filtering, and queueing
	// (for example to wire AccessibleTree.ApplyMirrorEvent). Always called with
	// no lock held.
	Invalidate func(raw ATSPIEvent) []Repair

	// Enrich optionally populates event metadata (such as Event.Source Role,
	// Name, and states) after DecodeGoEvent and Invalidate and before Filter,
	// pending-selection handling, and queueing. Always called with no lock held.
	Enrich func(raw ATSPIEvent, ev *Event)

	// OnSecureReset is optionally called after AdvanceSecureEpoch increments the
	// epoch and clears pending state. Always called with no lock held.
	OnSecureReset func(newEpoch uint64)

	// IsSecure optionally reports whether secure input (such as screen lock)
	// is currently active. When it returns true, events are dropped before
	// decoding, enrichment, filtering, or queueing.
	IsSecure func() bool
}

type pendingSelectionEvent struct {
	event Event
	epoch uint64
}

// GoEventDispatcher decodes, invalidates, filters, coalesces deferred
// selections, epoch-guards, and queues AT-SPI events without blocking the
// signal reader or holding locks while invoking callbacks.
type GoEventDispatcher struct {
	events      chan Event
	overflow    atomic.Uint64
	secureEpoch atomic.Uint64

	mu            sync.Mutex
	now           func() time.Time
	filter        func(Event) bool
	classify      func(Event) GoEventFilterDecision
	foreground    func() ForegroundState
	invalidate    func(raw ATSPIEvent) []Repair
	enrich        func(raw ATSPIEvent, ev *Event)
	onSecureReset func(newEpoch uint64)
	isSecure      func() bool
	pending       *pendingSelectionEvent
}

// NewGoEventDispatcher constructs a dispatcher with a public event channel of
// capacity eventQueueCapacity (64).
func NewGoEventDispatcher(cfg GoEventDispatcherConfig) *GoEventDispatcher {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &GoEventDispatcher{
		events:        make(chan Event, eventQueueCapacity),
		now:           now,
		filter:        cfg.Filter,
		classify:      cfg.Classify,
		foreground:    cfg.Foreground,
		invalidate:    cfg.Invalidate,
		enrich:        cfg.Enrich,
		onSecureReset: cfg.OnSecureReset,
		isSecure:      cfg.IsSecure,
	}
}

// Events returns the public read-only event channel (capacity 64).
func (d *GoEventDispatcher) Events() <-chan Event {
	return d.events
}

// Overflow returns the number of events dropped because the queue was full.
func (d *GoEventDispatcher) Overflow() uint64 {
	return d.overflow.Load()
}

// SecureEpoch returns the current secure-input epoch.
func (d *GoEventDispatcher) SecureEpoch() uint64 {
	return d.secureEpoch.Load()
}

// AdvanceSecureEpoch increments the secure epoch, clears any pending deferred
// selection, drains queued pre-epoch events, and invokes OnSecureReset outside
// the lock.
func (d *GoEventDispatcher) AdvanceSecureEpoch() uint64 {
	d.mu.Lock()
	newEpoch := d.secureEpoch.Add(1)
	d.pending = nil
	onReset := d.onSecureReset
	drainEvents(d.events)
	d.mu.Unlock()

	if onReset != nil {
		onReset(newEpoch)
	}
	return newEpoch
}

// SetFilter replaces the optional event filter callback.
func (d *GoEventDispatcher) SetFilter(filter func(Event) bool) {
	d.mu.Lock()
	d.filter = filter
	d.mu.Unlock()
}

// SetClassify replaces the optional event classifier callback.
func (d *GoEventDispatcher) SetClassify(classify func(Event) GoEventFilterDecision) {
	d.mu.Lock()
	d.classify = classify
	d.mu.Unlock()
}

// SetForeground replaces the optional foreground state provider callback.
func (d *GoEventDispatcher) SetForeground(foreground func() ForegroundState) {
	d.mu.Lock()
	d.foreground = foreground
	d.mu.Unlock()
}

// SetInvalidate replaces the optional invalidation callback.
func (d *GoEventDispatcher) SetInvalidate(invalidate func(raw ATSPIEvent) []Repair) {
	d.mu.Lock()
	d.invalidate = invalidate
	d.mu.Unlock()
}

// SetEnrich replaces the optional event enrichment callback.
func (d *GoEventDispatcher) SetEnrich(enrich func(raw ATSPIEvent, ev *Event)) {
	d.mu.Lock()
	d.enrich = enrich
	d.mu.Unlock()
}

// SetOnSecureReset replaces the optional secure-reset callback.
func (d *GoEventDispatcher) SetOnSecureReset(fn func(newEpoch uint64)) {
	d.mu.Lock()
	d.onSecureReset = fn
	d.mu.Unlock()
}

// SetNow replaces the clock function used for Event.Captured. Nil resets to
// time.Now.
func (d *GoEventDispatcher) SetNow(now func() time.Time) {
	if now == nil {
		now = time.Now
	}
	d.mu.Lock()
	d.now = now
	d.mu.Unlock()
}

// HasPendingSelection reports whether a deferred selection event is waiting to
// be flushed.
func (d *GoEventDispatcher) HasPendingSelection() bool {
	d.mu.Lock()
	has := d.pending != nil
	d.mu.Unlock()
	return has
}

// FlushPendingSelection enqueues the pending deferred selection event if one
// exists and matches the current secure epoch. It never blocks.
func (d *GoEventDispatcher) FlushPendingSelection() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	pending := d.pending
	d.pending = nil
	if pending == nil || d.isSecureLocked() || pending.epoch != d.secureEpoch.Load() {
		return false
	}
	return d.enqueueLocked(pending.event)
}

func (d *GoEventDispatcher) isSecureLocked() bool {
	return d.isSecure != nil && d.isSecure()
}

func (d *GoEventDispatcher) isSecureActive() bool {
	d.mu.Lock()
	fn := d.isSecure
	d.mu.Unlock()
	return fn != nil && fn()
}

// Dispatch decodes raw, applies Invalidate and Enrich before filtering or
// queueing, drops stale epochs and filtered events, enforces single-slot
// deferred selection ordering, and performs non-blocking delivery to Events().
// No locks are held while invoking Now, Invalidate, Enrich, or Filter.
func (d *GoEventDispatcher) Dispatch(raw ATSPIEvent, epoch uint64) (enqueued bool, repairs []Repair, err error) {
	return d.dispatchDecoded(raw, epoch, true)
}

func (d *GoEventDispatcher) dispatchDecoded(raw ATSPIEvent, epoch uint64, runInvalidate bool) (enqueued bool, repairs []Repair, err error) {
	if epoch != d.secureEpoch.Load() || d.isSecureActive() {
		return false, nil, nil
	}

	d.mu.Lock()
	now := d.now
	filter := d.filter
	classify := d.classify
	foreground := d.foreground
	invalidate := d.invalidate
	enrich := d.enrich
	d.mu.Unlock()

	captured := now()
	event, err := DecodeGoEvent(raw, captured)
	if err != nil {
		return false, nil, err
	}
	if foreground != nil && event.Foreground.Epoch == 0 {
		event.Foreground = foreground()
	}

	if runInvalidate && invalidate != nil {
		repairs = invalidate(raw)
	}
	if epoch != d.secureEpoch.Load() || d.isSecureActive() {
		return false, repairs, nil
	}
	if isNonSemanticPropertyChangeEvent(event.Type) {
		return false, repairs, nil
	}
	if enrich != nil {
		enrich(raw, &event)
	}
	if epoch != d.secureEpoch.Load() || d.isSecureActive() {
		return false, repairs, nil
	}
	applyGoFirefoxAutocomplete(&event.Source)
	if classify != nil {
		decision := classify(event)
		if decision.Mismatch {
			event.ForegroundMismatch = true
			if event.Type == WindowActivatedEvent && decision.Check != (ForegroundCheck{}) {
				event.ForegroundCheck = decision.Check
			}
		}
		if !decision.Allow {
			return false, repairs, nil
		}
	} else if filter != nil && !filter(event) {
		return false, repairs, nil
	}

	d.mu.Lock()
	defer d.mu.Unlock()
	currentEpoch := d.secureEpoch.Load()
	if epoch != currentEpoch || d.isSecureLocked() {
		return false, repairs, nil
	}

	if event.Type == SelectionChangedEvent {
		if d.pending != nil && d.pending.epoch == currentEpoch && d.pending.event.Source.ID() != event.Source.ID() {
			d.enqueueLocked(d.pending.event)
		}
		d.pending = &pendingSelectionEvent{event: event, epoch: epoch}
		return false, repairs, nil
	}

	if d.pending != nil {
		pending := d.pending
		d.pending = nil
		if pending.epoch == currentEpoch {
			d.enqueueLocked(pending.event)
		}
	}
	return d.enqueueLocked(event), repairs, nil
}

// DispatchSignal decodes a godbus AT-SPI event signal and dispatches it.
func (d *GoEventDispatcher) DispatchSignal(signal *dbus.Signal, epoch uint64) (enqueued bool, repairs []Repair, err error) {
	if epoch != d.secureEpoch.Load() || d.isSecureActive() {
		return false, nil, nil
	}
	raw, err := DecodeEventSignal(signal)
	if err != nil {
		return false, nil, err
	}
	return d.Dispatch(raw, epoch)
}

func (d *GoEventDispatcher) enqueueLocked(event Event) bool {
	select {
	case d.events <- event:
		return true
	default:
		d.overflow.Add(1)
		return false
	}
}

func drainEvents(events chan Event) {
	for {
		select {
		case <-events:
		default:
			return
		}
	}
}
