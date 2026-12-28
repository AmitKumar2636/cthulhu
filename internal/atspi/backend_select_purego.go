// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build atspi_purego

package atspi

import "errors"

func defaultBackendKind() BackendKind {
	return BackendKindGo
}

func newLegacyBackend() (Backend, error) {
	return nil, errors.New("libatspi legacy backend is disabled in this build (-tags atspi_purego)")
}
