// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

// RepairKind identifies a bounded refresh that the caller should perform after
// applying an AT-SPI mirror event.
type RepairKind int

const (
	RepairRefetchChildren RepairKind = iota
	RepairFetchSubtree
	RepairRefetchText
	RepairRefetchAttributes
)

func (kind RepairKind) String() string {
	switch kind {
	case RepairRefetchChildren:
		return "RepairRefetchChildren"
	case RepairFetchSubtree:
		return "RepairFetchSubtree"
	case RepairRefetchText:
		return "RepairRefetchText"
	case RepairRefetchAttributes:
		return "RepairRefetchAttributes"
	default:
		return "RepairUnknown"
	}
}

// Repair is a request for the caller to refresh part of the mirror state.
type Repair struct {
	Kind RepairKind
	Path string
}

// RepairLimits bounds the mirror's in-memory structures.
type RepairLimits struct {
	MaxNodes    int
	MaxPool     int
	MaxChildren int
}

// DefaultRepairLimits returns the default mirror bounds.
func DefaultRepairLimits() RepairLimits {
	return RepairLimits{
		MaxNodes:    50000,
		MaxPool:     16384,
		MaxChildren: 16384,
	}
}

func (limits RepairLimits) normalized() RepairLimits {
	defaults := DefaultRepairLimits()
	if limits.MaxNodes <= 0 {
		limits.MaxNodes = defaults.MaxNodes
	}
	if limits.MaxPool <= 0 {
		limits.MaxPool = defaults.MaxPool
	}
	if limits.MaxChildren <= 0 {
		limits.MaxChildren = defaults.MaxChildren
	}
	return limits
}

// MirrorNode is one cached accessible in the event-driven mirror.
type MirrorNode struct {
	Path               string
	Parent             string
	Role               string
	Children           []string
	Attributes         map[string]string
	HasDerivedPosition bool
	TextStale          bool
	Defunct            bool
}

// CacheEntry carries node data supplied by AddAccessible events or fetches.
type CacheEntry struct {
	Path       string
	Parent     string
	Role       string
	Children   []string
	Attributes map[string]string
}

// MirrorEventKind identifies an AT-SPI event applied to the mirror.
type MirrorEventKind int

const (
	EventChildrenAdd MirrorEventKind = iota
	EventChildrenRemove
	EventAddAccessible
	EventRemoveAccessible
	EventStateDefunct
	EventDocumentLoadComplete
	EventTextChanged
	EventPropertyChanged
	EventStateChanged
)

// MirrorEvent is the in-memory description of an AT-SPI event.
type MirrorEvent struct {
	Kind      MirrorEventKind
	Path      string
	ChildPath string
	Index     int
	Entry     *CacheEntry
}

type poolItem struct {
	path  string
	entry CacheEntry
}

// MirrorState is a pure, side-effect-free mirror of the AT-SPI tree. Applying
// events never performs D-Bus or native I/O; it only mutates bounded in-memory
// state and reports repairs to the caller.
type MirrorState struct {
	limits       RepairLimits
	nodes        map[string]*MirrorNode
	pool         map[string]*poolItem
	poolOrder    []*poolItem
	poolHead     int
	pending      map[Repair]struct{}
	pendingOrder []Repair
}

// NewMirrorState creates an empty mirror with the supplied bounds. Zero limits
// fall back to DefaultRepairLimits.
func NewMirrorState(limits RepairLimits) *MirrorState {
	limits = limits.normalized()
	return &MirrorState{
		limits:  limits,
		nodes:   make(map[string]*MirrorNode),
		pool:    make(map[string]*poolItem),
		pending: make(map[Repair]struct{}),
	}
}

func hasDerivedPosition(attributes map[string]string) bool {
	for _, key := range [...]string{"posinset", "setsize", "child-item-count", "table-cell-index"} {
		if _, ok := attributes[key]; ok {
			return true
		}
	}
	return false
}

func cloneAttributes(attributes map[string]string) map[string]string {
	if attributes == nil {
		return nil
	}
	cloned := make(map[string]string, len(attributes))
	for key, value := range attributes {
		cloned[key] = value
	}
	return cloned
}

