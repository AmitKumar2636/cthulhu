// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"fmt"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

// DefaultEventTypes returns a fresh copy of the AT-SPI event type list
// subscribed by the legacy adapter.
func DefaultEventTypes() []string {
	return append([]string(nil), eventTypes...)
}

// DecodeGoEvent converts a decoded D-Bus ATSPIEvent into an owned atspi.Event
// without touching CGo or live D-Bus objects.
//
// It preserves Event.Captured, canonicalizes object change event types (saving
// the raw spelling in NativeType when normalized), preserves single-character
// whitespace delimiters and original range metadata for text-inserted/deleted
// events via NewEventWithPayload, handles non-string any_data variants safely,
// sanitizes/truncates non-text fields to maxSnapshotFieldLength, and preserves
// the source ObjectID (falling back to AppBusName when Source.BusName is empty).
// Event has no Detail2 field; wire Detail2 remains available on ATSPIEvent.
func DecodeGoEvent(raw ATSPIEvent, captured time.Time) (Event, error) {
	rawType := raw.Type
	if rawType == "" && raw.Interface != "" && raw.Member != "" {
		rawType = ATSPIEventType(raw.Interface, raw.Member, "")
	}
	rawType = sanitizeSnapshotField(rawType)
	if rawType == "" {
		return Event{}, fmt.Errorf("%w: empty AT-SPI event type", ErrWireMalformed)
	}

	sourceBus := raw.Source.BusName
	if sourceBus == "" {
		sourceBus = raw.AppBusName
	}
	if sourceBus == "" {
		if propBus, ok := stringProperty(raw.Properties, "app-dbus-name"); ok {
			sourceBus = propBus
		}
	}

	source := Snapshot{
		BusName: sanitizeSnapshotField(sourceBus),
		Path:    sanitizeSnapshotField(string(raw.Source.Path)),
	}
	if raw.HasPID && raw.PID > 0 {
		source.ApplicationPID = int(raw.PID)
	}

	payload := ""
	if text, ok := unwrapVariant(raw.AnyData).(string); ok {
		payload = text
	}

	originPath := source.Path
	event := NewEventWithPayload(rawType, source, payload)
	event.OriginPath = originPath
	event.Detail1 = int(raw.Detail1)
	event.Captured = captured
	if event.Type == ActiveDescendantEvent {
		if childID, ok := extractEventObjectRef(raw.AnyData, source.BusName); ok {
			event.Source.BusName = sanitizeSnapshotField(childID.BusName)
			event.Source.Path = sanitizeSnapshotField(childID.Path)
		}
	}

	topLevelPath := string(raw.TopLevelObjectPath)
	if topLevelPath == "" {
		if propPath, ok := stringProperty(raw.Properties, "toplevel-object-path"); ok {
			topLevelPath = propPath
		}
	}
	if topLevelPath != "" {
		if windowID := NewObjectID(source.BusName, topLevelPath); windowID.Valid() {
			event.Window = windowID
		}
	}
	return event, nil
}

// MirrorEventFromATSPI maps wire AT-SPI events into MirrorEvent values suitable
// for AccessibleTree.ApplyMirrorEvent. Events that do not mutate tree or
// semantic mirror state return ok == false.
func MirrorEventFromATSPI(raw ATSPIEvent) (MirrorEvent, bool) {
	rawType := raw.Type
	if rawType == "" && raw.Interface != "" && raw.Member != "" {
		rawType = ATSPIEventType(raw.Interface, raw.Member, "")
	}
	rawType = sanitizeSnapshotField(rawType)
	sourcePath := sanitizeSnapshotField(string(raw.Source.Path))
	if rawType == "" || sourcePath == "" {
		return MirrorEvent{}, false
	}

	switch {
	case isGoDocumentLifecycleEvent(rawType):
		return MirrorEvent{Kind: EventDocumentLoadComplete, Path: sourcePath}, true
	case matchesEventKind(rawType, ChildrenAddedEvent):
		return MirrorEvent{
			Kind:      EventChildrenAdd,
			Path:      sourcePath,
			ChildPath: extractEventChildPath(raw.AnyData),
			Index:     int(raw.Detail1),
		}, true
	case matchesEventKind(rawType, ChildrenRemovedEvent):
		return MirrorEvent{
			Kind:      EventChildrenRemove,
			Path:      sourcePath,
			ChildPath: extractEventChildPath(raw.AnyData),
			Index:     int(raw.Detail1),
		}, true
	case rawType == DefunctStateEvent:
		if raw.Detail1 == 0 {
			return MirrorEvent{}, false
		}
		return MirrorEvent{Kind: EventStateDefunct, Path: sourcePath}, true
	case matchesEventKind(rawType, TextInsertedEvent),
		matchesEventKind(rawType, TextDeletedEvent),
		rawType == TextAttributesChangedEvent:
		return MirrorEvent{Kind: EventTextChanged, Path: sourcePath}, true
	case rawType == AccessibleNameEvent,
		rawType == ValueChangedEvent,
		rawType == AccessibleValueEvent:
		return MirrorEvent{Kind: EventPropertyChanged, Path: sourcePath}, true
	case isGoSemanticStateEvent(rawType):
		return MirrorEvent{Kind: EventStateChanged, Path: sourcePath}, true
	default:
		return MirrorEvent{}, false
	}
}

