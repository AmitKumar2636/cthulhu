// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestProviderQuirkChromium(t *testing.T) {
	frame := Snapshot{BusName: ":1.1", Path: "/f1", Role: "internal frame", ToolkitName: "Chromium"}
	if !IsChromiumInternalFrame(frame) {
		t.Fatal("expected Chromium internal frame match")
	}
	if IsChromiumInternalFrame(Snapshot{Role: "internal frame", ToolkitName: "Gecko"}) {
		t.Fatal("Gecko internal frame must not match Chromium quirk")
	}
	if IsChromiumInternalFrame(Snapshot{Role: "internal frame"}) {
		t.Fatal("empty toolkit must not match Chromium quirk")
	}
	if IsChromiumInternalFrame(Snapshot{Role: "panel", ToolkitName: "Chromium"}) {
		t.Fatal("panel must not match Chromium internal frame")
	}

	if !ShouldRefreshChromiumFrame(frame, frame) {
		t.Fatal("identical live Chromium internal frame must still refresh boundary")
	}
	defunctFrame := frame
	defunctFrame.Defunct = true
	if !ShouldRefreshChromiumFrame(frame, defunctFrame) {
		t.Fatal("live-to-defunct transition must refresh boundary")
	}
	if ShouldRefreshChromiumFrame(defunctFrame, defunctFrame) {
		t.Fatal("defunct-to-defunct Chromium internal frame need not refresh")
	}
	other := Snapshot{BusName: ":1.1", Path: "/p", Role: "panel", ToolkitName: "GTK"}
	if ShouldRefreshChromiumFrame(other, other) {
		t.Fatal("non-Chromium frame must not refresh")
	}

	anchor := Snapshot{Role: "link", HTMLTag: "a"}
	if !ChromiumAllowsDoDefault(anchor, true) {
		t.Fatal("anchor with passive clickAncestor child should allow doDefault")
	}
	if ChromiumAllowsDoDefault(anchor, false) {
		t.Fatal("anchor without passive clickAncestor child must reject doDefault")
	}
	if !ChromiumAllowsDoDefault(Snapshot{Role: "link"}, true) {
		t.Fatal("link without HTMLTag should allow doDefault when passive child has clickAncestor")
	}
	if ChromiumAllowsDoDefault(Snapshot{Role: "static", HTMLTag: "span"}, true) {
		t.Fatal("inert span must reject doDefault even with child flag")
	}
	if ChromiumAllowsDoDefault(Snapshot{Role: "link", HTMLTag: "a", Defunct: true}, true) {
		t.Fatal("defunct anchor must reject doDefault")
	}

	if !ChromiumLiveAtomic(map[string]string{"atomic": "true"}) {
		t.Fatal("atomic=true must return true")
	}
	for _, tc := range []map[string]string{
		nil,
		{},
		{"atomic": "false"},
		{"container-atomic": "true"},
		{"container-atomic": "true", "atomic": "false"},
		{"atomic": "TRUE"},
	} {
		if ChromiumLiveAtomic(tc) {
			t.Fatalf("ChromiumLiveAtomic(%v) = true, want false", tc)
		}
	}
}