func limitedChildren(children []string, limit int) []string {
	if len(children) == 0 || limit <= 0 {
		return nil
	}
	if len(children) > limit {
		children = children[:limit]
	}
	cloned := make([]string, len(children))
	copy(cloned, children)
	return cloned
}

func cloneCacheEntry(entry CacheEntry, maxChildren int) CacheEntry {
	return CacheEntry{
		Path:       entry.Path,
		Parent:     entry.Parent,
		Role:       entry.Role,
		Children:   limitedChildren(entry.Children, maxChildren),
		Attributes: cloneAttributes(entry.Attributes),
	}
}

func newMirrorNode(entry CacheEntry, maxChildren int) *MirrorNode {
	return &MirrorNode{
		Path:               entry.Path,
		Parent:             entry.Parent,
		Role:               entry.Role,
		Children:           limitedChildren(entry.Children, maxChildren),
		Attributes:         cloneAttributes(entry.Attributes),
		HasDerivedPosition: hasDerivedPosition(entry.Attributes),
	}
}

func cloneMirrorNode(node *MirrorNode) MirrorNode {
	cloned := *node
	cloned.Children = append([]string(nil), node.Children...)
	cloned.Attributes = cloneAttributes(node.Attributes)
	return cloned
}

// Seed inserts or updates a node without changing any parent's child list.
func (state *MirrorState) Seed(entry CacheEntry) bool {
	if node, ok := state.nodes[entry.Path]; ok {
		node.Parent = entry.Parent
		node.Role = entry.Role
		node.Children = limitedChildren(entry.Children, state.limits.MaxChildren)
		node.Attributes = cloneAttributes(entry.Attributes)
		node.HasDerivedPosition = hasDerivedPosition(entry.Attributes)
		node.TextStale = false
		node.Defunct = false
		return true
	}
	if len(state.nodes) >= state.limits.MaxNodes {
		return false
	}
	state.nodes[entry.Path] = newMirrorNode(entry, state.limits.MaxChildren)
	return true
}

// Node returns a defensive copy of a known node.
func (state *MirrorState) Node(path string) (MirrorNode, bool) {
	node, ok := state.nodes[path]
	if !ok {
		return MirrorNode{}, false
	}
	return cloneMirrorNode(node), true
}

// PoolSize returns the number of cached AddAccessible entries.
func (state *MirrorState) PoolSize() int {
	return len(state.pool)
}

// NodeCount returns the number of known mirror nodes.
func (state *MirrorState) NodeCount() int {
	return len(state.nodes)
}

func (state *MirrorState) compactPoolOrder() {
	if state.poolHead == 0 {
		return
	}
	if state.poolHead >= len(state.poolOrder) {
		state.poolOrder = state.poolOrder[:0]
		state.poolHead = 0
		return
	}
	if state.poolHead > 1024 && state.poolHead*2 >= len(state.poolOrder) {
		compacted := append([]*poolItem(nil), state.poolOrder[state.poolHead:]...)
		state.poolOrder = compacted
		state.poolHead = 0
	}
}

func (state *MirrorState) trimPoolOrder() {
	if len(state.poolOrder) <= state.limits.MaxPool*2 {
		return
	}
	kept := make([]*poolItem, 0, len(state.pool))
	for _, item := range state.poolOrder {
		if current, ok := state.pool[item.path]; ok && current == item {
			kept = append(kept, item)
		}
	}
	state.poolOrder = kept
	state.poolHead = 0
}

func (state *MirrorState) addPool(entry CacheEntry) {
	if item, ok := state.pool[entry.Path]; ok {
		item.entry = entry
		return
	}
	for len(state.pool) >= state.limits.MaxPool {
		if state.poolHead >= len(state.poolOrder) {
			state.poolOrder = state.poolOrder[:0]
			state.poolHead = 0
			if len(state.pool) >= state.limits.MaxPool {
				for path := range state.pool {
					delete(state.pool, path)
					break
				}
			}
			continue
		}
		oldest := state.poolOrder[state.poolHead]
		state.poolHead++
		if current, ok := state.pool[oldest.path]; ok && current == oldest {
			delete(state.pool, oldest.path)
		}
	}
	state.compactPoolOrder()
	item := &poolItem{path: entry.Path, entry: entry}
	state.pool[entry.Path] = item
	state.poolOrder = append(state.poolOrder, item)
	state.trimPoolOrder()
}

