// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/godbus/dbus/v5"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

const (
	// ATSPINullPath is the sentinel D-Bus object path returned by AT-SPI2
	// providers when no accessible object exists (for example, a hit-test miss).
	ATSPINullPath = "/org/a11y/atspi/null"

	// DefaultMaxHitTestDepth bounds iterative descent in HitTestDeepest when a
	// caller passes a non-positive maxDepth.
	DefaultMaxHitTestDepth = 24

	// DefaultMaxSwitcherApps and DefaultMaxSwitcherWindows bound top-level
	// window enumeration when callers pass non-positive limits.
	DefaultMaxSwitcherApps    = 128
	DefaultMaxSwitcherWindows = 256
)

// GoGeometryClient queries AT-SPI2 Component geometry and hit-testing over a
// DBusCaller with optional per-call timeouts.
type GoGeometryClient struct {
	Caller      DBusCaller
	CallTimeout time.Duration
}

// NewGoGeometryClient creates a GoGeometryClient backed by caller with
// DefaultDBusCallTimeout.
func NewGoGeometryClient(caller DBusCaller) *GoGeometryClient {
	return &GoGeometryClient{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

func (c *GoGeometryClient) timeoutValue() time.Duration {
	if c != nil && c.CallTimeout > 0 {
		return c.CallTimeout
	}
	return DefaultDBusCallTimeout
}

func (c *GoGeometryClient) call(ctx context.Context, id ObjectID, method string, args ...any) ([]any, error) {
	if c == nil || c.Caller == nil {
		return nil, errors.New("AT-SPI geometry D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !id.Valid() {
		return nil, fmt.Errorf("invalid AT-SPI object ID (%q, %q)", id.BusName, id.Path)
	}
	callCtx, cancel := context.WithTimeout(ctx, c.timeoutValue())
	defer cancel()
	values, err := c.Caller.Call(callCtx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  method,
		Args:    args,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, WrapDBusError(err)
	}
	return values, nil
}

// GetExtents queries Component.GetExtents and decodes the (iiii) rectangle.
func (c *GoGeometryClient) GetExtents(ctx context.Context, id ObjectID, coordType uint32) (Rectangle, error) {
	values, err := c.call(ctx, id, ATSPIComponentGetExtents, coordType)
	if err != nil {
		return Rectangle{}, err
	}
	var rect ATSPIRect
	if len(values) == 1 {
		rect, err = DecodeExtents(values[0])
	} else {
		rect, err = DecodeExtentsValues(values)
	}
	if err != nil {
		return Rectangle{}, err
	}
	return rect.Rectangle(), nil
}

// Contains reports whether (x, y) lies inside id via Component.Contains.
func (c *GoGeometryClient) Contains(ctx context.Context, id ObjectID, x, y int32, coordType uint32) (bool, error) {
	values, err := c.call(ctx, id, ATSPIComponentContains, x, y, coordType)
	if err != nil {
		return false, err
	}
	if len(values) != 1 {
		return false, fmt.Errorf("%w: Contains reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	inside, ok := values[0].(bool)
	if !ok {
		return false, fmt.Errorf("%w: Contains reply has type %T, want bool", ErrWireMalformed, values[0])
	}
	return inside, nil
}

// GetAccessibleAtPoint queries Component.GetAccessibleAtPoint and returns a
// zero ObjectID cleanly when the provider returns an empty reference or the
// AT-SPI null object path (/org/a11y/atspi/null).
func (c *GoGeometryClient) GetAccessibleAtPoint(ctx context.Context, id ObjectID, x, y int32, coordType uint32) (ObjectID, error) {
	values, err := c.call(ctx, id, ATSPIComponentGetAtPoint, x, y, coordType)
	if err != nil {
		return ObjectID{}, err
	}
	ref, err := DecodeObjectReferenceValues(values)
	if err != nil {
		return ObjectID{}, err
	}
	if ref.IsZero() || ref.BusName == "" || ref.Path == "" || ref.Path == ATSPINullPath {
		return ObjectID{}, nil
	}
	hit := ref.ObjectID()
	if !hit.Valid() {
		return ObjectID{}, fmt.Errorf("%w: invalid hit-test object ref (%q, %q)", ErrWireMalformed, ref.BusName, ref.Path)
	}
	return hit, nil
}

// HitTestDeepest performs a bounded, cycle-guarded iterative hit-test descent
// starting from root for pure-Go mouse review. Self-returning providers,
// cycles, null results, and unsupported child Component interfaces terminate
// cleanly and return the deepest reached ObjectID.
func (c *GoGeometryClient) HitTestDeepest(ctx context.Context, root ObjectID, x, y int32, coordType uint32, maxDepth int) (ObjectID, error) {
	if c == nil || c.Caller == nil {
		return ObjectID{}, errors.New("AT-SPI geometry D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ObjectID{}, err
	}
	if !root.Valid() {
		return ObjectID{}, fmt.Errorf("invalid AT-SPI root object ID (%q, %q)", root.BusName, root.Path)
	}
	if maxDepth <= 0 {
		maxDepth = DefaultMaxHitTestDepth
	}
	current := root
	visited := make(map[ObjectID]struct{}, min(maxDepth+1, 32))
	visited[root] = struct{}{}
	for depth := 0; depth < maxDepth; depth++ {
		if err := ctx.Err(); err != nil {
			return current, err
		}
		next, err := c.GetAccessibleAtPoint(ctx, current, x, y, coordType)
		if err != nil {
			if IsInterfaceUnsupportedError(err) {
				return current, nil
			}
			return current, err
		}
		if !next.Valid() || next == current {
			return current, nil
		}
		if _, seen := visited[next]; seen {
			return current, nil
		}
		visited[next] = struct{}{}
		current = next
	}
	return current, nil
}

// ResolveOCRGeometry computes OCR capture geometry in pure Go by fetching
// fresh AT-SPI screen extents for target and window and mapping them to
// physical X11 root coordinates via ocrScreenBounds (which uses
// ocrWindowMatches/scaledWindowMatches).
func (c *GoGeometryClient) ResolveOCRGeometry(ctx context.Context, target, window ObjectID, client xorg.Foreground) (OCRGeometry, error) {
	if c == nil || c.Caller == nil {
		return OCRGeometry{}, errors.New("AT-SPI geometry D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return OCRGeometry{}, err
	}
	if !target.Valid() || !window.Valid() {
		return OCRGeometry{}, ErrOCRGeometry
	}
	if !client.Known || client.Window == 0 {
		return OCRGeometry{}, ErrOCRGeometry
	}
	targetBounds, err := c.GetExtents(ctx, target, ATSPICoordScreen)
	if err != nil {
		return OCRGeometry{}, err
	}
	if !targetBounds.Valid() {
		return OCRGeometry{}, ErrOCRGeometry
	}
	windowBounds, err := c.GetExtents(ctx, window, ATSPICoordScreen)
	if err != nil {
		return OCRGeometry{}, err
	}
	if !windowBounds.Valid() {
		return OCRGeometry{}, ErrOCRGeometry
	}
	screenBounds, err := ocrScreenBounds(targetBounds, windowBounds, client)
	if err != nil {
		return OCRGeometry{}, err
	}
	return OCRGeometry{
		Object:         target,
		ProviderBounds: targetBounds,
		WindowBounds:   windowBounds,
		ScreenBounds:   screenBounds,
		Foreground:     ForegroundState{Client: client},
	}, nil
}

// GoWindowEntry describes one top-level accessible window enumerated by
// GoWindowSwitcher.
type GoWindowEntry struct {
	ID        ObjectID
	AppID     ObjectID
	Name      string
	Role      uint32
	Bounds    Rectangle
	Active    bool
	Showing   bool
	Iconified bool
	Visible   bool
}

// GoWindowSwitcher enumerates top-level accessible windows over a DBusCaller
// and skips hung or unavailable applications instead of aborting the scan.
type GoWindowSwitcher struct {
	Caller      DBusCaller
	CallTimeout time.Duration
}

// NewGoWindowSwitcher creates a GoWindowSwitcher backed by caller with
// DefaultDBusCallTimeout.
func NewGoWindowSwitcher(caller DBusCaller) *GoWindowSwitcher {
	return &GoWindowSwitcher{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

func (s *GoWindowSwitcher) timeoutValue() time.Duration {
	if s != nil && s.CallTimeout > 0 {
		return s.CallTimeout
	}
	return DefaultDBusCallTimeout
}

func (s *GoWindowSwitcher) call(ctx context.Context, id ObjectID, method string, args ...any) ([]any, error) {
	if s == nil || s.Caller == nil {
		return nil, errors.New("AT-SPI window switcher D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !id.Valid() {
		return nil, fmt.Errorf("invalid AT-SPI object ID (%q, %q)", id.BusName, id.Path)
	}
	callCtx, cancel := context.WithTimeout(ctx, s.timeoutValue())
	defer cancel()
	values, err := s.Caller.Call(callCtx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  method,
		Args:    args,
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, WrapDBusError(err)
	}
	return values, nil
}

func (s *GoWindowSwitcher) getChildren(ctx context.Context, id ObjectID) ([]ObjectID, error) {
	values, err := s.call(ctx, id, ATSPIAccessibleGetChildren)
	if err != nil {
		return nil, err
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetChildren reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	refs, err := DecodeObjectReferences(values[0])
	if err != nil {
		return nil, err
	}
	children := make([]ObjectID, 0, len(refs))
	for _, ref := range refs {
		if ref.IsZero() || ref.BusName == "" || ref.Path == "" || ref.Path == ATSPINullPath {
			continue
		}
		childID := ref.ObjectID()
		if !childID.Valid() {
			continue
		}
		children = append(children, childID)
	}
	return children, nil
}

func isWindowRoleCode(role uint32) bool {
	return role == ATSPIRoleFrame || role == ATSPIRoleDialog || role == ATSPIRoleWindow
}

// ListTopLevelWindows enumerates up to maxWindows top-level frame, dialog, or
// window accessibles across up to maxApps desktop children using GetChildren,
// GetRole, Name, GetState, and optional Component.GetExtents. Hung, missing, or
// otherwise unavailable applications and windows are skipped so one broken
// provider never aborts the entire listing.
func (s *GoWindowSwitcher) ListTopLevelWindows(ctx context.Context, desktopID ObjectID, maxApps, maxWindows int) ([]GoWindowEntry, error) {
	if s == nil || s.Caller == nil {
		return nil, errors.New("AT-SPI window switcher D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !desktopID.Valid() {
		return nil, fmt.Errorf("invalid AT-SPI desktop ID (%q, %q)", desktopID.BusName, desktopID.Path)
	}
	if maxApps <= 0 {
		maxApps = DefaultMaxSwitcherApps
	}
	if maxWindows <= 0 {
		maxWindows = DefaultMaxSwitcherWindows
	}

	apps, err := s.getChildren(ctx, desktopID)
	if err != nil {
		return nil, err
	}
	if len(apps) > maxApps {
		apps = apps[:maxApps]
	}

	geom := &GoGeometryClient{Caller: s.Caller, CallTimeout: s.timeoutValue()}
	windows := make([]GoWindowEntry, 0)
	for _, appID := range apps {
		if err := ctx.Err(); err != nil {
			return windows, err
		}
		if len(windows) >= maxWindows {
			break
		}
		children, err := s.getChildren(ctx, appID)
		if err != nil {
			if ctx.Err() != nil {
				return windows, ctx.Err()
			}
			continue
		}
		for _, winID := range children {
			if err := ctx.Err(); err != nil {
				return windows, err
			}
			if len(windows) >= maxWindows {
				break
			}
			roleValues, err := s.call(ctx, winID, ATSPIAccessibleGetRole)
			if err != nil {
				if ctx.Err() != nil {
					return windows, ctx.Err()
				}
				continue
			}
			if len(roleValues) != 1 {
				continue
			}
			role, ok := roleValues[0].(uint32)
			if !ok || !isWindowRoleCode(role) {
				continue
			}

			entry := GoWindowEntry{
				ID:    winID,
				AppID: appID,
				Role:  role,
			}

			stateValues, err := s.call(ctx, winID, ATSPIAccessibleGetState)
			if err != nil {
				if ctx.Err() != nil {
					return windows, ctx.Err()
				}
			} else if stateSet, decErr := DecodeStateSetValues(stateValues); decErr == nil {
				if stateSet.Has(ATSPIStateDefunct) {
					continue
				}
				entry.Active = stateSet.Has(ATSPIStateActive)
				entry.Showing = stateSet.Has(ATSPIStateShowing)
				entry.Iconified = stateSet.Has(ATSPIStateIconified)
				entry.Visible = stateSet.Has(ATSPIStateVisible)
			}

			nameValues, err := s.call(ctx, winID, dbusPropertiesGetMethod, ATSPIAccessibleIface, "Name")
			if err != nil {
				if ctx.Err() != nil {
					return windows, ctx.Err()
				}
			} else if name, ok := decodeStringProperty(nameValues); ok {
				entry.Name = sanitizeSnapshotField(name)
			}

			bounds, err := geom.GetExtents(ctx, winID, ATSPICoordScreen)
			if err != nil {
				if ctx.Err() != nil {
					return windows, ctx.Err()
				}
			} else if bounds.Valid() {
				entry.Bounds = bounds
			}

			windows = append(windows, entry)
		}
	}
	return windows, nil
}

// CorrelateForegroundWindow matches native X11 window bounds against candidate
// accessible windows using scaledWindowMatches. Exact matches take precedence
// over proportionally scaled matches, active/showing candidates win ties, and
// iconified or unbounded entries are ignored.
func CorrelateForegroundWindow(candidates []GoWindowEntry, native Rectangle) (GoWindowEntry, bool) {
	if !native.Valid() || len(candidates) == 0 {
		return GoWindowEntry{}, false
	}
	var (
		best          GoWindowEntry
		found         bool
		bestMatchRank int
		bestStateRank int
	)
	for _, candidate := range candidates {
		if candidate.Iconified || !candidate.Bounds.Valid() {
			continue
		}
		matchRank := 0
		switch {
		case candidate.Bounds == native:
			matchRank = 2
		case scaledWindowMatches(candidate.Bounds, native):
			matchRank = 1
		default:
			continue
		}
		stateRank := 0
		if candidate.Active && candidate.Showing {
			stateRank = 2
		} else if candidate.Showing {
			stateRank = 1
		}
		if !found || matchRank > bestMatchRank || (matchRank == bestMatchRank && stateRank > bestStateRank) {
			best = candidate
			found = true
			bestMatchRank = matchRank
			bestStateRank = stateRank
		}
	}
	return best, found
}
