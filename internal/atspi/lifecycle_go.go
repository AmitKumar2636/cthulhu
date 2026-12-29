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
	defaultGoEnrichTimeout     = 250 * time.Millisecond
	defaultGoIdleFlushInterval = 50 * time.Millisecond
	maxGoRetainedFocus         = 16

	atspiCacheMatchRule      = "type='signal',interface='" + CacheInterface + "'"
	dbusNameOwnerChangedRule = "type='signal',sender='" + DBusDaemonBusName + "',interface='" + DBusDaemonInterface + "',member='NameOwnerChanged'"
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

type goEnrichItem struct {
	raw   ATSPIEvent
	epoch uint64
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

	signalQueue   chan goQueuedSignal
	enrichQueue   chan goEnrichItem
	requests      chan goCaptureRequest
	recoverUnlock chan struct{}
	wg            sync.WaitGroup
	readerDone    chan struct{}
	ownerDone     chan struct{}
	enrichDone    chan struct{}
	captureDone   chan struct{}
	recoveryDone  chan struct{}
	fgDone        chan struct{}
	titleDone     chan struct{}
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
	reviewBus        string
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
	retainedFocus     []ObjectID
	preLockFocus      *goPreLockFocus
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
		Foreground: adapter.Foreground,
		Invalidate: adapter.invalidateFromEvent,
		Enrich:     adapter.enrichEvent,
		IsSecure:   adapter.isSecureInputActive,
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

func (a *GoAdapter) lookupCachedEntry(id ObjectID) (cachedTreeEntry, bool) {
	if a == nil || !id.Valid() {
		return cachedTreeEntry{}, false
	}
	for _, tree := range a.activeTrees() {
		if entry, ok := lookupTreeSnapshotEntry(tree, id); ok {
			return entry, true
		}
	}
	return cachedTreeEntry{}, false
}

func (a *GoAdapter) lookupCachedSnapshot(id ObjectID) (Snapshot, bool) {
	entry, ok := a.lookupCachedEntry(id)
	return entry.snapshot, ok
}

func (a *GoAdapter) lookupCachedSnapshotWithParent(id ObjectID) (Snapshot, ObjectID, bool) {
	if a == nil || !id.Valid() {
		return Snapshot{}, ObjectID{}, false
	}
	for _, tree := range a.activeTrees() {
		tree.mu.RLock()
		entry, ok := tree.nodes[id]
		var snap Snapshot
		var parent ObjectID
		if ok {
			snap = entry.snapshot
			if entry.hasParent {
				parent = entry.parent
			}
		}
		tree.mu.RUnlock()
		if ok {
			return snap, parent, true
		}
	}
	return Snapshot{}, ObjectID{}, false
}

func (a *GoAdapter) retainFocusObject(id ObjectID) {
	if a == nil || !id.Valid() {
		return
	}
	a.stateMu.Lock()
	for i, existing := range a.retainedFocus {
		if existing == id {
			if i != len(a.retainedFocus)-1 {
				copy(a.retainedFocus[i:], a.retainedFocus[i+1:])
				a.retainedFocus[len(a.retainedFocus)-1] = id
			}
			a.stateMu.Unlock()
			return
		}
	}
	if len(a.retainedFocus) >= maxGoRetainedFocus {
		copy(a.retainedFocus, a.retainedFocus[1:])
		a.retainedFocus[len(a.retainedFocus)-1] = id
	} else {
		a.retainedFocus = append(a.retainedFocus, id)
	}
	a.stateMu.Unlock()
}

func (a *GoAdapter) isRetainedDocumentObject(run *goAdapterRun, id ObjectID) bool {
	if a == nil || !id.Valid() {
		return false
	}
	a.stateMu.Lock()
	for _, existing := range a.retainedFocus {
		if existing == id {
			a.stateMu.Unlock()
			return true
		}
	}
	activeDoc := a.activeDocument
	a.stateMu.Unlock()
	if activeDoc == id {
		return true
	}
	if _, ok := a.lookupCachedEntry(id); ok {
		return true
	}
	if run != nil && run.docSlots != nil && run.docSlots.RetainedDocumentRoot(id).Valid() {
		return true
	}
	return false
}

func (a *GoAdapter) lookupCachedSnapshotWithParentStopAtRegistry(id ObjectID) (Snapshot, ObjectID, bool) {
	if id.BusName == ATSPIRegistryBusName && id.Path == ATSPIRootPath {
		return Snapshot{BusName: id.BusName, Path: id.Path, Role: "application"}, ObjectID{}, true
	}
	return a.lookupCachedSnapshotWithParent(id)
}

func (a *GoAdapter) resolveGoDocumentRoot(ctx context.Context, run *goAdapterRun, focus ObjectID) (ObjectID, error) {
	if !a.isRetainedDocumentObject(run, focus) {
		return ObjectID{}, fmt.Errorf("%w: document focus bus %q path %q", ErrObjectNotFound, focus.BusName, focus.Path)
	}
	if snap, _, ok := a.lookupCachedSnapshotWithParent(focus); ok && snap.Defunct {
		return ObjectID{}, fmt.Errorf("%w: %s", ErrDocumentRetired, focus.Path)
	}
	docCtx, err := run.documentOps.ResolveDocumentContext(ctx, focus, a.lookupCachedSnapshotWithParentStopAtRegistry)
	if err != nil {
		return ObjectID{}, err
	}
	if !docCtx.InDocument() {
		return ObjectID{}, ErrNotInDocument
	}
	if docCtx.TopLevel.Valid() {
		return docCtx.TopLevel, nil
	}
	return docCtx.Document, nil
}

func (a *GoAdapter) resolveGoWindowRoot(ctx context.Context, run *goAdapterRun, focus ObjectID) ObjectID {
	fallback := ObjectID{BusName: ATSPIRegistryBusName, Path: ATSPIRootPath}
	if !focus.Valid() || focus.Path == ATSPIRootPath || focus.BusName == ATSPIRegistryBusName {
		return fallback
	}
	if snap, _, ok := a.lookupCachedSnapshotWithParent(focus); ok && isGoTopLevelWindowRole(snap.Role) {
		return focus
	}
	if run != nil && run.documentOps != nil {
		if docCtx, err := run.documentOps.ResolveDocumentContext(ctx, focus, a.lookupCachedSnapshotWithParentStopAtRegistry); err == nil && docCtx.Window.Valid() {
			return docCtx.Window
		}
	}
	if run != nil && run.registry != nil {
		if winID := a.resolveGoWindowAncestor(ctx, run, focus); winID.Valid() {
			return winID
		}
	}
	return fallback
}

func isEnrichableEventType(eventType string) bool {
	if strings.HasPrefix(eventType, "object:property-change:") {
		return eventType == AccessibleNameEvent || eventType == AccessibleValueEvent
	}
	switch eventType {
	case FocusEvent,
		FocusedStateEvent,
		CaretEvent,
		SelectionChangedEvent,
		SelectedStateEvent,
		ActiveDescendantEvent,
		WindowActivatedEvent,
		WindowCreateEvent,
		AccessibleNameEvent,
		AccessibleValueEvent,
		ValueChangedEvent,
		AnnouncementEvent:
		return true
	}
	if strings.HasPrefix(eventType, "object:state-changed:") {
		return eventType != DefunctStateEvent
	}
	return false
}

func mergeEnrichedSnapshot(dst *Snapshot, src Snapshot, eventType string, detail1 int) {
	if dst.BusName == "" {
		dst.BusName = src.BusName
	}
	if dst.Path == "" {
		dst.Path = src.Path
	}
	if dst.Role == "" {
		dst.Role = src.Role
	}
	if dst.Name == "" {
		dst.Name = src.Name
	}
	if dst.Description == "" {
		dst.Description = src.Description
	}
	if dst.ApplicationName == "" {
		dst.ApplicationName = src.ApplicationName
	}
	if dst.ApplicationProcess == "" {
		dst.ApplicationProcess = src.ApplicationProcess
	}
	if dst.ApplicationPID == 0 {
		dst.ApplicationPID = src.ApplicationPID
	}
	if dst.ToolkitName == "" {
		dst.ToolkitName = src.ToolkitName
	}
	if !dst.StatesKnown && src.StatesKnown {
		dst.StatesKnown = true
		dst.Active = src.Active
		dst.Showing = src.Showing
		dst.Visible = src.Visible
		dst.Defunct = src.Defunct
		dst.Focusable = src.Focusable
		dst.Focused = src.Focused
		dst.Selected = src.Selected
		dst.Editable = src.Editable
		dst.Autocomplete = src.Autocomplete
		dst.AutocompletePopup = src.AutocompletePopup
		dst.HasPopup = src.HasPopup
		dst.Checkable = src.Checkable
		dst.Checked = src.Checked
		dst.Expandable = src.Expandable
		dst.Expanded = src.Expanded
		dst.Indeterminate = src.Indeterminate
		dst.Invalid = src.Invalid
		dst.Multiselectable = src.Multiselectable
		dst.ReadOnly = src.ReadOnly
		dst.Required = src.Required
		dst.Visited = src.Visited
	}
	if !dst.SensitiveKnown && src.SensitiveKnown {
		dst.Sensitive = src.Sensitive
		dst.SensitiveKnown = true
	}
	if !dst.BrowserTab && src.BrowserTab {
		dst.BrowserTab = true
	}
	if !dst.Autocomplete && src.Autocomplete {
		dst.Autocomplete = true
	}
	if !dst.AutocompletePopup && src.AutocompletePopup {
		dst.AutocompletePopup = true
	}
	if !dst.HasPopup && src.HasPopup {
		dst.HasPopup = true
	}
	if !dst.Editable && src.Editable {
		dst.Editable = true
	}
	if !(dst.SoundGeometry.ObjectKnown || dst.SoundGeometry.ReferenceKnown) &&
		(src.SoundGeometry.ObjectKnown || src.SoundGeometry.ReferenceKnown) {
		dst.SoundGeometry = src.SoundGeometry
	}
	if len(dst.BrailleContext) == 0 && len(src.BrailleContext) > 0 {
		dst.BrailleContext = src.BrailleContext
	}
	if len(dst.SpeechContext) == 0 && len(src.SpeechContext) > 0 {
		dst.SpeechContext = src.SpeechContext
	}
	if !dst.ChildCountKnown && src.ChildCountKnown {
		dst.ChildCount = src.ChildCount
		dst.ChildCountKnown = true
	}
	if dst.HeadingLevel == 0 && src.HeadingLevel > 0 {
		dst.HeadingLevel = src.HeadingLevel
	}
	if !dst.TablePositionKnown && src.TablePositionKnown {
		dst.TableRowIndex = src.TableRowIndex
		dst.TableColumnIndex = src.TableColumnIndex
		dst.TableRowSpan = src.TableRowSpan
		dst.TableColumnSpan = src.TableColumnSpan
		dst.TablePositionKnown = true
	}
	if dst.TableRowCount == 0 && src.TableRowCount > 0 {
		dst.TableRowCount = src.TableRowCount
	}
	if dst.TableColumnCount == 0 && src.TableColumnCount > 0 {
		dst.TableColumnCount = src.TableColumnCount
	}
	if dst.TableName == "" && src.TableName != "" {
		dst.TableName = src.TableName
	}
	if dst.TablePath == "" && src.TablePath != "" {
		dst.TablePath = src.TablePath
	}
	if dst.TableRowText == "" && src.TableRowText != "" {
		dst.TableRowText = src.TableRowText
	}
	if !dst.GUITable && src.GUITable {
		dst.GUITable = true
	}
	if !dst.Defunct {
		switch eventType {
		case FocusEvent:
			dst.Focused = true
		case FocusedStateEvent:
			dst.Focused = detail1 != 0
		case SelectedStateEvent:
			dst.Selected = detail1 != 0
		}
	}
	if dst.Role == "password text" {
		dst.Text = ""
		dst.ValueText = ""
		dst.SelectionText = ""
		dst.CaretCharacter = ""
		dst.TextBeforeCaret = ""
		dst.BrailleLine = ""
		dst.TextCaretKnown = false
		dst.DocumentTextDigest = [32]byte{}
	} else {
		if dst.Text == "" && src.Text != "" {
			dst.Text = src.Text
		}
		if !dst.ValueKnown && src.ValueKnown {
			dst.ValueKnown = true
			dst.CurrentValue = src.CurrentValue
			dst.MinimumValue = src.MinimumValue
			dst.MaximumValue = src.MaximumValue
			dst.MinimumIncrement = src.MinimumIncrement
		}
		if dst.ValueText == "" && src.ValueText != "" {
			dst.ValueText = src.ValueText
		}
	}
}

func (a *GoAdapter) enrichEvent(raw ATSPIEvent, ev *Event) {
	if a == nil || ev == nil || a.isSecureInputActive() {
		return
	}
	id := ev.Source.ID()
	if !id.Valid() {
		return
	}
	rawType := sanitizeSnapshotField(raw.Type)
	if rawType == "" && raw.Interface != "" && raw.Member != "" {
		rawType = sanitizeSnapshotField(ATSPIEventType(raw.Interface, raw.Member, ""))
	}
	eventType := ev.Type
	if eventType == "" {
		eventType = canonicalObjectChangeEventType(rawType)
	}
	if !isEnrichableEventType(eventType) {
		return
	}

	// Fast path: reuse cached tree snapshot without any D-Bus I/O, except when
	// selection/table focus on a container that may have children must resolve
	// its live selected child from the provider, when a table cell event still
	// lacks table coordinates/path, or when focus enters a non-password text
	// control without caret/braille line data.
	run := a.currentRun()
	canFetchLive := run != nil && run.snapshotFetcher != nil && run.registry != nil &&
		run.ctx.Err() == nil && !run.registry.IsProviderHung(id.BusName, time.Now())

	var cachedSnapshot Snapshot
	var hasCachedSnapshot bool
	if cachedEntry, ok := a.lookupCachedEntry(id); ok {
		cached := cachedEntry.snapshot
		cachedSnapshot = cached
		hasCachedSnapshot = true
		mayRedirect := cachedEntry.canHaveChildren &&
			(eventType == SelectionChangedEvent ||
				((eventType == FocusEvent || eventType == FocusedStateEvent) && isTableRedirectCandidateRole(cached.Role)))
		needsTableEnrich := isTableContextEventType(eventType) && cached.Role == "table cell" &&
			(!cached.TablePositionKnown || cached.TablePath == "")
		needsBrailleEnrich := needsGoBrailleLineEnrich(eventType, ev.Detail1, cached) && !cached.TextCaretKnown
		if !mayRedirect && eventType != CaretEvent && (!canFetchLive || (!needsTableEnrich && !needsBrailleEnrich)) {
			mergeEnrichedSnapshot(&ev.Source, cached, eventType, ev.Detail1)
			if eventType == FocusEvent || (eventType == FocusedStateEvent && ev.Detail1 != 0) || (eventType == WindowActivatedEvent && ev.Source.Focused) {
				a.retainFocusObject(ev.Source.ID())
			}
			if !ev.Window.Valid() {
				if winID, _, found := resolveGoEventWindow(*ev, ev.Source); found {
					ev.Window = winID
				}
			}
			a.populateGoEventWindowDescription(nil, nil, ev, false)
			a.maybeBindForegroundWindow(ev)
			if canFetchLive && a.captureSound.Load() && eventType == AccessibleNameEvent && !ev.Source.Defunct &&
				!(ev.Source.SoundGeometry.ObjectKnown && ev.Source.SoundGeometry.ReferenceKnown) {
				if enrichCtx, cancel, err := a.secureDerivedContext(run.ctx, defaultGoEnrichTimeout); err == nil {
					a.enrichGoSoundGeometry(enrichCtx, run, id, ev)
					cancel()
				}
			}
			if cached.Role != "" {
				return
			}
		}
	}

	if !canFetchLive {
		return
	}

	enrichCtx, cancel, err := a.secureDerivedContext(run.ctx, defaultGoEnrichTimeout)
	if err != nil {
		return
	}
	defer cancel()
	if eventType == CaretEvent {
		if hasCachedSnapshot {
			mergeEnrichedSnapshot(&ev.Source, cachedSnapshot, eventType, ev.Detail1)
		}
		if ev.Source.Role == "" || !hasCachedSnapshot {
			res, err := run.snapshotFetcher.FetchNode(enrichCtx, id, GoSnapshotOptions{
				SkipChildren:            true,
				IncludeBounds:           false,
				IncludeText:             false,
				IncludeActions:          false,
				IncludeDocumentMetadata: true,
			})
			if err != nil || a.isSecureInputActive() {
				return
			}
			mergeEnrichedSnapshot(&ev.Source, res.Snapshot, eventType, ev.Detail1)
			if strings.TrimSpace(ev.Source.Role) == "" {
				return
			}
		}
		a.enrichGoBrailleLine(enrichCtx, run, id, ev, ev.Detail1)
		if !ev.Window.Valid() {
			if winID, _, found := resolveGoEventWindow(*ev, ev.Source); found {
				ev.Window = winID
			}
		}
		a.populateGoEventWindowDescription(enrichCtx, run, ev, true)
		return
	}
	res, err := run.snapshotFetcher.FetchNode(enrichCtx, id, GoSnapshotOptions{
		SkipChildren:            true,
		IncludeBounds:           false,
		IncludeText:             false,
		IncludeActions:          false,
		IncludeDocumentMetadata: true,
	})
	if err != nil || a.isSecureInputActive() {
		return
	}
	if childID, ok := a.resolveGoEventTarget(enrichCtx, run, eventType, id, res); ok {
		if ev.OriginPath == "" {
			ev.OriginPath = id.Path
		}
		childRes, childErr := run.snapshotFetcher.FetchNode(enrichCtx, childID, GoSnapshotOptions{
			SkipChildren:            true,
			IncludeBounds:           false,
			IncludeText:             false,
			IncludeActions:          false,
			IncludeDocumentMetadata: true,
		})
		if childErr == nil && !a.isSecureInputActive() {
			origSource := ev.Source
			ev.Source = Snapshot{BusName: childID.BusName, Path: childID.Path}
			if ev.Source.ApplicationPID == 0 && res.Snapshot.ApplicationPID > 0 {
				ev.Source.ApplicationPID = res.Snapshot.ApplicationPID
			}
			if ev.Source.ApplicationProcess == "" && res.Snapshot.ApplicationProcess != "" {
				ev.Source.ApplicationProcess = res.Snapshot.ApplicationProcess
			}
			mergeEnrichedSnapshot(&ev.Source, childRes.Snapshot, eventType, ev.Detail1)
			if len(ev.Source.BrailleContext) == 0 || len(ev.Source.SpeechContext) == 0 {
				cachedChild, hasChild := a.lookupCachedSnapshot(childID)
				if len(ev.Source.BrailleContext) == 0 {
					switch {
					case hasChild && len(cachedChild.BrailleContext) > 0:
						ev.Source.BrailleContext = cachedChild.BrailleContext
					case len(origSource.BrailleContext) > 0:
						ev.Source.BrailleContext = origSource.BrailleContext
					case hasCachedSnapshot && len(cachedSnapshot.BrailleContext) > 0:
						ev.Source.BrailleContext = cachedSnapshot.BrailleContext
					}
				}
				if len(ev.Source.SpeechContext) == 0 {
					switch {
					case hasChild && len(cachedChild.SpeechContext) > 0:
						ev.Source.SpeechContext = cachedChild.SpeechContext
					case len(origSource.SpeechContext) > 0:
						ev.Source.SpeechContext = origSource.SpeechContext
					case hasCachedSnapshot && len(cachedSnapshot.SpeechContext) > 0:
						ev.Source.SpeechContext = cachedSnapshot.SpeechContext
					}
				}
			}
			if !ev.Source.Defunct && ev.Source.Role == "table cell" && ev.Source.Name == "" {
				remaining := 20
				if label := a.goTableCellLabel(enrichCtx, run, childID, 0, &remaining); label != "" {
					ev.Source.Name = sanitizeSnapshotField(label)
				}
			}
			a.enrichGoTableContext(enrichCtx, run, eventType, childID, ev)
			if needsGoBrailleLineEnrich(eventType, ev.Detail1, ev.Source) {
				a.enrichGoBrailleLine(enrichCtx, run, childID, ev, -1)
			}
			a.enrichGoSoundGeometry(enrichCtx, run, childID, ev)
			if eventType == FocusEvent || (eventType == FocusedStateEvent && ev.Detail1 != 0) || (eventType == WindowActivatedEvent && ev.Source.Focused) {
				a.retainFocusObject(ev.Source.ID())
			}
			if !ev.Window.Valid() {
				if winID, _, found := resolveGoEventWindow(*ev, ev.Source); found {
					ev.Window = winID
				}
			}
			a.populateGoEventWindowDescription(enrichCtx, run, ev, true)
			a.maybeBindForegroundWindow(ev)
			return
		}
	}
	mergeEnrichedSnapshot(&ev.Source, res.Snapshot, eventType, ev.Detail1)
	if hasCachedSnapshot {
		if len(ev.Source.BrailleContext) == 0 && len(cachedSnapshot.BrailleContext) > 0 {
			ev.Source.BrailleContext = cachedSnapshot.BrailleContext
		}
		if len(ev.Source.SpeechContext) == 0 && len(cachedSnapshot.SpeechContext) > 0 {
			ev.Source.SpeechContext = cachedSnapshot.SpeechContext
		}
	}
	if !ev.Source.Defunct && ev.Source.Role == "table cell" && ev.Source.Name == "" {
		remaining := 20
		if label := a.goTableCellLabel(enrichCtx, run, id, 0, &remaining); label != "" {
			ev.Source.Name = sanitizeSnapshotField(label)
		}
	}
	a.enrichGoTableContext(enrichCtx, run, eventType, id, ev)
	if needsGoBrailleLineEnrich(eventType, ev.Detail1, ev.Source) {
		a.enrichGoBrailleLine(enrichCtx, run, id, ev, -1)
	}
	a.enrichGoSoundGeometry(enrichCtx, run, id, ev)
	if eventType == FocusEvent || (eventType == FocusedStateEvent && ev.Detail1 != 0) || (eventType == WindowActivatedEvent && ev.Source.Focused) {
		a.retainFocusObject(ev.Source.ID())
	}
	if !ev.Window.Valid() {
		if winID, _, found := resolveGoEventWindow(*ev, ev.Source); found {
			ev.Window = winID
		}
	}
	a.populateGoEventWindowDescription(enrichCtx, run, ev, true)
	a.maybeBindForegroundWindow(ev)
}

func (a *GoAdapter) maybeBindForegroundWindow(ev *Event) {
	if a == nil || ev == nil || ev.Type != WindowActivatedEvent {
		return
	}
	fg := a.Foreground()
	if !fg.Client.Known || fg.Client.PID <= 0 || fg.Epoch == 0 {
		return
	}
	if ev.Foreground.Epoch != 0 && ev.Foreground.Epoch != fg.Epoch {
		return
	}
	pid := ev.Source.ApplicationPID
	if pid <= 0 && ev.Source.ID().Valid() {
		if cached, ok := a.lookupCachedSnapshot(ev.Source.ID()); ok {
			pid = cached.ApplicationPID
		}
	}
	if pid != fg.Client.PID {
		return
	}
	winID := ev.Window
	if !winID.Valid() {
		if resolved, _, found := resolveGoEventWindow(*ev, ev.Source); found {
			winID = resolved
			ev.Window = resolved
		} else if isGoWindowRole(ev.Source.Role) && ev.Source.ID().Valid() {
			winID = ev.Source.ID()
			ev.Window = winID
		}
	}
	if !winID.Valid() {
		return
	}
	a.stateMu.Lock()
	cur := a.Foreground()
	matched := cur.Epoch == fg.Epoch && cur.Client.Known && cur.Client.PID == pid
	if matched {
		a.foregroundWindow = winID
	}
	a.stateMu.Unlock()
	if !matched || a.filter == nil {
		return
	}
	if a.filter.Epoch() < cur.Epoch {
		a.filter.SetForeground(GoForegroundState{Foreground: cur, Window: winID})
		return
	}
	a.filter.SetForegroundWindow(cur.Epoch, winID)
}

func (a *GoAdapter) populateGoEventWindowDescription(ctx context.Context, run *goAdapterRun, ev *Event, allowDBus bool) {
	if ev == nil || ev.ForegroundMismatch || ev.WindowDescription != "" {
		return
	}
	if ev.Type != WindowActivatedEvent && ev.Source.Role != "table" && ev.Source.Role != "table cell" {
		return
	}
	for _, anc := range ev.Source.BrailleContext {
		if isGoWindowRole(anc.Role) && anc.Description != "" {
			ev.WindowDescription = sanitizeSnapshotField(anc.Description)
			return
		}
	}
	if !ev.Window.Valid() {
		if !allowDBus || ctx == nil || run == nil || run.registry == nil || ctx.Err() != nil {
			return
		}
		if winID := a.resolveGoWindowAncestor(ctx, run, ev.Source.ID()); winID.Valid() {
			ev.Window = winID
		} else {
			return
		}
	}
	if winSnap, ok := a.lookupCachedSnapshot(ev.Window); ok && winSnap.Description != "" {
		ev.WindowDescription = sanitizeSnapshotField(winSnap.Description)
		return
	}
	if !allowDBus || ctx == nil || run == nil || run.registry == nil || ctx.Err() != nil {
		return
	}
	if values, _, err := run.registry.CallProvider(ctx, ev.Window.BusName, DBusCall{
		BusName: ev.Window.BusName,
		Path:    dbus.ObjectPath(ev.Window.Path),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, "Description"},
	}, a.captureTimeout()); err == nil {
		if desc, ok := decodeStringProperty(values); ok && desc != "" {
			ev.WindowDescription = sanitizeSnapshotField(desc)
		}
	}
}

