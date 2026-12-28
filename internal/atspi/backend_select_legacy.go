// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

func defaultBackendKind() BackendKind {
	return BackendKindLegacy
}

func newLegacyBackend() (Backend, error) {
	return New(), nil
}

var _ Backend = (*Adapter)(nil)
