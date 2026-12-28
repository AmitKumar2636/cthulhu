// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	atspiActionGetDescriptionMethod = ATSPIActionIface + ".GetDescription"
	atspiActionDoActionMethod       = ATSPIActionIface + ".DoAction"

	atspiSelectionGetSelectedChild = ATSPISelectionIface + ".GetSelectedChild"
	atspiSelectionIsChildSelected  = ATSPISelectionIface + ".IsChildSelected"
	atspiSelectionSelectChild      = ATSPISelectionIface + ".SelectChild"
	atspiSelectionDeselectChild    = ATSPISelectionIface + ".DeselectChild"

	atspiNullObjectPath = "/org/a11y/atspi/null"

	defaultMaxGoActions     = 64
	maxActionInspectRetries = maxSnapshotAnchorChildInspect
)

var (
	// ErrActionRefused reports that an AT-SPI provider cleanly returned false
	// from Action.DoAction.
	ErrActionRefused = errors.New("AT-SPI action refused")
	// ErrNoPreferredAction reports that an object exposed no eligible action
	// matching the preferred activation policy.
	ErrNoPreferredAction = errors.New("no eligible preferred AT-SPI action")
)

// GoActionInfo describes one AT-SPI Action entry with its wire index and
// sanitized metadata.
type GoActionInfo struct {
	Index       int
	Name        string
	Description string
	KeyBinding  string
}

// GoActionClient performs pure-Go org.a11y.atspi.Action operations backed by
// a *ProviderRegistry or a direct DBusCaller.
type GoActionClient struct {
	Registry    *ProviderRegistry
	Caller      DBusCaller
	CallTimeout time.Duration
	MaxActions  int
}

// NewGoActionClient constructs a GoActionClient with package defaults.
func NewGoActionClient(caller DBusCaller) *GoActionClient {
	return &GoActionClient{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
		MaxActions:  defaultMaxGoActions,
	}
}

// NewGoActionClientWithRegistry constructs a GoActionClient routing calls
// through registry so P2P transports, capability caching, hung cooldowns, and
// generation tracking apply.
func NewGoActionClientWithRegistry(registry *ProviderRegistry) *GoActionClient {
	return &GoActionClient{
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
		MaxActions:  defaultMaxGoActions,
	}
}

func (c *GoActionClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoActionClient) maxActions() int {
	if c == nil || c.MaxActions <= 0 {
		return defaultMaxGoActions
	}
	return c.MaxActions
}

func (c *GoActionClient) call(ctx context.Context, call DBusCall) ([]any, error) {
	if c == nil {
		return nil, errors.New("AT-SPI Go action client is nil")
	}
	return callProviderOrCaller(ctx, c.Registry, c.Caller, c.timeout(), call)
}

// ListActions queries org.a11y.atspi.Action metadata for id, capping the
// number of inspected actions to MaxActions and sanitizing all returned text.
func (c *GoActionClient) ListActions(ctx context.Context, id ObjectID) ([]GoActionInfo, error) {
	if c == nil {
		return nil, errors.New("AT-SPI Go action client is nil")
	}
	if !id.Valid() {
		return nil, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	path := dbus.ObjectPath(id.Path)
	countValues, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIActionIface, "NActions"},
	})
	if err != nil {
		return nil, err
	}
	count, ok := decodeInt32Property(countValues)
	if !ok {
		return nil, fmt.Errorf("%w: Action.NActions returned unexpected value", ErrWireMalformed)
	}
	if count < 0 {
		return nil, fmt.Errorf("%w: negative Action.NActions %d", ErrWireMalformed, count)
	}
	limit := int(count)
	if limit > c.maxActions() {
		limit = c.maxActions()
	}
	actions := make([]GoActionInfo, 0, limit)
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		nameValues, err := c.call(ctx, DBusCall{
			BusName: id.BusName,
			Path:    path,
			Method:  atspiActionGetNameMethod,
			Args:    []any{int32(i)},
		})
		if err != nil {
			return nil, err
		}
		rawName, err := decodeStringReply(nameValues, "Action.GetName")
		if err != nil {
			return nil, err
		}
		name := sanitizeSnapshotField(rawName)
		if name == "" {
			continue
		}
		desc := c.optionalActionString(ctx, id.BusName, path, atspiActionGetDescriptionMethod, int32(i))
		keyBinding := c.optionalActionString(ctx, id.BusName, path, atspiActionGetKeyBindMethod, int32(i))
		actions = append(actions, GoActionInfo{
			Index:       i,
			Name:        name,
			Description: desc,
			KeyBinding:  keyBinding,
		})
	}
	return actions, nil
}

