// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"strings"
	"sync"
	"sync/atomic"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

// GoForegroundState carries the correlated X11 foreground client, its epoch,
// and the AT-SPI accessible window currently correlated with that client.
type GoForegroundState struct {
	Foreground ForegroundState
	Window     ObjectID
	// PreferencesPID optionally names a UI helper launched by this reader so
	// it can match foreground ownership independently of toolkit bounds.
	PreferencesPID int64
}

// GoEventFilterConfig configures a pure-Go, cache-only GoEventFilter.
// None of the callbacks may perform blocking D-Bus queries on unrelated
// background providers.
type GoEventFilterConfig struct {
	Foreground      GoForegroundState
	LookupSnapshot  func(ObjectID) (Snapshot, bool)
	IsWinePublisher func(busName string) bool
	OnSelectedTab   func(window, tab ObjectID)
}

// GoEventFilterDecision reports whether an event passed cache-only background
// filtering, along with a diagnostic reason and preserved origin/window IDs.
type GoEventFilterDecision struct {
	Allow         bool
	Reason        string
	OriginBusName string
	Window        ObjectID
	SelectedTab   bool
	Mismatch      bool
	Check         ForegroundCheck
}

// GoEventFilter performs pure-Go, cache-only background event filtering and
// foreground ownership checks without issuing D-Bus calls. All callbacks run
// outside internal locks.
type GoEventFilter struct {
	mu              sync.RWMutex
	state           GoForegroundState
	lookupSnapshot  func(ObjectID) (Snapshot, bool)
	isWinePublisher func(busName string) bool
	onSelectedTab   func(window, tab ObjectID)
	filtered        atomic.Uint64
}

// NewGoEventFilter constructs a GoEventFilter from cfg.
func NewGoEventFilter(cfg GoEventFilterConfig) *GoEventFilter {
	return &GoEventFilter{
		state:           cfg.Foreground,
		lookupSnapshot:  cfg.LookupSnapshot,
		isWinePublisher: cfg.IsWinePublisher,
		onSelectedTab:   cfg.OnSelectedTab,
	}
}

// Foreground returns a copy of the current foreground state.
func (f *GoEventFilter) Foreground() GoForegroundState {
	if f == nil {
		return GoForegroundState{}
	}
	f.mu.RLock()
	state := f.state
	f.mu.RUnlock()
	return state
}

// SetForeground replaces the foreground state and bumps the epoch whenever
// the X11 foreground client identity (Known or Window) changes. Strictly stale
// explicit updates (non-zero Epoch less than the current Epoch) are ignored.
func (f *GoEventFilter) SetForeground(next GoForegroundState) uint64 {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	prev := f.state
	if next.Foreground.Epoch != 0 && next.Foreground.Epoch < prev.Foreground.Epoch {
		epoch := prev.Foreground.Epoch
		f.mu.Unlock()
		return epoch
	}
	epoch := prev.Foreground.Epoch
	if next.Foreground.Epoch > epoch {
		epoch = next.Foreground.Epoch
	}
	if next.Foreground.Client.Known != prev.Foreground.Client.Known ||
		next.Foreground.Client.Window != prev.Foreground.Client.Window {
		if next.Foreground.Epoch > prev.Foreground.Epoch {
			epoch = next.Foreground.Epoch
		} else {
			epoch = prev.Foreground.Epoch + 1
		}
	}
	next.Foreground.Epoch = epoch
	f.state = next
	f.mu.Unlock()
	return epoch
}

// SetForegroundWindow attaches a correlated accessible window to the current
// foreground state only when epoch matches the current foreground epoch. It
// never bumps the epoch and returns false if the epoch is stale.
func (f *GoEventFilter) SetForegroundWindow(epoch uint64, window ObjectID) bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state.Foreground.Epoch != epoch {
		return false
	}
	f.state.Window = window
	return true
}

// Epoch returns the current foreground epoch.
func (f *GoEventFilter) Epoch() uint64 {
	if f == nil {
		return 0
	}
	f.mu.RLock()
	epoch := f.state.Foreground.Epoch
	f.mu.RUnlock()
	return epoch
}

// AdvanceEpoch increments the foreground epoch and returns the new value.
func (f *GoEventFilter) AdvanceEpoch() uint64 {
	if f == nil {
		return 0
	}
	f.mu.Lock()
	f.state.Foreground.Epoch++
	epoch := f.state.Foreground.Epoch
	f.mu.Unlock()
	return epoch
}

