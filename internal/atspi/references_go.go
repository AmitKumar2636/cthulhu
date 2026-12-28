// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"sync"
	"time"
)

const (
	// MaxSelectedBrowserTabs bounds the window-to-selected-tab map.
	MaxSelectedBrowserTabs = 32
	maxChromeTabSearchNode = 256
	chromeTabSearchTimeout = 250 * time.Millisecond
)

// GoObjectRef is a generation-tagged pure-Go reference to a remote AT-SPI
// accessible identity. It contains no native handles.
type GoObjectRef struct {
	ID         ObjectID
	Generation uint64
}

// Valid reports whether ref carries a valid object identity and non-zero
// provider generation.
func (ref GoObjectRef) Valid() bool {
	return ref.ID.Valid() && ref.Generation != 0
}

// GoReferenceTable is a concurrency-safe pure-Go store of retained remote
// accessible references.
type GoReferenceTable struct {
	mu   sync.Mutex
	refs map[ObjectID]GoObjectRef
}

// NewGoReferenceTable creates an empty GoReferenceTable.
func NewGoReferenceTable() *GoReferenceTable {
	return &GoReferenceTable{refs: make(map[ObjectID]GoObjectRef)}
}

// Retain records ref by its object ID. Invalid refs are ignored and report false.
func (t *GoReferenceTable) Retain(ref GoObjectRef) bool {
	if t == nil || !ref.Valid() {
		return false
	}
	t.mu.Lock()
	if t.refs == nil {
		t.refs = make(map[ObjectID]GoObjectRef)
	}
	t.refs[ref.ID] = ref
	t.mu.Unlock()
	return true
}

// Lookup returns the retained reference for id, if present.
func (t *GoReferenceTable) Lookup(id ObjectID) (GoObjectRef, bool) {
	if t == nil || !id.Valid() {
		return GoObjectRef{}, false
	}
	t.mu.Lock()
	ref, ok := t.refs[id]
	t.mu.Unlock()
	return ref, ok
}

// Release removes ref only if the stored entry matches both ID and Generation,
// preventing a stale release from dropping a newer generation's reference.
func (t *GoReferenceTable) Release(ref GoObjectRef) bool {
	if t == nil || !ref.Valid() {
		return false
	}
	t.mu.Lock()
	current, ok := t.refs[ref.ID]
	if ok && current.Generation == ref.Generation {
		delete(t.refs, ref.ID)
		t.mu.Unlock()
		return true
	}
	t.mu.Unlock()
	return false
}

// ReleaseBus removes all retained references belonging to busName and returns
// the number removed.
func (t *GoReferenceTable) ReleaseBus(busName string) int {
	if t == nil || busName == "" {
		return 0
	}
	t.mu.Lock()
	removed := 0
	for id := range t.refs {
		if id.BusName == busName {
			delete(t.refs, id)
			removed++
		}
	}
	t.mu.Unlock()
	return removed
}

// ReleaseGeneration removes all retained references for busName whose
// generation equals generation. Passing an empty busName matches any bus.
func (t *GoReferenceTable) ReleaseGeneration(busName string, generation uint64) int {
	if t == nil || generation == 0 {
		return 0
	}
	t.mu.Lock()
	removed := 0
	for id, ref := range t.refs {
		if ref.Generation != generation {
			continue
		}
		if busName != "" && id.BusName != busName {
			continue
		}
		delete(t.refs, id)
		removed++
	}
	t.mu.Unlock()
	return removed
}

// Clear removes every retained reference and returns the number removed.
func (t *GoReferenceTable) Clear() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	removed := len(t.refs)
	clear(t.refs)
	t.mu.Unlock()
	return removed
}

// Len returns the number of retained references.
func (t *GoReferenceTable) Len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	n := len(t.refs)
	t.mu.Unlock()
	return n
}

// GoDocumentSlot holds the retained pure-Go state for one document root.
type GoDocumentSlot struct {
	Root     ObjectID
	Tree     *AccessibleTree
	TextTree *AccessibleTree
	Refs     *GoReferenceTable
	Page     GoDocumentPage
}

