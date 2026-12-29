// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	defaultGoDocumentMaxDepth = 256
	maxGoDocumentActionCount  = 64
	maxGoDocumentSelections   = 16

	goATSPIActionDoActionMethod      = ATSPIActionIface + ".DoAction"
	goATSPIActionGetNameMethod       = ATSPIActionIface + ".GetName"
	goATSPITextGetNSelectionsMethod  = ATSPITextIface + ".GetNSelections"
	goATSPITextRemoveSelectionMethod = ATSPITextIface + ".RemoveSelection"
	goATSPIActionNActionsProperty    = "NActions"
	goATSPIAccessibleParentProperty  = "Parent"
	goATSPIAccessibleNameProperty    = "Name"
)

// AT-SPI2 scroll types from AtspiScrollType in atspi-constants.h.
const (
	ATSPIScrollTopLeft     uint32 = 0
	ATSPIScrollBottomRight uint32 = 1
	ATSPIScrollTopEdge     uint32 = 2
	ATSPIScrollBottomEdge  uint32 = 3
	ATSPIScrollLeftEdge    uint32 = 4
	ATSPIScrollRightEdge   uint32 = 5
	ATSPIScrollAnywhere    uint32 = 6
)

// GoDocumentContext holds the bounded ancestor walk results for a pure-Go
// document lookup. Ancestors are ordered from the queried object toward the
// top-level root.
type GoDocumentContext struct {
	Document  ObjectID
	TopLevel  ObjectID
	Window    ObjectID
	Ancestors []Snapshot
}

// InDocument reports whether an enclosing web document role was found.
func (c GoDocumentContext) InDocument() bool {
	return c.Document.Valid()
}

// GoCaretPlacementResult describes the outcome of PlaceDocumentCaret.
type GoCaretPlacementResult struct {
	CaretPlaced  bool
	FocusGrabbed bool
	Reason       string
}

// GoDocumentOps executes bounded pure-Go AT-SPI2 document operations using
// either a ProviderRegistry (preferred when non-nil) or a direct DBusCaller.
type GoDocumentOps struct {
	Caller      DBusCaller
	Registry    *ProviderRegistry
	CallTimeout time.Duration
	MaxDepth    int
}

// NewGoDocumentOps returns a GoDocumentOps configured with safe package
// defaults for CallTimeout and MaxDepth.
func NewGoDocumentOps(caller DBusCaller, registry *ProviderRegistry) *GoDocumentOps {
	return &GoDocumentOps{
		Caller:      caller,
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
		MaxDepth:    defaultGoDocumentMaxDepth,
	}
}

func (ops *GoDocumentOps) timeout() time.Duration {
	if ops == nil || ops.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return ops.CallTimeout
}

func (ops *GoDocumentOps) maxDepth() int {
	if ops == nil || ops.MaxDepth <= 0 {
		return defaultGoDocumentMaxDepth
	}
	return ops.MaxDepth
}

func (ops *GoDocumentOps) call(ctx context.Context, req DBusCall) ([]any, error) {
	if ops == nil {
		return nil, errors.New("AT-SPI Go document ops is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	timeout := ops.timeout()
	if ops.Registry != nil {
		values, _, err := ops.Registry.CallProvider(ctx, req.BusName, req, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, WrapDBusError(err)
		}
		return values, nil
	}
	if ops.Caller == nil {
		return nil, errors.New("AT-SPI D-Bus caller is nil")
	}
	callCtx := ctx
	cancel := func() {}
	if timeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, timeout)
	}
	defer cancel()
	values, err := ops.Caller.Call(callCtx, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(callCtx.Err(), context.DeadlineExceeded) && !errors.Is(err, context.DeadlineExceeded) {
			err = errors.Join(err, callCtx.Err())
		}
		return nil, WrapDBusError(err)
	}
	return values, nil
}

type goOpsCallerAdapter struct {
	ops *GoDocumentOps
}

func (a goOpsCallerAdapter) Call(ctx context.Context, req DBusCall) ([]any, error) {
	return a.ops.call(ctx, req)
}