// FilteredCount returns the total number of events rejected by this filter.
func (f *GoEventFilter) FilteredCount() uint64 {
	if f == nil {
		return 0
	}
	return f.filtered.Load()
}

// AllowEvent reports whether event passes cache-only foreground filtering.
func (f *GoEventFilter) AllowEvent(event Event) bool {
	return f.ClassifyEvent(event).Allow
}

// ClassifyEvent evaluates event using only event fields and cache-only
// callbacks. It never holds internal locks while calling LookupSnapshot,
// IsWinePublisher, or OnSelectedTab.
func (f *GoEventFilter) ClassifyEvent(event Event) GoEventFilterDecision {
	if f == nil {
		return GoEventFilterDecision{Allow: true, Reason: "filter disabled", OriginBusName: event.Source.BusName, Window: event.Window}
	}

	fgState := f.Foreground()
	eventType := canonicalObjectChangeEventType(event.Type)
	if isNonSemanticPropertyChangeEvent(eventType) {
		f.filtered.Add(1)
		return GoEventFilterDecision{
			Allow:         false,
			Reason:        "non-semantic property change",
			OriginBusName: event.Source.BusName,
			Window:        event.Window,
		}
	}

	src := event.Source
	originBus := src.BusName
	originID := src.ID()
	if !originID.Valid() && originBus != "" && event.OriginPath != "" {
		originID = NewObjectID(originBus, event.OriginPath)
	}
	if f.lookupSnapshot != nil && originID.Valid() {
		if cached, ok := f.lookupSnapshot(originID); ok {
			mergeMissingSnapshotFields(&src, cached)
			if originBus == "" {
				originBus = src.BusName
			}
		}
	}
	// Preserve the original provider bus across embedded/plug hierarchies.
	if originBus == "" && originID.Valid() {
		originBus = originID.BusName
	}

	windowID, windowFromContext, hasContextWindow := resolveGoEventWindow(event, src)
	var windowSnap Snapshot
	hasWindowSnap := false
	if windowID.Valid() && windowID == originID {
		windowSnap = src
		hasWindowSnap = true
	} else if windowID.Valid() && f.lookupSnapshot != nil {
		if cached, ok := f.lookupSnapshot(windowID); ok {
			windowSnap = cached
			hasWindowSnap = true
		}
	}
	if !hasWindowSnap && hasContextWindow {
		windowSnap = windowFromContext
		hasWindowSnap = true
	}

	allow := func(reason string) GoEventFilterDecision {
		decision := GoEventFilterDecision{
			Allow:         true,
			Reason:        reason,
			OriginBusName: originBus,
			Window:        windowID,
		}
		if isSelectedBrowserTabEvent(eventType, event.Detail1, src) {
			decision.SelectedTab = true
			if f.onSelectedTab != nil && windowID.Valid() && originID.Valid() {
				f.onSelectedTab(windowID, originID)
			}
		}
		return decision
	}
	reject := func(reason string) GoEventFilterDecision {
		f.filtered.Add(1)
		pid := windowSnap.ApplicationPID
		if pid == 0 && windowID.BusName == originBus {
			pid = src.ApplicationPID
		}
		check := ForegroundCheck{
			Reason:        reason,
			AccessiblePID: pid,
		}
		if hasWindowSnap && windowSnap.StatesKnown {
			check.Active = windowSnap.Active
			check.Showing = windowSnap.Showing
		}
		if hasWindowSnap && windowSnap.SoundGeometry.ObjectKnown {
			check.Bounds = windowSnap.SoundGeometry.Object
		}
		return GoEventFilterDecision{
			Allow:         false,
			Reason:        reason,
			OriginBusName: originBus,
			Window:        windowID,
			Mismatch:      true,
			Check:         check,
		}
	}

	// 1. Global lifecycle events and announcements always pass through.
	switch eventType {
	case WindowCreateEvent, WindowActivatedEvent, WindowDeactivatedEvent, WindowDestroyedEvent, DefunctStateEvent:
		return allow("global lifecycle: " + eventType)
	case AnnouncementEvent:
		return allow("announcement")
	}

	// 2. Unknown foreground passes conservatively, matching the legacy contract.
	client := fgState.Foreground.Client
	if !client.Known {
		return allow("unknown foreground")
	}

	// 3. Verified notifications and passive chat announcements always pass.
	if event.WebNotification != nil {
		return allow("web notification")
	}
	if event.ChatMessage != nil {
		return allow("chat message")
	}

	// 4. Cache-only notification check: missing role or application name takes
	// the conservative pass-through path so a newly published alert is not lost.
	if src.Role == "" {
		return allow("unknown metadata: missing role")
	}
	if src.Role == "alert" || src.Role == "notification" {
		return allow("notification role")
	}
	appName := src.ApplicationName
	if appName == "" && hasWindowSnap {
		appName = windowSnap.ApplicationName
	}
	if appName == "" {
		return allow("unknown metadata: missing application name")
	}
	if isGoNotificationDaemon(appName) {
		return allow("notification daemon")
	}

	sourceProcess := src.ApplicationProcess
	windowProcess := windowSnap.ApplicationProcess
	if sourceProcess == "" && hasWindowSnap && windowID.BusName == originBus {
		sourceProcess = windowSnap.ApplicationProcess
	}
	if windowProcess == "" && windowID.BusName == originBus {
		windowProcess = src.ApplicationProcess
	}

	// 5. Empty workspace rejects everything except verified mate-panel menus.
	if client.Window == 0 && sourceProcess != "mate-panel" {
		return reject("no foreground X11 window")
	}

	// 6. Missing window ancestor passes so document-detachment recovery runs.
	if !windowID.Valid() {
		return allow("unknown metadata: missing window ancestor")
	}

	isFocusGain := eventType == FocusEvent || (eventType == FocusedStateEvent && event.Detail1 != 0)
	focusedMenuItem := isFocusGain && isGoMenuItemRole(src.Role)

	// 7. Wine virtual desktop publisher exemption MUST run before cross-bus
	// fast rejection (matching origin/testing commit 8a5269b7).
	if fgState.Window.Valid() && originBus != fgState.Window.BusName &&
		windowID.BusName != fgState.Window.BusName && f.isWinePublisher != nil &&
		(f.isWinePublisher(originBus) || (windowID.BusName != "" && f.isWinePublisher(windowID.BusName))) {
		if hasWindowSnap && windowSnap.StatesKnown {
			if windowSnap.Defunct {
				return reject("wine publisher window defunct")
			}
			if !focusedMenuItem && (!windowSnap.Showing || !windowSnap.Active) {
				return reject("wine publisher window inactive")
			}
		}
		if hasWindowSnap && windowSnap.SoundGeometry.ObjectKnown && windowSnap.SoundGeometry.Object.Valid() {
			bounds := windowSnap.SoundGeometry.Object
			if !goNestedWindowMatches(client, bounds) && !foregroundWindowMatches(client, client.PID, bounds) {
				return reject("wine publisher window outside desktop")
			}
		}
		if focusedMenuItem {
			return allow("wine publisher menu popup")
		}
		return allow("wine publisher")
	}

	// 8. Cross-bus rejection. Embedded GTK applets share the host window's bus
	// via windowID.BusName while preserving originBus as the applet's own bus.
	if fgState.Window.Valid() && originBus != fgState.Window.BusName &&
		windowID.BusName != fgState.Window.BusName && sourceProcess != "mate-panel" {
		return reject("cross-bus background provider")
	}

	// 9. Native mate-panel popup and attached menus. Impostors claiming the
	// panel's accessible name fail the ApplicationProcess check above/below.
	if windowProcess == "mate-panel" {
		if isGoActiveMenuWindow(windowSnap, hasWindowSnap, src) {
			return allow("gtk panel menu")
		}
		if sourceProcess == "mate-panel" && isGoShowingAttachedMenu(src, windowSnap, hasWindowSnap) {
			return allow("attached panel menu")
		}
		// Delayed focused-item events from a closed panel menu must not borrow
		// another panel's same-process foreground ownership.
		focusedMenuItem = false
	}

	if client.Window == 0 {
		return reject("no foreground X11 window")
	}

	// 10. Direct foreground window correlation and embedded GTK applet pass.
	if fgState.Window.Valid() {
		if windowID == fgState.Window {
			if originBus != fgState.Window.BusName {
				return allow("embedded applet in foreground window")
			}
			return allow("foreground window")
		}
		menuContext := focusedMenuItem || isGoActiveMenuWindow(windowSnap, hasWindowSnap, src)
		menuPID := windowSnap.ApplicationPID
		if menuPID == 0 && windowID.BusName == originBus {
			menuPID = src.ApplicationPID
		}
		if foregroundMenuPopupMatches(client, fgState.Window, windowID, menuPID, menuContext) {
			if focusedMenuItem {
				return allow("focused menu item")
			}
			return allow("foreground menu popup")
		}
	} else if !hasWindowSnap {
		if client.PID > 0 && src.ApplicationPID > 0 && src.ApplicationPID != client.PID {
			return reject("background process mismatch")
		}
		return allow("unknown metadata: missing window snapshot")
	} else if windowSnap.StatesKnown && windowSnap.Active && windowSnap.Showing && !windowSnap.Defunct {
		pid := windowSnap.ApplicationPID
		if pid == 0 && windowID.BusName == originBus {
			pid = src.ApplicationPID
		}
		if preferencesForegroundMatches(client, pid, fgState.PreferencesPID) {
			return allow("preferences foreground")
		}
		if windowSnap.SoundGeometry.ObjectKnown && windowSnap.SoundGeometry.Object.Valid() {
			if foregroundWindowMatches(client, pid, windowSnap.SoundGeometry.Object) {
				return allow("foreground window bounds match")
			}
		} else if client.PID <= 0 || pid <= 0 || pid == client.PID {
			return allow("unknown metadata: foreground window bounds unavailable")
		}
	}

	// 11. Steam overlay focus gain within the foreground Steam process.
	if isFocusGain {
		pid := windowSnap.ApplicationPID
		if pid == 0 && windowID.BusName == originBus {
			pid = src.ApplicationPID
		}
		showing := hasWindowSnap && windowSnap.StatesKnown && windowSnap.Showing
		defunct := hasWindowSnap && windowSnap.StatesKnown && windowSnap.Defunct
		if steamOverlayFocusMatches(client, windowProcess, pid, true, showing, defunct) {
			return allow("steam overlay focus")
		}
	}

	// 12. Same-bus tooltips and autocomplete popups attached to an entry.
	if fgState.Window.Valid() && originBus == fgState.Window.BusName {
		if eventType == ShowingStateEvent && src.Role == "tool tip" {
			return allow("foreground tooltip")
		}
		if isGoAutocompletePopupRole(src.Role) && event.PopupFor.Valid() && event.PopupFor.BusName == originBus {
			if f.lookupSnapshot != nil {
				if target, ok := f.lookupSnapshot(event.PopupFor); ok && target.Role != "" {
					if target.Role == "autocomplete" || (target.Role == "entry" && target.Autocomplete) {
						return allow("autocomplete popup")
					}
					return reject("popup target not autocomplete")
				}
			}
			return allow("autocomplete popup")
		}
	}

	// Never infer foreground ownership solely from FOCUSED or SELECTED state
	// on a background control.
	return reject("background window")
}

