// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build atspi_purego

package preferences

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"git.stormux.org/storm/cthulhu/internal/glibwake"
	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

const (
	atspiBusService = "org.a11y.Bus"
	atspiBusPath    = "/org/a11y/bus"
	atspiBusIface   = "org.a11y.Bus"
	atspiGetAddress = atspiBusIface + ".GetAddress"

	atspiRegistryService = "org.a11y.atspi.Registry"
	atspiRootPath        = "/org/a11y/atspi/accessible/root"
	atspiAccessibleIface = "org.a11y.atspi.Accessible"
	atspiGetChildren     = atspiAccessibleIface + ".GetChildren"

	dbusService       = "org.freedesktop.DBus"
	dbusPath          = "/org/freedesktop/DBus"
	dbusGetConnPID    = dbusService + ".GetConnectionUnixProcessID"
	dbusPropertiesGet = dbusService + ".Properties.Get"

	maxAccessibleApplications = 4096
	atspiListCallTimeout      = 250 * time.Millisecond
	atspiListTotalTimeout     = 5 * time.Second
)

type applicationIdentity struct {
	name string
	pid  int
}

type atspiObjectRef struct {
	BusName string
	Path    dbus.ObjectPath
}

type a11yApplicationClient interface {
	GetChildren(ctx context.Context) ([]atspiObjectRef, error)
	GetName(ctx context.Context, ref atspiObjectRef) (string, error)
	GetPID(ctx context.Context, busName string) (int, error)
	Close() error
}

type dbusA11yClient struct {
	conn *dbus.Conn
}

func dialA11yApplicationClient(ctx context.Context) (*dbusA11yClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	sessionBus, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	defer sessionBus.Close()

	callCtx, cancel := context.WithTimeout(ctx, atspiListCallTimeout)
	defer cancel()
	var address string
	if err := sessionBus.Object(atspiBusService, atspiBusPath).CallWithContext(callCtx, atspiGetAddress, 0).Store(&address); err != nil {
		return nil, err
	}
	if address == "" {
		return nil, errors.New("AT-SPI bus address is empty")
	}
	conn, err := dbus.Connect(address, dbus.WithContext(ctx))
	if err != nil {
		return nil, err
	}
	return &dbusA11yClient{conn: conn}, nil
}

func (c *dbusA11yClient) GetChildren(ctx context.Context) ([]atspiObjectRef, error) {
	var children []atspiObjectRef
	err := c.conn.Object(atspiRegistryService, dbus.ObjectPath(atspiRootPath)).
		CallWithContext(ctx, atspiGetChildren, 0).
		Store(&children)
	if err != nil {
		return nil, err
	}
	return children, nil
}

func (c *dbusA11yClient) GetName(ctx context.Context, ref atspiObjectRef) (string, error) {
	var variant dbus.Variant
	err := c.conn.Object(ref.BusName, ref.Path).
		CallWithContext(ctx, dbusPropertiesGet, 0, atspiAccessibleIface, "Name").
		Store(&variant)
	if err != nil {
		return "", err
	}
	name, ok := variant.Value().(string)
	if !ok {
		return "", fmt.Errorf("unexpected AT-SPI Name property type %T", variant.Value())
	}
	return name, nil
}

func (c *dbusA11yClient) GetPID(ctx context.Context, busName string) (int, error) {
	var pid uint32
	err := c.conn.Object(dbusService, dbus.ObjectPath(dbusPath)).
		CallWithContext(ctx, dbusGetConnPID, 0, busName).
		Store(&pid)
	if err != nil {
		return 0, err
	}
	return int(pid), nil
}

func (c *dbusA11yClient) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

func readProcessComm(pid int) string {
	if pid <= 0 {
		return ""
	}
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(content))
}

func listAccessibleApplications(ctx context.Context, client a11yApplicationClient, readComm func(pid int) string) ([]applicationIdentity, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		return nil, errors.New("AT-SPI application client is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	childrenCtx, cancelChildren := context.WithTimeout(ctx, atspiListCallTimeout)
	children, err := client.GetChildren(childrenCtx)
	cancelChildren()
	if err != nil {
		return nil, err
	}
	if len(children) > maxAccessibleApplications {
		children = children[:maxAccessibleApplications]
	}

	pidsByBus := make(map[string]int, len(children))
	var applications []applicationIdentity
	for _, child := range children {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if child.BusName == "" || child.Path == "" {
			continue
		}

		nameCtx, cancelName := context.WithTimeout(ctx, atspiListCallTimeout)
		name, nameErr := client.GetName(nameCtx, child)
		cancelName()
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if nameErr != nil {
			name = ""
		}
		name = strings.TrimSpace(name)

		pid, cached := pidsByBus[child.BusName]
		if !cached {
			pidCtx, cancelPID := context.WithTimeout(ctx, atspiListCallTimeout)
			resolvedPID, pidErr := client.GetPID(pidCtx, child.BusName)
			cancelPID()
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if pidErr == nil && resolvedPID > 0 {
				pid = resolvedPID
			}
			pidsByBus[child.BusName] = pid
		}

		if name == "" && pid != 0 && readComm != nil {
			// Match the reader's process-name fallback for nameless providers.
			name = strings.TrimSpace(readComm(pid))
		}
		if name == "" {
			continue
		}
		applications = append(applications, applicationIdentity{name: name, pid: pid})
	}
	return applications, nil
}

func applicationChoices(accessible []applicationIdentity, windows []xorg.ApplicationWindow) []string {
	names := make(map[string]bool)
	byPID := make(map[int]string)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !strings.HasPrefix(strings.ToLower(name), "cthulhu") {
			names[name] = true
		}
	}
	for _, application := range accessible {
		add(application.name)
		if application.pid != 0 {
			byPID[application.pid] = application.name
		}
	}
	for _, window := range windows {
		name := window.Application
		if !window.Wine && byPID[window.PID] != "" {
			name = byPID[window.PID]
		}
		add(name)
	}
	var choices []string
	for name := range names {
		choices = append(choices, name)
	}
	sort.Slice(choices, func(i, j int) bool { return strings.ToLower(choices[i]) < strings.ToLower(choices[j]) })
	return choices
}

func runningApplications() []string {
	ctx, cancel := context.WithTimeout(context.Background(), atspiListTotalTimeout)
	defer cancel()
	var accessible []applicationIdentity
	if client, err := dialA11yApplicationClient(ctx); err == nil {
		defer client.Close()
		if listed, err := listAccessibleApplications(ctx, client, readProcessComm); err == nil {
			accessible = listed
		}
	}
	reader := xorg.OpenForegroundReader()
	defer reader.Close()
	return applicationChoices(accessible, reader.ApplicationWindows())
}

// chooseApplication requires the GTK chooser in native_applications.c, which
// cannot be invoked from this pure-Go file without separating GTK C calls from
// AT-SPI C calls.
func chooseApplication(ctx context.Context, loop *glibwake.Loop, updates <-chan Response, errorsIn <-chan error, output io.Writer) (Response, bool, error) {
	return Response{}, false, errors.New("application chooser is unavailable in atspi_purego build without split GTK chooser")
}