func wrapDocumentRetired(err error, snap Snapshot) error {
	if err == nil {
		if snap.Defunct {
			return ErrDocumentRetired
		}
		return nil
	}
	if errors.Is(err, ErrDocumentRetired) {
		return err
	}
	if IsDocumentObjectRetired(err, snap) {
		return fmt.Errorf("%w: %w", ErrDocumentRetired, err)
	}
	return err
}

func isGoTopLevelWindowRole(role string) bool {
	return role == "dialog" || role == "frame" || role == "window"
}

func goDocumentTargetGrabsFocus(snap Snapshot) bool {
	if !DocumentTargetSetsCaretGo(snap) || !snap.Focusable || snap.Editable || snap.Role == "entry" {
		return false
	}
	return snap.Role != "heading" && snap.Role != "image"
}

func goDocumentActionPriority(name string, anchor bool) int {
	direct := [...]string{"click", "click-ancestor", "press", "jump", "open", "activate"}
	for index, candidate := range direct {
		if strings.EqualFold(name, candidate) {
			return index + 1
		}
	}
	if !anchor {
		return 0
	}
	if strings.EqualFold(name, "clickAncestor") {
		return 7
	}
	if strings.EqualFold(name, "doDefault") {
		return 8
	}
	return 0
}

func decodeGoIntReply(values []any, label string) (int, error) {
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: %s reply has %d values, want 1", ErrWireMalformed, label, len(values))
	}
	raw := unwrapVariant(values[0])
	switch value := raw.(type) {
	case int32:
		return int(value), nil
	case uint32:
		return int(value), nil
	case int:
		return value, nil
	case int64:
		return int(value), nil
	case uint64:
		return int(value), nil
	default:
		return 0, fmt.Errorf("%w: %s has type %T, want integer", ErrWireMalformed, label, raw)
	}
}

func decodeGoStringReply(values []any, label string) (string, error) {
	if len(values) != 1 {
		return "", fmt.Errorf("%w: %s reply has %d values, want 1", ErrWireMalformed, label, len(values))
	}
	raw := unwrapVariant(values[0])
	text, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("%w: %s has type %T, want string", ErrWireMalformed, label, raw)
	}
	return text, nil
}

func decodeGoBoolReply(values []any, label string) (bool, error) {
	if len(values) != 1 {
		return false, fmt.Errorf("%w: %s reply has %d values, want 1", ErrWireMalformed, label, len(values))
	}
	raw := unwrapVariant(values[0])
	flag, ok := raw.(bool)
	if !ok {
		return false, fmt.Errorf("%w: %s has type %T, want bool", ErrWireMalformed, label, raw)
	}
	return flag, nil
}

// ResolveDocumentContext walks parent links from id toward the application
// root, consulting lookupCached first and falling back to D-Bus properties on
// misses (or when a cached non-application entry has no parent). It detects the
// innermost and outermost web document roots (via IsWebDocumentRole) and the
// nearest top-level window/frame/dialog. Cycles, defunct ancestors, and chains
// exceeding MaxDepth return an error wrapping ErrStaleObject (or
// ErrDocumentRetired for defunct objects). Non-web hierarchies succeed with
// Document empty (InDocument() == false).
func (ops *GoDocumentOps) ResolveDocumentContext(
	ctx context.Context,
	id ObjectID,
	lookupCached func(ObjectID) (Snapshot, ObjectID, bool),
) (GoDocumentContext, error) {
	if ops == nil {
		return GoDocumentContext{}, errors.New("AT-SPI Go document ops is nil")
	}
	if !id.Valid() {
		return GoDocumentContext{}, ErrStaleObject
	}
	if ctx == nil {
		ctx = context.Background()
	}
	maxDepth := ops.maxDepth()
	seen := make(map[ObjectID]struct{})
	var result GoDocumentContext
	current := id

	for current.Valid() {
		if err := ctx.Err(); err != nil {
			return GoDocumentContext{}, err
		}
		if _, duplicate := seen[current]; duplicate {
			return GoDocumentContext{}, fmt.Errorf("%w: parent cycle at %s", ErrStaleObject, current.Path)
		}
		if len(result.Ancestors) >= maxDepth {
			return GoDocumentContext{}, fmt.Errorf("%w: ancestor depth limit %d exceeded", ErrStaleObject, maxDepth)
		}
		seen[current] = struct{}{}

		var (
			snap   Snapshot
			parent ObjectID
			cached bool
		)
		if lookupCached != nil {
			snap, parent, cached = lookupCached(current)
		}
		if cached {
			if snap.BusName == "" {
				snap.BusName = current.BusName
			}
			if snap.Path == "" {
				snap.Path = current.Path
			}
			if snap.Defunct {
				return GoDocumentContext{}, fmt.Errorf("%w: %s", ErrDocumentRetired, current.Path)
			}
			if !parent.Valid() && snap.Role != "application" {
				var err error
				parent, err = ops.queryParent(ctx, current)
				if err != nil {
					return GoDocumentContext{}, wrapDocumentRetired(err, snap)
				}
			}
		} else {
			var err error
			snap, parent, err = ops.fetchContextNode(ctx, current)
			if err != nil {
				return GoDocumentContext{}, wrapDocumentRetired(err, snap)
			}
			if snap.Defunct {
				return GoDocumentContext{}, fmt.Errorf("%w: %s", ErrDocumentRetired, current.Path)
			}
		}

		result.Ancestors = append(result.Ancestors, snap)
		if IsWebDocumentRole(snap.Role) {
			if !result.Document.Valid() {
				result.Document = current
			}
			result.TopLevel = current
		}
		if isGoTopLevelWindowRole(snap.Role) && !result.Window.Valid() {
			result.Window = current
		}
		if snap.Role == "application" {
			break
		}
		current = parent
	}
	return result, nil
}

