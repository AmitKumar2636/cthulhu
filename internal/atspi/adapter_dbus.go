// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	dbusWarmCooldown = 5 * time.Second
	dbusWarmTimeout  = 500 * time.Millisecond

	accessibleGetChildrenMethod = "org.a11y.atspi.Accessible.GetChildren"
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

// getDBusConn returns the adapter's persistent accessibility-bus connection,
// dialing it lazily on first use. The mutex is never held during dialing so a
// background warm cannot stall the GLib thread on lock contention.
func (adapter *Adapter) getDBusConn(ctx context.Context) (*dbus.Conn, error) {
	if adapter == nil {
		return nil, errors.New("AT-SPI adapter is nil")
	}
	adapter.dbusMutex.Lock()
	if adapter.dbusConn != nil {
		conn := adapter.dbusConn
		adapter.dbusMutex.Unlock()
		return conn, nil
	}
	adapter.dbusMutex.Unlock()

	conn, err := dialAccessibilityBus(ctx)
	if err != nil {
		return nil, err
	}
	adapter.dbusMutex.Lock()
	if adapter.dbusConn != nil {
		existing := adapter.dbusConn
		adapter.dbusMutex.Unlock()
		_ = conn.Close()
		return existing, nil
	}
	adapter.dbusConn = conn
	adapter.dbusMutex.Unlock()
	return conn, nil
}

func (adapter *Adapter) dropDBusConn(conn *dbus.Conn) {
	if adapter == nil || conn == nil {
		return
	}
	adapter.dbusMutex.Lock()
	if adapter.dbusConn == conn {
		adapter.dbusConn = nil
	}
	adapter.dbusMutex.Unlock()
	_ = conn.Close()
}

// closeDBusConn closes and forgets the persistent accessibility-bus
// connection. It is safe on a zero-value Adapter.
func (adapter *Adapter) closeDBusConn() {
	if adapter == nil {
		return
	}
	adapter.dbusMutex.Lock()
	conn := adapter.dbusConn
	adapter.dbusConn = nil
	adapter.dbusMutex.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
}

// FetchBusCache retrieves org.a11y.atspi.Cache.GetItems for busName using
// pure-Go godbus without blocking the GLib main loop.
func (adapter *Adapter) FetchBusCache(ctx context.Context, busName string) ([]CacheItem, error) {
	if busName == "" {
		return nil, errors.New("AT-SPI bus name is empty")
	}
	conn, err := adapter.getDBusConn(ctx)
	if err != nil {
		return nil, err
	}
	items, err := FetchCacheItems(ctx, conn, busName)
	if err != nil {
		if !conn.Connected() {
			adapter.dropDBusConn(conn)
		}
		return nil, err
	}
	return items, nil
}

// WarmMirrorFromBus fetches an application's AT-SPI cache in a single bulk
// D-Bus call and seeds the adapter's bounded MirrorState without CGO.
func (adapter *Adapter) WarmMirrorFromBus(ctx context.Context, busName string) (int, error) {
	items, err := adapter.FetchBusCache(ctx, busName)
	if err != nil {
		return 0, err
	}
	index := BuildDBusCacheIndex(items)
	adapter.dbusMutex.Lock()
	if adapter.dbusCache == nil {
		adapter.dbusCache = make(map[string]map[ObjectID]CacheItem)
	}
	adapter.dbusCache[busName] = index
	adapter.dbusMutex.Unlock()

	state := adapter.mirrorState()
	adapter.mirrorMutex.Lock()
	defer adapter.mirrorMutex.Unlock()
	seeded := 0
	for _, item := range items {
		if state.Seed(CacheEntry{
			Path:   string(item.Object.Path),
			Parent: string(item.Parent.Path),
		}) {
			seeded++
		}
	}
	return seeded, nil
}

