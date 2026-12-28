// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

// Owned by the GLib thread and cleared with the foreground client. This only
// resolves process identity; fresh window state and geometry still decide
// whether an accessible can own focus.
func (adapter *Adapter) foregroundProcessID(pid int) int {
	client := adapter.Foreground().Client
	if client.Window == 0 || client.PID <= 0 || pid <= 0 || pid == client.PID {
		return pid
	}
	matched, known := adapter.foregroundProcesses[pid]
	if !known {
		matched = sameFlatpakInstance("/proc", client.PID, pid)
		if adapter.foregroundProcesses == nil || len(adapter.foregroundProcesses) >= 128 {
			adapter.foregroundProcesses = make(map[int]bool)
		}
		adapter.foregroundProcesses[pid] = matched
	}
	if matched {
		return client.PID
	}
	return pid
}
