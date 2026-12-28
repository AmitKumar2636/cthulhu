// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// IsChromiumInternalFrame reports whether snap is a Chromium internal frame
// boundary whose child document can be swapped without invalidating the frame.
func IsChromiumInternalFrame(snap Snapshot) bool {
	return snap.Role == "internal frame" && strings.EqualFold(snap.ToolkitName, "chromium")
}

// ShouldRefreshChromiumFrame reports whether a Chromium internal frame
// boundary must bypass cached children on recapture. Chromium can replace a
// sibling iframe document without invalidating the retained frame object, so
// any non-defunct Chromium internal frame boundary is refreshed.
func ShouldRefreshChromiumFrame(prev, next Snapshot) bool {
	if !IsChromiumInternalFrame(prev) && !IsChromiumInternalFrame(next) {
		return false
	}
	if prev.Defunct && next.Defunct {
		return false
	}
	return true
}

// ChromiumAllowsDoDefault enforces Chromium's anchor activation rule: inert
// text exposes doDefault, so only a non-defunct anchor with a passive text
// child offering clickAncestor may treat doDefault as clickable.
func ChromiumAllowsDoDefault(snap Snapshot, hasPassiveTextChildWithClickAncestor bool) bool {
	if snap.Defunct || !hasPassiveTextChildWithClickAncestor {
		return false
	}
	if snap.HTMLTag != "" {
		return strings.EqualFold(snap.HTMLTag, "a")
	}
	return snap.Role == "link"
}

// ChromiumLiveAtomic reports whether AT-SPI attributes mark a live region
// atomic. Chromium emits atomic=false on ordinary descendants even under
// container-atomic=true, so only explicit atomic=true returns true.
func ChromiumLiveAtomic(attrs map[string]string) bool {
	return attrs["atomic"] == "true"
}

// IsGeckoUnnamedLeaf reports whether snap is a bounded, unnamed, non-editable
// document text leaf whose content may be fingerprinted with DocumentTextDigest.
func IsGeckoUnnamedLeaf(snap Snapshot, childCount int) bool {
	if snap.Defunct || snap.Editable || strings.TrimSpace(snap.Name) != "" {
		return false
	}
	if childCount > 0 || (snap.ChildCountKnown && snap.ChildCount > 0) {
		return false
	}
	if snap.CharacterCount < 0 || snap.CharacterCount > maxSnapshotFieldLength {
		return false
	}
	switch snap.Role {
	case "paragraph", "static", "text", "heading":
		return true
	default:
		return false
	}
}

// ShouldCaptureHeadingVisibleText reports whether a heading's visible text
// should be captured directly because it exposes no accessible name or children.
func ShouldCaptureHeadingVisibleText(snap Snapshot, childCount int) bool {
	return snap.Role == "heading" && IsGeckoUnnamedLeaf(snap, childCount)
}

// IsGeckoTabSelectionEvent reports whether ev is a Gecko browser chrome tab
// selection event (which Gecko emits via SelectionChanged rather than
// object:state-changed:selected).
func IsGeckoTabSelectionEvent(ev Event) bool {
	return ev.Type == SelectionChangedEvent &&
		ev.Source.BrowserTab &&
		ev.Source.Selected &&
		strings.EqualFold(ev.Source.ToolkitName, "gecko")
}

// GTKUsesTableRowSelection reports whether a GTK list container retains a
// Table interface and must resolve selection via selected rows rather than
// counting individual selected cells.
func GTKUsesTableRowSelection(snap Snapshot, hasTableIface bool) bool {
	return hasTableIface &&
		!snap.Defunct &&
		snap.Role == "list" &&
		strings.EqualFold(snap.ToolkitName, "gtk")
}

// PickGTKTreeRowLabel returns the first non-empty sanitized label from a GTK
// tree row's candidate cell labels, truncated to maxLen bytes on a valid UTF-8
// boundary. Passing maxLen <= 0 uses maxSnapshotFieldLength.
func PickGTKTreeRowLabel(candidateLabels []string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = maxSnapshotFieldLength
	}
	for _, candidate := range candidateLabels {
		cleaned := sanitizeSnapshotField(candidate)
		if cleaned == "" {
			continue
		}
		return truncateValidUTF8Bytes(cleaned, maxLen)
	}
	return ""
}

// IsGTKPanelOrAttachedMenu reports whether snap is a showing GTK panel or
// attached menu item anchored to a menu bar through showing, selected menu
// ancestors. Closed menus, hidden submenus, plain panels, and non-GTK toolkits
// return false.
func IsGTKPanelOrAttachedMenu(snap Snapshot) bool {
	if snap.Defunct || !snap.StatesKnown || !snap.Showing {
		return false
	}
	if snap.ToolkitName != "" && !strings.EqualFold(snap.ToolkitName, "gtk") {
		return false
	}
	if !isGoMenuOrItemRole(snap.Role) {
		return false
	}
	for _, ancestors := range [][]Snapshot{snap.BrailleContext, snap.SpeechContext} {
		if len(ancestors) == 0 {
			continue
		}
		previousSelected := snap.Selected
		for depth, anc := range ancestors {
			if depth >= 32 {
				break
			}
			if anc.Role == "menu bar" {
				return previousSelected
			}
			if !isGoMenuOrItemRole(anc.Role) {
				break
			}
			if anc.StatesKnown && (!anc.Showing || anc.Defunct || !anc.Selected) {
				break
			}
			if anc.StatesKnown {
				previousSelected = anc.Selected
			}
		}
	}
	return false
}

