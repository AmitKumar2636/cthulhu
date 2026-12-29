// Cthulhu screen reader.
// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version.
//
// This program is distributed in the hope that it will be useful, but WITHOUT
// ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or
// FITNESS FOR A PARTICULAR PURPOSE. See the GNU General Public License for
// more details.
//
// You should have received a copy of the GNU General Public License along with
// this program. If not, see <https://www.gnu.org/licenses/gpl-3.0.html>.

//go:build atspi_purego

package atspi

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const atspiVersionQueryTimeout = 250 * time.Millisecond

var (
	pureGoVersionOnce   sync.Once
	pureGoVersionCached string
)

// pureGoBaselineVersion returns the pure-Go AT-SPI2 protocol fallback used
// when no AT_SPI_BUS_ADDRESS is active or the registry does not expose a
// uint32 "version" property.
func pureGoBaselineVersion() string {
	return GoBackendVersionFallback
}

// Version returns the pure-Go AT-SPI2 backend version string (for example
// "go-atspi/2.0"). Unlike the cgo backend, pure-Go does not link libatspi and
// never fabricates a libatspi patch triple. It is strictly non-activating: it
// never dials the session bus and never calls org.a11y.Bus.GetAddress. When
// AT_SPI_BUS_ADDRESS is already set in the environment, it performs a single
// short, bounded query directly against that bus address for the AT-SPI2
// registry's lowercase uint32 "version" property and falls back to
// GoBackendVersionFallback on any error or missing/zero value. Otherwise it
// returns GoBackendVersionFallback immediately with zero D-Bus traffic.
func Version() string {
	pureGoVersionOnce.Do(func() {
		pureGoVersionCached = detectPureGoATSPIVersion()
	})
	return pureGoVersionCached
}

func detectPureGoATSPIVersion() string {
	return detectPureGoATSPIVersionWithDial(dialPureGoAccessibilityBus)
}

func detectPureGoATSPIVersionWithDial(dial func(ctx context.Context, address string) (*dbus.Conn, error)) string {
	address := strings.TrimSpace(os.Getenv("AT_SPI_BUS_ADDRESS"))
	if address == "" || dial == nil {
		return pureGoBaselineVersion()
	}
	ctx, cancel := context.WithTimeout(context.Background(), atspiVersionQueryTimeout)
	defer cancel()
	conn, err := dial(ctx, address)
	if err != nil || conn == nil {
		return pureGoBaselineVersion()
	}
	defer conn.Close()
	if version, ok := queryRegistryVersion(ctx, GodbusCaller{Conn: conn}); ok {
		return version
	}
	return pureGoBaselineVersion()
}

func dialPureGoAccessibilityBus(ctx context.Context, address string) (*dbus.Conn, error) {
	return dbus.Connect(address, dbus.WithContext(ctx))
}

func queryRegistryVersion(ctx context.Context, caller DBusCaller) (string, bool) {
	if caller == nil {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return "", false
	}
	callCtx, cancel := context.WithTimeout(ctx, atspiVersionQueryTimeout)
	defer cancel()
	values, err := caller.Call(callCtx, DBusCall{
		BusName: ATSPIRegistryBusName,
		Path:    dbus.ObjectPath(ATSPIRegistryPath),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIRegistryIface, "version"},
	})
	if err != nil || len(values) != 1 {
		return "", false
	}
	v, ok := unwrapVariant(values[0]).(uint32)
	if !ok || v == 0 {
		return "", false
	}
	return fmt.Sprintf("go-atspi/%d.0", v), true
}
