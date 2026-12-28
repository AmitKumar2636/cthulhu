// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

// SetPreferencesProcess scopes geometry-independent foreground matching to the
// UI child launched by this reader. Clear it when that child exits.
func (adapter *Adapter) SetPreferencesProcess(pid int) {
	adapter.preferencesPID.Store(int64(pid))
}