func (slot GoDocumentSlot) hasContent() bool {
	return slot.Tree != nil || slot.TextTree != nil || slot.Refs != nil || slot.Page.Valid()
}

// GoDocumentSlots tracks the active document slot and a bounded LRU stash of
// up to maxStashedDocuments (3) inactive document slots. Release callbacks
// always execute outside the internal lock so reentrant calls cannot deadlock.
type GoDocumentSlots struct {
	mu         sync.Mutex
	maxStashed int
	active     GoDocumentSlot
	stashed    map[ObjectID]GoDocumentSlot
	order      []ObjectID // oldest (LRU) to newest (MRU)
	release    func(GoDocumentSlot)
}

// NewGoDocumentSlots constructs a GoDocumentSlots container. When maxStashed
// is <= 0, maxStashedDocuments (3) is used. release may be nil.
func NewGoDocumentSlots(maxStashed int, release func(GoDocumentSlot)) *GoDocumentSlots {
	if maxStashed <= 0 {
		maxStashed = maxStashedDocuments
	}
	return &GoDocumentSlots{
		maxStashed: maxStashed,
		stashed:    make(map[ObjectID]GoDocumentSlot),
		release:    release,
	}
}

func (s *GoDocumentSlots) releaseAll(retired []GoDocumentSlot) {
	if s == nil || s.release == nil {
		return
	}
	for _, slot := range retired {
		s.release(slot)
	}
}

func (s *GoDocumentSlots) removeOrderLocked(root ObjectID) {
	for i, id := range s.order {
		if id == root {
			s.order = append(s.order[:i], s.order[i+1:]...)
			return
		}
	}
}

func (s *GoDocumentSlots) stashLocked(slot GoDocumentSlot) []GoDocumentSlot {
	if !slot.Root.Valid() {
		return nil
	}
	var retired []GoDocumentSlot
	if s.stashed == nil {
		s.stashed = make(map[ObjectID]GoDocumentSlot)
	}
	if old, ok := s.stashed[slot.Root]; ok {
		retired = append(retired, old)
		s.removeOrderLocked(slot.Root)
	}
	s.stashed[slot.Root] = slot
	s.order = append(s.order, slot.Root)
	for len(s.order) > s.maxStashed {
		oldest := s.order[0]
		retired = append(retired, s.stashed[oldest])
		delete(s.stashed, oldest)
		s.order = s.order[1:]
	}
	return retired
}

// Active returns a copy of the active document slot descriptor.
func (s *GoDocumentSlots) Active() GoDocumentSlot {
	if s == nil {
		return GoDocumentSlot{}
	}
	s.mu.Lock()
	slot := s.active
	s.mu.Unlock()
	return slot
}

// ActiveRoot returns the active document root identity.
func (s *GoDocumentSlots) ActiveRoot() ObjectID {
	if s == nil {
		return ObjectID{}
	}
	s.mu.Lock()
	root := s.active.Root
	s.mu.Unlock()
	return root
}

// StashedLen returns the number of currently stashed document slots.
func (s *GoDocumentSlots) StashedLen() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	n := len(s.stashed)
	s.mu.Unlock()
	return n
}

// StashedRoots returns the stashed document roots in oldest-to-newest order.
func (s *GoDocumentSlots) StashedRoots() []ObjectID {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	roots := append([]ObjectID(nil), s.order...)
	s.mu.Unlock()
	return roots
}

