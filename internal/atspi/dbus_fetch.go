// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	// DefaultBatchInFlight stays below the D-Bus daemon's default limit of
	// 128 pending replies.
	DefaultBatchInFlight      = 64
	MaxBatchInFlight          = 128
	DefaultDBusCallTimeout    = time.Second
	CacheInterface            = "org.a11y.atspi.Cache"
	CachePath                 = "/org/a11y/atspi/cache"
	CacheGetItemsMethod       = "org.a11y.atspi.Cache.GetItems"
	atspiCacheItemFieldCount       = 10
	atspiLegacyCacheItemFieldCount = 9
	atspiObjectReferenceField      = 2
)

var (
	ErrDBusUnanswered   = errors.New("AT-SPI D-Bus call unanswered")
	ErrInvalidCacheItem = errors.New("invalid AT-SPI cache item")
)

// DBusObjRef identifies an accessible object on the AT-SPI bus.
type DBusObjRef struct {
	BusName string
	Path    dbus.ObjectPath
}

// CacheItem is one entry returned by org.a11y.atspi.Cache.GetItems.
type CacheItem struct {
	Object        DBusObjRef
	Application   DBusObjRef
	Parent        DBusObjRef
	IndexInParent int32
	ChildCount    int32
	Children      []DBusObjRef
	Interfaces    []string
	Name          string
	Role          uint32
	Description   string
	States        []uint32
}

// DBusCall describes one method invocation on the AT-SPI bus.
type DBusCall struct {
	BusName string
	Path    dbus.ObjectPath
	Method  string
	Args    []any
}

// DBusBatchResult is the outcome of one call in a batch.
type DBusBatchResult struct {
	Values     []any
	Err        error
	Unanswered bool
}

// DBusCaller performs AT-SPI D-Bus method calls.
type DBusCaller interface {
	Call(ctx context.Context, call DBusCall) ([]any, error)
}

// GodbusCaller adapts a godbus connection to DBusCaller.
type GodbusCaller struct {
	Conn *dbus.Conn
}

// Call invokes call on the wrapped connection.
func (c GodbusCaller) Call(ctx context.Context, call DBusCall) ([]any, error) {
	if c.Conn == nil {
		return nil, errors.New("AT-SPI D-Bus connection is nil")
	}
	reply := c.Conn.Object(call.BusName, call.Path).CallWithContext(ctx, call.Method, 0, call.Args...)
	if reply.Err != nil {
		return nil, reply.Err
	}
	return reply.Body, nil
}

// NormalizeBatchInFlight clamps a requested in-flight limit to the supported
// range.
func NormalizeBatchInFlight(inFlight int) int {
	if inFlight <= 0 {
		return DefaultBatchInFlight
	}
	if inFlight > MaxBatchInFlight {
		return MaxBatchInFlight
	}
	return inFlight
}

// BatchCall runs calls concurrently with a bounded number in flight and
// returns their results in the same order as calls.
func BatchCall(ctx context.Context, caller DBusCaller, calls []DBusCall, inFlight int, perCallTimeout time.Duration) []DBusBatchResult {
	results := make([]DBusBatchResult, len(calls))
	if len(calls) == 0 {
		return results
	}
	timeout := perCallTimeout
	if timeout <= 0 {
		timeout = DefaultDBusCallTimeout
	}
	if len(calls) == 1 {
		results[0] = invokeDBusCall(ctx, caller, calls[0], timeout)
		return results
	}
	limit := NormalizeBatchInFlight(inFlight)
	if limit > len(calls) {
		limit = len(calls)
	}
	jobs := make(chan int)
	var workers sync.WaitGroup
	workers.Add(limit)
	for range limit {
		go func() {
			defer workers.Done()
			for index := range jobs {
				results[index] = invokeDBusCall(ctx, caller, calls[index], timeout)
			}
		}()
	}
	for index := range calls {
		if err := ctx.Err(); err != nil {
			results[index] = unansweredDBusResult(err)
			continue
		}
		select {
		case <-ctx.Done():
			results[index] = unansweredDBusResult(ctx.Err())
		case jobs <- index:
		}
	}
	close(jobs)
	workers.Wait()
	return results
}