func (a *GoAdapter) resolveGoWindowAncestor(ctx context.Context, run *goAdapterRun, start ObjectID) ObjectID {
	if !start.Valid() || ctx == nil || run == nil || run.registry == nil || ctx.Err() != nil {
		return ObjectID{}
	}
	seen := make(map[ObjectID]bool, 16)
	current := start
	var windowID ObjectID
	timeout := a.captureTimeout()
	for depth := 0; depth < 64 && ctx.Err() == nil; depth++ {
		if !current.Valid() || current.Path == atspiNullObjectPath || seen[current] {
			break
		}
		seen[current] = true
		parent, err := readAncestorParent(ctx, run.registry, nil, timeout, current.BusName, dbus.ObjectPath(current.Path))
		if err != nil || !parent.Valid() || parent.Path == atspiNullObjectPath || seen[parent] {
			break
		}
		role, err := readAncestorRole(ctx, run.registry, nil, timeout, parent.BusName, dbus.ObjectPath(parent.Path))
		if err != nil || role == "" || role == "invalid" || role == "application" {
			break
		}
		if isGoWindowRole(role) {
			windowID = parent
		}
		current = parent
	}
	return windowID
}

func isTableContextEventType(eventType string) bool {
	switch eventType {
	case WindowActivatedEvent, FocusEvent, FocusedStateEvent, SelectionChangedEvent, ActiveDescendantEvent:
		return true
	default:
		return false
	}
}