func TestProviderQuirkGecko(t *testing.T) {
	for _, role := range []string{"paragraph", "static", "text", "heading"} {
		snap := Snapshot{Role: role, CharacterCount: 12}
		if !IsGeckoUnnamedLeaf(snap, 0) {
			t.Fatalf("expected %s unnamed leaf match", role)
		}
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", Name: "Named"}, 0) {
		t.Fatal("named paragraph must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", Editable: true}, 0) {
		t.Fatal("editable paragraph must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", Defunct: true}, 0) {
		t.Fatal("defunct paragraph must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph"}, 1) {
		t.Fatal("paragraph with children must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", ChildCountKnown: true, ChildCount: 2}, 0) {
		t.Fatal("paragraph with known non-zero ChildCount must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", CharacterCount: maxSnapshotFieldLength + 1}, 0) {
		t.Fatal("oversized paragraph must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "paragraph", CharacterCount: -1}, 0) {
		t.Fatal("negative CharacterCount must not match unnamed leaf")
	}
	if IsGeckoUnnamedLeaf(Snapshot{Role: "button"}, 0) {
		t.Fatal("button must not match unnamed leaf")
	}

	if !ShouldCaptureHeadingVisibleText(Snapshot{Role: "heading", CharacterCount: 5}, 0) {
		t.Fatal("unnamed childless heading should capture visible text")
	}
	if ShouldCaptureHeadingVisibleText(Snapshot{Role: "paragraph", CharacterCount: 5}, 0) {
		t.Fatal("paragraph must not match heading visible text quirk")
	}
	if ShouldCaptureHeadingVisibleText(Snapshot{Role: "heading", Name: "Title"}, 0) {
		t.Fatal("named heading must not trigger fallback capture")
	}
	if ShouldCaptureHeadingVisibleText(Snapshot{Role: "heading"}, 1) {
		t.Fatal("heading with children must not trigger fallback capture")
	}

	geckoTab := Event{
		Type: SelectionChangedEvent,
		Source: Snapshot{
			Role:        "page tab",
			BrowserTab:  true,
			Selected:    true,
			ToolkitName: "Gecko",
		},
	}
	if !IsGeckoTabSelectionEvent(geckoTab) {
		t.Fatal("expected Gecko browser tab selection event match")
	}
	nonBrowserTab := geckoTab
	nonBrowserTab.Source.BrowserTab = false
	if IsGeckoTabSelectionEvent(nonBrowserTab) {
		t.Fatal("page-authored tab must not match Gecko chrome tab selection")
	}
	wrongToolkit := geckoTab
	wrongToolkit.Source.ToolkitName = "Chromium"
	if IsGeckoTabSelectionEvent(wrongToolkit) {
		t.Fatal("Chromium tab must not match Gecko tab selection")
	}
	wrongEvent := geckoTab
	wrongEvent.Type = SelectedStateEvent
	if IsGeckoTabSelectionEvent(wrongEvent) {
		t.Fatal("SelectedStateEvent must not match SelectionChangedEvent check")
	}
	unselected := geckoTab
	unselected.Source.Selected = false
	if IsGeckoTabSelectionEvent(unselected) {
		t.Fatal("unselected tab must not match")
	}
}

func TestProviderQuirkGTK(t *testing.T) {
	gtkList := Snapshot{Role: "list", ToolkitName: "GTK"}
	if !GTKUsesTableRowSelection(gtkList, true) {
		t.Fatal("expected GTK list with Table interface to use row selection")
	}
	if GTKUsesTableRowSelection(gtkList, false) {
		t.Fatal("GTK list without Table interface must return false")
	}
	if GTKUsesTableRowSelection(Snapshot{Role: "list", ToolkitName: "Qt"}, true) {
		t.Fatal("Qt list must not match GTK row selection quirk")
	}
	if GTKUsesTableRowSelection(Snapshot{Role: "table", ToolkitName: "GTK"}, true) {
		t.Fatal("GTK table role should not trigger list-as-table quirk")
	}
	if GTKUsesTableRowSelection(Snapshot{Role: "list", ToolkitName: "GTK", Defunct: true}, true) {
		t.Fatal("defunct GTK list must return false")
	}

	if got := PickGTKTreeRowLabel([]string{"", "   \t\n", "  report.pdf  ", "size"}, 0); got != "report.pdf" {
		t.Fatalf("PickGTKTreeRowLabel = %q, want %q", got, "report.pdf")
	}
	if got := PickGTKTreeRowLabel([]string{"", "   "}, 10); got != "" {
		t.Fatalf("PickGTKTreeRowLabel empty candidates = %q, want empty", got)
	}
	utf8Candidate := strings.Repeat("a", 5) + "é" + "rest"
	if got := PickGTKTreeRowLabel([]string{utf8Candidate}, 6); got != "aaaaa" || !utf8.ValidString(got) {
		t.Fatalf("PickGTKTreeRowLabel UTF-8 boundary = %q valid=%v, want %q", got, utf8.ValidString(got), "aaaaa")
	}

	attached := Snapshot{
		Role:        "menu item",
		ToolkitName: "GTK",
		StatesKnown: true,
		Showing:     true,
		Selected:    true,
		BrailleContext: []Snapshot{
			{Role: "menu", StatesKnown: true, Showing: true, Selected: true},
			{Role: "menu bar", StatesKnown: true, Showing: true},
		},
	}
	if !IsGTKPanelOrAttachedMenu(attached) {
		t.Fatal("expected showing attached GTK menu item to match")
	}
	hiddenSub := attached
	hiddenSub.BrailleContext = []Snapshot{
		{Role: "menu", StatesKnown: true, Showing: false, Selected: true},
		{Role: "menu bar", StatesKnown: true, Showing: true},
	}
	if IsGTKPanelOrAttachedMenu(hiddenSub) {
		t.Fatal("hidden submenu must return false")
	}
	unselectedParent := attached
	unselectedParent.BrailleContext = []Snapshot{
		{Role: "menu", StatesKnown: true, Showing: true, Selected: false},
		{Role: "menu bar", StatesKnown: true, Showing: true},
	}
	if IsGTKPanelOrAttachedMenu(unselectedParent) {
		t.Fatal("unselected parent menu must return false")
	}
	plainPanel := Snapshot{Role: "panel", ToolkitName: "GTK", StatesKnown: true, Showing: true}
	if IsGTKPanelOrAttachedMenu(plainPanel) {
		t.Fatal("plain panel window must return false")
	}
	nonGTK := attached
	nonGTK.ToolkitName = "Qt"
	if IsGTKPanelOrAttachedMenu(nonGTK) {
		t.Fatal("non-GTK menu must return false")
	}
	closed := attached
	closed.Showing = false
	if IsGTKPanelOrAttachedMenu(closed) {
		t.Fatal("closed menu must return false")
	}
}

func TestProviderQuirkQt(t *testing.T) {
	if !QtUsesTablePolicy(Snapshot{Role: "tree", ToolkitName: "Qt"}, true) {
		t.Fatal("Qt tree with Table interface should use table policy")
	}
	if !QtUsesTablePolicy(Snapshot{Role: "tree table", ToolkitName: "Qt6"}, true) {
		t.Fatal("Qt6 tree table with Table interface should use table policy")
	}
	if QtUsesTablePolicy(Snapshot{Role: "tree", ToolkitName: "Qt"}, false) {
		t.Fatal("Qt tree without Table interface must return false")
	}
	if QtUsesTablePolicy(Snapshot{Role: "tree", ToolkitName: "GTK"}, true) {
		t.Fatal("GTK tree must not match Qt table policy")
	}
	if QtUsesTablePolicy(Snapshot{Role: "list", ToolkitName: "Qt"}, true) {
		t.Fatal("Qt list must not match table policy")
	}

	combo := Snapshot{Role: "combo box"}
	lineEdit := Snapshot{Role: "text", Editable: true, ReadOnly: true}
	if !QtEditableComboIsReadOnlyLineEdit(combo, lineEdit) {
		t.Fatal("expected Qt editable+read-only combo text child match")
	}
	if !QtEditableComboIsReadOnlyLineEdit(combo, Snapshot{Role: "entry", ReadOnly: true}) {
		t.Fatal("expected Qt read-only entry child match")
	}
	if QtEditableComboIsReadOnlyLineEdit(combo, Snapshot{Role: "text", Editable: true, ReadOnly: false}) {
		t.Fatal("writable combo text must return false")
	}
	if QtEditableComboIsReadOnlyLineEdit(Snapshot{Role: "panel"}, lineEdit) {
		t.Fatal("non-combo parent must return false")
	}
	if QtEditableComboIsReadOnlyLineEdit(combo, Snapshot{Role: "text", ReadOnly: true, Defunct: true}) {
		t.Fatal("defunct child must return false")
	}

	showing := []bool{true, false, true, false, true}
	got := QtFilterVisibleColumns(len(showing), func(i int) bool { return showing[i] })
	want := []int{0, 2, 4}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("QtFilterVisibleColumns = %v, want %v", got, want)
	}
	if QtFilterVisibleColumns(0, func(int) bool { return true }) != nil {
		t.Fatal("zero count should return nil")
	}
	if QtFilterVisibleColumns(3, nil) != nil {
		t.Fatal("nil callback should return nil")
	}
}