func (state *MirrorState) consumePool(path string) (CacheEntry, bool) {
	item, ok := state.pool[path]
	if !ok {
		return CacheEntry{}, false
	}
	delete(state.pool, path)
	state.trimPoolOrder()
	return cloneCacheEntry(item.entry, state.limits.MaxChildren), true
}

func (state *MirrorState) dropPool(path string) {
	delete(state.pool, path)
	state.trimPoolOrder()
}

func containsPath(paths []string, path string) bool {
	for _, candidate := range paths {
		if candidate == path {
			return true
		}
	}
	return false
}

func removePath(paths []string, path string) []string {
	kept := paths[:0]
	for _, candidate := range paths {
		if candidate != path {
			kept = append(kept, candidate)
		}
	}
	if len(kept) == 0 {
		return nil
	}
	return kept
}

func insertPath(paths []string, index int, path string) []string {
	if index < 0 {
		index = 0
	}
	if index > len(paths) {
		index = len(paths)
	}
	paths = append(paths, "")
	copy(paths[index+1:], paths[index:])
	paths[index] = path
	return paths
}

func appendRepair(repairs *[]Repair, seen map[Repair]struct{}, kind RepairKind, path string) {
	repair := Repair{Kind: kind, Path: path}
	if _, ok := seen[repair]; ok {
		return
	}
	seen[repair] = struct{}{}
	*repairs = append(*repairs, repair)
}

func (state *MirrorState) emitDerivedSiblings(repairs *[]Repair, seen map[Repair]struct{}, parent *MirrorNode, exclude string) {
	for _, childPath := range parent.Children {
		if childPath == exclude {
			continue
		}
		child, ok := state.nodes[childPath]
		if !ok || child.Defunct || !child.HasDerivedPosition {
			continue
		}
		appendRepair(repairs, seen, RepairRefetchAttributes, childPath)
	}
}

func (state *MirrorState) isAncestor(ancestor, nodePath string) bool {
	visited := make(map[string]struct{})
	current := nodePath
	for current != "" {
		if current == ancestor {
			return true
		}
		if _, ok := visited[current]; ok {
			return false
		}
		visited[current] = struct{}{}
		node, ok := state.nodes[current]
		if !ok {
			return false
		}
		current = node.Parent
	}
	return false
}

func (state *MirrorState) pruneSubtree(path string) {
	stack := []string{path}
	visited := make(map[string]struct{})
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, ok := visited[current]; ok {
			continue
		}
		visited[current] = struct{}{}
		node, ok := state.nodes[current]
		if !ok {
			continue
		}
		stack = append(stack, node.Children...)
		delete(state.nodes, current)
	}
}

func (state *MirrorState) pruneDescendants(path string) {
	node, ok := state.nodes[path]
	if !ok {
		return
	}
	children := node.Children
	node.Children = nil
	stack := append([]string(nil), children...)
	visited := map[string]struct{}{path: {}}
	for len(stack) > 0 {
		current := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if _, ok := visited[current]; ok {
			continue
		}
		visited[current] = struct{}{}
		child, ok := state.nodes[current]
		if !ok {
			continue
		}
		stack = append(stack, child.Children...)
		delete(state.nodes, current)
	}
}