func needsGoBrailleLineEnrich(eventType string, detail1 int, snap Snapshot) bool {
	if eventType != FocusEvent && (eventType != FocusedStateEvent || detail1 == 0) {
		return false
	}
	if snap.Defunct || isPasswordRole(snap.Role) {
		return false
	}
	if snap.Editable {
		return true
	}
	switch snap.Role {
	case "text", "entry", "terminal":
		return true
	default:
		return false
	}
}

func (a *GoAdapter) enrichGoSoundGeometry(ctx context.Context, run *goAdapterRun, id ObjectID, ev *Event) {
	if a == nil || ev == nil || run == nil || run.documentOps == nil || ctx == nil {
		return
	}
	if !a.captureSound.Load() || ev.Source.Defunct || a.isSecureInputActive() || ctx.Err() != nil {
		return
	}
	if ev.Type == FocusedStateEvent && ev.Detail1 == 0 {
		return
	}
	if ev.Source.SoundGeometry.ObjectKnown && ev.Source.SoundGeometry.ReferenceKnown {
		return
	}
	geom, err := run.documentOps.CaptureSoundGeometry(ctx, id, nil, a.lookupCachedSnapshotWithParentStopAtRegistry)
	if err != nil || a.isSecureInputActive() {
		return
	}
	if geom.ObjectKnown || geom.ReferenceKnown {
		ev.Source.SoundGeometry = geom
	}
}

