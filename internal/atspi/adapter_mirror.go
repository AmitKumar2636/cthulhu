// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

import (
	"strconv"
	"strings"
)

func (adapter *Adapter) mirrorState() *MirrorState {
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	if adapter.mirror == nil {
		adapter.mirror = NewMirrorState(DefaultRepairLimits())
	}
	return adapter.mirror
}

// PendingMirrorRepairs returns deduplicated side-effect-free repairs recorded
// by the event-driven mirror that have not yet been cleared.
func (adapter *Adapter) PendingMirrorRepairs() []Repair {
	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	return state.PendingRepairs()
}

// RecordMirrorRepairFailure queues a failed repair for retry without mutating
// any known mirror node state.
func (adapter *Adapter) RecordMirrorRepairFailure(repair Repair) {
	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	state.RecordRepairFailure(repair)
}

// ClearMirrorRepairFailure removes a completed repair from the retry queue.
func (adapter *Adapter) ClearMirrorRepairFailure(repair Repair) {
	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	state.ClearRepairFailure(repair)
}

// SeedMirrorFromTree copies nodes from an owned AccessibleTree into the
// adapter's bounded MirrorState so subsequent AT-SPI events can compute
// targeted repairs and enforce cycle guards without extra native queries.
func (adapter *Adapter) SeedMirrorFromTree(tree *AccessibleTree) int {
	if tree == nil {
		return 0
	}
	tree.mu.RLock()
	entries := make([]CacheEntry, 0, len(tree.nodes))
	for id, entry := range tree.nodes {
		children := make([]string, len(entry.children))
		for index, child := range entry.children {
			children[index] = child.Path
		}
		var attrs map[string]string
		if entry.snapshot.PositionInSet > 0 || entry.snapshot.SetSize > 0 {
			attrs = make(map[string]string, 2)
			if entry.snapshot.PositionInSet > 0 {
				attrs["posinset"] = strconv.Itoa(entry.snapshot.PositionInSet)
			}
			if entry.snapshot.SetSize > 0 {
				attrs["setsize"] = strconv.Itoa(entry.snapshot.SetSize)
			}
		}
		entries = append(entries, CacheEntry{
			Path:       id.Path,
			Parent:     entry.parent.Path,
			Role:       entry.snapshot.Role,
			Children:   children,
			Attributes: attrs,
		})
	}
	tree.mu.RUnlock()

	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	seeded := 0
	for _, entry := range entries {
		if state.Seed(entry) {
			seeded++
		}
	}
	return seeded
}

func (adapter *Adapter) recordMirrorEvent(eventType string, detail1 int, sourceID, childID ObjectID) []Repair {
	var event MirrorEvent
	switch {
	case isDocumentLifecycleEvent(eventType):
		event = MirrorEvent{Kind: EventDocumentLoadComplete, Path: sourceID.Path}
	case strings.HasPrefix(eventType, ChildrenAddedEvent):
		event = MirrorEvent{Kind: EventChildrenAdd, Path: sourceID.Path, ChildPath: childID.Path, Index: detail1}
	case strings.HasPrefix(eventType, ChildrenRemovedEvent):
		event = MirrorEvent{Kind: EventChildrenRemove, Path: sourceID.Path, ChildPath: childID.Path, Index: detail1}
	case eventType == DefunctStateEvent && detail1 != 0:
		event = MirrorEvent{Kind: EventStateDefunct, Path: sourceID.Path}
	case strings.HasPrefix(eventType, TextInsertedEvent) || strings.HasPrefix(eventType, TextDeletedEvent) || eventType == TextAttributesChangedEvent:
		event = MirrorEvent{Kind: EventTextChanged, Path: sourceID.Path}
	case semanticSnapshotChanged(eventType):
		event = MirrorEvent{Kind: EventPropertyChanged, Path: sourceID.Path}
	default:
		return nil
	}
	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	repairs := state.ApplyEvent(event)
	return repairs
}
