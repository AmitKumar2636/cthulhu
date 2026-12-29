// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
)

func dialAccessibilityBus(ctx context.Context) (*dbus.Conn, error) {
	return dialAccessibilityBusWithEnv(ctx, os.LookupEnv)
}

func dialAccessibilityBusWithEnv(ctx context.Context, lookupEnv func(string) (string, bool)) (*dbus.Conn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if lookupEnv != nil {
		if raw, ok := lookupEnv("AT_SPI_BUS_ADDRESS"); ok {
			if address := strings.TrimSpace(raw); address != "" {
				return connectDBusWithSetupContext(ctx, address)
			}
		}
	}
	sessionBus, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer sessionBus.Close()
	a11yBusObj := sessionBus.Object("org.a11y.Bus", "/org/a11y/bus")
	var address string
	if err := a11yBusObj.CallWithContext(ctx, "org.a11y.Bus.GetAddress", 0).Store(&address); err != nil {
		return nil, err
	}
	if address == "" {
		return nil, errors.New("AT-SPI bus address is empty")
	}
	// Best-effort enable accessibility in cold sessions (matching at-spi2-core's atspi_init()).
	_ = a11yBusObj.CallWithContext(ctx, "org.freedesktop.DBus.Properties.Set", 0, "org.a11y.Status", "IsEnabled", dbus.MakeVariant(true)).Err
	return connectDBusWithSetupContext(ctx, address)
}

// connectDBusWithSetupContext connects to a message bus address using ctx only
// to bound dial, authentication, and Hello. The returned connection stays open
// after ctx is canceled until the caller closes it.
func connectDBusWithSetupContext(ctx context.Context, address string) (*dbus.Conn, error) {
	conn, err := DialP2P(ctx, address)
	if err != nil {
		return nil, err
	}
	helloDone := make(chan error, 1)
	go func() {
		helloDone <- conn.Hello()
	}()
	select {
	case <-ctx.Done():
		_ = conn.Close()
		<-helloDone
		return nil, ctx.Err()
	case err := <-helloDone:
		if err != nil {
			_ = conn.Close()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, errors.Join(ctxErr, err)
			}
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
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
