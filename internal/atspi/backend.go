// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
)

// BackendKind identifies an internal AT-SPI backend implementation during the
// pure-Go migration. It is not a user-facing preference.
type BackendKind string

const (
	// BackendKindLegacy selects the existing libatspi/C backend.
	BackendKindLegacy BackendKind = "libatspi"
	// BackendKindGo selects the pure-Go D-Bus backend once capture and event
	// layers are wired.
	BackendKindGo BackendKind = "go"
)

// Backend is the minimal adapter surface consumed by the reader. The legacy
// *Adapter satisfies it unchanged; later milestones implement the same
// contract with the pure-Go provider/cache/registry layers.
type Backend interface {
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Events() <-chan Event
	Overflow() uint64
	TreeInvalidations() uint64
	CaptureDesktop(ctx context.Context) (*AccessibleTree, error)
	CaptureReviewWindow(ctx context.Context, focus ObjectID) (*AccessibleTree, error)
	CaptureDocument(ctx context.Context, focus ObjectID) (*AccessibleTree, error)
	CaptureDocumentText(ctx context.Context, focus ObjectID) (*AccessibleTree, error)
}

// BackendSelection selects the backend implementation internally.
type BackendSelection struct {
	Kind BackendKind
}

// DefaultBackendSelection preserves the legacy backend default in M1.
func DefaultBackendSelection() BackendSelection {
	return BackendSelection{Kind: BackendKindLegacy}
}

// NewBackend constructs the selected backend. The default selection remains
// the legacy adapter; the pure-Go selection reports unavailable until the
// capture and event layers land in M2/M3.
func NewBackend(selection BackendSelection) (Backend, error) {
	switch selection.Kind {
	case "", BackendKindLegacy:
		return New(), nil
	case BackendKindGo:
		return nil, errors.New("pure-Go AT-SPI backend capture and event layers are not available yet")
	default:
		return nil, fmt.Errorf("unknown AT-SPI backend kind %q", selection.Kind)
	}
}

var _ Backend = (*Adapter)(nil)