func (a *GoAdapter) enrichGoBrailleLine(ctx context.Context, run *goAdapterRun, id ObjectID, ev *Event, caretOffset int) {
	if ev == nil {
		return
	}
	a.enrichGoBrailleLineSnapshot(ctx, run, id, &ev.Source, caretOffset)
}

func (a *GoAdapter) enrichGoBrailleLineSnapshot(ctx context.Context, run *goAdapterRun, id ObjectID, snap *Snapshot, caretOffset int) {
	if a == nil || run == nil || run.textClient == nil || snap == nil || ctx == nil {
		return
	}
	if snap.Defunct || strings.TrimSpace(snap.Role) == "" || isPasswordRole(snap.Role) || a.isSecureInputActive() || ctx.Err() != nil {
		return
	}
	if caretOffset < 0 {
		offset, err := run.textClient.GetCaretOffset(ctx, id)
		if err != nil || offset < 0 || a.isSecureInputActive() {
			return
		}
		caretOffset = offset
	}
	rng, err := run.textClient.ReadLineAtCaret(ctx, id, caretOffset)
	if err != nil || a.isSecureInputActive() {
		return
	}
	rawRunes := []rune(rng.Text)
	rel := caretOffset - int(rng.Start)
	if rel < 0 {
		rel = 0
	} else if rel > len(rawRunes) {
		rel = len(rawRunes)
	}
	beforeCaret := string(rawRunes[:rel])
	captureBrailleLine(snap, rng.Text, beforeCaret, int(rng.Start))
	line := expandGoDocumentText(ctx, run, id, *snap, DocumentCaretText{
		Start:   int(rng.Start),
		End:     int(rng.End),
		Text:    rng.Text,
		RawText: rng.Text,
	})
	snap.Text = line.Text
	snap.TextCaretKnown = true
}

