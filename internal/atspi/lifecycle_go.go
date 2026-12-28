// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	// GoBackendVersionFallback is returned by ProtocolVersion when the AT-SPI
	// registry does not expose a protocol version property.
	GoBackendVersionFallback = "go-atspi/2.0"

	// DefaultGoSignalBuffer is the default capacity of the owner signal queue.
	DefaultGoSignalBuffer = 256

	defaultGoCaptureTimeout    = 800 * time.Millisecond
	defaultGoIdleFlushInterval = 50 * time.Millisecond
)

// ErrGoAdapterStopped is returned when a capture is rejected or interrupted
// because the GoAdapter is stopped or shutting down.
var ErrGoAdapterStopped = errors.New("pure-Go AT-SPI adapter is stopped")

// GoBackendTransport supplies the D-Bus transport primitives used by a
// GoAdapter session.
type GoBackendTransport struct {
	Shared       DBusCaller
	Signals      <-chan *dbus.Signal
	Close        func() error
	DialProvider providerDialFunc
	LookupEnv    func(string) (string, bool)
}

// GoAdapterConfig configures a pure-Go AT-SPI Backend implementation.
// Callbacks are optional hooks wired by higher layers (for example, event
// decoding/dispatch and filtering).
type GoAdapterConfig struct {
	Transport          GoBackendTransport
	Connect            func(ctx context.Context) (GoBackendTransport, error)
	EventTypes         []string
	SignalBuffer       int
	CaptureTimeout     time.Duration
	CachePrepareBudget time.Duration
	HandleSignal       func(signal *dbus.Signal)
	FlushIdle          func()
	OnReset            func()
	EventsChan         <-chan Event
	OverflowFunc       func() uint64
	ForegroundMonitor  GoForegroundMonitorConfig
}

type goCaptureKind uint8

const (
	goCaptureDesktop goCaptureKind = iota
	goCaptureReviewWindow
	goCaptureDocument
	goCaptureDocumentText
)

type goCaptureResult struct {
	tree *AccessibleTree
	err  error
}

type goCaptureRequest struct {
	ctx        context.Context
	kind       goCaptureKind
	root       ObjectID
	reviewBus  string
	resetEpoch uint64
	result     chan goCaptureResult
}

type goQueuedSignal struct {
	signal *dbus.Signal
	epoch  uint64
}

type goAdapterRun struct {
	ctx    context.Context
	cancel context.CancelFunc

	transport       GoBackendTransport
	registry        *ProviderRegistry
	registryClient  *RegistryClient
	snapshotFetcher *GoSnapshotFetcher
	nodeFetcher     *GoSnapshotNodeFetcher
	capturer        *GoTreeCapturer
	textClient      *GoTextClient
	documentOps     *GoDocumentOps
	actions         *GoActionClient
	selections      *GoSelectionClient
	values          *GoValueClient
	tables          *GoTableClient
	geometry        *GoGeometryClient
	windowSwitcher  *GoWindowSwitcher
	keyboard        *GoKeyboardClient
	transfer        *GoTransferReader
	focusedSnapshot *GoFocusedSnapshotReader
	docSlots        *GoDocumentSlots
	selectedTabs    *GoSelectedBrowserTabs
	refs            *GoReferenceTable

	signalQueue chan goQueuedSignal
	requests    chan goCaptureRequest
	wg          sync.WaitGroup
	readerDone  chan struct{}
	ownerDone   chan struct{}
	fgDone      chan struct{}
	titleDone   chan struct{}
}

// GoAdapter implements Backend using the pure-Go D-Bus provider, registry,
// cache, snapshot, event, and tree-capture layers with a single owner goroutine
// and a non-blocking signal-reader goroutine.
type GoAdapter struct {
	cfg        GoAdapterConfig
	filter     *GoEventFilter
	dispatcher *GoEventDispatcher

	opMu    sync.Mutex
	stateMu sync.Mutex

	activeRun        *goAdapterRun
	tree             *AccessibleTree
	documentTree     *AccessibleTree
	documentTextTree *AccessibleTree

	overflow          atomic.Uint64
	treeInvalidations atomic.Uint64
	resetEpoch        atomic.Uint64

	foreground        atomic.Pointer[ForegroundState]
	foregroundChanges chan struct{}
	foregroundTitle   atomic.Pointer[ForegroundTitle]
	titleChanges      chan struct{}
	preferencesPID    atomic.Int64

	secure       atomic.Bool
	secureMu     sync.Mutex
	secureCtx    context.Context
	secureCancel context.CancelFunc

	captureLogger         atomic.Pointer[slog.Logger]
	captureSound          atomic.Bool
	captureTextAttributes atomic.Bool

	echoFocus          atomic.Pointer[goEchoFocus]
	libreOfficeHeaders goLibreOfficeHeaderStore

	// Guarded by stateMu.
	foregroundWindow  ObjectID
	activeDocument    ObjectID
	selectedTabWindow ObjectID
	navigationEcho    map[ObjectID]uint8
}