func TestProviderQuirkWine(t *testing.T) {
	if !WinePublisherMatches(":1.10", ":1.20", true) {
		t.Fatal("cross-bus Wine publisher with same X11 client must match")
	}
	if WinePublisherMatches(":1.10", ":1.20", false) {
		t.Fatal("cross-bus publisher with different X11 client must fail")
	}
	if !WinePublisherMatches(":1.10", ":1.10", false) {
		t.Fatal("same bus must match")
	}
	if WinePublisherMatches("", ":1.20", true) || WinePublisherMatches(":1.10", "bad", true) {
		t.Fatal("invalid bus names must return false")
	}

	wineDesktop := Snapshot{Role: "desktop frame", ApplicationProcess: "wine64"}
	if got := NormalizeWineVirtualDesktopRole(wineDesktop); got.Role != "frame" {
		t.Fatalf("NormalizeWineVirtualDesktopRole(wine64) Role = %q, want frame", got.Role)
	}
	wineToolkit := Snapshot{Role: "desktop frame", ToolkitName: "Wine"}
	if got := NormalizeWineVirtualDesktopRole(wineToolkit); got.Role != "frame" {
		t.Fatalf("NormalizeWineVirtualDesktopRole(Wine toolkit) Role = %q, want frame", got.Role)
	}
	// Accessible name alone must never trigger Wine normalization.
	realDesktop := Snapshot{Role: "desktop frame", ApplicationProcess: "mate-desktop", ApplicationName: "Wine"}
	if got := NormalizeWineVirtualDesktopRole(realDesktop); got.Role != "desktop frame" {
		t.Fatalf("non-Wine desktop frame must remain unchanged, got %q", got.Role)
	}
	if got := NormalizeWineVirtualDesktopRole(Snapshot{Role: "dialog", ApplicationProcess: "wine"}); got.Role != "dialog" {
		t.Fatalf("non-desktop Wine role must remain unchanged, got %q", got.Role)
	}
}

