// Cthulhu screen reader.
// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"time"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

const eventQueueCapacity = 64

const maxStashedDocuments = 3

const providerHungCooldown = 2 * time.Second

const (
	FocusEvent                 = "focus:"
	FocusedStateEvent          = "object:state-changed:focused"
	WindowActivatedEvent       = "window:activate"
	WindowDeactivatedEvent     = "window:deactivate"
	WindowDestroyedEvent       = "window:destroy"
	WindowCreateEvent          = "window:create"
	CaretEvent                 = "object:text-caret-moved"
	MouseButtonEvent           = "mouse:button"
	TextSelectionChangedEvent  = "object:text-selection-changed"
	TextInsertedEvent          = "object:text-changed:insert"
	TextDeletedEvent           = "object:text-changed:delete"
	ValueChangedEvent          = "object:value-changed"
	AccessibleValueEvent       = "object:property-change:accessible-value"
	AccessibleNameEvent        = "object:property-change:accessible-name"
	ActiveDescendantEvent      = "object:active-descendant-changed"
	SelectionChangedEvent      = "object:selection-changed"
	SelectedStateEvent         = "object:state-changed:selected"
	ChildrenChangedEvent       = "object:children-changed"
	ChildrenAddedEvent         = "object:children-changed:add"
	ChildrenRemovedEvent       = "object:children-changed:remove"
	DefunctStateEvent          = "object:state-changed:defunct"
	BoundsChangedEvent         = "object:bounds-changed"
	VisibleStateEvent          = "object:state-changed:visible"
	ShowingStateEvent          = "object:state-changed:showing"
	TextBoundsChangedEvent     = "object:text-bounds-changed"
	TextAttributesChangedEvent = "object:text-attributes-changed"
	DocumentReloadEvent        = "document:reload"
	DocumentLoadCompleteEvent  = "document:load-complete"
	DocumentLoadStoppedEvent   = "document:load-stopped"
	BusyStateEvent             = "object:state-changed:busy"
	AnnouncementEvent          = "object:announcement"
)

var eventTypes = []string{
	FocusEvent,
	FocusedStateEvent,
	WindowActivatedEvent,
	WindowDeactivatedEvent,
	WindowDestroyedEvent,
	WindowCreateEvent,
	CaretEvent,
	TextSelectionChangedEvent,
	TextInsertedEvent,
	TextDeletedEvent,
	ValueChangedEvent,
	AccessibleValueEvent,
	AccessibleNameEvent,
	ActiveDescendantEvent,
	SelectionChangedEvent,
	ChildrenChangedEvent,
	DefunctStateEvent,
	BoundsChangedEvent,
	VisibleStateEvent,
	ShowingStateEvent,
	TextBoundsChangedEvent,
	TextAttributesChangedEvent,
	DocumentReloadEvent,
	DocumentLoadCompleteEvent,
	DocumentLoadStoppedEvent,
	BusyStateEvent,
	AnnouncementEvent,
	"object:state-changed:checked",
	"object:state-changed:expanded",
	"object:state-changed:indeterminate",
	"object:state-changed:invalid-entry",
	"object:state-changed:pressed",
	"object:state-changed:read-only",
	"object:state-changed:editable",
	"object:state-changed:required",
	SelectedStateEvent,
	"object:state-changed:sensitive",
	"object:state-changed:visited",
	MouseButtonEvent,
}

// PointReview is copied metadata for the accessible at a screen point.
// Text ranges are optional and never include password contents.
type PointReview struct {
	Snapshot   Snapshot
	Window     ObjectID
	Word, Line string
	LineStart  int
	Offset     int // native text offset at the pointer, or -1
}

type AccessibleAction struct{ Name, Label string }

type ActionTarget struct {
	Object, Window, Focus ObjectID
	Epoch                 uint64
	Role                  string
}

type ActionSet struct {
	Target  ActionTarget
	Actions []AccessibleAction
}

// BrailleRoute refers to the exact source span which produced the display.
// Revalidate it on the GLib thread so edits or focus changes cannot route a
// delayed hardware key into different content.
type BrailleRoute struct {
	Focus         ObjectID
	Position      ObjectReference // Valid only for document browse routing.
	Line          string
	Start, Offset int
}

// CharacterAttributes is a copy of the current AT-SPI text attribute run.
// Native handles remain on the GLib thread.
type CharacterAttributes struct {
	Object ObjectID
	Values map[string]string
}

type TransferItem struct{ Text, Path string }

// ForegroundTitle binds copied title metadata to the foreground ownership epoch.
type ForegroundTitle struct {
	Title xorg.WindowTitle
	Epoch uint64
}