var _ Backend = (*GoAdapter)(nil)

// NewGoAdapter constructs a GoAdapter with the supplied configuration.
// If cfg.EventTypes is nil, the default AT-SPI event subscriptions are used;
// passing a non-nil empty slice registers no events.
func NewGoAdapter(cfg GoAdapterConfig) *GoAdapter {
	copied := cfg
	if cfg.EventTypes != nil {
		copied.EventTypes = append([]string(nil), cfg.EventTypes...)
	} else {
		copied.EventTypes = DefaultEventTypes()
	}
	if copied.SignalBuffer <= 0 {
		copied.SignalBuffer = DefaultGoSignalBuffer
	}
	if copied.CaptureTimeout <= 0 {
		copied.CaptureTimeout = defaultGoCaptureTimeout
	}
	if copied.CachePrepareBudget <= 0 {
		copied.CachePrepareBudget = ATSPICacheWaitBudget
	}
	secureCtx, secureCancel := context.WithCancel(context.Background())
	adapter := &GoAdapter{
		cfg:               copied,
		foregroundChanges: make(chan struct{}, 1),
		titleChanges:      make(chan struct{}, 1),
		secureCtx:         secureCtx,
		secureCancel:      secureCancel,
	}
	adapter.captureSound.Store(true)
	adapter.filter = NewGoEventFilter(GoEventFilterConfig{
		LookupSnapshot: adapter.lookupCachedSnapshot,
		OnSelectedTab: func(window, tab ObjectID) {
			if run := adapter.currentRun(); run != nil && run.selectedTabs != nil {
				run.selectedTabs.Remember(window, tab)
			}
		},
	})
	adapter.dispatcher = NewGoEventDispatcher(GoEventDispatcherConfig{
		Filter:     adapter.filter.AllowEvent,
		Invalidate: adapter.invalidateFromEvent,
	})
	return adapter
}

// Filter returns the adapter's default cache-only GoEventFilter.
func (a *GoAdapter) Filter() *GoEventFilter {
	if a == nil {
		return nil
	}
	return a.filter
}

// Dispatcher returns the adapter's default GoEventDispatcher.
func (a *GoAdapter) Dispatcher() *GoEventDispatcher {
	if a == nil {
		return nil
	}
	return a.dispatcher
}

// Text returns the live registry-backed GoTextClient, or nil when stopped.
func (a *GoAdapter) Text() *GoTextClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.textClient
}

// DocumentOps returns the live registry/transport-backed GoDocumentOps, or nil when stopped.
func (a *GoAdapter) DocumentOps() *GoDocumentOps {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.documentOps
}

// Actions returns the live registry-backed GoActionClient, or nil when stopped.
func (a *GoAdapter) Actions() *GoActionClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.actions
}

// Selections returns the live registry-backed GoSelectionClient, or nil when stopped.
func (a *GoAdapter) Selections() *GoSelectionClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.selections
}

// Values returns the live registry-backed GoValueClient, or nil when stopped.
func (a *GoAdapter) Values() *GoValueClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.values
}

// Tables returns the live registry-backed GoTableClient, or nil when stopped.
func (a *GoAdapter) Tables() *GoTableClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.tables
}

// Geometry returns the live registry-backed GoGeometryClient, or nil when stopped.
func (a *GoAdapter) Geometry() *GoGeometryClient {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.geometry
}

// WindowSwitcher returns the live registry-backed GoWindowSwitcher, or nil when stopped.
func (a *GoAdapter) WindowSwitcher() *GoWindowSwitcher {
	run := a.currentRun()
	if run == nil {
		return nil
	}
	return run.windowSwitcher
}

func (a *GoAdapter) activeTrees() []*AccessibleTree {
	a.stateMu.Lock()
	candidates := [3]*AccessibleTree{a.tree, a.documentTree, a.documentTextTree}
	a.stateMu.Unlock()
	trees := make([]*AccessibleTree, 0, 3)
	for _, tree := range candidates {
		if tree == nil {
			continue
		}
		dup := false
		for _, existing := range trees {
			if existing == tree {
				dup = true
				break
			}
		}
		if !dup {
			trees = append(trees, tree)
		}
	}
	return trees
}

