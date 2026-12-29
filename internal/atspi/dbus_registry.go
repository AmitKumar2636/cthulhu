// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	DBusDaemonBusName   = "org.freedesktop.DBus"
	DBusDaemonPath      = "/org/freedesktop/DBus"
	DBusDaemonInterface = "org.freedesktop.DBus"
	DBusAddMatchMethod  = DBusDaemonInterface + ".AddMatch"
	DBusRemoveMatch     = DBusDaemonInterface + ".RemoveMatch"
)

// ErrRegistryClosed is returned when a stopped RegistryClient is reused.
var ErrRegistryClosed = errors.New("AT-SPI registry client is closed")

// ATSPIRegisteredEvent is one (ss) entry returned by GetRegisteredEvents.
type ATSPIRegisteredEvent struct {
	BusName string
	Event   string
}

type registryRegistration struct {
	properties []string
}

// RegistryClient manages event registration, deregistration, and the local
// D-Bus match rules for one accessibility-bus connection.
type RegistryClient struct {
	mu      sync.Mutex
	opLock  chan struct{}
	caller  DBusCaller
	appBus  string
	busName string
	path    dbus.ObjectPath
	timeout time.Duration

	closed     bool
	tornDown   bool
	registered map[string]registryRegistration
	matchCount map[string]int
}

// NewRegistryClient creates a registry client using caller for all D-Bus
// calls. appBus is the application bus name passed to newer registry peers
// and may be empty.
func NewRegistryClient(caller DBusCaller, appBus string) *RegistryClient {
	return &RegistryClient{
		opLock:     make(chan struct{}, 1),
		caller:     caller,
		appBus:     appBus,
		busName:    ATSPIRegistryBusName,
		path:       dbus.ObjectPath(ATSPIRegistryPath),
		timeout:    DefaultDBusCallTimeout,
		registered: make(map[string]registryRegistration),
		matchCount: make(map[string]int),
	}
}

func (client *RegistryClient) acquireOp(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case client.opLock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (client *RegistryClient) releaseOp() {
	<-client.opLock
}

func (client *RegistryClient) call(ctx context.Context, method string, args ...any) ([]any, error) {
	if client == nil {
		return nil, errors.New("AT-SPI registry client is nil")
	}
	return client.callTarget(ctx, client.busName, client.path, method, args...)
}

func (client *RegistryClient) callTarget(ctx context.Context, busName string, path dbus.ObjectPath, method string, args ...any) ([]any, error) {
	if client == nil {
		return nil, errors.New("AT-SPI registry client is nil")
	}
	if client.caller == nil {
		return nil, errors.New("AT-SPI registry D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if client.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, client.timeout)
		defer cancel()
	}
	values, err := client.caller.Call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  method,
		Args:    args,
	})
	if err != nil {
		return nil, WrapDBusError(err)
	}
	return values, nil
}

func (client *RegistryClient) addMatch(ctx context.Context, rule string) error {
	_, err := client.callTarget(ctx, DBusDaemonBusName, dbus.ObjectPath(DBusDaemonPath), DBusAddMatchMethod, rule)
	return err
}

func (client *RegistryClient) removeMatch(ctx context.Context, rule string) error {
	_, err := client.callTarget(ctx, DBusDaemonBusName, dbus.ObjectPath(DBusDaemonPath), DBusRemoveMatch, rule)
	return err
}

// RegisterMatchRule installs and tracks an additional D-Bus match rule (such
// as org.a11y.atspi.Cache or NameOwnerChanged) so Stop removes it cleanly.
// Duplicate registrations increment the reference count without calling AddMatch
// again.
func (client *RegistryClient) RegisterMatchRule(ctx context.Context, rule string) error {
	if client == nil {
		return errors.New("AT-SPI registry client is nil")
	}
	rule = strings.TrimSpace(rule)
	if rule == "" {
		return errors.New("AT-SPI D-Bus match rule is empty")
	}

	client.mu.Lock()
	closed := client.closed
	client.mu.Unlock()
	if closed {
		return ErrRegistryClosed
	}

	if err := client.acquireOp(ctx); err != nil {
		return err
	}
	defer client.releaseOp()

	client.mu.Lock()
	if client.closed {
		client.mu.Unlock()
		return ErrRegistryClosed
	}
	needMatch := client.matchCount[rule] == 0
	client.mu.Unlock()

	if needMatch {
		if err := client.addMatch(ctx, rule); err != nil {
			return err
		}
	}
	client.mu.Lock()
	client.matchCount[rule]++
	client.mu.Unlock()
	return nil
}