func invokeDBusCall(ctx context.Context, caller DBusCaller, call DBusCall, timeout time.Duration) DBusBatchResult {
	if err := ctx.Err(); err != nil {
		return unansweredDBusResult(err)
	}
	if caller == nil {
		return DBusBatchResult{Err: errors.New("AT-SPI D-Bus caller is nil")}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	values, err := caller.Call(callCtx, call)
	if err == nil {
		return DBusBatchResult{Values: values}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return unansweredDBusResult(err)
	}
	return DBusBatchResult{Err: err}
}

func unansweredDBusResult(err error) DBusBatchResult {
	return DBusBatchResult{
		Err:        errors.Join(ErrDBusUnanswered, err),
		Unanswered: true,
	}
}

// DecodeCacheItems decodes the item list returned by Cache.GetItems. It also
// accepts the single-array return argument wrapper produced when decoding a
// full GetItems reply body.
func DecodeCacheItems(raw []any) ([]CacheItem, error) {
	entries := raw
	if len(raw) == 1 {
		if inner, ok := raw[0].([]any); ok && !isCacheItemTuple(inner) {
			entries = inner
		}
	}
	items := make([]CacheItem, len(entries))
	for index, entry := range entries {
		item, err := decodeCacheItem(entry)
		if err != nil {
			return nil, fmt.Errorf("%w: item %d: %w", ErrInvalidCacheItem, index, err)
		}
		items[index] = item
	}
	return items, nil
}

func isCacheItemTuple(value []any) bool {
	if len(value) != atspiCacheItemFieldCount && len(value) != atspiLegacyCacheItemFieldCount {
		return false
	}
	object, ok := value[0].([]any)
	return ok && len(object) == atspiObjectReferenceField
}

func decodeCacheItem(raw any) (CacheItem, error) {
	fields, ok := raw.([]any)
	if !ok {
		return CacheItem{}, fmt.Errorf("item has type %T, want tuple", raw)
	}
	if len(fields) != atspiCacheItemFieldCount && len(fields) != atspiLegacyCacheItemFieldCount {
		return CacheItem{}, fmt.Errorf("item has %d fields, want %d or %d", len(fields), atspiCacheItemFieldCount, atspiLegacyCacheItemFieldCount)
	}
	object, err := decodeDBusObjRef(fields[0])
	if err != nil {
		return CacheItem{}, fmt.Errorf("object: %w", err)
	}
	application, err := decodeDBusObjRef(fields[1])
	if err != nil {
		return CacheItem{}, fmt.Errorf("application: %w", err)
	}
	parent, err := decodeDBusObjRef(fields[2])
	if err != nil {
		return CacheItem{}, fmt.Errorf("parent: %w", err)
	}
	var (
		indexInParent int32
		childCount    int32
		children      []DBusObjRef
		tailOffset    int
	)
	if len(fields) == atspiCacheItemFieldCount {
		indexInParent, ok = fields[3].(int32)
		if !ok {
			return CacheItem{}, fmt.Errorf("index in parent has type %T, want int32", fields[3])
		}
		childCount, ok = fields[4].(int32)
		if !ok {
			return CacheItem{}, fmt.Errorf("child count has type %T, want int32", fields[4])
		}
		tailOffset = 5
	} else {
		children, err = decodeDBusObjRefSlice(fields[3])
		if err != nil {
			return CacheItem{}, fmt.Errorf("children: %w", err)
		}
		indexInParent = -1
		childCount = int32(len(children))
		tailOffset = 4
	}
	interfaces, ok := fields[tailOffset].([]string)
	if !ok {
		return CacheItem{}, fmt.Errorf("interfaces have type %T, want []string", fields[tailOffset])
	}
	name, ok := fields[tailOffset+1].(string)
	if !ok {
		return CacheItem{}, fmt.Errorf("name has type %T, want string", fields[tailOffset+1])
	}
	role, ok := fields[tailOffset+2].(uint32)
	if !ok {
		return CacheItem{}, fmt.Errorf("role has type %T, want uint32", fields[tailOffset+2])
	}
	description, ok := fields[tailOffset+3].(string)
	if !ok {
		return CacheItem{}, fmt.Errorf("description has type %T, want string", fields[tailOffset+3])
	}
	states, ok := fields[tailOffset+4].([]uint32)
	if !ok {
		return CacheItem{}, fmt.Errorf("states have type %T, want []uint32", fields[tailOffset+4])
	}
	return CacheItem{
		Object:        object,
		Application:   application,
		Parent:        parent,
		IndexInParent: indexInParent,
		ChildCount:    childCount,
		Children:      children,
		Interfaces:    interfaces,
		Name:          name,
		Role:          role,
		Description:   description,
		States:        states,
	}, nil
}

func decodeDBusObjRefSlice(raw any) ([]DBusObjRef, error) {
	switch entries := raw.(type) {
	case []any:
		refs := make([]DBusObjRef, len(entries))
		for index, entry := range entries {
			ref, err := decodeDBusObjRef(entry)
			if err != nil {
				return nil, fmt.Errorf("child %d: %w", index, err)
			}
			refs[index] = ref
		}
		return refs, nil
	case [][]any:
		refs := make([]DBusObjRef, len(entries))
		for index, entry := range entries {
			ref, err := decodeDBusObjRef(entry)
			if err != nil {
				return nil, fmt.Errorf("child %d: %w", index, err)
			}
			refs[index] = ref
		}
		return refs, nil
	default:
		return nil, fmt.Errorf("children have type %T, want []any or [][]any", raw)
	}
}

func decodeDBusObjRef(raw any) (DBusObjRef, error) {
	tuple, ok := raw.([]any)
	if !ok {
		return DBusObjRef{}, fmt.Errorf("reference has type %T, want tuple", raw)
	}
	if len(tuple) != atspiObjectReferenceField {
		return DBusObjRef{}, fmt.Errorf("reference has %d fields, want %d", len(tuple), atspiObjectReferenceField)
	}
	busName, ok := tuple[0].(string)
	if !ok {
		return DBusObjRef{}, fmt.Errorf("bus name has type %T, want string", tuple[0])
	}
	path, ok := tuple[1].(dbus.ObjectPath)
	if !ok {
		return DBusObjRef{}, fmt.Errorf("path has type %T, want dbus.ObjectPath", tuple[1])
	}
	return DBusObjRef{BusName: busName, Path: path}, nil
}

// FetchCacheItems retrieves the complete AT-SPI cache from busName.
func FetchCacheItems(ctx context.Context, conn *dbus.Conn, busName string) ([]CacheItem, error) {
	if conn == nil {
		return nil, errors.New("AT-SPI D-Bus connection is nil")
	}
	caller := GodbusCaller{Conn: conn}
	values, err := caller.Call(ctx, DBusCall{
		BusName: busName,
		Path:    dbus.ObjectPath(CachePath),
		Method:  CacheGetItemsMethod,
	})
	if err != nil {
		return nil, err
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetItems returned %d values", ErrInvalidCacheItem, len(values))
	}
	switch raw := values[0].(type) {
	case nil:
		return []CacheItem{}, nil
	case []any:
		return DecodeCacheItems(raw)
	case [][]any:
		items := make([]CacheItem, len(raw))
		for index := range raw {
			item, err := decodeCacheItem(raw[index])
			if err != nil {
				return nil, fmt.Errorf("%w: item %d: %w", ErrInvalidCacheItem, index, err)
			}
			items[index] = item
		}
		return items, nil
	default:
		return nil, fmt.Errorf("%w: GetItems result has type %T", ErrInvalidCacheItem, values[0])
	}
}

// DialP2P connects directly to a peer-to-peer AT-SPI D-Bus address and
// authenticates without sending Hello to a bus daemon.
//
// ctx bounds only the dial and authentication attempts; canceling ctx after
// DialP2P returns does not close the returned connection.
func DialP2P(ctx context.Context, address string) (*dbus.Conn, error) {
	if strings.TrimSpace(address) == "" {
		return nil, errors.New("AT-SPI D-Bus address is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	conn, err := dialDBusConn(ctx, address)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	authDone := make(chan error, 1)
	go func() {
		authDone <- conn.Auth(nil)
	}()
	select {
	case <-ctx.Done():
		_ = conn.Close()
		<-authDone
		return nil, ctx.Err()
	case err := <-authDone:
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

func dialDBusConn(ctx context.Context, address string) (*dbus.Conn, error) {
	if unixAddr, ok := parseUnixDBusAddress(address); ok {
		var dialer net.Dialer
		netConn, err := dialer.DialContext(ctx, "unix", unixAddr)
		if err != nil {
			return nil, err
		}
		if err := ctx.Err(); err != nil {
			_ = netConn.Close()
			return nil, err
		}
		conn, err := dbus.NewConn(netConn)
		if err != nil {
			_ = netConn.Close()
			return nil, err
		}
		return conn, nil
	}
	type dialResult struct {
		conn *dbus.Conn
		err  error
	}
	dialed := make(chan dialResult, 1)
	go func() {
		conn, err := dbus.Dial(address)
		dialed <- dialResult{conn: conn, err: err}
	}()
	select {
	case <-ctx.Done():
		go func() {
			result := <-dialed
			if result.conn != nil {
				_ = result.conn.Close()
			}
		}()
		return nil, ctx.Err()
	case result := <-dialed:
		if result.err != nil {
			if result.conn != nil {
				_ = result.conn.Close()
			}
			return nil, result.err
		}
		return result.conn, nil
	}
}

func parseUnixDBusAddress(address string) (string, bool) {
	trimmed := strings.TrimSpace(address)
	if !strings.HasPrefix(trimmed, "unix:") || strings.Contains(trimmed, ";") {
		return "", false
	}
	params := strings.TrimPrefix(trimmed, "unix:")
	for _, pair := range strings.Split(params, ",") {
		key, rawVal, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		val, err := url.PathUnescape(rawVal)
		if err != nil {
			return "", false
		}
		switch key {
		case "path":
			if val == "" {
				return "", false
			}
			return val, true
		case "abstract":
			if val == "" {
				return "", false
			}
			return "@" + val, true
		}
	}
	return "", false
}