func (c *GoActionClient) optionalActionString(ctx context.Context, busName string, path dbus.ObjectPath, method string, index int32) string {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  method,
		Args:    []any{index},
	})
	if err != nil {
		return ""
	}
	raw, err := decodeStringReply(values, method)
	if err != nil {
		return ""
	}
	return sanitizeSnapshotField(raw)
}

// DoAction invokes Action.DoAction for the given zero-based wire index.
func (c *GoActionClient) DoAction(ctx context.Context, id ObjectID, index int) error {
	if c == nil {
		return errors.New("AT-SPI Go action client is nil")
	}
	if !id.Valid() {
		return fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if index < 0 || index > math.MaxInt32 {
		return fmt.Errorf("%w: invalid action index %d", ErrWireMalformed, index)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  atspiActionDoActionMethod,
		Args:    []any{int32(index)},
	})
	if err != nil {
		return err
	}
	accepted, err := decodeBoolReply(values, "Action.DoAction")
	if err != nil {
		return err
	}
	if !accepted {
		return ErrActionRefused
	}
	return nil
}

// DoPreferredAction selects and executes the highest-priority eligible action
// on id following the repository's document action policy:
// click > click-ancestor > press > jump > open > activate >
// clickAncestor (anchor only) > doDefault (labelled anchor only).
//
// Matching Chromium's rule, doDefault on inert text or on an anchor without a
// passive static/text child offering clickAncestor is never activated.
func (c *GoActionClient) DoPreferredAction(ctx context.Context, id ObjectID, snap Snapshot) (GoActionInfo, error) {
	if c == nil {
		return GoActionInfo{}, errors.New("AT-SPI Go action client is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if snap.Defunct {
		return GoActionInfo{}, ErrStaleObject
	}
	actions, err := c.ListActions(ctx, id)
	if err != nil {
		return GoActionInfo{}, err
	}
	isAnchor := strings.EqualFold(snap.HTMLTag, "a")
	priorities := make([]int, len(actions))
	sawDoDefault := false
	for i, act := range actions {
		p := documentActionDirectPriority(act.Name, isAnchor)
		priorities[i] = p
		if p == 0 && isAnchor && strings.EqualFold(act.Name, "doDefault") {
			sawDoDefault = true
		}
	}

	// Try direct and anchor clickAncestor actions before inspecting children
	// for Chromium's doDefault anchor label rule.
	for wanted := 1; wanted <= 7; wanted++ {
		for i, p := range priorities {
			if p != wanted {
				continue
			}
			err := c.DoAction(ctx, id, actions[i].Index)
			if err == nil {
				return actions[i], nil
			}
			if !errors.Is(err, ErrActionRefused) {
				return GoActionInfo{}, err
			}
		}
	}

	if sawDoDefault {
		labelled, err := c.anchorHasClickLabel(ctx, id)
		if err != nil {
			return GoActionInfo{}, err
		}
		if labelled {
			for _, act := range actions {
				if !strings.EqualFold(act.Name, "doDefault") {
					continue
				}
				err := c.DoAction(ctx, id, act.Index)
				if err == nil {
					return act, nil
				}
				if !errors.Is(err, ErrActionRefused) {
					return GoActionInfo{}, err
				}
			}
		}
	}

	return GoActionInfo{}, ErrNoPreferredAction
}

// anchorHasClickLabel implements Chromium's rule: only an anchor with a
// direct passive static/text child (not focusable, not editable) explicitly
// exposing clickAncestor permits activating doDefault.
func (c *GoActionClient) anchorHasClickLabel(ctx context.Context, id ObjectID) (bool, error) {
	path := dbus.ObjectPath(id.Path)
	countValues, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, "ChildCount"},
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs || kind == DBusErrorObjectMissing {
			return false, nil
		}
		return false, err
	}
	count, ok := decodeInt32Property(countValues)
	if !ok || count <= 0 {
		return false, nil
	}
	limit := int(count)
	if limit > maxActionInspectRetries {
		limit = maxActionInspectRetries
	}
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		childValues, err := c.call(ctx, DBusCall{
			BusName: id.BusName,
			Path:    path,
			Method:  ATSPIAccessibleGetChildAtIndex,
			Args:    []any{int32(i)},
		})
		if err != nil {
			kind := ClassifyDBusError(err)
			if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs || kind == DBusErrorObjectMissing {
				continue
			}
			return false, err
		}
		childID, err := decodeNonNullObjectID(childValues, "Accessible.GetChildAtIndex")
		if err != nil {
			if errors.Is(err, ErrObjectNotFound) {
				continue
			}
			return false, err
		}
		childPath := dbus.ObjectPath(childID.Path)
		roleValues, err := c.call(ctx, DBusCall{
			BusName: childID.BusName,
			Path:    childPath,
			Method:  ATSPIAccessibleGetRole,
		})
		if err != nil || len(roleValues) != 1 {
			continue
		}
		roleCode, ok := roleValues[0].(uint32)
		if !ok || (roleCode != ATSPIRoleStatic && roleCode != ATSPIRoleText) {
			continue
		}
		stateValues, err := c.call(ctx, DBusCall{
			BusName: childID.BusName,
			Path:    childPath,
			Method:  ATSPIAccessibleGetState,
		})
		if err != nil {
			continue
		}
		states, err := DecodeStateSetValues(stateValues)
		if err != nil || states.Has(ATSPIStateFocusable) || states.Has(ATSPIStateEditable) {
			continue
		}
		actCountValues, err := c.call(ctx, DBusCall{
			BusName: childID.BusName,
			Path:    childPath,
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPIActionIface, "NActions"},
		})
		if err != nil {
			continue
		}
		nActions, ok := decodeInt32Property(actCountValues)
		if !ok || nActions <= 0 {
			continue
		}
		n := int(nActions)
		if n > maxSnapshotChildActionInspect {
			n = maxSnapshotChildActionInspect
		}
		for a := 0; a < n; a++ {
			nameValues, err := c.call(ctx, DBusCall{
				BusName: childID.BusName,
				Path:    childPath,
				Method:  atspiActionGetNameMethod,
				Args:    []any{int32(a)},
			})
			if err != nil {
				continue
			}
			rawName, err := decodeStringReply(nameValues, "Action.GetName")
			if err != nil {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(rawName), "clickAncestor") {
				return true, nil
			}
		}
	}
	return false, nil
}

