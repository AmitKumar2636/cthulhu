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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// defaultPureGoATSPIVersion is the pure-Go AT-SPI2 protocol baseline fallback
// returned when no AT_SPI_BUS_ADDRESS is active in the environment (whereas
// libatspi reports its linked library patch version).
const (
	defaultPureGoATSPIVersion = "2.62.0"
	atspiVersionQueryTimeout  = 250 * time.Millisecond
)

var (
	pureGoVersionOnce   sync.Once
	pureGoVersionCached string
)

// pureGoBaselineVersion returns the pure-Go AT-SPI2 protocol baseline fallback
// used when no AT_SPI_BUS_ADDRESS is active (whereas libatspi reports its
// linked library patch version).
func pureGoBaselineVersion() string {
	return defaultPureGoATSPIVersion
}

// Version returns the AT-SPI version as a numeric major.minor.micro triple.
// When AT_SPI_BUS_ADDRESS is already set in the environment, it performs a
// single short, bounded query directly against that bus address without calling
// org.a11y.Bus.GetAddress or triggering auto-activation of org.a11y.Bus.
// Otherwise it returns defaultPureGoATSPIVersion immediately with zero D-Bus
// traffic.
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
		Args:    []any{ATSPIRegistryIface, "Version"},
	})
	if err != nil || len(values) != 1 {
		return "", false
	}
	raw, ok := unwrapVariant(values[0]).(string)
	if !ok {
		return "", false
	}
	return parseATSPIVersionTriple(raw)
}

func parseATSPIVersionTriple(raw string) (string, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 {
		return "", false
	}
	nums := make([]int, 3)
	for i, part := range parts {
		if part == "" {
			return "", false
		}
		for j := 0; j < len(part); j++ {
			if part[j] < '0' || part[j] > '9' {
				return "", false
			}
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return "", false
		}
		nums[i] = n
	}
	return fmt.Sprintf("%d.%d.%d", nums[0], nums[1], nums[2]), true
}