func (ops *GoDocumentOps) fetchContextNode(ctx context.Context, id ObjectID) (Snapshot, ObjectID, error) {
	snap := Snapshot{
		BusName: id.BusName,
		Path:    id.Path,
	}
	roleValues, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPIAccessibleGetRoleName,
	})
	if err != nil {
		return snap, ObjectID{}, err
	}
	role, err := decodeGoStringReply(roleValues, "GetRoleName")
	if err != nil {
		return snap, ObjectID{}, err
	}
	snap.Role = sanitizeSnapshotField(role)

	nameValues, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  goDBusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, goATSPIAccessibleNameProperty},
	})
	if err != nil {
		if IsDocumentObjectRetired(err, snap) {
			return snap, ObjectID{}, err
		}
		if ctx.Err() != nil {
			return snap, ObjectID{}, ctx.Err()
		}
	} else if name, decErr := decodeGoStringReply(nameValues, "Name"); decErr == nil {
		snap.Name = sanitizeSnapshotField(name)
	}

	stateValues, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPIAccessibleGetState,
	})
	if err != nil {
		if IsDocumentObjectRetired(err, snap) {
			return snap, ObjectID{}, err
		}
		if ctx.Err() != nil {
			return snap, ObjectID{}, ctx.Err()
		}
	} else if states, decErr := DecodeStateSetValues(stateValues); decErr == nil {
		snap.StatesKnown = true
		snap.Defunct = states.Has(ATSPIStateDefunct)
		snap.Focusable = states.Has(ATSPIStateFocusable)
		snap.Focused = states.Has(ATSPIStateFocused)
		snap.Editable = states.Has(ATSPIStateEditable)
		snap.SensitiveKnown = true
		snap.Sensitive = states.Has(ATSPIStateSensitive)
		if snap.Defunct {
			return snap, ObjectID{}, nil
		}
	}

	if snap.Role == "application" {
		return snap, ObjectID{}, nil
	}
	parent, err := ops.queryParent(ctx, id)
	if err != nil {
		return snap, ObjectID{}, err
	}
	return snap, parent, nil
}