func matchesEventKind(eventType, kind string) bool {
	return eventType == kind || strings.HasPrefix(eventType, kind+":")
}

func isGoDocumentLifecycleEvent(eventType string) bool {
	return eventType == DocumentReloadEvent ||
		eventType == DocumentLoadCompleteEvent ||
		eventType == DocumentLoadStoppedEvent
}

func isNonSemanticPropertyChangeEvent(eventType string) bool {
	return (eventType == "object:property-change" || strings.HasPrefix(eventType, "object:property-change:")) &&
		eventType != AccessibleNameEvent &&
		eventType != AccessibleValueEvent
}

func goSnapshotInDocument(snapshot Snapshot) bool {
	for _, ancestors := range [][]Snapshot{snapshot.BrailleContext, snapshot.SpeechContext} {
		for _, anc := range ancestors {
			if anc.Role == "document web" || anc.Role == "document frame" {
				return true
			}
		}
	}
	return false
}

func applyGoFirefoxAutocomplete(snapshot *Snapshot) {
	if snapshot == nil || snapshot.Autocomplete {
		return
	}
	if snapshot.Role == "combo box" && strings.EqualFold(snapshot.ApplicationProcess, "firefox") {
		snapshot.Autocomplete = isFirefoxChromeAutocomplete(*snapshot, goSnapshotInDocument(*snapshot))
	}
}

func isGoSemanticStateEvent(eventType string) bool {
	switch eventType {
	case "object:state-changed:checked",
		"object:state-changed:expanded",
		"object:state-changed:indeterminate",
		"object:state-changed:invalid-entry",
		"object:state-changed:pressed",
		"object:state-changed:read-only",
		"object:state-changed:required",
		SelectedStateEvent,
		"object:state-changed:sensitive",
		"object:state-changed:visited":
		return true
	default:
		return false
	}
}

func stringProperty(properties map[string]any, key string) (string, bool) {
	if len(properties) == 0 {
		return "", false
	}
	raw, ok := properties[key]
	if !ok {
		return "", false
	}
	text, ok := unwrapVariant(raw).(string)
	if !ok || text == "" {
		return "", false
	}
	return text, true
}

func extractEventObjectRef(anyData any, fallbackBus string) (ObjectID, bool) {
	var ref ATSPIObjectReference
	switch value := unwrapVariant(anyData).(type) {
	case ATSPIObjectReference:
		ref = value
	case []any:
		decoded, err := DecodeObjectReference(value)
		if err != nil {
			return ObjectID{}, false
		}
		ref = decoded
	default:
		return ObjectID{}, false
	}
	path := string(ref.Path)
	if path == "" || path == atspiNullObjectPath {
		return ObjectID{}, false
	}
	bus := ref.BusName
	if bus == "" {
		bus = fallbackBus
	}
	id := NewObjectID(bus, path)
	return id, id.Valid()
}

func extractEventChildPath(anyData any) string {
	switch value := unwrapVariant(anyData).(type) {
	case ATSPIObjectReference:
		return sanitizeSnapshotField(string(value.Path))
	case dbus.ObjectPath:
		return sanitizeSnapshotField(string(value))
	case []any:
		ref, err := DecodeObjectReference(value)
		if err != nil {
			return ""
		}
		return sanitizeSnapshotField(string(ref.Path))
	case string:
		return sanitizeSnapshotField(value)
	default:
		return ""
	}
}