func TestProviderQuirkLibreOffice(t *testing.T) {
	if got := NormalizeLibreOfficeCellText("=CONCAT(\"a  b\",\t\"c\")", 0); got != "=CONCAT(\"a  b\",\t\"c\")" {
		t.Fatalf("formula whitespace should be preserved, got %q", got)
	}
	if got := NormalizeLibreOfficeCellText("", 0); got != "" {
		t.Fatalf("empty text = %q, want empty", got)
	}
	if got := NormalizeLibreOfficeCellText("line1\rline2\x00end", 0); got != "line1\nline2\uFFFDend" {
		t.Fatalf("control char normalization = %q", got)
	}
	longFormula := "=A1+" + strings.Repeat("1", 5000)
	if got := NormalizeLibreOfficeCellText(longFormula, 12); got != "=A1+11111111" {
		t.Fatalf("prefix truncation = %q, want %q", got, "=A1+11111111")
	}
	utf8Formula := "=123é" + strings.Repeat("x", 20)
	if got := NormalizeLibreOfficeCellText(utf8Formula, 5); got != "=123" || !utf8.ValidString(got) {
		t.Fatalf("UTF-8 boundary truncation = %q valid=%v, want %q", got, utf8.ValidString(got), "=123")
	}

	if !IsLibreOfficeSpreadsheetCell(Snapshot{
		Role:               "table cell",
		ApplicationProcess: "soffice.bin",
		Spreadsheet:        true,
	}) {
		t.Fatal("expected Calc cell via process+Spreadsheet flag to match")
	}
	if !IsLibreOfficeSpreadsheetCell(Snapshot{
		Role:        "table cell",
		LibreOffice: &LibreOfficeContext{InSpreadsheet: true, Cell: true},
	}) {
		t.Fatal("expected Calc cell via LibreOfficeContext to match")
	}
	if IsLibreOfficeSpreadsheetCell(Snapshot{
		Role:               "table cell",
		ApplicationProcess: "soffice.bin",
		Spreadsheet:        true,
		Defunct:            true,
	}) {
		t.Fatal("defunct cell must return false")
	}
	if IsLibreOfficeSpreadsheetCell(Snapshot{
		Role:               "table cell",
		ApplicationName:    "LibreOffice Calc",
		ApplicationProcess: "other",
		Spreadsheet:        true,
	}) {
		t.Fatal("accessible name must never spoof LibreOffice process identity")
	}
	if IsLibreOfficeSpreadsheetCell(Snapshot{
		Role:               "paragraph",
		ApplicationProcess: "soffice.bin",
		Spreadsheet:        true,
	}) {
		t.Fatal("paragraph role must not match spreadsheet cell")
	}
}
