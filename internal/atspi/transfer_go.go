// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

// DefaultTransferMaxBytes matches the native ReadTransferItem limit.
const DefaultTransferMaxBytes = 4096

var (
	// ErrSecureInputActive reports that an operation was refused because
	// secure input (e.g., screen lock) is active.
	ErrSecureInputActive = errors.New("secure input active")
	// ErrProtectedItem reports that a transfer read was refused for a
	// password or otherwise protected accessible object.
	ErrProtectedItem = errors.New("protected item")
)

// GoTransferItem holds one bounded text snippet or explicit file path read
// from an AT-SPI2 object without CGO.
type GoTransferItem struct {
	Text string
	Path string
}

// GoTransferReader reads bounded transfer items over D-Bus without CGO,
// refusing secure input and redacting password controls.
type GoTransferReader struct {
	Registry    *ProviderRegistry
	Caller      DBusCaller
	CallTimeout time.Duration
	MaxBytes    int
}

// NewGoTransferReader constructs a GoTransferReader backed directly by caller.
func NewGoTransferReader(caller DBusCaller) *GoTransferReader {
	return &GoTransferReader{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
		MaxBytes:    DefaultTransferMaxBytes,
	}
}

// NewGoTransferReaderWithRegistry constructs a GoTransferReader routing calls
// through registry.
func NewGoTransferReaderWithRegistry(registry *ProviderRegistry) *GoTransferReader {
	return &GoTransferReader{
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
		MaxBytes:    DefaultTransferMaxBytes,
	}
}

func (r *GoTransferReader) timeout() time.Duration {
	if r == nil || r.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return r.CallTimeout
}

func (r *GoTransferReader) maxBytes() int {
	if r == nil || r.MaxBytes <= 0 {
		return DefaultTransferMaxBytes
	}
	return r.MaxBytes
}

func (r *GoTransferReader) call(ctx context.Context, call DBusCall) ([]any, error) {
	return callProviderOrCaller(ctx, r.Registry, r.Caller, r.timeout(), call)
}

// ReadTransferItem reads one explicit file path or one bounded line/selection/
// name/value from id. It never walks descendants, refuses calls when secure is
// true, and refuses password controls without reading their contents.
func (r *GoTransferReader) ReadTransferItem(ctx context.Context, id ObjectID, secure bool) (GoTransferItem, error) {
	if r == nil {
		return GoTransferItem{}, errors.New("AT-SPI Go transfer reader is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GoTransferItem{}, err
	}
	if secure {
		return GoTransferItem{}, ErrSecureInputActive
	}
	if !id.Valid() {
		return GoTransferItem{}, ErrStaleObject
	}

	path := dbus.ObjectPath(id.Path)
	roleName, err := r.readRoleName(ctx, id.BusName, path)
	if err != nil {
		if isGoneDBusError(err) {
			return GoTransferItem{}, ErrStaleObject
		}
		return GoTransferItem{}, err
	}
	if isPasswordRole(roleName) {
		return GoTransferItem{}, ErrProtectedItem
	}

	if states, err := r.readStates(ctx, id.BusName, path); err == nil && states.Has(ATSPIStateDefunct) {
		return GoTransferItem{}, ErrStaleObject
	} else if err != nil && isGoneDBusError(err) {
		return GoTransferItem{}, ErrStaleObject
	}

	attrs, err := r.readAttributes(ctx, id.BusName, path)
	if err != nil && isGoneDBusError(err) {
		return GoTransferItem{}, ErrStaleObject
	}
	if attrs != nil {
		if strings.EqualFold(strings.TrimSpace(attrs["input-type"]), "password") {
			return GoTransferItem{}, ErrProtectedItem
		}
		for _, key := range []string{"file-uri", "uri", "file-path"} {
			candidate := strings.TrimSpace(attrs[key])
			if strings.HasPrefix(candidate, "file:") || strings.HasPrefix(candidate, "/") {
				if len(candidate) >= r.maxBytes() {
					return GoTransferItem{}, errors.New("focused item exceeds transfer limit")
				}
				if strings.ContainsRune(candidate, 0) || !utf8.ValidString(candidate) {
					return GoTransferItem{}, errors.New("invalid file path attribute")
				}
				return GoTransferItem{Path: candidate}, nil
			}
		}
	}

	// File icons and rows without explicit paths must not become text messages.
	isSpreadsheet := attrs != nil && strings.EqualFold(strings.TrimSpace(attrs["spreadsheet"]), "true")
	if roleName == "icon" || roleName == "list item" || (roleName == "table cell" && !isSpreadsheet) {
		return GoTransferItem{}, errors.New("file item does not expose a reliable path")
	}

	limit := r.maxBytes()
	value, hasText, err := r.readBoundedTextOrSelection(ctx, id.BusName, path, limit)
	if err != nil {
		if isGoneDBusError(err) {
			return GoTransferItem{}, ErrStaleObject
		}
		return GoTransferItem{}, err
	}
	if !hasText {
		value, err = r.readNameOrValue(ctx, id.BusName, path)
		if err != nil {
			if isGoneDBusError(err) {
				return GoTransferItem{}, ErrStaleObject
			}
			return GoTransferItem{}, err
		}
	}

	value = strings.ToValidUTF8(value, "")
	value = strings.TrimRight(value, "\r\n")
	if len(value) >= limit {
		return GoTransferItem{}, errors.New("focused item exceeds transfer limit")
	}
	if value == "" {
		return GoTransferItem{}, errors.New("focused item has no text or path")
	}
	if err := ctx.Err(); err != nil {
		return GoTransferItem{}, err
	}
	normalized := strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(value)
	return GoTransferItem{Text: normalized}, nil
}

func (r *GoTransferReader) readRoleName(ctx context.Context, busName string, path dbus.ObjectPath) (string, error) {
	values, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetRole,
	})
	if err == nil && len(values) == 1 {
		if code, ok := unwrapVariant(values[0]).(uint32); ok {
			return ATSPIRoleName(code), nil
		}
		return "", fmt.Errorf("%w: GetRole returned type %T, want uint32", ErrWireMalformed, values[0])
	}
	if err != nil && !errors.Is(err, ErrDBusUnsupported) {
		return "", err
	}
	nameValues, nameErr := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetRoleName,
	})
	if nameErr != nil {
		return "", nameErr
	}
	raw, decodeErr := decodeStringReply(nameValues, "Accessible.GetRoleName")
	if decodeErr != nil {
		return "", decodeErr
	}
	return strings.TrimSpace(strings.ToLower(raw)), nil
}