// BuildDBusCacheIndex indexes bulk cache items by their object identity,
// skipping entries without a usable bus name or path. The result is bounded
// by the default mirror node limit.
func BuildDBusCacheIndex(items []CacheItem) map[ObjectID]CacheItem {
	limit := DefaultRepairLimits().MaxNodes
	index := make(map[ObjectID]CacheItem)
	for _, item := range items {
		if item.Object.BusName == "" || item.Object.Path == "" {
			continue
		}
		id := ObjectID{BusName: item.Object.BusName, Path: string(item.Object.Path)}
		if _, exists := index[id]; !exists && limit > 0 && len(index) >= limit {
			continue
		}
		index[id] = item
	}
	return index
}

// DBusCacheItem returns a cached bulk cache item for id when available.
func (adapter *Adapter) DBusCacheItem(id ObjectID) (CacheItem, bool) {
	if adapter == nil || id.BusName == "" || id.Path == "" {
		return CacheItem{}, false
	}
	adapter.dbusMutex.Lock()
	defer adapter.dbusMutex.Unlock()
	items, ok := adapter.dbusCache[id.BusName]
	if !ok {
		return CacheItem{}, false
	}
	item, ok := items[id]
	return item, ok
}

// PrefetchChildrenBatch fetches Accessible.GetChildren for many objects in one
// bounded concurrent batch. Failed, unanswered, or malformed replies are
// omitted rather than aborting the whole batch.
func (adapter *Adapter) PrefetchChildrenBatch(ctx context.Context, caller DBusCaller, busName string, paths []dbus.ObjectPath, inFlight int, timeout time.Duration) map[dbus.ObjectPath][]dbus.ObjectPath {
	result := make(map[dbus.ObjectPath][]dbus.ObjectPath)
	if len(paths) == 0 || busName == "" {
		return result
	}
	if ctx == nil {
		ctx = context.Background()
	}
	calls := make([]DBusCall, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		calls = append(calls, DBusCall{
			BusName: busName,
			Path:    path,
			Method:  accessibleGetChildrenMethod,
		})
	}
	if len(calls) == 0 {
		return result
	}
	results := BatchCall(ctx, caller, calls, inFlight, timeout)
	for index, batchResult := range results {
		if batchResult.Err != nil || batchResult.Unanswered {
			continue
		}
		children, ok := decodeGetChildrenReply(batchResult.Values)
		if !ok {
			continue
		}
		result[calls[index].Path] = children
	}
	return result
}

func decodeGetChildrenReply(values []any) ([]dbus.ObjectPath, bool) {
	if len(values) == 0 {
		return nil, false
	}
	if len(values) == 1 {
		return decodeChildrenValue(values[0])
	}
	if isDBusChildTuple(values) {
		path, ok := decodeDBusChildTuple(values)
		if !ok {
			return nil, false
		}
		return []dbus.ObjectPath{path}, true
	}
	return decodeChildrenValue(values)
}

func decodeChildrenValue(raw any) ([]dbus.ObjectPath, bool) {
	switch value := raw.(type) {
	case nil:
		return []dbus.ObjectPath{}, true
	case []dbus.ObjectPath:
		children := make([]dbus.ObjectPath, 0, len(value))
		for _, path := range value {
			if path != "" {
				children = append(children, path)
			}
		}
		return children, true
	case []DBusObjRef:
		children := make([]dbus.ObjectPath, 0, len(value))
		for _, ref := range value {
			if ref.Path != "" {
				children = append(children, ref.Path)
			}
		}
		return children, true
	case [][]any:
		children := make([]dbus.ObjectPath, 0, len(value))
		for _, entry := range value {
			if path, ok := decodeDBusChildTuple(entry); ok {
				children = append(children, path)
			}
		}
		return children, true
	case []any:
		if isDBusChildTuple(value) {
			path, ok := decodeDBusChildTuple(value)
			if !ok {
				return []dbus.ObjectPath{}, true
			}
			return []dbus.ObjectPath{path}, true
		}
		children := make([]dbus.ObjectPath, 0, len(value))
		for _, entry := range value {
			if path, ok := decodeDBusChildAny(entry); ok {
				children = append(children, path)
			}
		}
		return children, true
	default:
		return nil, false
	}
}