// QtUsesTablePolicy reports whether a Qt item view should use table
// row-selection policy. Qt uses TREE even for flat multi-column playlists, so
// the Table interface is required.
func QtUsesTablePolicy(snap Snapshot, hasTableIface bool) bool {
	if !hasTableIface || snap.Defunct {
		return false
	}
	if snap.ToolkitName != "" && !strings.HasPrefix(strings.ToLower(snap.ToolkitName), "qt") {
		return false
	}
	switch snap.Role {
	case "table", "tree", "tree table":
		return true
	default:
		return false
	}
}

// QtEditableComboIsReadOnlyLineEdit reports whether child is the read-only
// line edit of an editable Qt combo box. Qt leaves EDITABLE set on such text
// children, so ReadOnly plus a direct combo-box parent identifies the quirk.
func QtEditableComboIsReadOnlyLineEdit(parent, child Snapshot) bool {
	if parent.Defunct || child.Defunct {
		return false
	}
	if parent.Role != "combo box" {
		return false
	}
	if child.Role != "text" && child.Role != "entry" {
		return false
	}
	return child.ReadOnly
}

// QtFilterVisibleColumns filters table column indices to those reported as
// showing, excluding hidden columns that Qt keeps in the Table interface.
func QtFilterVisibleColumns(count int, isShowing func(int) bool) []int {
	if count <= 0 || isShowing == nil {
		return nil
	}
	var visible []int
	for i := 0; i < count; i++ {
		if isShowing(i) {
			visible = append(visible, i)
		}
	}
	return visible
}

// WinePublisherMatches reports whether an active frame published on
// publisherBus may satisfy window ownership for windowBus. Wine can publish
// active frames from a separate bus belonging to the same X11 client.
func WinePublisherMatches(publisherBus, windowBus string, sameX11Client bool) bool {
	if !validBusName(publisherBus) || !validBusName(windowBus) {
		return false
	}
	return publisherBus == windowBus || sameX11Client
}

// NormalizeWineVirtualDesktopRole maps a Wine virtual desktop's "desktop frame"
// role to "frame" so it is treated as an application window rather than the
// window manager's root desktop frame. Non-Wine snapshots are returned unchanged.
func NormalizeWineVirtualDesktopRole(snap Snapshot) Snapshot {
	if snap.Role != "desktop frame" || !isWineSnapshot(snap) {
		return snap
	}
	snap.Role = "frame"
	return snap
}

func isWineSnapshot(snap Snapshot) bool {
	if strings.EqualFold(snap.ToolkitName, "wine") {
		return true
	}
	proc := strings.ToLower(snap.ApplicationProcess)
	return proc == "wine" || proc == "wine64" || proc == "wine-preloader" ||
		proc == "wine64-preloader" || strings.HasPrefix(proc, "wine-")
}

// NormalizeLibreOfficeCellText sanitizes LibreOffice cell text or formula
// strings while preserving internal whitespace and truncating from the end
// (keeping the prefix) to at most maxLen bytes on a valid UTF-8 boundary.
// Passing maxLen <= 0 uses maxSnapshotFieldLength.
func NormalizeLibreOfficeCellText(raw string, maxLen int) string {
	if maxLen <= 0 {
		maxLen = maxSnapshotFieldLength
	}
	if raw == "" {
		return ""
	}
	value := strings.ToValidUTF8(raw, "\uFFFD")
	value = strings.Map(func(r rune) rune {
		if r == '\r' {
			return '\n'
		}
		if r != '\n' && r != '\t' && unicode.IsControl(r) {
			return '\uFFFD'
		}
		return r
	}, value)
	return truncateValidUTF8Bytes(value, maxLen)
}

// IsLibreOfficeSpreadsheetCell reports whether snap represents a LibreOffice
// Calc spreadsheet table cell using verified LibreOffice metadata or process
// identity (never accessible names or window titles).
func IsLibreOfficeSpreadsheetCell(snap Snapshot) bool {
	if snap.Defunct || snap.Role != "table cell" {
		return false
	}
	if snap.LibreOffice != nil && snap.LibreOffice.InSpreadsheet && snap.LibreOffice.Cell {
		return true
	}
	return IsLibreOfficeProcess(snap.ApplicationProcess) && snap.Spreadsheet
}

func truncateValidUTF8Bytes(value string, maxLen int) string {
	if maxLen <= 0 || len(value) <= maxLen {
		return value
	}
	value = value[:maxLen]
	for len(value) > 0 && !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}