func isRegistrySignatureFallbackError(err error) bool {
	kind := ClassifyDBusError(err)
	return kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs
}

func (client *RegistryClient) registerRemote(ctx context.Context, event string, properties []string) error {
	attempts := [][]any{
		{event, properties, client.appBus},
		{event, properties},
		{event},
	}
	var errs []error
	for index, args := range attempts {
		_, err := client.call(ctx, ATSPIRegistryRegisterEvent, args...)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
		if index == len(attempts)-1 || !isRegistrySignatureFallbackError(err) {
			break
		}
	}
	return errors.Join(errs...)
}

func (client *RegistryClient) deregisterRemote(ctx context.Context, event string) error {
	attempts := [][]any{
		{event, client.appBus},
		{event},
	}
	var errs []error
	for index, args := range attempts {
		_, err := client.call(ctx, ATSPIRegistryDeregisterEvent, args...)
		if err == nil {
			return nil
		}
		errs = append(errs, err)
		if index == len(attempts)-1 || !isRegistrySignatureFallbackError(err) {
			break
		}
	}
	return errors.Join(errs...)
}

// RegisterEvent registers one event type and installs the required match
// rule. It is idempotent for an event already registered by this client.
func (client *RegistryClient) RegisterEvent(ctx context.Context, event string, properties []string) error {
	if client == nil {
		return errors.New("AT-SPI registry client is nil")
	}
	event = strings.TrimSpace(event)
	if event == "" {
		return errors.New("AT-SPI registry event type is empty")
	}
	rule, err := ATSPIEventMatchRule(event)
	if err != nil {
		return err
	}
	propertiesCopy := append([]string(nil), properties...)
	if propertiesCopy == nil {
		propertiesCopy = []string{}
	}

	client.mu.Lock()
	closed := client.closed
	client.mu.Unlock()
	if closed {
		return ErrRegistryClosed
	}

	if err := client.acquireOp(ctx); err != nil {
		return err
	}
	defer client.releaseOp()

	client.mu.Lock()
	if client.closed {
		client.mu.Unlock()
		return ErrRegistryClosed
	}
	if _, exists := client.registered[event]; exists {
		client.mu.Unlock()
		return nil
	}
	needMatch := client.matchCount[rule] == 0
	client.mu.Unlock()

	if needMatch {
		if err := client.addMatch(ctx, rule); err != nil {
			return err
		}
		client.mu.Lock()
		client.matchCount[rule]++
		client.mu.Unlock()
	} else {
		client.mu.Lock()
		client.matchCount[rule]++
		client.mu.Unlock()
	}

	if err := client.registerRemote(ctx, event, propertiesCopy); err != nil {
		var rollbackErr error
		client.mu.Lock()
		client.matchCount[rule]--
		removeRule := client.matchCount[rule] <= 0
		if removeRule {
			delete(client.matchCount, rule)
		}
		client.mu.Unlock()
		if removeRule {
			rollbackErr = client.removeMatch(ctx, rule)
		}
		if rollbackErr != nil {
			return errors.Join(err, rollbackErr)
		}
		return err
	}

	client.mu.Lock()
	client.registered[event] = registryRegistration{properties: propertiesCopy}
	client.mu.Unlock()
	return nil
}