func (ops *GoDocumentOps) queryParent(ctx context.Context, id ObjectID) (ObjectID, error) {
	values, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  goDBusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, goATSPIAccessibleParentProperty},
	})
	if err != nil {
		if IsDocumentObjectRetired(err, Snapshot{}) {
			return ObjectID{}, err
		}
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs {
			return ObjectID{}, nil
		}
		return ObjectID{}, err
	}
	if len(values) != 1 {
		return ObjectID{}, fmt.Errorf("%w: Parent reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	parentRef, err := DecodeObjectReference(unwrapVariant(values[0]))
	if err != nil {
		return ObjectID{}, err
	}
	if !parentRef.Valid() {
		return ObjectID{}, nil
	}
	return parentRef.ObjectID(), nil
}

// GetDocumentAttributes calls Document.GetAttributes on docID and returns the
// decoded key-value map.
func (ops *GoDocumentOps) GetDocumentAttributes(ctx context.Context, docID ObjectID) (map[string]string, error) {
	if ops == nil {
		return nil, errors.New("AT-SPI Go document ops is nil")
	}
	if !docID.Valid() {
		return nil, ErrStaleObject
	}
	values, err := ops.call(ctx, DBusCall{
		BusName: docID.BusName,
		Path:    dbus.ObjectPath(docID.Path),
		Method:  ATSPIDocumentGetAttributes,
	})
	if err != nil {
		return nil, wrapDocumentRetired(err, Snapshot{})
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetAttributes reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeAttributes(values[0])
}

// GetDocumentLocale calls Document.GetLocale on docID.
func (ops *GoDocumentOps) GetDocumentLocale(ctx context.Context, docID ObjectID) (string, error) {
	if ops == nil {
		return "", errors.New("AT-SPI Go document ops is nil")
	}
	if !docID.Valid() {
		return "", ErrStaleObject
	}
	values, err := ops.call(ctx, DBusCall{
		BusName: docID.BusName,
		Path:    dbus.ObjectPath(docID.Path),
		Method:  ATSPIDocumentGetLocale,
	})
	if err != nil {
		return "", wrapDocumentRetired(err, Snapshot{})
	}
	return decodeGoStringReply(values, "GetLocale")
}

// GetDocumentURIHash reads Chromium's "URI" or Firefox's "DocURL" document
// attribute (falling back to Document.GetAttributes) and returns its SHA-256
// digest via HashDocumentURI. It returns the zero digest when no URI is
// exposed.
func (ops *GoDocumentOps) GetDocumentURIHash(ctx context.Context, docID ObjectID) ([32]byte, error) {
	if ops == nil {
		return [32]byte{}, errors.New("AT-SPI Go document ops is nil")
	}
	if !docID.Valid() {
		return [32]byte{}, ErrStaleObject
	}
	for _, key := range []string{"URI", "DocURL"} {
		values, err := ops.call(ctx, DBusCall{
			BusName: docID.BusName,
			Path:    dbus.ObjectPath(docID.Path),
			Method:  ATSPIDocumentGetAttributeValue,
			Args:    []any{key},
		})
		if err != nil {
			if IsDocumentObjectRetired(err, Snapshot{}) {
				return [32]byte{}, wrapDocumentRetired(err, Snapshot{})
			}
			if ctx != nil && ctx.Err() != nil {
				return [32]byte{}, ctx.Err()
			}
			kind := ClassifyDBusError(err)
			if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs {
				continue
			}
			return [32]byte{}, err
		}
		uri, decErr := decodeGoStringReply(values, "GetAttributeValue")
		if decErr != nil {
			return [32]byte{}, decErr
		}
		if uri != "" {
			return HashDocumentURI(uri), nil
		}
	}

	attrs, err := ops.GetDocumentAttributes(ctx, docID)
	if err != nil {
		return [32]byte{}, err
	}
	for _, key := range []string{"URI", "DocURL"} {
		if uri := attrs[key]; uri != "" {
			return HashDocumentURI(uri), nil
		}
	}
	for key, uri := range attrs {
		if IsDocURLAttribute(key) && uri != "" {
			return HashDocumentURI(uri), nil
		}
	}
	return [32]byte{}, nil
}

// PlaceDocumentCaret moves the provider text caret to offset on id. Disabled
// controls (SensitiveKnown && !Sensitive) are refused without calling
// SetCaretOffset or GrabFocus and return CaretPlaced: false with a nil error.
// Defunct snapshots and retired/missing D-Bus errors return an error wrapping
// ErrDocumentRetired.
func (ops *GoDocumentOps) PlaceDocumentCaret(ctx context.Context, id ObjectID, snap Snapshot, offset int) (GoCaretPlacementResult, error) {
	if ops == nil {
		return GoCaretPlacementResult{}, errors.New("AT-SPI Go document ops is nil")
	}
	if !id.Valid() || offset < 0 {
		return GoCaretPlacementResult{}, ErrStaleObject
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GoCaretPlacementResult{}, err
	}
	if snap.Defunct {
		return GoCaretPlacementResult{}, fmt.Errorf("%w: %s", ErrDocumentRetired, id.Path)
	}
	if !DocumentTargetSetsCaretGo(snap) {
		return GoCaretPlacementResult{
			CaretPlaced: false,
			Reason:      "control is not sensitive",
		}, nil
	}

	var result GoCaretPlacementResult
	if goDocumentTargetGrabsFocus(snap) {
		values, err := ops.call(ctx, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  ATSPIComponentGrabFocus,
		})
		if err != nil {
			if IsDocumentObjectRetired(err, snap) {
				return result, wrapDocumentRetired(err, snap)
			}
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
		} else if grabbed, decErr := decodeGoBoolReply(values, "GrabFocus"); decErr == nil {
			result.FocusGrabbed = grabbed
		}
	}

	// Best-effort clear of existing selections before moving the browse caret.
	selValues, selErr := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  goATSPITextGetNSelectionsMethod,
	})
	if selErr != nil {
		if IsDocumentObjectRetired(selErr, snap) {
			return result, wrapDocumentRetired(selErr, snap)
		}
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
	} else if count, decErr := decodeGoIntReply(selValues, "GetNSelections"); decErr == nil && count > 0 {
		limit := min(count, maxGoDocumentSelections)
		for range limit {
			if err := ctx.Err(); err != nil {
				return result, err
			}
			_, remErr := ops.call(ctx, DBusCall{
				BusName: id.BusName,
				Path:    dbus.ObjectPath(id.Path),
				Method:  goATSPITextRemoveSelectionMethod,
				Args:    []any{int32(0)},
			})
			if remErr != nil {
				if IsDocumentObjectRetired(remErr, snap) {
					return result, wrapDocumentRetired(remErr, snap)
				}
				break
			}
		}
	}

	values, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPITextSetCaretOffset,
		Args:    []any{int32(offset)},
	})
	if err != nil {
		if IsDocumentObjectRetired(err, snap) {
			return result, wrapDocumentRetired(err, snap)
		}
		if ClassifyDBusError(err) == DBusErrorUnsupported {
			result.Reason = "text interface unsupported"
			return result, nil
		}
		return result, err
	}
	placed, err := decodeGoBoolReply(values, "SetCaretOffset")
	if err != nil {
		return result, err
	}
	if !placed {
		result.Reason = "browser refused document caret"
		return result, errors.New("browser refused document caret")
	}
	result.CaretPlaced = true
	return result, nil
}