// ApplyEvent applies one AT-SPI event to the mirror and returns deduplicated
// repairs in deterministic first-seen order.
func (state *MirrorState) ApplyEvent(event MirrorEvent) []Repair {
	var repairs []Repair
	seen := make(map[Repair]struct{})
	switch event.Kind {
	case EventChildrenAdd:
		parent, ok := state.nodes[event.Path]
		if !ok || parent.Defunct {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		childPath := event.ChildPath
		if childPath == "" {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		if childPath == event.Path || state.isAncestor(childPath, event.Path) {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		if event.Index < 0 || event.Index > len(parent.Children) {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		parentAlreadyHasChild := containsPath(parent.Children, childPath)
		if !parentAlreadyHasChild && len(parent.Children) >= state.limits.MaxChildren {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}

		childNode, childKnown := state.nodes[childPath]
		if childKnown {
			oldParentPath := childNode.Parent
			if oldParentPath != "" && oldParentPath != event.Path {
				if oldParent, ok := state.nodes[oldParentPath]; ok {
					oldParent.Children = removePath(oldParent.Children, childPath)
					state.emitDerivedSiblings(&repairs, seen, oldParent, "")
				}
			}
		}
		if parentAlreadyHasChild {
			parent.Children = removePath(parent.Children, childPath)
		}

		if !childKnown {
			if _, pooled := state.pool[childPath]; pooled && len(state.nodes) < state.limits.MaxNodes {
				if entry, ok := state.consumePool(childPath); ok {
					childNode = newMirrorNode(entry, state.limits.MaxChildren)
					childNode.Path = childPath
					childNode.Parent = event.Path
					childNode.Defunct = false
					childNode.TextStale = false
					state.nodes[childPath] = childNode
					childKnown = true
				}
			}
			if !childKnown {
				appendRepair(&repairs, seen, RepairFetchSubtree, childPath)
			}
		} else {
			childNode.Parent = event.Path
			childNode.Defunct = false
		}

		index := event.Index
		if index > len(parent.Children) {
			index = len(parent.Children)
		}
		parent.Children = insertPath(parent.Children, index, childPath)
		state.emitDerivedSiblings(&repairs, seen, parent, childPath)

	case EventChildrenRemove:
		parent, ok := state.nodes[event.Path]
		if !ok || parent.Defunct {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		found := -1
		for index, childPath := range parent.Children {
			if childPath == event.ChildPath {
				found = index
				break
			}
		}
		if found < 0 {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		if event.Index >= 0 {
			if event.Index >= len(parent.Children) || event.Index != found || parent.Children[event.Index] != event.ChildPath {
				appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
				break
			}
		}
		parent.Children = removePath(parent.Children, event.ChildPath)
		state.pruneSubtree(event.ChildPath)
		state.emitDerivedSiblings(&repairs, seen, parent, "")

	case EventAddAccessible:
		if event.Entry != nil {
			state.addPool(cloneCacheEntry(*event.Entry, state.limits.MaxChildren))
		}

	case EventRemoveAccessible, EventStateDefunct:
		node, ok := state.nodes[event.Path]
		if !ok {
			state.dropPool(event.Path)
			break
		}
		node.Defunct = true
		if node.Parent != "" && node.Parent != event.Path {
			if parent, ok := state.nodes[node.Parent]; ok {
				parent.Children = removePath(parent.Children, event.Path)
				state.emitDerivedSiblings(&repairs, seen, parent, "")
			}
		}
		state.pruneDescendants(event.Path)

	case EventDocumentLoadComplete:
		appendRepair(&repairs, seen, RepairFetchSubtree, event.Path)

	case EventTextChanged:
		node, ok := state.nodes[event.Path]
		if !ok || node.Defunct {
			appendRepair(&repairs, seen, RepairRefetchChildren, event.Path)
			break
		}
		node.TextStale = true
		appendRepair(&repairs, seen, RepairRefetchText, event.Path)

	case EventPropertyChanged, EventStateChanged:
		node, ok := state.nodes[event.Path]
		if !ok || node.Defunct {
			appendRepair(&repairs, seen, RepairFetchSubtree, event.Path)
			break
		}
		if node.HasDerivedPosition {
			appendRepair(&repairs, seen, RepairRefetchAttributes, event.Path)
		}
	}
	return repairs
}

// RecordRepairFailure adds a failed repair to the pending retry queue without
// changing any mirror node state.
func (state *MirrorState) RecordRepairFailure(repair Repair) {
	if _, ok := state.pending[repair]; ok {
		return
	}
	state.pending[repair] = struct{}{}
	state.pendingOrder = append(state.pendingOrder, repair)
}

// PendingRepairs returns deduplicated repairs waiting for retry.
func (state *MirrorState) PendingRepairs() []Repair {
	if len(state.pendingOrder) == 0 {
		return nil
	}
	return append([]Repair(nil), state.pendingOrder...)
}

// ClearRepairFailure removes one repair from the pending retry queue.
func (state *MirrorState) ClearRepairFailure(repair Repair) {
	if _, ok := state.pending[repair]; !ok {
		return
	}
	delete(state.pending, repair)
	kept := state.pendingOrder[:0]
	for _, pending := range state.pendingOrder {
		if pending != repair {
			kept = append(kept, pending)
		}
	}
	state.pendingOrder = kept
}