func (a *GoAdapter) lookupCachedSnapshot(id ObjectID) (Snapshot, bool) {
	if a == nil || !id.Valid() {
		return Snapshot{}, false
	}
	for _, tree := range a.activeTrees() {
		if snap, ok := lookupTreeSnapshot(tree, id); ok {
			return snap, true
		}
	}
	return Snapshot{}, false
}

func lookupTreeSnapshot(tree *AccessibleTree, id ObjectID) (Snapshot, bool) {
	if tree == nil || !id.Valid() {
		return Snapshot{}, false
	}
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	entry, ok := tree.nodes[id]
	if !ok {
		return Snapshot{}, false
	}
	snap := entry.snapshot
	if len(snap.BrailleContext) == 0 && len(snap.SpeechContext) == 0 && entry.hasParent {
		parentID := entry.parent
		var ancestors []Snapshot
		for depth := 0; depth < 64; depth++ {
			parent, present := tree.nodes[parentID]
			if !present {
				break
			}
			ancestors = append(ancestors, parent.snapshot)
			if !parent.hasParent {
				break
			}
			parentID = parent.parent
		}
		if len(ancestors) > 0 {
			snap.BrailleContext = ancestors
		}
	}
	return snap, true
}

func eventBusName(raw ATSPIEvent) string {
	if raw.Source.BusName != "" {
		return raw.Source.BusName
	}
	if raw.AppBusName != "" {
		return raw.AppBusName
	}
	if propBus, ok := stringProperty(raw.Properties, "app-dbus-name"); ok {
		return propBus
	}
	return ""
}

func applyMirrorEventToTree(tree *AccessibleTree, busName string, ev MirrorEvent) ([]Repair, bool) {
	if tree == nil || busName == "" {
		return nil, false
	}
	tree.mu.RLock()
	before := tree.revision
	tree.mu.RUnlock()
	repairs := tree.ApplyMirrorEvent(busName, ev)
	tree.mu.RLock()
	after := tree.revision
	tree.mu.RUnlock()
	return repairs, len(repairs) > 0 || after != before
}

func (a *GoAdapter) invalidateFromEvent(raw ATSPIEvent) []Repair {
	mirrorEv, ok := MirrorEventFromATSPI(raw)
	if !ok {
		return nil
	}
	busName := sanitizeSnapshotField(eventBusName(raw))
	if busName == "" {
		return nil
	}
	var allRepairs []Repair
	invalidated := false
	for _, tree := range a.activeTrees() {
		repairs, mutated := applyMirrorEventToTree(tree, busName, mirrorEv)
		if mutated {
			invalidated = true
		}
		if len(repairs) > 0 {
			allRepairs = append(allRepairs, repairs...)
		}
	}
	if invalidated {
		a.treeInvalidations.Add(1)
	}
	return allRepairs
}

func (a *GoAdapter) captureTimeout() time.Duration {
	if a == nil || a.cfg.CaptureTimeout <= 0 {
		return defaultGoCaptureTimeout
	}
	return a.cfg.CaptureTimeout
}

func (a *GoAdapter) cachePrepareBudget() time.Duration {
	if a == nil || a.cfg.CachePrepareBudget <= 0 {
		return ATSPICacheWaitBudget
	}
	return a.cfg.CachePrepareBudget
}

func (a *GoAdapter) currentRun() *goAdapterRun {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	run := a.activeRun
	a.stateMu.Unlock()
	return run
}

func (a *GoAdapter) defaultConnect(ctx context.Context) (GoBackendTransport, error) {
	conn, err := dialAccessibilityBus(ctx)
	if err != nil {
		return GoBackendTransport{}, err
	}
	signals := make(chan *dbus.Signal, a.cfg.SignalBuffer)
	conn.Signal(signals)
	return GoBackendTransport{
		Shared:  GodbusCaller{Conn: conn},
		Signals: signals,
		Close: func() error {
			conn.RemoveSignal(signals)
			return conn.Close()
		},
	}, nil
}