func (a *GoAdapter) enrichGoTableContext(ctx context.Context, run *goAdapterRun, eventType string, id ObjectID, ev *Event) {
	if ev == nil || ev.Source.Defunct || ev.Source.Role != "table cell" || !isTableContextEventType(eventType) || ctx.Err() != nil {
		return
	}
	if !ev.Source.TablePositionKnown {
		if spanValues, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  ATSPITableCellIface + ".GetRowColumnSpan",
		}, a.captureTimeout()); err == nil {
			if row, col, rSpan, cSpan, ok := decodeRowColumnSpan(spanValues); ok {
				ev.Source.TableRowIndex = int(row)
				ev.Source.TableColumnIndex = int(col)
				ev.Source.TableRowSpan = int(rSpan)
				ev.Source.TableColumnSpan = int(cSpan)
				ev.Source.TablePositionKnown = row >= 0 && col >= 0 && rSpan > 0 && cSpan > 0
			}
		}
	}
	var tableID ObjectID
	if values, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPITableCellIface, "Table"},
	}, a.captureTimeout()); err == nil && len(values) == 1 {
		if ref, ok := extractEventObjectRef(values[0], id.BusName); ok {
			tableID = ref
		}
	}
	if !tableID.Valid() && ev.OriginPath != "" && ev.OriginPath != id.Path {
		if originID := NewObjectID(id.BusName, ev.OriginPath); originID.Valid() {
			tableID = originID
		}
	}
	if !tableID.Valid() {
		for _, anc := range ev.Source.BrailleContext {
			if isTableRedirectCandidateRole(anc.Role) {
				if ancID := anc.ID(); ancID.Valid() {
					tableID = ancID
					break
				}
			}
		}
	}
	if !tableID.Valid() {
		return
	}

	guiTable := true
	tableName := ev.Source.TableName
	if cachedTable, ok := a.lookupCachedSnapshot(tableID); ok {
		if tableName == "" {
			tableName = cachedTable.Name
		}
		for _, anc := range cachedTable.BrailleContext {
			switch anc.Role {
			case "document web", "document frame", "document text", "document spreadsheet":
				guiTable = false
			}
		}
	}
	if tableName == "" {
		if values, _, err := run.registry.CallProvider(ctx, tableID.BusName, DBusCall{
			BusName: tableID.BusName,
			Path:    dbus.ObjectPath(tableID.Path),
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPIAccessibleIface, "Name"},
		}, a.captureTimeout()); err == nil {
			if name, ok := decodeStringProperty(values); ok {
				tableName = sanitizeSnapshotField(name)
			}
		}
	}

	rows, cols := ev.Source.TableRowCount, ev.Source.TableColumnCount
	if rows == 0 {
		if values, _, err := run.registry.CallProvider(ctx, tableID.BusName, DBusCall{
			BusName: tableID.BusName,
			Path:    dbus.ObjectPath(tableID.Path),
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPITableIface, "NRows"},
		}, a.captureTimeout()); err == nil {
			if v, ok := decodeInt32Property(values); ok && v >= 0 {
				rows = int(v)
			}
		}
	}
	if cols == 0 {
		if values, _, err := run.registry.CallProvider(ctx, tableID.BusName, DBusCall{
			BusName: tableID.BusName,
			Path:    dbus.ObjectPath(tableID.Path),
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPITableIface, "NColumns"},
		}, a.captureTimeout()); err == nil {
			if v, ok := decodeInt32Property(values); ok && v >= 0 {
				cols = int(v)
			}
		}
	}

	ev.Source.TableRowCount = rows
	ev.Source.TableColumnCount = cols
	ev.Source.TableName = tableName
	ev.Source.TablePath = tableID.Path
	ev.Source.GUITable = guiTable

	if ev.Source.TablePositionKnown && ev.Source.TableRowIndex >= 0 && ev.Source.TableRowIndex < rows && cols > 0 && cols <= 32 {
		var b strings.Builder
		remaining := 32
		for col := 0; col < cols && ctx.Err() == nil; col++ {
			values, _, err := run.registry.CallProvider(ctx, tableID.BusName, DBusCall{
				BusName: tableID.BusName,
				Path:    dbus.ObjectPath(tableID.Path),
				Method:  ATSPITableGetAccessibleAt,
				Args:    []any{int32(ev.Source.TableRowIndex), int32(col)},
			}, a.captureTimeout())
			if err != nil || len(values) != 1 {
				continue
			}
			itemID, ok := extractEventObjectRef(values[0], tableID.BusName)
			if !ok {
				continue
			}
			if guiTable {
				stateVals, _, stateErr := run.registry.CallProvider(ctx, itemID.BusName, DBusCall{
					BusName: itemID.BusName,
					Path:    dbus.ObjectPath(itemID.Path),
					Method:  ATSPIAccessibleGetState,
				}, a.captureTimeout())
				if stateErr != nil {
					continue
				}
				states, decErr := DecodeStateSetValues(stateVals)
				if decErr != nil || !states.Has(ATSPIStateShowing) {
					continue
				}
			}
			var label string
			if nameVals, _, nameErr := run.registry.CallProvider(ctx, itemID.BusName, DBusCall{
				BusName: itemID.BusName,
				Path:    dbus.ObjectPath(itemID.Path),
				Method:  dbusPropertiesGetMethod,
				Args:    []any{ATSPIAccessibleIface, "Name"},
			}, a.captureTimeout()); nameErr == nil {
				if name, ok := decodeStringProperty(nameVals); ok {
					label = strings.TrimSpace(name)
				}
			}
			if label == "" && remaining > 0 {
				label = a.goTableCellLabel(ctx, run, itemID, 0, &remaining)
			}
			if label != "" && b.Len()+len(label) < 4096 {
				if b.Len() > 0 {
					b.WriteString(", ")
				}
				b.WriteString(label)
			}
		}
		if b.Len() > 0 {
			ev.Source.TableRowText = sanitizeSnapshotField(b.String())
		}
	}
	ev.Source.TableRowText = mumbleTableRowText(ev.Source)
}

// goTableCellLabel mirrors legacy cthulhu_table_cell_label: GTK tree rows can
// be unnamed while their renderer children hold the visible label.
func (a *GoAdapter) goTableCellLabel(ctx context.Context, run *goAdapterRun, id ObjectID, depth int, remaining *int) string {
	if remaining == nil || *remaining <= 0 || depth > 2 || !id.Valid() || ctx.Err() != nil {
		return ""
	}
	*remaining--
	if depth > 0 {
		values, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPIAccessibleIface, "Name"},
		}, a.captureTimeout())
		if err == nil {
			if name, ok := decodeStringProperty(values); ok {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	if depth >= 2 || *remaining <= 0 {
		return ""
	}
	childrenVals, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPIAccessibleGetChildren,
	}, a.captureTimeout())
	if err != nil || len(childrenVals) != 1 {
		return ""
	}
	refs, err := DecodeObjectReferences(childrenVals[0])
	if err != nil {
		return ""
	}
	for i := 0; i < len(refs) && i < 12 && *remaining > 0; i++ {
		childID := refs[i].ObjectID()
		if !childID.Valid() || childID.Path == atspiNullObjectPath {
			continue
		}
		if label := a.goTableCellLabel(ctx, run, childID, depth+1, remaining); label != "" {
			return label
		}
	}
	return ""
}

func isTableRedirectCandidateRole(role string) bool {
	switch role {
	case "table", "tree table", "list", "tree":
		return true
	default:
		return false
	}
}

func (a *GoAdapter) resolveGoEventTarget(ctx context.Context, run *goAdapterRun, eventType string, id ObjectID, res GoNodeCaptureResult) (ObjectID, bool) {
	if eventType != SelectionChangedEvent && eventType != FocusEvent && eventType != FocusedStateEvent {
		return ObjectID{}, false
	}
	if res.Snapshot.Defunct || !containsInterface(res.Interfaces, ATSPISelectionIface) {
		return ObjectID{}, false
	}
	role := res.Snapshot.Role
	isTable := role == "table" || role == "tree table" ||
		(role == "list" && strings.EqualFold(res.Snapshot.ToolkitName, "gtk") && containsInterface(res.Interfaces, ATSPITableIface)) ||
		(role == "tree" && containsInterface(res.Interfaces, ATSPITableIface))
	if !isTable && eventType != SelectionChangedEvent {
		return ObjectID{}, false
	}
	if isTable && containsInterface(res.Interfaces, ATSPITableIface) {
		values, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  ATSPITableGetSelectedRows,
		}, a.captureTimeout())
		if err != nil {
			return ObjectID{}, false
		}
		rows, err := decodeInt32SliceReply(values, "Table.GetSelectedRows")
		if err != nil || len(rows) != 1 {
			return ObjectID{}, false
		}
	}
	values, _, err := run.registry.CallProvider(ctx, id.BusName, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  atspiSelectionGetSelectedChild,
		Args:    []any{int32(0)},
	}, a.captureTimeout())
	if err != nil || len(values) != 1 {
		return ObjectID{}, false
	}
	childID, ok := extractEventObjectRef(values[0], id.BusName)
	if !ok {
		return ObjectID{}, false
	}
	return childID, true
}