// DeregisterEvent removes one event registration and its match rule when no
// other registered event uses that interface.
func (client *RegistryClient) DeregisterEvent(ctx context.Context, event string) error {
	if client == nil {
		return errors.New("AT-SPI registry client is nil")
	}
	event = strings.TrimSpace(event)
	if event == "" {
		return errors.New("AT-SPI registry event type is empty")
	}
	rule, err := ATSPIEventMatchRule(event)
	if err != nil {
		return err
	}

	client.mu.Lock()
	closed := client.closed
	client.mu.Unlock()
	if closed {
		return ErrRegistryClosed
	}

	if err := client.acquireOp(ctx); err != nil {
		return err
	}
	defer client.releaseOp()

	client.mu.Lock()
	if client.closed {
		client.mu.Unlock()
		return ErrRegistryClosed
	}
	if _, exists := client.registered[event]; !exists {
		client.mu.Unlock()
		return nil
	}
	client.mu.Unlock()

	if err := client.deregisterRemote(ctx, event); err != nil {
		return err
	}

	client.mu.Lock()
	delete(client.registered, event)
	remaining := client.matchCount[rule] - 1
	if remaining > 0 {
		client.matchCount[rule] = remaining
		client.mu.Unlock()
		return nil
	}
	// Keep the zero-valued entry on failure so Stop can retry removing it.
	client.matchCount[rule] = 0
	client.mu.Unlock()

	if err := client.removeMatch(ctx, rule); err != nil {
		return err
	}
	client.mu.Lock()
	delete(client.matchCount, rule)
	client.mu.Unlock()
	return nil
}

