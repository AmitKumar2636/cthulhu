// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"

	"github.com/godbus/dbus/v5"
)

func dialAccessibilityBus(ctx context.Context) (*dbus.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sessionBus, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer sessionBus.Close()
	var address string
	if err := sessionBus.Object("org.a11y.Bus", "/org/a11y/bus").CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address); err != nil {
		return nil, err
	}
	if address == "" {
		return nil, errors.New("AT-SPI bus address is empty")
	}
	return dbus.Connect(address, dbus.WithContext(ctx))
}

// IsEchoEditField requires positive editable metadata. Text roles alone also
// describe labels and read-only documents; terminals are not edit fields.
func IsEchoEditField(snapshot Snapshot) bool {
	return snapshot.Editable && !snapshot.ReadOnly && !snapshot.Defunct &&
		snapshot.Role != "password text" && snapshot.Role != "terminal"
}

func admitNativeChild(scheduled map[ObjectID]struct{}, childID ObjectID) bool {
	if _, duplicate := scheduled[childID]; duplicate {
		return false
	}
	scheduled[childID] = struct{}{}
	return true
}

func semanticSnapshotChanged(eventType string) bool {
	if eventType == AccessibleNameEvent || eventType == ValueChangedEvent || eventType == AccessibleValueEvent {
		return true
	}
	switch eventType {
	case "object:state-changed:checked",
		"object:state-changed:expanded",
		"object:state-changed:indeterminate",
		"object:state-changed:invalid-entry",
		"object:state-changed:pressed",
		"object:state-changed:read-only",
		"object:state-changed:required",
		"object:state-changed:selected",
		"object:state-changed:sensitive",
		"object:state-changed:visited":
		return true
	default:
		return false
	}
}

func shouldSpeakEvent(eventType string, detail1 int) bool {
	return eventType != FocusedStateEvent || detail1 == 1
}

func isDocumentLifecycleEvent(eventType string) bool {
	return eventType == DocumentReloadEvent || eventType == DocumentLoadCompleteEvent || eventType == DocumentLoadStoppedEvent
}