type cachedTreeEntry struct {
	snapshot        Snapshot
	canHaveChildren bool
}

func lookupTreeSnapshotEntry(tree *AccessibleTree, id ObjectID) (cachedTreeEntry, bool) {
	if tree == nil || !id.Valid() {
		return cachedTreeEntry{}, false
	}
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	entry, ok := tree.nodes[id]
	if !ok {
		return cachedTreeEntry{}, false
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
	canHaveChildren := len(entry.children) > 0 ||
		entry.childrenInvalid ||
		entry.childrenUnavailable ||
		entry.childrenTrimmed ||
		(entry.snapshot.ChildCountKnown && entry.snapshot.ChildCount > 0) ||
		entry.snapshot.TableRowCount > 0
	return cachedTreeEntry{
		snapshot:        snap,
		canHaveChildren: canHaveChildren,
	}, true
}

func lookupTreeSnapshot(tree *AccessibleTree, id ObjectID) (Snapshot, bool) {
	entry, ok := lookupTreeSnapshotEntry(tree, id)
	return entry.snapshot, ok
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

func (a *GoAdapter) invalidateProviderCacheFromEvent(raw ATSPIEvent) {
	run := a.currentRun()
	if run == nil || run.registry == nil {
		return
	}
	busName := sanitizeSnapshotField(eventBusName(raw))
	if busName == "" || raw.Source.Path == "" {
		return
	}
	id := NewObjectID(busName, string(raw.Source.Path))
	if !id.Valid() {
		return
	}
	cache := run.registry.Cache(busName)
	if cache == nil {
		return
	}
	eventType := strings.ToLower(strings.TrimSpace(sanitizeSnapshotField(raw.Type)))
	if eventType == "" && raw.Interface != "" && raw.Member != "" {
		eventType = strings.ToLower(strings.TrimSpace(sanitizeSnapshotField(ATSPIEventType(raw.Interface, raw.Member, ""))))
	}
	switch {
	case eventType == DefunctStateEvent:
		cache.InvalidateObject(id)
	case strings.HasPrefix(eventType, "object:state-changed:"),
		eventType == AccessibleNameEvent,
		eventType == "object:property-change:accessible-description",
		strings.HasPrefix(eventType, "object:children-changed:"):
		cache.ClearFields(id, CacheFieldsMutable)
	}
}

func (a *GoAdapter) invalidateFromEvent(raw ATSPIEvent) []Repair {
	a.invalidateProviderCacheFromEvent(raw)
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
	// Match legacy adapter_tree_native.go: semantic snapshot changes only
	// invalidate documentTree; desktop/review and document-text trees remain
	// usable until text, geometry, child, or lifecycle invalidation.
	semanticOnly := mirrorEv.Kind == EventPropertyChanged || mirrorEv.Kind == EventStateChanged
	var trees []*AccessibleTree
	if semanticOnly {
		a.stateMu.Lock()
		docTree := a.documentTree
		a.stateMu.Unlock()
		if docTree != nil {
			trees = []*AccessibleTree{docTree}
		}
	} else {
		trees = a.activeTrees()
	}
	for _, tree := range trees {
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
	for _, rule := range []string{atspiCacheMatchRule, dbusNameOwnerChangedRule} {
		if err := ctx.Err(); err != nil {
			return errors.Join(err, cleanupPartial())
		}
		if err := registryClient.RegisterMatchRule(ctx, rule); err != nil {
			slog.Warn("pure-Go AT-SPI AddMatch rule registration failed; continuing", "rule", rule, "error", err)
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
	snapshotFetcher.PrepareBusCache = func(fetchCtx context.Context, busName string) {
		run := a.currentRun()
		if run == nil {
			return
		}
		a.prepareBusCache(fetchCtx, run, busName)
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
		enrichQueue:     make(chan goEnrichItem, a.cfg.SignalBuffer),
		requests:        make(chan goCaptureRequest, 4),
		recoverUnlock:   make(chan struct{}, 1),
		readerDone:      make(chan struct{}),
		ownerDone:       make(chan struct{}),
		enrichDone:      make(chan struct{}),
		captureDone:     make(chan struct{}),
		recoveryDone:    make(chan struct{}),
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
	go a.runEnrichWorker(run)
	go a.runCaptureWorker(run)
	go a.runRecoveryWorker(run)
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
	a.reviewBus = ""
	a.documentTree = nil
	a.documentTextTree = nil
	a.foregroundWindow = ObjectID{}
	a.activeDocument = ObjectID{}
	a.selectedTabWindow = ObjectID{}
	clear(a.navigationEcho)
	a.retainedFocus = nil
	a.preLockFocus = nil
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
	doneChans := []chan struct{}{run.readerDone, run.ownerDone, run.enrichDone, run.captureDone, run.recoveryDone, run.fgDone, run.titleDone}
	for _, done := range doneChans {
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
		for _, done := range doneChans {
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
			if a.isSecureInputActive() {
				if iface, _, ok := splitDBusMember(sig.Name); !ok || (iface != DBusDaemonInterface && iface != CacheInterface) {
					continue
				}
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

func (a *GoAdapter) secureDerivedContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc, error) {
	secCtx, cancelSec, err := a.secureRequestContext(parent)
	if err != nil {
		return nil, cancelSec, err
	}
	derivedCtx, cancelTimeout := context.WithTimeout(secCtx, timeout)
	return derivedCtx, func() {
		cancelTimeout()
		cancelSec()
	}, nil
}

func (a *GoAdapter) runOwner(run *goAdapterRun) {
	defer close(run.ownerDone)

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
	}()
	armIdle := func() {
		if a.cfg.FlushIdle == nil {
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
		case item := <-run.signalQueue:
			a.handleSignalOnOwner(run, item)
			armIdle()
		case <-idleCh:
			if a.cfg.FlushIdle != nil {
				a.cfg.FlushIdle()
			}
		}
	}
}

func (a *GoAdapter) runEnrichWorker(run *goAdapterRun) {
	defer close(run.enrichDone)

	var idleTimer *time.Timer
	var idleCh <-chan time.Time
	defer func() {
		if idleTimer != nil {
			idleTimer.Stop()
		}
	}()
	armIdle := func() {
		if a.cfg.FlushIdle != nil || a.cfg.HandleSignal != nil || a.dispatcher == nil {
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
		case item := <-run.enrichQueue:
			if a.dispatcher != nil && !a.isSecureInputActive() && item.epoch == a.dispatcher.SecureEpoch() {
				_, _, _ = a.dispatcher.dispatchDecoded(item.raw, item.epoch, false)
			}
			armIdle()
		case <-idleCh:
			if a.dispatcher != nil {
				a.dispatcher.FlushPendingSelection()
			}
		}
	}
}

func (a *GoAdapter) runCaptureWorker(run *goAdapterRun) {
	defer close(run.captureDone)
	defer a.failPendingRequests(run, ErrGoAdapterStopped)

	for {
		select {
		case <-run.ctx.Done():
			return
		case req := <-run.requests:
			a.handleCaptureRequest(run, req)
		}
	}
}

func (a *GoAdapter) runRecoveryWorker(run *goAdapterRun) {
	defer close(run.recoveryDone)

	for {
		select {
		case <-run.ctx.Done():
			return
		case <-run.recoverUnlock:
			a.recoverGoForeground(run)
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
					if member == "RemoveAccessible" {
						if ref, _, err := cache.ApplyRemoveAccessibleValues(sig.Body); err == nil && !ref.IsZero() {
							cache.InvalidateObject(ref.ObjectID())
						}
					} else {
						_, _ = cache.ApplyCacheSignal(sig)
					}
				}
			}
			if a.cfg.HandleSignal != nil {
				a.cfg.HandleSignal(sig)
			}
			return
		}
	}
	if a.isSecureInputActive() {
		return
	}
	if a.cfg.HandleSignal != nil {
		a.cfg.HandleSignal(sig)
		return
	}
	if a.dispatcher != nil {
		if item.epoch != a.dispatcher.SecureEpoch() {
			return
		}
		raw, err := DecodeEventSignal(sig)
		if err != nil {
			return
		}
		a.invalidateFromEvent(raw)
		select {
		case run.enrichQueue <- goEnrichItem{raw: raw, epoch: item.epoch}:
		default:
			a.overflow.Add(1)
		}
	}
}

func (a *GoAdapter) recoverGoForeground(run *goAdapterRun) {
	if a == nil || run == nil || run.registry == nil || run.snapshotFetcher == nil || a.dispatcher == nil {
		return
	}
	if a.isSecureInputActive() || run.ctx.Err() != nil {
		return
	}
	state := a.Foreground()
	if !state.Client.Known || state.Client.Window == 0 || state.Client.PID <= 0 {
		return
	}
	secureEpoch := a.dispatcher.SecureEpoch()
	ctx, cancel, err := a.secureDerivedContext(run.ctx, a.captureTimeout())
	if err != nil {
		return
	}
	defer cancel()

	desktopVals, _, err := run.registry.CallProvider(ctx, ATSPIRegistryBusName, DBusCall{
		BusName: ATSPIRegistryBusName,
		Path:    dbus.ObjectPath(ATSPIRootPath),
		Method:  ATSPIAccessibleGetChildren,
	}, a.captureTimeout())
	if err != nil || len(desktopVals) != 1 || a.isSecureInputActive() {
		return
	}
	appRefs, err := DecodeObjectReferences(desktopVals[0])
	if err != nil {
		return
	}
	for i := 0; i < len(appRefs) && i < 128 && ctx.Err() == nil; i++ {
		appID := appRefs[i].ObjectID()
		if !appID.Valid() || appID.Path == atspiNullObjectPath {
			continue
		}
		if run.transport.Shared == nil {
			continue
		}
		pidVals, pidErr := run.transport.Shared.Call(ctx, DBusCall{
			BusName: DBusDaemonBusName,
			Path:    dbus.ObjectPath(DBusDaemonPath),
			Method:  DBusDaemonInterface + ".GetConnectionUnixProcessID",
			Args:    []any{appID.BusName},
		})
		if pidErr != nil || len(pidVals) != 1 {
			continue
		}
		pid, ok := unwrapVariant(pidVals[0]).(uint32)
		if !ok || int(pid) != state.Client.PID {
			continue
		}
		winVals, _, winErr := run.registry.CallProvider(ctx, appID.BusName, DBusCall{
			BusName: appID.BusName,
			Path:    dbus.ObjectPath(appID.Path),
			Method:  ATSPIAccessibleGetChildren,
		}, a.captureTimeout())
		if winErr != nil || len(winVals) != 1 {
			continue
		}
		winRefs, err := DecodeObjectReferences(winVals[0])
		if err != nil {
			continue
		}
		for j := 0; j < len(winRefs) && j < 128 && ctx.Err() == nil; j++ {
			winID := winRefs[j].ObjectID()
			if !winID.Valid() || winID.Path == atspiNullObjectPath {
				continue
			}
			winRole, rErr := readAncestorRole(ctx, run.registry, nil, a.captureTimeout(), winID.BusName, dbus.ObjectPath(winID.Path))
			if rErr != nil || !isGoWindowRole(winRole) {
				continue
			}
			winStateVals, _, sErr := run.registry.CallProvider(ctx, winID.BusName, DBusCall{
				BusName: winID.BusName,
				Path:    dbus.ObjectPath(winID.Path),
				Method:  ATSPIAccessibleGetState,
			}, a.captureTimeout())
			if sErr != nil {
				continue
			}
			winStates, dErr := DecodeStateSetValues(winStateVals)
			if dErr != nil || !winStates.Has(ATSPIStateActive) {
				continue
			}
			targetID := a.findGoFocusedDescendant(ctx, run, winID)
			if !targetID.Valid() {
				targetID = winID
			}
			targetRes, tErr := run.snapshotFetcher.FetchNode(ctx, targetID, GoSnapshotOptions{
				SkipChildren:            true,
				IncludeBounds:           false,
				IncludeText:             false,
				IncludeActions:          false,
				IncludeDocumentMetadata: true,
			})
			if tErr != nil || a.isSecureInputActive() {
				return
			}
			if childID, redirected := a.resolveGoEventTarget(ctx, run, FocusEvent, targetID, targetRes); redirected {
				if childRes, cErr := run.snapshotFetcher.FetchNode(ctx, childID, GoSnapshotOptions{
					SkipChildren:            true,
					IncludeBounds:           false,
					IncludeText:             false,
					IncludeActions:          false,
					IncludeDocumentMetadata: true,
				}); cErr == nil && !a.isSecureInputActive() {
					targetID = childID
					targetRes = childRes
				}
			}
			snap := targetRes.Snapshot
			if isPasswordRole(snap.Role) || snap.Editable {
				snap.Name = ""
				snap.Text = ""
				snap.ValueText = ""
				snap.SelectionText = ""
				snap.BrailleLine = ""
				snap.TextCaretKnown = false
			}
			ev := NewEvent(WindowActivatedEvent, snap)
			ev.Window = winID
			ev.OriginPath = winID.Path
			ev.Foreground = a.Foreground()
			if !ev.Source.Defunct && ev.Source.Role == "table cell" && ev.Source.Name == "" {
				remaining := 20
				if label := a.goTableCellLabel(ctx, run, targetID, 0, &remaining); label != "" {
					ev.Source.Name = sanitizeSnapshotField(label)
				}
			}
			a.enrichGoTableContext(ctx, run, WindowActivatedEvent, targetID, &ev)
			a.populateGoEventWindowDescription(ctx, run, &ev, true)

			a.dispatcher.mu.Lock()
			if !a.isSecureInputActive() && secureEpoch == a.dispatcher.secureEpoch.Load() {
				a.dispatcher.enqueueLocked(ev)
			}
			a.dispatcher.mu.Unlock()
			return
		}
	}
}

func (a *GoAdapter) findGoFocusedDescendant(ctx context.Context, run *goAdapterRun, root ObjectID) ObjectID {
	type queueItem struct {
		id    ObjectID
		depth int
	}
	queue := []queueItem{{id: root, depth: 0}}
	seen := map[ObjectID]bool{root: true}
	var best ObjectID
	timeout := a.captureTimeout()
	for len(queue) > 0 && len(seen) < 256 && ctx.Err() == nil {
		item := queue[0]
		queue = queue[1:]
		stateVals, _, sErr := run.registry.CallProvider(ctx, item.id.BusName, DBusCall{
			BusName: item.id.BusName,
			Path:    dbus.ObjectPath(item.id.Path),
			Method:  ATSPIAccessibleGetState,
		}, timeout)
		if sErr == nil {
			if states, dErr := DecodeStateSetValues(stateVals); dErr == nil && states.Has(ATSPIStateFocused) {
				best = item.id
			}
		}
		if item.depth >= 12 {
			continue
		}
		childVals, _, cErr := run.registry.CallProvider(ctx, item.id.BusName, DBusCall{
			BusName: item.id.BusName,
			Path:    dbus.ObjectPath(item.id.Path),
			Method:  ATSPIAccessibleGetChildren,
		}, timeout)
		if cErr != nil || len(childVals) != 1 {
			continue
		}
		refs, err := DecodeObjectReferences(childVals[0])
		if err != nil {
			continue
		}
		for i := 0; i < len(refs) && i < 64 && len(seen) < 256; i++ {
			cid := refs[i].ObjectID()
			if !cid.Valid() || cid.Path == atspiNullObjectPath || seen[cid] {
				continue
			}
			seen[cid] = true
			queue = append(queue, queueItem{id: cid, depth: item.depth + 1})
		}
	}
	return best
}

func (a *GoAdapter) drainSignalsSlice(run *goAdapterRun, ctx context.Context) bool {
	return ctx.Err() == nil
}

func (a *GoAdapter) prepareBusCache(ctx context.Context, run *goAdapterRun, busName string) {
	if a == nil || run == nil || run.registry == nil || busName == "" || busName == ATSPIRegistryBusName {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		return
	}
	if run.registry.IsProviderHung(busName, time.Now()) {
		return
	}
	if CacheWaitDisabled(run.registry.lookupEnv) {
		if cache := run.registry.Cache(busName); cache != nil {
			cache.MarkDisabled()
		}
		return
	}
	cache := run.registry.Cache(busName)
	if cache == nil {
		return
	}
	switch cache.State() {
	case CacheStateReady, CacheStateUnsupported, CacheStateDisabled, CacheStatePending, CacheStateExpired:
		return
	}
	if !cache.BeginGetItems(CacheLayoutLegacy) {
		return
	}
	// Use route.Caller directly so a slow/unsupported Cache.GetItems does not
	// trip the provider's hung-breaker for ordinary per-node fetches.
	// Decouple the RPC deadline from short caller contexts (such as
	// enrichEvent's 250ms enrichCtx) so a caller timing out does not
	// permanently expire the provider cache.
	getItemsTimeout := a.captureTimeout()
	if getItemsTimeout < 2*time.Second {
		getItemsTimeout = 2 * time.Second
	}
	callCtx, cancel := context.WithTimeout(run.ctx, getItemsTimeout)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		route, err := run.registry.ResolveRoute(callCtx, busName)
		if err != nil {
			cache.FailGetItems(err)
			return
		}
		values, callErr := route.Caller.Call(callCtx, DBusCall{
			BusName: busName,
			Path:    dbus.ObjectPath(CachePath),
			Method:  CacheGetItemsMethod,
		})
		if callErr != nil && callCtx.Err() != nil {
			cache.FailGetItems(callCtx.Err())
			return
		}
		_ = cache.ApplyGetItemsReply(values, callErr)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (a *GoAdapter) prepareCacheForRoot(run *goAdapterRun, root ObjectID) func(context.Context, ObjectID) error {
	if !root.Valid() || root.BusName == ATSPIRegistryBusName {
		return nil
	}
	return func(ctx context.Context, target ObjectID) error {
		a.prepareBusCache(ctx, run, target.BusName)
		if err := ctx.Err(); err != nil {
			return err
		}
		cache := run.registry.Cache(target.BusName)
		if cache == nil {
			return nil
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

	captureRoot := req.root
	if isDocument && run.documentOps != nil {
		resolved, err := a.resolveGoDocumentRoot(capCtx, run, req.root)
		if err != nil {
			if run.ctx.Err() != nil {
				req.result <- goCaptureResult{err: ErrGoAdapterStopped}
				return
			}
			req.result <- goCaptureResult{err: err}
			return
		}
		captureRoot = resolved
	} else if req.kind == goCaptureReviewWindow {
		captureRoot = a.resolveGoWindowRoot(capCtx, run, req.root)
	}

	var prevTree *AccessibleTree
	var prevReviewBus string
	a.stateMu.Lock()
	switch req.kind {
	case goCaptureDocument:
		prevTree = a.documentTree
	case goCaptureDocumentText:
		prevTree = a.documentTextTree
	default:
		prevTree = a.tree
		prevReviewBus = a.reviewBus
	}
	a.stateMu.Unlock()

	var previous map[ObjectID]GoCachedNode
	var isSettled func(ObjectID) bool
	if prevTree != nil && (isDocument || prevReviewBus == req.reviewBus) {
		if prevRoot, err := prevTree.Root(); err == nil && prevRoot.ID() == captureRoot {
			previous = CachedNodesFromTree(prevTree)
			settled := IsChildrenSettledChecker(prevTree)
			if req.kind == goCaptureDesktop && settled != nil {
				// Always refresh the desktop root's direct child list so newly
				// registered applications appear even if a registry signal was missed.
				isSettled = func(id ObjectID) bool {
					if id == captureRoot {
						return false
					}
					return settled(id)
				}
			} else {
				isSettled = settled
			}
		}
	}

	opts := GoCaptureOptions{
		Root:              captureRoot,
		ReviewBusName:     req.reviewBus,
		Document:          isDocument,
		DocumentText:      isDocumentText,
		PrepareCache:      a.prepareCacheForRoot(run, captureRoot),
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
			if oldRoot, rootErr := a.documentTextTree.Root(); rootErr != nil || oldRoot.ID() != captureRoot {
				a.documentTextTree = nil
			}
		}
		a.documentTree = tree
		docTree = a.documentTree
		docTextTree = a.documentTextTree
	case goCaptureDocumentText:
		if a.documentTree != nil {
			if oldRoot, rootErr := a.documentTree.Root(); rootErr != nil || oldRoot.ID() != captureRoot {
				a.documentTree = nil
			}
		}
		a.documentTextTree = tree
		docTree = a.documentTree
		docTextTree = a.documentTextTree
	default:
		a.tree = tree
		a.reviewBus = req.reviewBus
	}
	a.stateMu.Unlock()

	if isDocument {
		slot := run.docSlots.Rotate(captureRoot, GoDocumentPage{})
		slotRefs := slot.Refs
		if slotRefs == nil {
			slotRefs = NewGoReferenceTable()
		}
		if res.Generation != 0 {
			slotRefs.Retain(GoObjectRef{ID: captureRoot, Generation: res.Generation})
		}
		run.docSlots.SetActive(docTree, docTextTree, slotRefs, GoDocumentPage{})
	}
	if res.Generation != 0 {
		run.refs.Retain(GoObjectRef{ID: captureRoot, Generation: res.Generation})
	}
	req.result <- goCaptureResult{tree: tree}
}

func (a *GoAdapter) isSecureInputActiveSynced() bool {
	if a == nil {
		return false
	}
	a.secureMu.Lock()
	active := a.secure.Load()
	a.secureMu.Unlock()
	return active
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
	reqCtx, cancel, err := a.secureRequestContext(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	run := a.currentRun()
	if run == nil {
		return nil, fmt.Errorf("capture AT-SPI %s: %w", captureName, ErrGoAdapterStopped)
	}
	req := goCaptureRequest{
		ctx:        reqCtx,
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
	case <-reqCtx.Done():
		if a.isSecureInputActiveSynced() {
			return nil, ErrSecureInputActive
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, reqCtx.Err()
	}
	select {
	case res := <-req.result:
		if a.isSecureInputActiveSynced() {
			return nil, ErrSecureInputActive
		}
		return res.tree, res.err
	case <-run.ctx.Done():
		return nil, fmt.Errorf("capture AT-SPI %s: %w", captureName, ErrGoAdapterStopped)
	case <-reqCtx.Done():
		if a.isSecureInputActiveSynced() {
			return nil, ErrSecureInputActive
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, reqCtx.Err()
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

// CaptureReviewWindow captures the focused application's owning window subtree
// (falling back to the desktop root if no owning window can be resolved).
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

// ProtocolVersion queries the AT-SPI registry's lowercase uint32 "version"
// property (matching version_go.go) and formats "go-atspi/<v>.0" when non-zero,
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
	if version, ok := queryRegistryVersion(callCtx, run.transport.Shared); ok {
		return version
	}
	return GoBackendVersionFallback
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
	a.reviewBus = ""
	a.documentTree = nil
	a.documentTextTree = nil
	a.foregroundWindow = ObjectID{}
	a.activeDocument = ObjectID{}
	a.selectedTabWindow = ObjectID{}
	clear(a.navigationEcho)
	a.retainedFocus = nil
	a.stateMu.Unlock()

	if hadTree {
		a.treeInvalidations.Add(1)
	}
	if run != nil {
		drainEnrichQueue(run.enrichQueue)
		run.docSlots.Reset()
		run.refs.Clear()
		run.selectedTabs.Clear()
	}
	if a.cfg.OnReset != nil {
		a.cfg.OnReset()
	}
}

func drainEnrichQueue(queue chan goEnrichItem) {
	for {
		select {
		case <-queue:
		default:
			return
		}
	}
}
