// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"testing"
	"time"
)

func TestDialAccessibilityBusWithEnvUsesTrimmedOverride(t *testing.T) {
	address := startTestDBusDaemon(t)
	// Point the session bus at a nonexistent socket to prove the override
	// connects directly without touching the session bus.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/cthulhu-session-bus")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := dialAccessibilityBusWithEnv(ctx, func(key string) (string, bool) {
		if key == "AT_SPI_BUS_ADDRESS" {
			return "  \t" + address + "\n ", true
		}
		return "", false
	})
	if err != nil {
		t.Fatalf("dialAccessibilityBusWithEnv failed: %v", err)
	}
	defer conn.Close()

	var names []string
	if err := conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus.ListNames", 0).Store(&names); err != nil {
		t.Fatalf("ListNames on overridden bus failed: %v", err)
	}
}

func TestDialAccessibilityBusWithEnvBlankFallsBackToSessionBus(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/cthulhu-session-bus")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	conn, err := dialAccessibilityBusWithEnv(ctx, func(key string) (string, bool) {
		if key == "AT_SPI_BUS_ADDRESS" {
			return "   \t\n", true
		}
		return "", false
	})
	if err == nil {
		_ = conn.Close()
		t.Fatal("expected fallback to session bus to fail with invalid DBUS_SESSION_BUS_ADDRESS")
	}
}