func mergeMissingSnapshotFields(dst *Snapshot, cached Snapshot) {
	if dst.BusName == "" {
		dst.BusName = cached.BusName
	}
	if dst.Path == "" {
		dst.Path = cached.Path
	}
	if dst.Role == "" {
		dst.Role = cached.Role
	}
	if dst.Name == "" {
		dst.Name = cached.Name
	}
	if dst.ApplicationName == "" {
		dst.ApplicationName = cached.ApplicationName
	}
	if dst.ApplicationProcess == "" {
		dst.ApplicationProcess = cached.ApplicationProcess
	}
	if dst.ApplicationPID == 0 {
		dst.ApplicationPID = cached.ApplicationPID
	}
	if dst.ToolkitName == "" {
		dst.ToolkitName = cached.ToolkitName
	}
	if !dst.StatesKnown && cached.StatesKnown {
		dst.StatesKnown = true
		dst.Active = cached.Active
		dst.Showing = cached.Showing
		dst.Visible = cached.Visible
		dst.Defunct = cached.Defunct
		dst.Focused = cached.Focused
		dst.Selected = cached.Selected
	}
	if !dst.BrowserTab && cached.BrowserTab {
		dst.BrowserTab = true
	}
	if !dst.Autocomplete && cached.Autocomplete {
		dst.Autocomplete = true
	}
	if !dst.AutocompletePopup && cached.AutocompletePopup {
		dst.AutocompletePopup = true
	}
	if !dst.SoundGeometry.ObjectKnown && cached.SoundGeometry.ObjectKnown {
		dst.SoundGeometry = cached.SoundGeometry
	}
	if len(dst.BrailleContext) == 0 && len(cached.BrailleContext) > 0 {
		dst.BrailleContext = cached.BrailleContext
	}
	if len(dst.SpeechContext) == 0 && len(cached.SpeechContext) > 0 {
		dst.SpeechContext = cached.SpeechContext
	}
}