// RetainedDocumentRoot finds the document root whose retained references
// contain id, checking the active slot first and then stashed slots.
func (s *GoDocumentSlots) RetainedDocumentRoot(id ObjectID) ObjectID {
	if s == nil || !id.Valid() {
		return ObjectID{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active.Refs != nil {
		if _, ok := s.active.Refs.Lookup(id); ok {
			return s.active.Root
		}
	}
	for _, root := range s.order {
		slot := s.stashed[root]
		if slot.Refs != nil {
			if _, ok := slot.Refs.Lookup(id); ok {
				return root
			}
		}
	}
	return ObjectID{}
}

// Rotate makes root the active document slot, restoring any stashed state for
// root before stashing the previously active slot (so returning to a stashed
// root at capacity never evicts it). Retired slots are released outside lock.
func (s *GoDocumentSlots) Rotate(root ObjectID, page GoDocumentPage) GoDocumentSlot {
	if s == nil || !root.Valid() {
		return GoDocumentSlot{}
	}
	var retired []GoDocumentSlot
	s.mu.Lock()
	if s.active.Root == root {
		if page.Valid() {
			s.active.Page = page
		}
		active := s.active
		s.mu.Unlock()
		return active
	}
	restored := s.stashed[root]
	delete(s.stashed, root)
	s.removeOrderLocked(root)

	if s.active.Root.Valid() && s.active.hasContent() {
		retired = s.stashLocked(s.active)
	} else if s.active.Refs != nil {
		retired = append(retired, s.active)
	}

	restored.Root = root
	if page.Valid() {
		restored.Page = page
	}
	s.active = restored
	active := s.active
	s.mu.Unlock()

	s.releaseAll(retired)
	return active
}

// SetActive updates the active slot's trees, refs, and page. If refs replaces
// a distinct previous table, the previous table is released outside the lock.
func (s *GoDocumentSlots) SetActive(tree, textTree *AccessibleTree, refs *GoReferenceTable, page GoDocumentPage) {
	if s == nil {
		return
	}
	var retired []GoDocumentSlot
	s.mu.Lock()
	if s.active.Refs != nil && s.active.Refs != refs {
		retired = append(retired, GoDocumentSlot{Root: s.active.Root, Refs: s.active.Refs})
	}
	s.active.Tree = tree
	s.active.TextTree = textTree
	s.active.Refs = refs
	if page.Valid() {
		s.active.Page = page
	}
	s.mu.Unlock()
	s.releaseAll(retired)
}

// Stash inserts or refreshes slot in the bounded LRU stash, releasing any
// replaced or evicted slot outside the lock.
func (s *GoDocumentSlots) Stash(slot GoDocumentSlot) {
	if s == nil || !slot.Root.Valid() {
		return
	}
	s.mu.Lock()
	retired := s.stashLocked(slot)
	s.mu.Unlock()
	s.releaseAll(retired)
}

// Restore removes and returns the stashed slot for root, if present.
func (s *GoDocumentSlots) Restore(root ObjectID) (GoDocumentSlot, bool) {
	if s == nil || !root.Valid() {
		return GoDocumentSlot{}, false
	}
	s.mu.Lock()
	slot, ok := s.stashed[root]
	if ok {
		delete(s.stashed, root)
		s.removeOrderLocked(root)
	}
	s.mu.Unlock()
	return slot, ok
}

// Evict removes root from the stash or clears it if it is active, releasing
// the retired slot outside the lock.
func (s *GoDocumentSlots) Evict(root ObjectID) bool {
	if s == nil || !root.Valid() {
		return false
	}
	var retired []GoDocumentSlot
	s.mu.Lock()
	if s.active.Root == root {
		retired = append(retired, s.active)
		s.active = GoDocumentSlot{}
	}
	if slot, ok := s.stashed[root]; ok {
		retired = append(retired, slot)
		delete(s.stashed, root)
		s.removeOrderLocked(root)
	}
	s.mu.Unlock()
	s.releaseAll(retired)
	return len(retired) > 0
}

// Reset clears the active slot and all stashed slots, releasing every retired
// slot outside the lock.
func (s *GoDocumentSlots) Reset() {
	if s == nil {
		return
	}
	s.mu.Lock()
	retired := make([]GoDocumentSlot, 0, len(s.stashed)+1)
	if s.active.Root.Valid() || s.active.hasContent() {
		retired = append(retired, s.active)
	}
	for _, root := range s.order {
		retired = append(retired, s.stashed[root])
	}
	s.active = GoDocumentSlot{}
	s.stashed = make(map[ObjectID]GoDocumentSlot)
	s.order = nil
	s.mu.Unlock()
	s.releaseAll(retired)
}

// GoSelectedBrowserTabs is a bounded window-to-selected-tab map matching
// origin/testing's 32-entry cap.
type GoSelectedBrowserTabs struct {
	mu   sync.Mutex
	tabs map[ObjectID]ObjectID
}

// NewGoSelectedBrowserTabs creates an empty GoSelectedBrowserTabs map.
func NewGoSelectedBrowserTabs() *GoSelectedBrowserTabs {
	return &GoSelectedBrowserTabs{tabs: make(map[ObjectID]ObjectID)}
}

// Remember associates window with tab. When adding a new window at the
// MaxSelectedBrowserTabs cap, the map is cleared first, matching origin/testing.
func (m *GoSelectedBrowserTabs) Remember(window, tab ObjectID) {
	if m == nil || !window.Valid() || !tab.Valid() {
		return
	}
	m.mu.Lock()
	if m.tabs == nil {
		m.tabs = make(map[ObjectID]ObjectID)
	}
	if _, known := m.tabs[window]; !known && len(m.tabs) >= MaxSelectedBrowserTabs {
		clear(m.tabs)
	}
	m.tabs[window] = tab
	m.mu.Unlock()
}

// Lookup returns the remembered selected tab for window, if any.
func (m *GoSelectedBrowserTabs) Lookup(window ObjectID) (ObjectID, bool) {
	if m == nil || !window.Valid() {
		return ObjectID{}, false
	}
	m.mu.Lock()
	tab, ok := m.tabs[window]
	m.mu.Unlock()
	return tab, ok
}

// Forget removes any remembered tab for window.
func (m *GoSelectedBrowserTabs) Forget(window ObjectID) {
	if m == nil || !window.Valid() {
		return
	}
	m.mu.Lock()
	delete(m.tabs, window)
	m.mu.Unlock()
}

// Clear drops all remembered window-to-tab mappings (e.g., on secure reset).
func (m *GoSelectedBrowserTabs) Clear() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clear(m.tabs)
	m.mu.Unlock()
}

// Len returns the number of remembered window-to-tab mappings.
func (m *GoSelectedBrowserTabs) Len() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	n := len(m.tabs)
	m.mu.Unlock()
	return n
}