func (r *GoTransferReader) readStates(ctx context.Context, busName string, path dbus.ObjectPath) (ATSPIStateSet, error) {
	values, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetState,
	})
	if err != nil {
		return ATSPIStateSet{}, err
	}
	return DecodeStateSetValues(values)
}

func (r *GoTransferReader) readAttributes(ctx context.Context, busName string, path dbus.ObjectPath) (map[string]string, error) {
	values, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetAttributes,
	})
	if err != nil {
		return nil, err
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetAttributes returned %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeAttributes(values[0])
}

func (r *GoTransferReader) readBoundedTextOrSelection(ctx context.Context, busName string, path dbus.ObjectPath, limit int) (string, bool, error) {
	// Prefer an active text selection when exposed.
	if nSelValues, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPITextGetNSelections,
	}); err == nil {
		if nSel, ok := decodeInt32Property(nSelValues); ok && nSel > 0 {
			selValues, selErr := r.call(ctx, DBusCall{
				BusName: busName,
				Path:    path,
				Method:  ATSPITextGetSelection,
				Args:    []any{int32(0)},
			})
			if selErr == nil && len(selValues) == 2 {
				start, sOK := asInt32(unwrapVariant(selValues[0]))
				end, eOK := asInt32(unwrapVariant(selValues[1]))
				if sOK && eOK && start >= 0 && end > start {
					boundedEnd := end
					if int64(boundedEnd)-int64(start) > int64(limit) {
						return "", true, errors.New("focused item exceeds transfer limit")
					}
					text, textErr := r.readTextRange(ctx, busName, path, start, boundedEnd)
					if textErr == nil {
						return text, true, nil
					}
					return "", true, textErr
				}
			}
		}
	} else if !errors.Is(err, ErrDBusUnsupported) && isGoneDBusError(err) {
		return "", false, err
	}

	// Read the current caret line when Text interface is supported.
	caretValues, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPITextIface, atspiTextCaretOffset},
	})
	if err != nil {
		if errors.Is(err, ErrDBusUnsupported) {
			return "", false, nil
		}
		return "", false, err
	}
	offset, ok := decodeInt32Property(caretValues)
	if !ok {
		return "", false, fmt.Errorf("%w: Text.CaretOffset returned unexpected value", ErrWireMalformed)
	}
	if offset < 0 {
		offset = 0
	}
	lineValues, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPITextGetStringAtOffset,
		Args:    []any{offset, ATSPITextGranularityLine},
	})
	if err == nil {
		rng, decErr := DecodeTextRange(lineValues)
		if decErr != nil {
			return "", true, decErr
		}
		return rng.Text, true, nil
	}
	if !errors.Is(err, ErrDBusUnsupported) {
		return "", true, errors.New("focused line unavailable")
	}
	// Fallback to bounded Text.GetText when GetStringAtOffset is unsupported.
	text, fallbackErr := r.readTextRange(ctx, busName, path, 0, int32(min(limit, math.MaxInt32)))
	if fallbackErr != nil {
		return "", true, errors.New("focused line unavailable")
	}
	return text, true, nil
}

func (r *GoTransferReader) readTextRange(ctx context.Context, busName string, path dbus.ObjectPath, start, end int32) (string, error) {
	values, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPITextGetText,
		Args:    []any{start, end},
	})
	if err != nil {
		return "", err
	}
	return decodeStringReply(values, "Text.GetText")
}

func (r *GoTransferReader) readNameOrValue(ctx context.Context, busName string, path dbus.ObjectPath) (string, error) {
	nameValues, err := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, "Name"},
	})
	if err == nil {
		if name, ok := decodeStringProperty(nameValues); ok && name != "" {
			return name, nil
		}
	} else if !errors.Is(err, ErrDBusUnsupported) && isGoneDBusError(err) {
		return "", err
	}

	valValues, valErr := r.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIValueIface, "CurrentValue"},
	})
	if valErr != nil {
		if errors.Is(valErr, ErrDBusUnsupported) {
			return "", nil
		}
		return "", valErr
	}
	if len(valValues) != 1 {
		return "", nil
	}
	num, ok := unwrapVariant(valValues[0]).(float64)
	if !ok {
		if i, iOK := asInt32(unwrapVariant(valValues[0])); iOK {
			num = float64(i)
		} else {
			return "", nil
		}
	}
	if math.IsNaN(num) || math.IsInf(num, 0) {
		return "", nil
	}
	return strconv.FormatFloat(num, 'f', -1, 64), nil
}

func isPasswordRole(role string) bool {
	return strings.EqualFold(strings.TrimSpace(role), "password text")
}

func isGoneDBusError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrStaleObject) || errors.Is(err, ErrObjectNotFound) || errors.Is(err, ErrDBusServiceGone) {
		return true
	}
	kind := ClassifyDBusError(err)
	return kind == DBusErrorObjectMissing || kind == DBusErrorServiceGone
}