// resolveGoEventWindow returns the explicit event window or the outermost
// window/frame/dialog before the application boundary in cached ancestry,
// matching cthulhu_window_ancestor for nested frames and embedded GTK plugs.
func resolveGoEventWindow(event Event, src Snapshot) (ObjectID, Snapshot, bool) {
	if event.Window.Valid() {
		return event.Window, Snapshot{}, false
	}
	for _, ancestors := range [][]Snapshot{src.BrailleContext, src.SpeechContext} {
		var windowSnap Snapshot
		var windowID ObjectID
		found := false
		for _, ancestor := range ancestors {
			if ancestor.Role == "application" {
				break
			}
			if isGoWindowRole(ancestor.Role) {
				if id := ancestor.ID(); id.Valid() {
					windowID = id
					windowSnap = ancestor
					found = true
				}
			}
		}
		if found {
			return windowID, windowSnap, true
		}
	}
	return ObjectID{}, Snapshot{}, false
}

func isGoWindowRole(role string) bool {
	return role == "frame" || role == "window" || role == "dialog"
}

func isGoMenuItemRole(role string) bool {
	return role == "menu item" || role == "check menu item" || role == "radio menu item"
}

func isGoMenuOrItemRole(role string) bool {
	return role == "menu" || isGoMenuItemRole(role)
}

