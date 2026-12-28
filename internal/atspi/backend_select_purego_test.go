// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build atspi_purego

package atspi

import "testing"

func TestDefaultBackendSelectionPureGo(t *testing.T) {
	sel := DefaultBackendSelection()
	if sel.Kind != BackendKindGo {
		t.Fatalf("DefaultBackendSelection().Kind = %q, want %q", sel.Kind, BackendKindGo)
	}
	backend, err := NewBackend(sel)
	if err != nil {
		t.Fatalf("NewBackend(DefaultBackendSelection()): %v", err)
	}
	if _, ok := backend.(*GoAdapter); !ok {
		t.Fatalf("NewBackend(BackendKindGo) returned %T, want *GoAdapter", backend)
	}
	if _, err := NewBackend(BackendSelection{Kind: BackendKindLegacy}); err == nil {
		t.Fatal("NewBackend(BackendKindLegacy) succeeded under -tags atspi_purego, want error")
	}
}