// ScrollDocumentTarget invokes Component.ScrollTo(scrollType) on id.
func (ops *GoDocumentOps) ScrollDocumentTarget(ctx context.Context, id ObjectID, scrollType uint32) error {
	if ops == nil {
		return errors.New("AT-SPI Go document ops is nil")
	}
	if !id.Valid() {
		return ErrStaleObject
	}
	_, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPIComponentScrollTo,
		Args:    []any{scrollType},
	})
	return wrapDocumentRetired(err, Snapshot{})
}

// ActivateDocumentTarget invokes the highest-priority accessible action on id
// via Action.DoAction. Defunct snapshots return ErrDocumentRetired; objects
// that are neither links nor marked SupportsClick are rejected before any
// D-Bus traffic.
func (ops *GoDocumentOps) ActivateDocumentTarget(ctx context.Context, id ObjectID, snap Snapshot) error {
	if ops == nil {
		return errors.New("AT-SPI Go document ops is nil")
	}
	if !id.Valid() {
		return ErrStaleObject
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if snap.Defunct {
		return fmt.Errorf("%w: %s", ErrDocumentRetired, id.Path)
	}
	if snap.Role != "link" && !snap.SupportsClick {
		return errors.New("current document object is not activatable")
	}

	countValues, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  goDBusPropertiesGetMethod,
		Args:    []any{ATSPIActionIface, goATSPIActionNActionsProperty},
	})
	if err != nil {
		return wrapDocumentRetired(err, snap)
	}
	count, err := decodeGoIntReply(countValues, "NActions")
	if err != nil {
		return err
	}
	limit := min(max(count, 0), maxGoDocumentActionCount)
	if limit == 0 {
		return errors.New("current document object has no accessible action")
	}

	anchor := snap.HTMLTag == "a"
	priorities := make([]int, limit)
	for index := range priorities {
		if err := ctx.Err(); err != nil {
			return err
		}
		nameValues, nameErr := ops.call(ctx, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  goATSPIActionGetNameMethod,
			Args:    []any{int32(index)},
		})
		if nameErr != nil {
			if IsDocumentObjectRetired(nameErr, snap) {
				return wrapDocumentRetired(nameErr, snap)
			}
			continue
		}
		if name, decErr := decodeGoStringReply(nameValues, "GetName"); decErr == nil {
			priorities[index] = goDocumentActionPriority(name, anchor)
		}
	}

	for wanted := 1; wanted <= 8; wanted++ {
		for index, priority := range priorities {
			if priority != wanted {
				continue
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			values, doErr := ops.call(ctx, DBusCall{
				BusName: id.BusName,
				Path:    dbus.ObjectPath(id.Path),
				Method:  goATSPIActionDoActionMethod,
				Args:    []any{int32(index)},
			})
			if doErr != nil {
				return wrapDocumentRetired(doErr, snap)
			}
			activated, decErr := decodeGoBoolReply(values, "DoAction")
			if decErr != nil {
				return decErr
			}
			if activated {
				return nil
			}
		}
	}
	return errors.New("current document object refused activation")
}