func transportAppBusName(transport GoBackendTransport) string {
	godbus, ok := transport.Shared.(GodbusCaller)
	if !ok || godbus.Conn == nil {
		return ""
	}
	names := godbus.Conn.Names()
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// Start connects the D-Bus transport (unless injected), registers configured
// event types, and launches the non-blocking signal reader and owner loop.
// If Start fails or ctx is canceled before startup completes, all partial
// registrations, provider routes, and transports are cleaned up without
// leaving background goroutines running.
func (a *GoAdapter) Start(ctx context.Context) error {
	if a == nil {
		return errors.New("pure-Go AT-SPI adapter is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	a.opMu.Lock()
	defer a.opMu.Unlock()

	if a.currentRun() != nil {
		return errors.New("pure-Go AT-SPI adapter already started")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	transport := a.cfg.Transport
	connectedHere := false
	if transport.Shared == nil {
		connectFn := a.cfg.Connect
		if connectFn == nil {
			connectFn = a.defaultConnect
		}
		var err error
		transport, err = connectFn(ctx)
		if err != nil {
			return err
		}
		connectedHere = true
	}
	if transport.Shared == nil {
		if connectedHere && transport.Close != nil {
			_ = transport.Close()
		}
		return errors.New("pure-Go AT-SPI transport caller is nil")
	}

	registry := NewProviderRegistry(transport.Shared)
	registry.callTimeout = a.captureTimeout()
	if transport.DialProvider != nil {
		registry.dialProvider = transport.DialProvider
	}
	if transport.LookupEnv != nil {
		registry.lookupEnv = transport.LookupEnv
	}

	registryClient := NewRegistryClient(transport.Shared, transportAppBusName(transport))
	registryClient.timeout = a.captureTimeout()

	cleanupPartial := func() error {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), a.captureTimeout())
		defer cleanupCancel()
		var errs []error
		if err := registryClient.Stop(cleanupCtx); err != nil {
			errs = append(errs, err)
		}
		if err := registry.Close(); err != nil {
			errs = append(errs, err)
		}
		if transport.Close != nil {
			if err := transport.Close(); err != nil {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}

	for _, eventType := range a.cfg.EventTypes {
		if err := ctx.Err(); err != nil {
			return errors.Join(err, cleanupPartial())
		}
		if err := registryClient.RegisterEvent(ctx, eventType, nil); err != nil {
			return errors.Join(err, cleanupPartial())
		}
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, cleanupPartial())
	}

	snapshotFetcher := NewGoSnapshotFetcher(registry)
	snapshotFetcher.CallTimeout = a.captureTimeout()
	snapshotFetcher.LookupCache = func(id ObjectID) (CachedCacheItem, bool) {
		if !id.Valid() {
			return CachedCacheItem{}, false
		}
		cache := registry.Cache(id.BusName)
		if cache == nil {
			return CachedCacheItem{}, false
		}
		return cache.CachedItem(id)
	}
	nodeFetcher := NewGoSnapshotNodeFetcher(snapshotFetcher)
	capturer := NewGoTreeCapturer(nodeFetcher)

	timeout := a.captureTimeout()
	textClient := NewGoTextClient(registry)
	textClient.CallTimeout = timeout
	documentOps := NewGoDocumentOps(transport.Shared, registry)
	documentOps.CallTimeout = timeout
	actions := NewGoActionClientWithRegistry(registry)
	actions.CallTimeout = timeout
	selections := NewGoSelectionClientWithRegistry(registry)
	selections.CallTimeout = timeout
	values := NewGoValueClientWithRegistry(registry)
	values.CallTimeout = timeout
	tables := NewGoTableClientWithRegistry(registry)
	tables.CallTimeout = timeout
	geometry := NewGoGeometryClientWithRegistry(registry)
	geometry.CallTimeout = timeout
	windowSwitcher := NewGoWindowSwitcherWithRegistry(registry)
	windowSwitcher.CallTimeout = timeout
	keyboard := NewGoKeyboardClientWithRegistry(registry)
	keyboard.CallTimeout = timeout
	keyboard.Secure = a.isSecureInputActive
	transfer := NewGoTransferReaderWithRegistry(registry)
	transfer.CallTimeout = timeout
	focusedSnapshot := NewGoFocusedSnapshotReaderWithRegistry(registry)
	focusedSnapshot.CallTimeout = timeout
	focusedSnapshot.SnapshotFetcher = snapshotFetcher

	docSlots := NewGoDocumentSlots(maxStashedDocuments, func(slot GoDocumentSlot) {
		if slot.Refs != nil {
			slot.Refs.Clear()
		}
	})
	runCtx, runCancel := context.WithCancel(context.Background())
	run := &goAdapterRun{
		ctx:             runCtx,
		cancel:          runCancel,
		transport:       transport,
		registry:        registry,
		registryClient:  registryClient,
		snapshotFetcher: snapshotFetcher,
		nodeFetcher:     nodeFetcher,
		capturer:        capturer,
		textClient:      textClient,
		documentOps:     documentOps,
		actions:         actions,
		selections:      selections,
		values:          values,
		tables:          tables,
		geometry:        geometry,
		windowSwitcher:  windowSwitcher,
		keyboard:        keyboard,
		transfer:        transfer,
		focusedSnapshot: focusedSnapshot,
		docSlots:        docSlots,
		selectedTabs:    NewGoSelectedBrowserTabs(),
		refs:            NewGoReferenceTable(),
		signalQueue:     make(chan goQueuedSignal, a.cfg.SignalBuffer),
		requests:        make(chan goCaptureRequest, 4),
		readerDone:      make(chan struct{}),
		ownerDone:       make(chan struct{}),
	}

	a.seedForegroundMonitor(ctx)
	if err := ctx.Err(); err != nil {
		run.cancel()
		return errors.Join(err, cleanupPartial())
	}

	a.stateMu.Lock()
	a.activeRun = run
	a.stateMu.Unlock()

	go a.runSignalReader(run)
	go a.runOwner(run)
	a.startForegroundMonitor(run)
	return nil
}

// Stop cancels pending captures and timers, drains the signal-reader and owner
// goroutines, deregisters registry events and match rules (bounded by ctx),
// closes provider routes and the transport, and clears retained state outside
// internal locks. Stop is idempotent.
func (a *GoAdapter) Stop(ctx context.Context) error {
	if a == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	a.opMu.Lock()
	defer a.opMu.Unlock()

	a.stateMu.Lock()
	run := a.activeRun
	a.activeRun = nil
	hadTree := a.tree != nil || a.documentTree != nil || a.documentTextTree != nil
	a.tree = nil
	a.documentTree = nil
	a.documentTextTree = nil
	a.foregroundWindow = ObjectID{}
	a.activeDocument = ObjectID{}
	a.selectedTabWindow = ObjectID{}
	clear(a.navigationEcho)
	a.stateMu.Unlock()
	a.echoFocus.Store(nil)
	a.libreOfficeHeaders.reset()

	if run == nil {
		return nil
	}
	if hadTree {
		a.treeInvalidations.Add(1)
	}

	// Cancel run context first so both goroutines and any in-flight capture
	// unwind immediately without waiting for external I/O.
	run.cancel()

	var errs []error
	timedOut := false
	for _, done := range []chan struct{}{run.readerDone, run.ownerDone, run.fgDone, run.titleDone} {
		if done == nil || timedOut {
			continue
		}
		select {
		case <-done:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("wait for pure-Go AT-SPI loops: %w", ctx.Err()))
			timedOut = true
		}
	}

	if err := run.registryClient.Stop(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := run.registry.Close(); err != nil {
		errs = append(errs, err)
	}
	if run.transport.Close != nil {
		if err := run.transport.Close(); err != nil {
			errs = append(errs, err)
		}
	}

	// If shutdown hit ctx.Done() before the goroutines exited, give them one
	// more quick check after closing transports in case a close unblocked them.
	if timedOut {
		for _, done := range []chan struct{}{run.readerDone, run.ownerDone, run.fgDone, run.titleDone} {
			if done == nil {
				continue
			}
			select {
			case <-done:
			default:
			}
		}
	}

	// Clear retained slots, references, and tabs strictly outside locks.
	run.docSlots.Reset()
	run.refs.Clear()
	run.selectedTabs.Clear()
	return errors.Join(errs...)
}

func (a *GoAdapter) runSignalReader(run *goAdapterRun) {
	defer close(run.readerDone)
	signals := run.transport.Signals
	if signals == nil {
		return
	}
	for {
		select {
		case <-run.ctx.Done():
			return
		case sig, ok := <-signals:
			if !ok {
				return
			}
			if sig == nil {
				continue
			}
			var epoch uint64
			if a.dispatcher != nil {
				epoch = a.dispatcher.SecureEpoch()
			}
			select {
			case run.signalQueue <- goQueuedSignal{signal: sig, epoch: epoch}:
			default:
				a.overflow.Add(1)
			}
		}
	}
}

func (a *GoAdapter) runOwner(run *goAdapterRun) {
	defer close(run.ownerDone)
	defer a.failPendingRequests(run, ErrGoAdapterStopped)

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
	}()
	armIdle := func() {
		if a.cfg.FlushIdle == nil && (a.cfg.HandleSignal != nil || a.dispatcher == nil) {
			return
		}
		if idleTimer == nil {
			idleTimer = time.NewTimer(defaultGoIdleFlushInterval)
			idleCh = idleTimer.C
			return
		}
		if !idleTimer.Stop() {
			select {
			case <-idleTimer.C:
			default:
			}
		}
		idleTimer.Reset(defaultGoIdleFlushInterval)
	}

	for {
		select {
		case <-run.ctx.Done():
			return
		case req := <-run.requests:
			a.handleCaptureRequest(run, req)
			armIdle()
		case item := <-run.signalQueue:
			a.handleSignalOnOwner(run, item)
			armIdle()
		case <-idleCh:
			if a.cfg.FlushIdle != nil {
				a.cfg.FlushIdle()
			} else if a.dispatcher != nil {
				a.dispatcher.FlushPendingSelection()
			}
		}
	}
}

func (a *GoAdapter) failPendingRequests(run *goAdapterRun, err error) {
	for {
		select {
		case req := <-run.requests:
			req.result <- goCaptureResult{err: err}
		default:
			return
		}
	}
}

func (a *GoAdapter) handleSignalOnOwner(run *goAdapterRun, item goQueuedSignal) {
	sig := item.signal
	if sig == nil {
		return
	}
	if iface, member, ok := splitDBusMember(sig.Name); ok {
		if iface == DBusDaemonInterface && member == "NameOwnerChanged" {
			if info, changed, err := run.registry.HandleDBusSignal(sig); err == nil && changed {
				run.refs.ReleaseBus(info.BusName)
				if !info.Alive {
					a.treeInvalidations.Add(1)
				}
			}
			if a.cfg.HandleSignal != nil {
				a.cfg.HandleSignal(sig)
			}
			return
		} else if iface == CacheInterface {
			if sig.Sender != "" {
				if cache := run.registry.Cache(sig.Sender); cache != nil {
					_, _ = cache.ApplyCacheSignal(sig)
				}
			}
			if a.cfg.HandleSignal != nil {
				a.cfg.HandleSignal(sig)
			}
			return
		}
	}
	if a.cfg.HandleSignal != nil {
		a.cfg.HandleSignal(sig)
		return
	}
	if a.dispatcher != nil {
		_, _, _ = a.dispatcher.DispatchSignal(sig, item.epoch)
	}
}

func (a *GoAdapter) drainSignalsSlice(run *goAdapterRun, ctx context.Context) bool {
	for {
		if ctx.Err() != nil {
			return false
		}
		select {
		case item := <-run.signalQueue:
			a.handleSignalOnOwner(run, item)
		default:
			return true
		}
	}
}

func (a *GoAdapter) prepareCacheForRoot(run *goAdapterRun, root ObjectID) func(context.Context, ObjectID) error {
	if !root.Valid() || root.BusName == ATSPIRegistryBusName {
		return nil
	}
	return func(ctx context.Context, target ObjectID) error {
		cache := run.registry.Cache(target.BusName)
		if cache == nil {
			return nil
		}
		if cache.BeginGetItems(CacheLayoutLegacy) {
			values, _, err := run.registry.CallProvider(ctx, target.BusName, DBusCall{
				BusName: target.BusName,
				Path:    dbus.ObjectPath(CachePath),
				Method:  CacheGetItemsMethod,
			}, a.captureTimeout())
			if ctx.Err() != nil {
				cache.FailGetItems(ctx.Err())
				return ctx.Err()
			}
			_ = cache.ApplyGetItemsReply(values, err)
		}
		_, err := PrepareProviderCache(ctx, cache, CachePrepareOps{
			Budget: a.cachePrepareBudget(),
			DispatchShared: func(sliceCtx context.Context, _ time.Duration) (bool, error) {
				return a.drainSignalsSlice(run, sliceCtx), nil
			},
			ForceRoleQuery: func(qCtx context.Context) error {
				_, _, roleErr := run.registry.CallProvider(qCtx, target.BusName, DBusCall{
					BusName: target.BusName,
					Path:    dbus.ObjectPath(target.Path),
					Method:  ATSPIAccessibleGetRole,
				}, a.captureTimeout())
				if roleErr != nil && qCtx.Err() != nil {
					return qCtx.Err()
				}
				return nil
			},
		})
		return err
	}
}

func (a *GoAdapter) handleCaptureRequest(run *goAdapterRun, req goCaptureRequest) {
	if req.ctx == nil {
		req.result <- goCaptureResult{err: errors.New("capture context is nil")}
		return
	}
	if err := req.ctx.Err(); err != nil {
		req.result <- goCaptureResult{err: err}
		return
	}
	if err := run.ctx.Err(); err != nil {
		req.result <- goCaptureResult{err: ErrGoAdapterStopped}
		return
	}

	capCtx, cancel := context.WithCancel(req.ctx)
	stopCancel := context.AfterFunc(run.ctx, cancel)
	defer func() {
		stopCancel()
		cancel()
	}()

	isDocument := req.kind == goCaptureDocument || req.kind == goCaptureDocumentText
	isDocumentText := req.kind == goCaptureDocumentText

	var prevTree *AccessibleTree
	a.stateMu.Lock()
	switch req.kind {
	case goCaptureDocument:
		prevTree = a.documentTree
	case goCaptureDocumentText:
		prevTree = a.documentTextTree
	default:
		prevTree = a.tree
	}
	a.stateMu.Unlock()

	var previous map[ObjectID]GoCachedNode
	var isSettled func(ObjectID) bool
	if prevTree != nil {
		if prevRoot, err := prevTree.Root(); err == nil && prevRoot.ID() == req.root {
			previous = CachedNodesFromTree(prevTree)
			isSettled = IsChildrenSettledChecker(prevTree)
		}
	}

	opts := GoCaptureOptions{
		Root:              req.root,
		ReviewBusName:     req.reviewBus,
		Document:          isDocument,
		DocumentText:      isDocumentText,
		PrepareCache:      a.prepareCacheForRoot(run, req.root),
		IsChildrenSettled: isSettled,
	}
	res, err := run.capturer.Capture(capCtx, opts, previous)
	if err != nil {
		if run.ctx.Err() != nil {
			req.result <- goCaptureResult{err: ErrGoAdapterStopped}
			return
		}
		req.result <- goCaptureResult{err: err}
		return
	}

	tree, err := NewAccessibleTree(res.Root, res.Nodes)
	if err != nil {
		req.result <- goCaptureResult{err: err}
		return
	}

	if a.resetEpoch.Load() != req.resetEpoch || run.ctx.Err() != nil {
		req.result <- goCaptureResult{err: ErrGoAdapterStopped}
		return
	}

	var docTree, docTextTree *AccessibleTree
	a.stateMu.Lock()
	if a.activeRun != run || a.resetEpoch.Load() != req.resetEpoch {
		a.stateMu.Unlock()
		req.result <- goCaptureResult{err: ErrGoAdapterStopped}
		return
	}
	switch req.kind {
	case goCaptureDocument:
		if a.documentTextTree != nil {
			if oldRoot, rootErr := a.documentTextTree.Root(); rootErr != nil || oldRoot.ID() != req.root {
				a.documentTextTree = nil
			}
		}
		a.documentTree = tree
		docTree = a.documentTree
		docTextTree = a.documentTextTree
	case goCaptureDocumentText:
		if a.documentTree != nil {
			if oldRoot, rootErr := a.documentTree.Root(); rootErr != nil || oldRoot.ID() != req.root {
				a.documentTree = nil
			}
		}
		a.documentTextTree = tree
		docTree = a.documentTree
		docTextTree = a.documentTextTree
	default:
		a.tree = tree
	}
	a.stateMu.Unlock()

	if isDocument {
		slot := run.docSlots.Rotate(req.root, GoDocumentPage{})
		slotRefs := slot.Refs
		if slotRefs == nil {
			slotRefs = NewGoReferenceTable()
		}
		if res.Generation != 0 {
			slotRefs.Retain(GoObjectRef{ID: req.root, Generation: res.Generation})
		}
		run.docSlots.SetActive(docTree, docTextTree, slotRefs, GoDocumentPage{})
	}
	if res.Generation != 0 {
		run.refs.Retain(GoObjectRef{ID: req.root, Generation: res.Generation})
	}
	req.result <- goCaptureResult{tree: tree}
}

func (a *GoAdapter) submitCapture(ctx context.Context, kind goCaptureKind, root ObjectID, reviewBus, captureName string) (*AccessibleTree, error) {
	if a == nil {
		return nil, fmt.Errorf("capture AT-SPI %s: adapter is nil", captureName)
	}
	if ctx == nil {
		return nil, fmt.Errorf("capture AT-SPI %s: nil context", captureName)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	run := a.currentRun()
	if run == nil {
		return nil, fmt.Errorf("capture AT-SPI %s: %w", captureName, ErrGoAdapterStopped)
	}
	req := goCaptureRequest{
		ctx:        ctx,
		kind:       kind,
		root:       root,
		reviewBus:  reviewBus,
		resetEpoch: a.resetEpoch.Load(),
		result:     make(chan goCaptureResult, 1),
	}
	select {
	case run.requests <- req:
	case <-run.ctx.Done():
		return nil, fmt.Errorf("capture AT-SPI %s: %w", captureName, ErrGoAdapterStopped)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case res := <-req.result:
		return res.tree, res.err
	case <-run.ctx.Done():
		return nil, fmt.Errorf("capture AT-SPI %s: %w", captureName, ErrGoAdapterStopped)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Events returns the event stream exposed to the reader.
func (a *GoAdapter) Events() <-chan Event {
	if a == nil {
		return nil
	}
	if a.cfg.EventsChan != nil {
		return a.cfg.EventsChan
	}
	if a.dispatcher != nil {
		return a.dispatcher.Events()
	}
	return nil
}

// Overflow returns the total number of dropped events/signals.
func (a *GoAdapter) Overflow() uint64 {
	if a == nil {
		return 0
	}
	drops := a.overflow.Load()
	if a.cfg.OverflowFunc != nil {
		drops += a.cfg.OverflowFunc()
	} else if a.dispatcher != nil {
		drops += a.dispatcher.Overflow()
	}
	return drops
}

// TreeInvalidations returns the count of tree invalidations observed by the adapter.
func (a *GoAdapter) TreeInvalidations() uint64 {
	if a == nil {
		return 0
	}
	return a.treeInvalidations.Load()
}

// CaptureDesktop captures the AT-SPI desktop root via GoTreeCapturer.
func (a *GoAdapter) CaptureDesktop(ctx context.Context) (*AccessibleTree, error) {
	root := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	return a.submitCapture(ctx, goCaptureDesktop, root, "", "desktop")
}

// CaptureReviewWindow captures the focused application's window subtree.
func (a *GoAdapter) CaptureReviewWindow(ctx context.Context, focus ObjectID) (*AccessibleTree, error) {
	if !focus.Valid() {
		return nil, errors.New("capture AT-SPI review window: invalid focus")
	}
	return a.submitCapture(ctx, goCaptureReviewWindow, focus, focus.BusName, "review window")
}

// CaptureDocument captures document semantics without full text range work.
func (a *GoAdapter) CaptureDocument(ctx context.Context, focus ObjectID) (*AccessibleTree, error) {
	if !focus.Valid() {
		return nil, errors.New("capture AT-SPI document: invalid focus")
	}
	return a.submitCapture(ctx, goCaptureDocument, focus, "", "document")
}

// CaptureDocumentText captures document semantics including text ranges.
func (a *GoAdapter) CaptureDocumentText(ctx context.Context, focus ObjectID) (*AccessibleTree, error) {
	if !focus.Valid() {
		return nil, errors.New("capture AT-SPI document text: invalid focus")
	}
	return a.submitCapture(ctx, goCaptureDocumentText, focus, "", "document text")
}

// ProtocolVersion queries the AT-SPI registry's Version property when exposed,
// otherwise returning GoBackendVersionFallback.
func (a *GoAdapter) ProtocolVersion(ctx context.Context) string {
	if a == nil {
		return GoBackendVersionFallback
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return GoBackendVersionFallback
	}
	run := a.currentRun()
	if run == nil || run.transport.Shared == nil {
		return GoBackendVersionFallback
	}
	callCtx, cancel := context.WithTimeout(ctx, a.captureTimeout())
	defer cancel()
	values, err := run.transport.Shared.Call(callCtx, DBusCall{
		BusName: ATSPIRegistryBusName,
		Path:    dbus.ObjectPath(ATSPIRegistryPath),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIRegistryIface, "Version"},
	})
	if err != nil || len(values) != 1 {
		return GoBackendVersionFallback
	}
	raw := unwrapVariant(values[0])
	version, ok := raw.(string)
	if !ok {
		return GoBackendVersionFallback
	}
	version = strings.TrimSpace(version)
	if version == "" {
		return GoBackendVersionFallback
	}
	return version
}

// Tree returns the most recently installed desktop/review AccessibleTree.
func (a *GoAdapter) Tree() *AccessibleTree {
	if a == nil {
		return nil
	}
	a.stateMu.Lock()
	tree := a.tree
	a.stateMu.Unlock()
	return tree
}

// ResetSecureState advances the adapter and dispatcher secure epochs, drops
// retained trees, document slots, references, and selected browser tabs
// strictly outside internal locks, drains buffered events, and invokes
// OnReset when configured.
func (a *GoAdapter) ResetSecureState() {
	if a == nil {
		return
	}
	a.resetEpoch.Add(1)
	if a.dispatcher != nil {
		a.dispatcher.AdvanceSecureEpoch()
	}
	a.echoFocus.Store(nil)
	a.stateMu.Lock()
	run := a.activeRun
	hadTree := a.tree != nil || a.documentTree != nil || a.documentTextTree != nil
	a.tree = nil
	a.documentTree = nil
	a.documentTextTree = nil
	a.foregroundWindow = ObjectID{}
	a.activeDocument = ObjectID{}
	a.selectedTabWindow = ObjectID{}
	clear(a.navigationEcho)
	a.stateMu.Unlock()

	if hadTree {
		a.treeInvalidations.Add(1)
	}
	if run != nil {
		run.docSlots.Reset()
		run.refs.Clear()
		run.selectedTabs.Clear()
	}
	if a.cfg.OnReset != nil {
		a.cfg.OnReset()
	}
}