// GoSelectionClient performs pure-Go org.a11y.atspi.Selection operations
// backed by a *ProviderRegistry or a direct DBusCaller.
type GoSelectionClient struct {
	Registry    *ProviderRegistry
	Caller      DBusCaller
	CallTimeout time.Duration
}

// NewGoSelectionClient constructs a GoSelectionClient with package defaults.
func NewGoSelectionClient(caller DBusCaller) *GoSelectionClient {
	return &GoSelectionClient{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

// NewGoSelectionClientWithRegistry constructs a GoSelectionClient routing calls
// through registry so P2P transports, capability caching, hung cooldowns, and
// generation tracking apply.
func NewGoSelectionClientWithRegistry(registry *ProviderRegistry) *GoSelectionClient {
	return &GoSelectionClient{
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

func (c *GoSelectionClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoSelectionClient) call(ctx context.Context, call DBusCall) ([]any, error) {
	if c == nil {
		return nil, errors.New("AT-SPI Go selection client is nil")
	}
	return callProviderOrCaller(ctx, c.Registry, c.Caller, c.timeout(), call)
}

// GetNSelectedChildren returns Selection.NSelectedChildren for id.
func (c *GoSelectionClient) GetNSelectedChildren(ctx context.Context, id ObjectID) (int, error) {
	if c == nil {
		return 0, errors.New("AT-SPI Go selection client is nil")
	}
	if !id.Valid() {
		return 0, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPISelectionIface, "NSelectedChildren"},
	})
	if err != nil {
		return 0, err
	}
	count, ok := decodeInt32Property(values)
	if !ok {
		return 0, fmt.Errorf("%w: Selection.NSelectedChildren returned unexpected value", ErrWireMalformed)
	}
	if count < 0 {
		return 0, fmt.Errorf("%w: negative Selection.NSelectedChildren %d", ErrWireMalformed, count)
	}
	return int(count), nil
}

// GetSelectedChild returns the ObjectID of the selectedIndex-th selected child.
func (c *GoSelectionClient) GetSelectedChild(ctx context.Context, id ObjectID, selectedIndex int) (ObjectID, error) {
	if c == nil {
		return ObjectID{}, errors.New("AT-SPI Go selection client is nil")
	}
	if !id.Valid() {
		return ObjectID{}, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if selectedIndex < 0 || selectedIndex > math.MaxInt32 {
		return ObjectID{}, fmt.Errorf("%w: invalid selected child index %d", ErrWireMalformed, selectedIndex)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  atspiSelectionGetSelectedChild,
		Args:    []any{int32(selectedIndex)},
	})
	if err != nil {
		return ObjectID{}, err
	}
	return decodeNonNullObjectID(values, "Selection.GetSelectedChild")
}

// IsChildSelected reports whether childIndex is currently selected.
func (c *GoSelectionClient) IsChildSelected(ctx context.Context, id ObjectID, childIndex int) (bool, error) {
	return c.callChildBool(ctx, id, atspiSelectionIsChildSelected, "Selection.IsChildSelected", childIndex)
}

// SelectChild asks the provider to select childIndex.
func (c *GoSelectionClient) SelectChild(ctx context.Context, id ObjectID, childIndex int) (bool, error) {
	return c.callChildBool(ctx, id, atspiSelectionSelectChild, "Selection.SelectChild", childIndex)
}

// DeselectChild asks the provider to deselect childIndex.
func (c *GoSelectionClient) DeselectChild(ctx context.Context, id ObjectID, childIndex int) (bool, error) {
	return c.callChildBool(ctx, id, atspiSelectionDeselectChild, "Selection.DeselectChild", childIndex)
}

func (c *GoSelectionClient) callChildBool(ctx context.Context, id ObjectID, method, label string, childIndex int) (bool, error) {
	if c == nil {
		return false, errors.New("AT-SPI Go selection client is nil")
	}
	if !id.Valid() {
		return false, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if childIndex < 0 || childIndex > math.MaxInt32 {
		return false, fmt.Errorf("%w: invalid child index %d", ErrWireMalformed, childIndex)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  method,
		Args:    []any{int32(childIndex)},
	})
	if err != nil {
		return false, err
	}
	return decodeBoolReply(values, label)
}

// GoValueInfo holds the numeric range and current value read from
// org.a11y.atspi.Value.
type GoValueInfo struct {
	Current      float64
	Min          float64
	Max          float64
	MinIncrement float64
	HasIncrement bool
}

// GoValueClient reads org.a11y.atspi.Value properties backed by a
// *ProviderRegistry or a direct DBusCaller.
type GoValueClient struct {
	Registry    *ProviderRegistry
	Caller      DBusCaller
	CallTimeout time.Duration
}

// NewGoValueClient constructs a GoValueClient with package defaults.
func NewGoValueClient(caller DBusCaller) *GoValueClient {
	return &GoValueClient{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

// NewGoValueClientWithRegistry constructs a GoValueClient routing calls
// through registry so P2P transports, capability caching, hung cooldowns, and
// generation tracking apply.
func NewGoValueClientWithRegistry(registry *ProviderRegistry) *GoValueClient {
	return &GoValueClient{
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

func (c *GoValueClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoValueClient) call(ctx context.Context, call DBusCall) ([]any, error) {
	if c == nil {
		return nil, errors.New("AT-SPI Go value client is nil")
	}
	return callProviderOrCaller(ctx, c.Registry, c.Caller, c.timeout(), call)
}

// ReadValue reads CurrentValue, MinimumValue, MaximumValue, and optionally
// MinimumIncrement from org.a11y.atspi.Value.
func (c *GoValueClient) ReadValue(ctx context.Context, id ObjectID) (GoValueInfo, error) {
	if c == nil {
		return GoValueInfo{}, errors.New("AT-SPI Go value client is nil")
	}
	if !id.Valid() {
		return GoValueInfo{}, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	path := dbus.ObjectPath(id.Path)
	cur, err := c.readRequiredFloat(ctx, id.BusName, path, "CurrentValue")
	if err != nil {
		return GoValueInfo{}, err
	}
	minVal, err := c.readRequiredFloat(ctx, id.BusName, path, "MinimumValue")
	if err != nil {
		return GoValueInfo{}, err
	}
	maxVal, err := c.readRequiredFloat(ctx, id.BusName, path, "MaximumValue")
	if err != nil {
		return GoValueInfo{}, err
	}
	info := GoValueInfo{
		Current: cur,
		Min:     minVal,
		Max:     maxVal,
	}
	incValues, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIValueIface, "MinimumIncrement"},
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs {
			return info, nil
		}
		return GoValueInfo{}, err
	}
	inc, ok := decodeFloat64Property(incValues)
	if !ok || math.IsNaN(inc) || math.IsInf(inc, 0) {
		return GoValueInfo{}, fmt.Errorf("%w: Value.MinimumIncrement returned invalid float", ErrWireMalformed)
	}
	info.MinIncrement = inc
	info.HasIncrement = true
	return info, nil
}

func (c *GoValueClient) readRequiredFloat(ctx context.Context, busName string, path dbus.ObjectPath, prop string) (float64, error) {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIValueIface, prop},
	})
	if err != nil {
		return 0, err
	}
	v, ok := decodeFloat64Property(values)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%w: Value.%s returned invalid float", ErrWireMalformed, prop)
	}
	return v, nil
}

// NormalizeMenuRadioState applies Cthulhu's menu/radio checkability
// conventions (matching adapter_menu_states.c and Snapshot.ControlRole):
//   - Defunct snapshots or snapshots without StatesKnown are returned without
//     inferring checkability.
//   - A "menu item" with Checked or Indeterminate set establishes Checkable=true
//     even when the provider omits STATE_CHECKABLE (e.g. Qt 5).
//   - Dedicated "check menu item", "radio menu item", and "radio button" roles
//     with StatesKnown always report Checkable=true.
//   - RadioGroupName is sanitized without altering Role.
func NormalizeMenuRadioState(snap Snapshot) Snapshot {
	snap.RadioGroupName = sanitizeSnapshotField(snap.RadioGroupName)
	if snap.Defunct || !snap.StatesKnown {
		return snap
	}
	switch snap.Role {
	case "menu item":
		if snap.Checked || snap.Indeterminate {
			snap.Checkable = true
		}
	case "check menu item", "radio menu item", "radio button":
		snap.Checkable = true
	}
	return snap
}

func callProviderOrCaller(ctx context.Context, registry *ProviderRegistry, caller DBusCaller, timeout time.Duration, call DBusCall) ([]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, WrapDBusError(err)
	}
	if timeout <= 0 {
		timeout = DefaultDBusCallTimeout
	}
	if registry != nil {
		values, _, err := registry.CallProvider(ctx, call.BusName, call, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return nil, WrapDBusError(ctx.Err())
			}
			return nil, WrapDBusError(err)
		}
		if ctx.Err() != nil {
			return nil, WrapDBusError(ctx.Err())
		}
		return values, nil
	}
	if caller == nil {
		return nil, errors.New("AT-SPI D-Bus registry and caller are nil")
	}
	return callWithTimeout(ctx, caller, timeout, call)
}