// GetSoundGeometry captures object and enclosing top-level window sound
// geometry on id when enabled is true. When enabled is false it skips all
// D-Bus calls and returns a zero SoundGeometry immediately.
func (ops *GoDocumentOps) GetSoundGeometry(ctx context.Context, id ObjectID, enabled bool) (SoundGeometry, error) {
	if !enabled {
		return SoundGeometry{}, nil
	}
	return ops.CaptureSoundGeometry(ctx, id, nil, nil)
}

// CaptureSoundGeometry mirrors legacy cthulhu_capture_sound_rect /
// cthulhu_capture_sound_geometry:
//   - Gates the object's screen rect on VISIBLE && SHOWING (using knownStates
//     when provided, else querying Accessible.GetState) and
//     Component.GetExtents(ATSPICoordScreen) with positive Width/Height and
//     non-sentinel X/Y (math.MinInt32).
//   - Walks ancestors via lookup (cached parent) or Accessible.Parent, bounded
//     to depth 256 and cycle-guarded, until role is "dialog", "frame", or
//     "window", then captures that ancestor's rect with the same checks into
//     Reference / ReferenceKnown.
//   - Never holds any locks across D-Bus I/O and respects ctx.Err().
func (ops *GoDocumentOps) CaptureSoundGeometry(
	ctx context.Context,
	id ObjectID,
	knownStates *ATSPIStateSet,
	lookup func(ObjectID) (Snapshot, ObjectID, bool),
) (SoundGeometry, error) {
	if ops == nil {
		return SoundGeometry{}, errors.New("AT-SPI Go document ops is nil")
	}
	if !id.Valid() {
		return SoundGeometry{}, ErrStaleObject
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SoundGeometry{}, err
	}

	objRect, ok, err := ops.captureSoundRect(ctx, id, knownStates, true)
	if err != nil {
		return SoundGeometry{}, err
	}
	if !ok {
		return SoundGeometry{}, nil
	}

	result := SoundGeometry{
		Object:      objRect,
		ObjectKnown: true,
	}

	maxDepth := ops.maxDepth()
	if maxDepth > defaultGoDocumentMaxDepth {
		maxDepth = defaultGoDocumentMaxDepth
	}
	seen := make(map[ObjectID]struct{})
	current := id

	for depth := 0; current.Valid() && depth < maxDepth; depth++ {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		if _, dup := seen[current]; dup {
			return result, nil
		}
		seen[current] = struct{}{}

		var (
			snap   Snapshot
			parent ObjectID
			cached bool
		)
		if lookup != nil {
			snap, parent, cached = lookup(current)
		}

		role := ""
		if cached && snap.Role != "" {
			role = snap.Role
		} else {
			roleValues, roleErr := ops.call(ctx, DBusCall{
				BusName: current.BusName,
				Path:    dbus.ObjectPath(current.Path),
				Method:  ATSPIAccessibleGetRoleName,
			})
			if roleErr != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				return result, nil
			}
			decodedRole, decErr := decodeGoStringReply(roleValues, "GetRoleName")
			if decErr != nil {
				return result, nil
			}
			role = sanitizeSnapshotField(decodedRole)
		}

		if isGoTopLevelWindowRole(role) {
			var refStates *ATSPIStateSet
			if current == id && knownStates != nil {
				refStates = knownStates
			} else if cached && snap.StatesKnown {
				if !snap.Visible || !snap.Showing {
					return result, nil
				}
				var synthesized ATSPIStateSet
				synthesized.words[0] = (uint64(1) << ATSPIStateVisible) | (uint64(1) << ATSPIStateShowing)
				refStates = &synthesized
			}
			refRect, refOK, refErr := ops.captureSoundRect(ctx, current, refStates, false)
			if refErr != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				return result, nil
			}
			if refOK {
				result.Reference = refRect
				result.ReferenceKnown = true
			}
			return result, nil
		}

		if cached && parent.Valid() {
			current = parent
			continue
		}
		if role == "application" {
			return result, nil
		}
		nextParent, parentErr := ops.queryParent(ctx, current)
		if parentErr != nil {
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			return result, nil
		}
		current = nextParent
	}
	return result, nil
}