// FindSelectedBrowserTab performs a bounded BFS over browser chrome starting
// at frameID to locate the currently selected page tab, without descending
// into document subtrees. It visits at most 256 chrome nodes within a 250 ms
// timeout derived from ctx.
func FindSelectedBrowserTab(ctx context.Context, fetcher GoNodeFetcher, frameID ObjectID) ObjectID {
	if fetcher == nil || !frameID.Valid() {
		return ObjectID{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	searchCtx, cancel := context.WithTimeout(ctx, chromeTabSearchTimeout)
	defer cancel()

	queue := []ObjectID{frameID}
	seen := map[ObjectID]struct{}{frameID: {}}
	opts := GoCaptureOptions{Root: frameID}
	for visited := 0; len(queue) > 0 && visited < maxChromeTabSearchNode && searchCtx.Err() == nil; visited++ {
		id := queue[0]
		queue = queue[1:]

		node, err := fetcher.FetchNode(searchCtx, id, opts)
		if err != nil {
			if searchCtx.Err() != nil {
				return ObjectID{}
			}
			continue
		}
		role := node.Snapshot.Role
		if role == "page tab" {
			if node.Snapshot.Selected {
				if node.ID.Valid() {
					return node.ID
				}
				return id
			}
			continue
		}
		if role == "document web" || role == "document frame" || role == "embedded" {
			continue
		}
		for _, child := range node.Children {
			if visited+len(queue) >= maxChromeTabSearchNode || searchCtx.Err() != nil {
				break
			}
			if !child.Valid() {
				continue
			}
			if _, duplicate := seen[child]; duplicate {
				continue
			}
			seen[child] = struct{}{}
			queue = append(queue, child)
		}
	}
	return ObjectID{}
}
