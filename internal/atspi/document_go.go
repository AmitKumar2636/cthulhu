// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/godbus/dbus/v5"
)

const (
	goDBusPropertiesGetMethod = "org.freedesktop.DBus.Properties.Get"
	goATSPIChildCountProperty = "ChildCount"
)

// GoDocumentPage aliases DocumentPage so pure-Go document helpers share the
// tree's page identity type directly without conversion.
type GoDocumentPage = DocumentPage

// Valid reports whether the page records both a valid tab ID and a URI digest.
func (p DocumentPage) Valid() bool {
	return p.Tab.Valid() && p.URI != [32]byte{}
}

// NewGoDocumentPage builds a GoDocumentPage from a tab ID and raw URI.
func NewGoDocumentPage(tab ObjectID, uri string) GoDocumentPage {
	if !tab.Valid() || uri == "" {
		return GoDocumentPage{}
	}
	return GoDocumentPage{Tab: tab, URI: HashDocumentURI(uri)}
}

// HashDocumentURI returns the SHA-256 digest of uri, or the zero digest when
// uri is empty.
func HashDocumentURI(uri string) [32]byte {
	if uri == "" {
		return [32]byte{}
	}
	return sha256.Sum256([]byte(uri))
}

// ValidateDocumentBranchOrder verifies that the provider's live ChildCount and
// child slots under parent match expectedChildren. It returns
// ErrIncompleteTree on any count or order mismatch.
func ValidateDocumentBranchOrder(ctx context.Context, caller DBusCaller, parent ObjectID, expectedChildren []ObjectID) error {
	if !parent.Valid() {
		return ErrStaleObject
	}
	if caller == nil {
		return errors.New("AT-SPI D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	count, err := queryChildCount(ctx, caller, parent)
	if err != nil {
		return err
	}
	if count != len(expectedChildren) {
		return ErrIncompleteTree
	}
	return validateChildSlots(ctx, caller, parent, expectedChildren, 0, count-1)
}

// ValidateDocumentBranchOrderAt verifies parent's ChildCount and the slot of
// child plus its immediately adjacent siblings against expectedChildren,
// matching origin/testing's validateNativeDocumentBranchOrder.
func ValidateDocumentBranchOrderAt(ctx context.Context, caller DBusCaller, parent, child ObjectID, expectedChildren []ObjectID) error {
	if !parent.Valid() || !child.Valid() {
		return ErrStaleObject
	}
	index := slices.Index(expectedChildren, child)
	if index < 0 {
		return ErrStaleObject
	}
	if caller == nil {
		return errors.New("AT-SPI D-Bus caller is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	count, err := queryChildCount(ctx, caller, parent)
	if err != nil {
		return err
	}
	if count != len(expectedChildren) {
		return ErrIncompleteTree
	}
	start := max(0, index-1)
	end := min(count-1, index+1)
	return validateChildSlots(ctx, caller, parent, expectedChildren, start, end)
}

func queryChildCount(ctx context.Context, caller DBusCaller, parent ObjectID) (int, error) {
	values, err := caller.Call(ctx, DBusCall{
		BusName: parent.BusName,
		Path:    dbus.ObjectPath(parent.Path),
		Method:  goDBusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, goATSPIChildCountProperty},
	})
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, WrapDBusError(err)
	}
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: ChildCount reply has %d values, want 1", ErrWireMalformed, len(values))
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
	default:
		return 0, fmt.Errorf("%w: ChildCount has type %T, want integer", ErrWireMalformed, raw)
	}
}

func validateChildSlots(ctx context.Context, caller DBusCaller, parent ObjectID, expected []ObjectID, start, end int) error {
	for slot := start; slot <= end; slot++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		values, err := caller.Call(ctx, DBusCall{
			BusName: parent.BusName,
			Path:    dbus.ObjectPath(parent.Path),
			Method:  ATSPIAccessibleGetChildAtIndex,
			Args:    []any{int32(slot)},
		})
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return WrapDBusError(err)
		}
		ref, err := DecodeObjectReferenceValues(values)
		if err != nil {
			return err
		}
		if ref.ObjectID() != expected[slot] {
			return ErrIncompleteTree
		}
	}
	return ctx.Err()
}

// DocumentTargetSetsCaretGo reports whether placing the provider text caret is
// allowed for snap. Disabled controls remain browse stops, but moving their
// caret can cause Chromium to refocus the document and reset virtual navigation.
func DocumentTargetSetsCaretGo(snap Snapshot) bool {
	return !snap.SensitiveKnown || snap.Sensitive
}

// IsDocumentObjectRetired reports whether snap or err proves a document object
// has retired (defunct state, ErrDeadObject, missing-object or service-gone
// D-Bus error, or Chromium's missing-object error text).
func IsDocumentObjectRetired(err error, snap Snapshot) bool {
	if snap.Defunct {
		return true
	}
	if err == nil {
		return false
	}
	if errors.Is(err, ErrDeadObject) {
		return true
	}
	switch ClassifyDBusError(err) {
	case DBusErrorObjectMissing, DBusErrorServiceGone:
		return true
	}
	msg := strings.ToLower(strings.TrimSpace(err.Error()))
	return strings.Contains(msg, "could not be processed as object") &&
		strings.Contains(msg, "does not exist")
}