func (ops *GoDocumentOps) captureSoundRect(
	ctx context.Context,
	id ObjectID,
	knownStates *ATSPIStateSet,
	reportRetired bool,
) (Rectangle, bool, error) {
	if err := ctx.Err(); err != nil {
		return Rectangle{}, false, err
	}

	var available bool
	if knownStates != nil {
		available = knownStates.Has(ATSPIStateVisible) && knownStates.Has(ATSPIStateShowing)
	} else {
		stateValues, err := ops.call(ctx, DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  ATSPIAccessibleGetState,
		})
		if err != nil {
			if ctx.Err() != nil {
				return Rectangle{}, false, ctx.Err()
			}
			if reportRetired && IsDocumentObjectRetired(err, Snapshot{}) {
				return Rectangle{}, false, wrapDocumentRetired(err, Snapshot{})
			}
			return Rectangle{}, false, nil
		}
		states, decErr := DecodeStateSetValues(stateValues)
		if decErr != nil {
			return Rectangle{}, false, nil
		}
		available = states.Has(ATSPIStateVisible) && states.Has(ATSPIStateShowing)
	}
	if !available {
		return Rectangle{}, false, nil
	}

	values, err := ops.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPIComponentGetExtents,
		Args:    []any{ATSPICoordScreen},
	})
	if err != nil {
		if ctx.Err() != nil {
			return Rectangle{}, false, ctx.Err()
		}
		if reportRetired && IsDocumentObjectRetired(err, Snapshot{}) {
			return Rectangle{}, false, wrapDocumentRetired(err, Snapshot{})
		}
		return Rectangle{}, false, nil
	}
	rect, err := DecodeExtentsValues(values)
	if err != nil {
		return Rectangle{}, false, nil
	}
	out := rect.Rectangle()
	if !out.Valid() {
		return Rectangle{}, false, nil
	}
	return out, true, nil
}

// CheckBranchOrder delegates branch-order verification to
// ValidateDocumentBranchOrder using the configured Registry or Caller.
func (ops *GoDocumentOps) CheckBranchOrder(ctx context.Context, parent ObjectID, expected []ObjectID) error {
	if ops == nil {
		return errors.New("AT-SPI Go document ops is nil")
	}
	var caller DBusCaller
	if ops.Registry != nil {
		caller = goOpsCallerAdapter{ops: ops}
	} else {
		caller = ops.Caller
	}
	return ValidateDocumentBranchOrder(ctx, caller, parent, expected)
}
