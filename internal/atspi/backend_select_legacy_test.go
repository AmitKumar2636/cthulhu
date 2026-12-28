// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

import "testing"

func TestDefaultBackendSelectionLegacy(t *testing.T) {
	sel := DefaultBackendSelection()
	if sel.Kind != BackendKindLegacy {
		t.Fatalf("DefaultBackendSelection().Kind = %q, want %q", sel.Kind, BackendKindLegacy)
	}
	backend, err := NewBackend(BackendSelection{Kind: BackendKindGo})
	if err != nil {
		t.Fatalf("NewBackend(BackendKindGo): %v", err)
	}
	if _, ok := backend.(*GoAdapter); !ok {
		t.Fatalf("NewBackend(BackendKindGo) returned %T, want *GoAdapter", backend)
	}
	legacy, err := NewBackend(BackendSelection{Kind: BackendKindLegacy})
	if err != nil {
		t.Fatalf("NewBackend(BackendKindLegacy): %v", err)
	}
	if _, ok := legacy.(*Adapter); !ok {
		t.Fatalf("NewBackend(BackendKindLegacy) returned %T, want *Adapter", legacy)
	}
}
