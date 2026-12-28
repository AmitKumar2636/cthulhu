// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	// DefaultMaxFocusedAncestors bounds the privacy ancestor walk matching
	// nativeFocusedLineContext in current_line_native.go.
	DefaultMaxFocusedAncestors  = 64
	defaultFocusedWalkTimeout   = 100 * time.Millisecond
)

// GoFocusedSnapshotReader fetches a live focused node snapshot without CGO and
// walks its ancestor chain (bounded and cycle-guarded) to enforce password and
// secure-input privacy boundaries.
type GoFocusedSnapshotReader struct {
	Registry        *ProviderRegistry
	Caller          DBusCaller
	SnapshotFetcher *GoSnapshotFetcher
	MaxAncestors    int
	CallTimeout     time.Duration
	AncestorTimeout time.Duration
}

// NewGoFocusedSnapshotReader constructs a GoFocusedSnapshotReader backed by
// caller and an optional snapshot fetcher.
func NewGoFocusedSnapshotReader(caller DBusCaller, fetcher *GoSnapshotFetcher) *GoFocusedSnapshotReader {
	return &GoFocusedSnapshotReader{
		Caller:          caller,
		SnapshotFetcher: fetcher,
		MaxAncestors:    DefaultMaxFocusedAncestors,
		CallTimeout:     DefaultDBusCallTimeout,
		AncestorTimeout: defaultFocusedWalkTimeout,
	}
}

// NewGoFocusedSnapshotReaderWithRegistry constructs a GoFocusedSnapshotReader
// routing calls through registry and defaulting to a fresh GoSnapshotFetcher.
func NewGoFocusedSnapshotReaderWithRegistry(registry *ProviderRegistry) *GoFocusedSnapshotReader {
	return &GoFocusedSnapshotReader{
		Registry:        registry,
		SnapshotFetcher: NewGoSnapshotFetcher(registry),
		MaxAncestors:    DefaultMaxFocusedAncestors,
		CallTimeout:     DefaultDBusCallTimeout,
		AncestorTimeout: defaultFocusedWalkTimeout,
	}
}

func (r *GoFocusedSnapshotReader) maxAncestors() int {
	if r == nil || r.MaxAncestors <= 0 {
		return DefaultMaxFocusedAncestors
	}
	return r.MaxAncestors
}

func (r *GoFocusedSnapshotReader) callTimeout() time.Duration {
	if r == nil || r.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return r.CallTimeout
}

func (r *GoFocusedSnapshotReader) ancestorTimeout() time.Duration {
	if r == nil || r.AncestorTimeout <= 0 {
		return defaultFocusedWalkTimeout
	}
	return r.AncestorTimeout
}

func (r *GoFocusedSnapshotReader) resolveFetcher() (*GoSnapshotFetcher, error) {
	if r.SnapshotFetcher != nil {
		return r.SnapshotFetcher, nil
	}
	if r.Registry != nil {
		return NewGoSnapshotFetcher(r.Registry), nil
	}
	return nil, errors.New("AT-SPI Go focused snapshot reader has no snapshot fetcher or registry")
}

func (r *GoFocusedSnapshotReader) walkRegistry() *ProviderRegistry {
	if r.Registry != nil {
		return r.Registry
	}
	if r.Caller == nil && r.SnapshotFetcher != nil {
		return r.SnapshotFetcher.Registry
	}
	return nil
}

// ReadFocusedSnapshot captures a fresh live Snapshot of focus via
// SnapshotFetcher and walks up to MaxAncestors (default 64) ancestors with cycle
// detection to check password privacy boundaries. When secure is true, all text
// capture is refused immediately without issuing D-Bus calls.
func (r *GoFocusedSnapshotReader) ReadFocusedSnapshot(ctx context.Context, focus ObjectID, secure bool) (Snapshot, error) {
	if r == nil {
		return Snapshot{}, errors.New("AT-SPI Go focused snapshot reader is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if secure {
		return Snapshot{}, ErrSecureInputActive
	}
	if !focus.Valid() {
		return Snapshot{}, ErrStaleObject
	}

	fetcher, err := r.resolveFetcher()
	if err != nil {
		return Snapshot{}, err
	}

	captured, err := fetcher.FetchNode(ctx, focus, GoSnapshotOptions{
		SkipChildren:  true,
		IgnoreCache:   true,
		IncludeBounds: true,
		IncludeValue:  true,
		IncludeText:   true,
	})
	if err != nil {
		return Snapshot{}, err
	}
	snapshot := captured.Snapshot
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}

	ancestors, passwordBoundary := r.walkPrivacyAncestors(ctx, focus, snapshot.Role)
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if passwordBoundary {
		redactFocusedPasswordFields(&snapshot)
	}
	if len(ancestors) > 1 {
		snapshot.BrailleContext = ancestors[1:]
	}
	return snapshot, nil
}

