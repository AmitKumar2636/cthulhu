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
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	defaultPureGoATSPIVersion = "2.62.0"
	atspiVersionQueryTimeout  = 250 * time.Millisecond
)

var (
	pureGoVersionOnce   sync.Once
	pureGoVersionCached string
)

// Version returns the AT-SPI version as a numeric major.minor.micro triple.
// It performs a single short, bounded query against the AT-SPI registry and
// falls back to defaultPureGoATSPIVersion if the bus or Version property is
// unavailable or not a numeric triple.
func Version() string {
	pureGoVersionOnce.Do(func() {
		pureGoVersionCached = detectPureGoATSPIVersion()
	})
	return pureGoVersionCached
}

func detectPureGoATSPIVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), atspiVersionQueryTimeout)
	defer cancel()
	conn, err := dialPureGoAccessibilityBus(ctx)
	if err != nil {
		return defaultPureGoATSPIVersion
	}
	defer conn.Close()
	if version, ok := queryRegistryVersion(ctx, GodbusCaller{Conn: conn}); ok {
		return version
	}
	return defaultPureGoATSPIVersion
}

func dialPureGoAccessibilityBus(ctx context.Context) (*dbus.Conn, error) {
	if address := strings.TrimSpace(os.Getenv("AT_SPI_BUS_ADDRESS")); address != "" {
		return dbus.Connect(address, dbus.WithContext(ctx))
	}
	sessionBus, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer sessionBus.Close()
	var address string
	if err := sessionBus.Object(ATSPIBusService, dbus.ObjectPath(ATSPIBusPath)).
		CallWithContext(ctx, ATSPIBusIface+".GetAddress", 0).
		Store(&address); err != nil {
		return nil, err
	}
	address = strings.TrimSpace(address)
	if address == "" {
		return nil, errors.New("AT-SPI bus address is empty")
	}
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
