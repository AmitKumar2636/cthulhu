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
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

type versionFakeCaller struct {
	fn    func(ctx context.Context, call DBusCall) ([]any, error)
	calls []DBusCall
}

func (f *versionFakeCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	f.calls = append(f.calls, call)
	return f.fn(ctx, call)
}

func TestVersionParseATSPIVersionTriple(t *testing.T) {
	tests := []struct {
		name   string
		raw    string
		want   string
		wantOK bool
	}{
		{name: "standard", raw: "2.62.0", want: "2.62.0", wantOK: true},
		{name: "trimmed", raw: "  2.54.3\n", want: "2.54.3", wantOK: true},
		{name: "leading zeros", raw: "02.04.00", want: "2.4.0", wantOK: true},
		{name: "empty", raw: "", wantOK: false},
		{name: "two components", raw: "2.1", wantOK: false},
		{name: "four components", raw: "2.62.0.1", wantOK: false},
		{name: "fallback banner", raw: "go-atspi/2.0", wantOK: false},
		{name: "prerelease suffix", raw: "2.62.0-rc1", wantOK: false},
		{name: "non numeric", raw: "2.x.0", wantOK: false},
		{name: "negative component", raw: "2.-1.0", wantOK: false},
		{name: "plus sign", raw: "+2.62.0", wantOK: false},
		{name: "empty component", raw: "2..0", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseATSPIVersionTriple(tc.raw)
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("parseATSPIVersionTriple(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestVersionDefaultFallbackIsNumericTriple(t *testing.T) {
	got, ok := parseATSPIVersionTriple(defaultPureGoATSPIVersion)
	if !ok || got != "2.62.0" {
		t.Fatalf("defaultPureGoATSPIVersion = %q parsed as (%q, %v), want (\"2.62.0\", true)", defaultPureGoATSPIVersion, got, ok)
	}
	if baseline := pureGoBaselineVersion(); baseline != defaultPureGoATSPIVersion {
		t.Fatalf("pureGoBaselineVersion() = %q, want %q", baseline, defaultPureGoATSPIVersion)
	}
}

func resetPureGoVersionCacheForTest(t *testing.T) {
	t.Helper()
	pureGoVersionOnce = sync.Once{}
	pureGoVersionCached = ""
	t.Cleanup(func() {
		pureGoVersionOnce = sync.Once{}
		pureGoVersionCached = ""
	})
}

func TestVersionEmptyBusAddressZeroDBusActivation(t *testing.T) {
	resetPureGoVersionCacheForTest(t)

	sockPath := filepath.Join(t.TempDir(), "session-bus.sock")
	listener, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix socket: %v", err)
	}
	var accepted atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	t.Setenv("AT_SPI_BUS_ADDRESS", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+sockPath)

	got := Version()
	if got != defaultPureGoATSPIVersion {
		t.Fatalf("Version() = %q, want %q", got, defaultPureGoATSPIVersion)
	}
	if _, ok := parseATSPIVersionTriple(got); !ok {
		t.Fatalf("Version() = %q is not a valid numeric triple", got)
	}
	if count := accepted.Load(); count != 0 {
		t.Fatalf("expected 0 session D-Bus connection attempts when AT_SPI_BUS_ADDRESS is empty, got %d", count)
	}
}

func TestVersionDetectPureGoATSPIVersionDialBehavior(t *testing.T) {
	t.Run("empty AT_SPI_BUS_ADDRESS never dials", func(t *testing.T) {
		t.Setenv("AT_SPI_BUS_ADDRESS", "")
		got := detectPureGoATSPIVersionWithDial(func(context.Context, string) (*dbus.Conn, error) {
			t.Fatal("dial must not be called when AT_SPI_BUS_ADDRESS is empty")
			return nil, nil
		})
		if got != defaultPureGoATSPIVersion {
			t.Fatalf("detectPureGoATSPIVersionWithDial() = %q, want %q", got, defaultPureGoATSPIVersion)
		}
	})

	t.Run("whitespace AT_SPI_BUS_ADDRESS never dials", func(t *testing.T) {
		t.Setenv("AT_SPI_BUS_ADDRESS", "  \t\n ")
		got := detectPureGoATSPIVersionWithDial(func(context.Context, string) (*dbus.Conn, error) {
			t.Fatal("dial must not be called when AT_SPI_BUS_ADDRESS is whitespace")
			return nil, nil
		})
		if got != defaultPureGoATSPIVersion {
			t.Fatalf("detectPureGoATSPIVersionWithDial() = %q, want %q", got, defaultPureGoATSPIVersion)
		}
	})

	t.Run("set AT_SPI_BUS_ADDRESS dials exact address and falls back on dial error", func(t *testing.T) {
		t.Setenv("AT_SPI_BUS_ADDRESS", "  unix:path=/tmp/test-atspi-bus  ")
		var dialedAddress string
		var sawDeadline bool
		dialCalls := 0
		got := detectPureGoATSPIVersionWithDial(func(ctx context.Context, address string) (*dbus.Conn, error) {
			dialCalls++
			dialedAddress = address
			_, sawDeadline = ctx.Deadline()
			return nil, errors.New("dial failed")
		})
		if dialCalls != 1 {
			t.Fatalf("dialCalls = %d, want 1", dialCalls)
		}
		if dialedAddress != "unix:path=/tmp/test-atspi-bus" {
			t.Fatalf("dialedAddress = %q, want %q", dialedAddress, "unix:path=/tmp/test-atspi-bus")
		}
		if !sawDeadline {
			t.Fatal("expected bounded context deadline when dialing AT_SPI_BUS_ADDRESS")
		}
		if got != defaultPureGoATSPIVersion {
			t.Fatalf("detectPureGoATSPIVersionWithDial() = %q, want %q", got, defaultPureGoATSPIVersion)
		}
	})
}

func TestVersionQueryRegistryVersion(t *testing.T) {
	t.Run("variant triple and bounded timeout", func(t *testing.T) {
		var sawDeadline bool
		caller := &versionFakeCaller{
			fn: func(ctx context.Context, call DBusCall) ([]any, error) {
				deadline, ok := ctx.Deadline()
				if !ok {
					t.Fatal("expected bounded deadline on context")
				}
				sawDeadline = time.Until(deadline) <= atspiVersionQueryTimeout+50*time.Millisecond
				if call.BusName != ATSPIRegistryBusName || string(call.Path) != ATSPIRegistryPath || call.Method != dbusPropertiesGetMethod {
					t.Fatalf("unexpected call target: %+v", call)
				}
				if len(call.Args) != 2 || call.Args[0] != ATSPIRegistryIface || call.Args[1] != "Version" {
					t.Fatalf("unexpected call args: %+v", call.Args)
				}
				return []any{dbus.MakeVariant("2.58.1")}, nil
			},
		}
		got, ok := queryRegistryVersion(context.Background(), caller)
		if !ok || got != "2.58.1" {
			t.Fatalf("queryRegistryVersion() = (%q, %v), want (\"2.58.1\", true)", got, ok)
		}
		if !sawDeadline {
			t.Fatal("expected deadline within atspiVersionQueryTimeout")
		}
	})

	t.Run("plain string triple", func(t *testing.T) {
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return []any{"2.60.4"}, nil
			},
		}
		got, ok := queryRegistryVersion(context.Background(), caller)
		if !ok || got != "2.60.4" {
			t.Fatalf("queryRegistryVersion() = (%q, %v), want (\"2.60.4\", true)", got, ok)
		}
	})

	t.Run("rejects protocol pair", func(t *testing.T) {
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return []any{dbus.MakeVariant("2.1")}, nil
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), caller); ok || got != "" {
			t.Fatalf("queryRegistryVersion() = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("rejects UnknownMethod cleanly", func(t *testing.T) {
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return nil, dbus.Error{
					Name: "org.freedesktop.DBus.Error.UnknownMethod",
					Body: []any{"No such property 'Version'"},
				}
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), caller); ok || got != "" {
			t.Fatalf("queryRegistryVersion(UnknownMethod) = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("rejects uint32 interface spec version", func(t *testing.T) {
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return []any{dbus.MakeVariant(uint32(2))}, nil
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), caller); ok || got != "" {
			t.Fatalf("queryRegistryVersion(uint32) = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("rejects non-string value", func(t *testing.T) {
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return []any{dbus.MakeVariant(int32(262))}, nil
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), caller); ok || got != "" {
			t.Fatalf("queryRegistryVersion() = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("rejects error and wrong arity", func(t *testing.T) {
		errCaller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return nil, errors.New("boom")
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), errCaller); ok || got != "" {
			t.Fatalf("queryRegistryVersion(err) = (%q, %v), want (\"\", false)", got, ok)
		}

		arityCaller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				return []any{"2.62.0", "extra"}, nil
			},
		}
		if got, ok := queryRegistryVersion(context.Background(), arityCaller); ok || got != "" {
			t.Fatalf("queryRegistryVersion(arity) = (%q, %v), want (\"\", false)", got, ok)
		}
	})

	t.Run("nil caller and canceled context", func(t *testing.T) {
		if got, ok := queryRegistryVersion(context.Background(), nil); ok || got != "" {
			t.Fatalf("queryRegistryVersion(nil) = (%q, %v), want (\"\", false)", got, ok)
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		caller := &versionFakeCaller{
			fn: func(context.Context, DBusCall) ([]any, error) {
				t.Fatal("caller must not be invoked with canceled context")
				return nil, nil
			},
		}
		if got, ok := queryRegistryVersion(ctx, caller); ok || got != "" {
			t.Fatalf("queryRegistryVersion(canceled) = (%q, %v), want (\"\", false)", got, ok)
		}
	})
}

func TestVersionStableAcrossCalls(t *testing.T) {
	first := Version()
	second := Version()
	if first != second {
		t.Fatalf("Version() changed across calls: %q vs %q", first, second)
	}
	if _, ok := parseATSPIVersionTriple(first); !ok {
		t.Fatalf("Version() = %q is not a valid numeric triple", first)
	}
}