// GetRegisteredEvents queries the registry's currently registered events.
func (client *RegistryClient) GetRegisteredEvents(ctx context.Context) ([]ATSPIRegisteredEvent, error) {
	if client == nil {
		return nil, errors.New("AT-SPI registry client is nil")
	}
	client.mu.Lock()
	closed := client.closed
	client.mu.Unlock()
	if closed {
		return nil, ErrRegistryClosed
	}
	values, err := client.call(ctx, ATSPIRegistryRegistered)
	if err != nil {
		return nil, err
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetRegisteredEvents returned %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeRegisteredEvents(values[0])
}

// DecodeRegisteredEvents decodes the a(ss) result of GetRegisteredEvents.
func DecodeRegisteredEvents(raw any) ([]ATSPIRegisteredEvent, error) {
	if raw == nil {
		return []ATSPIRegisteredEvent{}, nil
	}
	var entries []any
	switch value := raw.(type) {
	case []ATSPIRegisteredEvent:
		return append([]ATSPIRegisteredEvent(nil), value...), nil
	case []any:
		entries = value
	case [][]any:
		entries = make([]any, len(value))
		for index := range value {
			entries[index] = value[index]
		}
	case [][2]string:
		events := make([]ATSPIRegisteredEvent, 0, len(value))
		for _, entry := range value {
			events = append(events, ATSPIRegisteredEvent{BusName: entry[0], Event: entry[1]})
		}
		return events, nil
	default:
		return nil, fmt.Errorf("%w: registered events have type %T, want a(ss)", ErrWireMalformed, raw)
	}
	events := make([]ATSPIRegisteredEvent, 0, len(entries))
	for index, entry := range entries {
		switch tuple := entry.(type) {
		case []any:
			if len(tuple) != 2 {
				return nil, fmt.Errorf("%w: registered event %d has %d fields, want 2", ErrWireMalformed, index, len(tuple))
			}
			busName, ok := tuple[0].(string)
			if !ok {
				return nil, fmt.Errorf("%w: registered event %d bus name has type %T", ErrWireMalformed, index, tuple[0])
			}
			event, ok := tuple[1].(string)
			if !ok {
				return nil, fmt.Errorf("%w: registered event %d event has type %T", ErrWireMalformed, index, tuple[1])
			}
			events = append(events, ATSPIRegisteredEvent{BusName: busName, Event: event})
		case []string:
			if len(tuple) != 2 {
				return nil, fmt.Errorf("%w: registered event %d has %d fields, want 2", ErrWireMalformed, index, len(tuple))
			}
			events = append(events, ATSPIRegisteredEvent{BusName: tuple[0], Event: tuple[1]})
		case [2]string:
			events = append(events, ATSPIRegisteredEvent{BusName: tuple[0], Event: tuple[1]})
		default:
			return nil, fmt.Errorf("%w: registered event %d has type %T, want tuple", ErrWireMalformed, index, entry)
		}
	}
	return events, nil
}

// ATSPIEventListenerSignal is one EventListenerRegistered/Deregistered
// registry signal payload.
type ATSPIEventListenerSignal struct {
	BusName    string
	Event      string
	Properties []string
}

// DecodeEventListenerRegistered decodes EventListenerRegistered(bus, event,
// properties).
func DecodeEventListenerRegistered(body []any) (ATSPIEventListenerSignal, error) {
	if len(body) != 3 {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerRegistered has %d fields, want 3", ErrWireMalformed, len(body))
	}
	busName, ok := body[0].(string)
	if !ok {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerRegistered bus has type %T", ErrWireMalformed, body[0])
	}
	event, ok := body[1].(string)
	if !ok {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerRegistered event has type %T", ErrWireMalformed, body[1])
	}
	properties, err := decodeStringList(body[2])
	if err != nil {
		return ATSPIEventListenerSignal{}, fmt.Errorf("EventListenerRegistered properties: %w", err)
	}
	return ATSPIEventListenerSignal{BusName: busName, Event: event, Properties: properties}, nil
}

// DecodeEventListenerDeregistered decodes EventListenerDeregistered(bus,
// event).
func DecodeEventListenerDeregistered(body []any) (ATSPIEventListenerSignal, error) {
	if len(body) != 2 {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerDeregistered has %d fields, want 2", ErrWireMalformed, len(body))
	}
	busName, ok := body[0].(string)
	if !ok {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerDeregistered bus has type %T", ErrWireMalformed, body[0])
	}
	event, ok := body[1].(string)
	if !ok {
		return ATSPIEventListenerSignal{}, fmt.Errorf("%w: EventListenerDeregistered event has type %T", ErrWireMalformed, body[1])
	}
	return ATSPIEventListenerSignal{BusName: busName, Event: event}, nil
}

func decodeStringList(raw any) ([]string, error) {
	switch values := raw.(type) {
	case nil:
		return []string{}, nil
	case []string:
		return append([]string(nil), values...), nil
	case []any:
		result := make([]string, 0, len(values))
		for index, value := range values {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%w: string list entry %d has type %T", ErrWireMalformed, index, value)
			}
			result = append(result, text)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%w: string list has type %T", ErrWireMalformed, raw)
	}
}

// RegistrationEvents returns the sorted event types currently registered by
// this client.
func (client *RegistryClient) RegistrationEvents() []string {
	if client == nil {
		return []string{}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	events := make([]string, 0, len(client.registered))
	for event := range client.registered {
		events = append(events, event)
	}
	sort.Strings(events)
	return events
}

// MatchRules returns the sorted local D-Bus match rules currently installed
// by this client.
func (client *RegistryClient) MatchRules() []string {
	if client == nil {
		return []string{}
	}
	client.mu.Lock()
	defer client.mu.Unlock()
	rules := make([]string, 0, len(client.matchCount))
	for rule, count := range client.matchCount {
		if count > 0 {
			rules = append(rules, rule)
		}
	}
	sort.Strings(rules)
	return rules
}

// Stop deregisters all events, removes all installed match rules, and marks
// the client closed. It is safe to call more than once.
func (client *RegistryClient) Stop(ctx context.Context) error {
	if client == nil {
		return nil
	}
	client.mu.Lock()
	client.closed = true
	if client.tornDown {
		client.mu.Unlock()
		return nil
	}
	client.mu.Unlock()

	if err := client.acquireOp(ctx); err != nil {
		return err
	}
	defer client.releaseOp()

	client.mu.Lock()
	if client.tornDown {
		client.mu.Unlock()
		return nil
	}
	events := make([]string, 0, len(client.registered))
	for event := range client.registered {
		events = append(events, event)
	}
	rules := make([]string, 0, len(client.matchCount))
	for rule := range client.matchCount {
		rules = append(rules, rule)
	}
	client.mu.Unlock()

	sort.Strings(events)
	sort.Strings(rules)

	var errs []error
	for _, event := range events {
		if err := client.deregisterRemote(ctx, event); err != nil {
			errs = append(errs, err)
		}
	}
	for _, rule := range rules {
		if err := client.removeMatch(ctx, rule); err != nil {
			errs = append(errs, err)
		}
	}

	client.mu.Lock()
	client.registered = make(map[string]registryRegistration)
	client.matchCount = make(map[string]int)
	client.tornDown = true
	client.mu.Unlock()
	return errors.Join(errs...)
}