// walkPrivacyAncestors mirrors nativeFocusedLineContext: starting at focus,
// it walks parent links up to MaxAncestors (default 64) without scanning
// children, stops cleanly at role == "application", guards against cycles, and
// records whether any node in the chain crosses a password boundary. Failed,
// cyclic, or truncated walks return nil ancestors without failing the read.
func (r *GoFocusedSnapshotReader) walkPrivacyAncestors(ctx context.Context, focus ObjectID, focusRole string) ([]Snapshot, bool) {
	walkCtx, cancel := context.WithTimeout(ctx, r.ancestorTimeout())
	defer cancel()

	limit := r.maxAncestors()
	timeout := r.callTimeout()
	registry := r.walkRegistry()
	caller := r.Caller
	if registry == nil && caller == nil {
		return nil, isPasswordRole(focusRole)
	}

	passwordBoundary := isPasswordRole(focusRole)
	seen := make(map[ObjectID]bool, limit)
	chain := make([]Snapshot, 0, min(limit, 16))
	current := focus
	complete := false

	for len(chain) < limit && walkCtx.Err() == nil {
		if !current.Valid() || current.Path == atspiNullObjectPath || seen[current] {
			break
		}
		seen[current] = true

		path := dbus.ObjectPath(current.Path)
		role, err := readAncestorRole(walkCtx, registry, caller, timeout, current.BusName, path)
		if err != nil {
			break
		}
		if isPasswordRole(role) {
			passwordBoundary = true
		}

		defunct, err := readAncestorDefunct(walkCtx, registry, caller, timeout, current.BusName, path)
		if err != nil {
			break
		}

		chain = append(chain, Snapshot{
			BusName: current.BusName,
			Path:    current.Path,
			Role:    role,
			Defunct: defunct,
		})
		if role == "application" {
			complete = walkCtx.Err() == nil
			break
		}

		parent, err := readAncestorParent(walkCtx, registry, caller, timeout, current.BusName, path)
		if err != nil || !parent.Valid() || parent.Path == atspiNullObjectPath {
			break
		}
		current = parent
	}

	if !complete {
		return nil, passwordBoundary
	}
	return chain, passwordBoundary
}

func readAncestorRole(ctx context.Context, registry *ProviderRegistry, caller DBusCaller, timeout time.Duration, busName string, path dbus.ObjectPath) (string, error) {
	values, err := callProviderOrCaller(ctx, registry, caller, timeout, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetRoleName,
	})
	if err == nil {
		raw, decErr := decodeStringReply(values, "Accessible.GetRoleName")
		if decErr == nil && strings.TrimSpace(raw) != "" {
			return strings.TrimSpace(strings.ToLower(raw)), nil
		}
	}
	codeValues, codeErr := callProviderOrCaller(ctx, registry, caller, timeout, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetRole,
	})
	if codeErr != nil {
		if err != nil {
			return "", err
		}
		return "", codeErr
	}
	if len(codeValues) != 1 {
		return "", ErrWireMalformed
	}
	code, ok := unwrapVariant(codeValues[0]).(uint32)
	if !ok {
		return "", ErrWireMalformed
	}
	return ATSPIRoleName(code), nil
}

func readAncestorDefunct(ctx context.Context, registry *ProviderRegistry, caller DBusCaller, timeout time.Duration, busName string, path dbus.ObjectPath) (bool, error) {
	values, err := callProviderOrCaller(ctx, registry, caller, timeout, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  ATSPIAccessibleGetState,
	})
	if err != nil {
		return false, err
	}
	states, err := DecodeStateSetValues(values)
	if err != nil {
		return false, err
	}
	return states.Has(ATSPIStateDefunct), nil
}

func readAncestorParent(ctx context.Context, registry *ProviderRegistry, caller DBusCaller, timeout time.Duration, busName string, path dbus.ObjectPath) (ObjectID, error) {
	values, err := callProviderOrCaller(ctx, registry, caller, timeout, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, "Parent"},
	})
	if err != nil {
		return ObjectID{}, err
	}
	if len(values) != 1 {
		return ObjectID{}, ErrWireMalformed
	}
	ref, err := DecodeObjectReference(unwrapVariant(values[0]))
	if err != nil {
		return ObjectID{}, err
	}
	if isNullATSPIRef(ref) {
		return ObjectID{}, ErrObjectNotFound
	}
	return ref.ObjectID(), nil
}

func redactFocusedPasswordFields(snapshot *Snapshot) {
	snapshot.Text = ""
	snapshot.ValueText = ""
	snapshot.SelectionText = ""
	snapshot.SelectionStart = 0
	snapshot.SelectionEnd = 0
	snapshot.BrailleLine = ""
	snapshot.BrailleLineStart = 0
	snapshot.BrailleCaret = 0
	snapshot.TextBeforeCaret = ""
	snapshot.CaretCharacter = ""
	snapshot.TextCaretKnown = false
	snapshot.CaretWord = ""
	snapshot.CaretWordStart = 0
	snapshot.CaretWordEnd = 0
	snapshot.CompletionPrefixCharacter = ""
	snapshot.TableRowText = ""
	snapshot.CurrentValue = 0
	snapshot.ValueKnown = false
	snapshot.DocumentTextDigest = [32]byte{}
}