func decodeDBusChildAny(raw any) (dbus.ObjectPath, bool) {
	switch value := raw.(type) {
	case DBusObjRef:
		if value.Path == "" {
			return "", false
		}
		return value.Path, true
	case *DBusObjRef:
		if value == nil || value.Path == "" {
			return "", false
		}
		return value.Path, true
	case []any:
		return decodeDBusChildTuple(value)
	default:
		return "", false
	}
}

func isDBusChildTuple(raw []any) bool {
	if len(raw) != 2 {
		return false
	}
	if _, ok := raw[0].(string); !ok {
		return false
	}
	switch raw[1].(type) {
	case dbus.ObjectPath, string:
		return true
	default:
		return false
	}
}

func decodeDBusChildTuple(tuple []any) (dbus.ObjectPath, bool) {
	if len(tuple) != 2 {
		return "", false
	}
	busName, ok := tuple[0].(string)
	if !ok || busName == "" {
		return "", false
	}
	switch path := tuple[1].(type) {
	case dbus.ObjectPath:
		if path == "" {
			return "", false
		}
		return path, true
	case string:
		if path == "" {
			return "", false
		}
		return dbus.ObjectPath(path), true
	default:
		return "", false
	}
}

// scheduleBusCacheWarm starts at most one background cache warm per bus and
// enforces a short cooldown. It never waits for D-Bus work on the caller's
// thread.
func (adapter *Adapter) scheduleBusCacheWarm(busName string) bool {
	if adapter == nil || busName == "" || adapter.secure.Load() {
		return false
	}
	now := time.Now()
	adapter.dbusMutex.Lock()
	if adapter.dbusWarmInFlight == nil {
		adapter.dbusWarmInFlight = make(map[string]bool)
	}
	if adapter.dbusWarmLast == nil {
		adapter.dbusWarmLast = make(map[string]time.Time)
	}
	if adapter.dbusWarmInFlight[busName] {
		adapter.dbusMutex.Unlock()
		return false
	}
	if last, ok := adapter.dbusWarmLast[busName]; ok && now.Sub(last) < dbusWarmCooldown {
		adapter.dbusMutex.Unlock()
		return false
	}
	adapter.dbusWarmInFlight[busName] = true
	adapter.dbusWarmLast[busName] = now
	runner := adapter.warmBusFunc
	adapter.dbusMutex.Unlock()
	if runner == nil {
		runner = adapter.WarmMirrorFromBus
	}
	go func() {
		defer func() {
			adapter.dbusMutex.Lock()
			delete(adapter.dbusWarmInFlight, busName)
			adapter.dbusMutex.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), dbusWarmTimeout)
		defer cancel()
		_, _ = runner(ctx, busName)
	}()
	return true
}

// BatchFetchDBus executes a pipelined batch of AT-SPI D-Bus calls over the
// adapter's persistent pure-Go connection with bounded concurrency.
func (adapter *Adapter) BatchFetchDBus(ctx context.Context, calls []DBusCall, inFlight int, perCallTimeout time.Duration) ([]DBusBatchResult, error) {
	if len(calls) == 0 {
		return []DBusBatchResult{}, nil
	}
	conn, err := adapter.getDBusConn(ctx)
	if err != nil {
		return nil, err
	}
	results := BatchCall(ctx, GodbusCaller{Conn: conn}, calls, inFlight, perCallTimeout)
	for _, result := range results {
		if (result.Err != nil || result.Unanswered) && !conn.Connected() {
			adapter.dropDBusConn(conn)
			break
		}
	}
	return results, nil
}

// DialAppP2P connects directly to an application's peer-to-peer AT-SPI D-Bus
// address, bypassing the accessibility bus daemon.
func (adapter *Adapter) DialAppP2P(ctx context.Context, address string) (*dbus.Conn, error) {
	return DialP2P(ctx, address)
}