func callWithTimeout(ctx context.Context, caller DBusCaller, timeout time.Duration, call DBusCall) ([]any, error) {
	if caller == nil {
		return nil, errors.New("AT-SPI D-Bus caller is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = DefaultDBusCallTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	values, err := caller.Call(callCtx, call)
	callErr := callCtx.Err()
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if callErr != nil && !errors.Is(err, context.DeadlineExceeded) && ClassifyDBusError(err) == DBusErrorOther {
			err = errors.Join(err, callErr)
		}
		return nil, WrapDBusError(err)
	}
	return values, nil
}

func decodeBoolReply(values []any, label string) (bool, error) {
	if len(values) != 1 {
		return false, fmt.Errorf("%w: %s returned %d values, want 1", ErrWireMalformed, label, len(values))
	}
	v, ok := unwrapVariant(values[0]).(bool)
	if !ok {
		return false, fmt.Errorf("%w: %s returned type %T, want bool", ErrWireMalformed, label, values[0])
	}
	return v, nil
}

func decodeStringReply(values []any, label string) (string, error) {
	if len(values) != 1 {
		return "", fmt.Errorf("%w: %s returned %d values, want 1", ErrWireMalformed, label, len(values))
	}
	v, ok := unwrapVariant(values[0]).(string)
	if !ok {
		return "", fmt.Errorf("%w: %s returned type %T, want string", ErrWireMalformed, label, values[0])
	}
	return v, nil
}

func decodeInt32SliceReply(values []any, label string) ([]int32, error) {
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: %s returned %d values, want 1", ErrWireMalformed, label, len(values))
	}
	raw := unwrapVariant(values[0])
	if raw == nil {
		return nil, nil
	}
	switch typed := raw.(type) {
	case []int32:
		return append([]int32(nil), typed...), nil
	case []any:
		out := make([]int32, 0, len(typed))
		for i, item := range typed {
			n, ok := asInt32(unwrapVariant(item))
			if !ok {
				return nil, fmt.Errorf("%w: %s element %d has type %T, want int32", ErrWireMalformed, label, i, item)
			}
			out = append(out, n)
		}
		return out, nil
	default:
		return nil, fmt.Errorf("%w: %s returned type %T, want []int32", ErrWireMalformed, label, raw)
	}
}

func isNullATSPIRef(ref ATSPIObjectReference) bool {
	return ref.IsZero() || ref.Path == atspiNullObjectPath
}

func decodeNonNullObjectID(values []any, label string) (ObjectID, error) {
	ref, err := DecodeObjectReferenceValues(values)
	if err != nil {
		return ObjectID{}, err
	}
	if isNullATSPIRef(ref) {
		return ObjectID{}, ErrObjectNotFound
	}
	id := ref.ObjectID()
	if !id.Valid() {
		return ObjectID{}, fmt.Errorf("%w: %s returned invalid object reference %q/%q", ErrWireMalformed, label, ref.BusName, ref.Path)
	}
	return id, nil
}