func isGoAutocompletePopupRole(role string) bool {
	switch role {
	case "list", "list box", "list item", "menu", "menu item", "button", "push button", "toggle button":
		return true
	default:
		return false
	}
}

func isGoNotificationDaemon(appName string) bool {
	switch strings.ToLower(appName) {
	case "notification-daemon", "mate-notification-daemon", "xfce4-notifyd", "notify-osd":
		return true
	default:
		return false
	}
}

func isGoActiveMenuWindow(window Snapshot, hasWindow bool, src Snapshot) bool {
	if !hasWindow || !window.StatesKnown || !window.Active || !window.Showing || window.Defunct {
		return false
	}
	if window.Role != "window" && window.Role != "frame" {
		return false
	}
	if window.ChildCountKnown && window.ChildCount != 1 {
		return false
	}
	if isGoMenuOrItemRole(src.Role) || src.Role == "menu bar" {
		return true
	}
	for _, ancestors := range [][]Snapshot{src.BrailleContext, src.SpeechContext} {
		for _, anc := range ancestors {
			if anc.Role == "menu" || (window.Role == "frame" && window.Name == "" && anc.Role == "menu bar") {
				return true
			}
		}
	}
	return false
}

func isGoShowingAttachedMenu(src Snapshot, window Snapshot, hasWindow bool) bool {
	if !hasWindow || !window.StatesKnown || !window.Showing || window.Defunct {
		return false
	}
	if !src.StatesKnown || !src.Showing || src.Defunct || !isGoMenuOrItemRole(src.Role) {
		return false
	}
	for _, ancestors := range [][]Snapshot{src.BrailleContext, src.SpeechContext} {
		if len(ancestors) == 0 {
			continue
		}
		previousSelected := src.Selected
		for depth, anc := range ancestors {
			if depth >= 32 {
				break
			}
			if anc.Role == "menu bar" {
				return previousSelected
			}
			if !isGoMenuOrItemRole(anc.Role) {
				break
			}
			if anc.StatesKnown && (!anc.Showing || anc.Defunct || !anc.Selected) {
				break
			}
			if anc.StatesKnown {
				previousSelected = anc.Selected
			}
		}
	}
	return false
}

func isSelectedBrowserTabEvent(eventType string, detail1 int, snapshot Snapshot) bool {
	if !snapshot.BrowserTab {
		return false
	}
	if eventType == SelectedStateEvent && detail1 != 0 && snapshot.Selected {
		return true
	}
	return eventType == SelectionChangedEvent && snapshot.Selected && strings.EqualFold(snapshot.ToolkitName, "Gecko")
}

// goNestedWindowMatches correlates a frame inside a Wine virtual desktop with
// the desktop's X11 client. Matching origin/testing's wine_process.go, the
// frame is smaller than the desktop and may extend past its edges, so require
// positive overlap rather than equal bounds.
func goNestedWindowMatches(client xorg.Foreground, bounds Rectangle) bool {
	if !bounds.Valid() || client.Width <= 0 || client.Height <= 0 {
		return false
	}
	left := max(int64(bounds.X), int64(client.X))
	top := max(int64(bounds.Y), int64(client.Y))
	right := min(int64(bounds.X)+int64(bounds.Width), int64(client.X)+int64(client.Width))
	bottom := min(int64(bounds.Y)+int64(bounds.Height), int64(client.Y)+int64(client.Height))
	return right > left && bottom > top
}
