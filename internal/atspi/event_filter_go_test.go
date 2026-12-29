// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"sync"
	"testing"

	"git.stormux.org/storm/cthulhu/internal/messaging"
	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"git.stormux.org/storm/cthulhu/internal/webscripts"
)

func goTestForeground() GoForegroundState {
	return GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{
				Known:       true,
				Window:      1001,
				PID:         4200,
				X:           0,
				Y:           0,
				Width:       1280,
				Height:      800,
				OuterX:      0,
				OuterY:      0,
				OuterWidth:  1280,
				OuterHeight: 800,
			},
			Epoch: 1,
		},
		Window: NewObjectID(":1.10", "/win/main"),
	}
}

func TestGoEventFilterGlobalLifecycleAndAnnouncements(t *testing.T) {
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
	})
	bgWin := NewObjectID(":1.99", "/win/bg")
	for _, eventType := range []string{
		WindowCreateEvent,
		WindowActivatedEvent,
		WindowDeactivatedEvent,
		WindowDestroyedEvent,
		DefunctStateEvent,
		AnnouncementEvent,
	} {
		t.Run(eventType, func(t *testing.T) {
			ev := NewEvent(eventType, Snapshot{
				BusName:         ":1.99",
				Path:            "/obj/1",
				Role:            "push button",
				ApplicationName: "bg-app",
			})
			ev.Window = bgWin
			decision := filter.ClassifyEvent(ev)
			if !decision.Allow {
				t.Fatalf("event %s rejected: %s", eventType, decision.Reason)
			}
			if decision.OriginBusName != ":1.99" {
				t.Fatalf("origin bus = %q, want :1.99", decision.OriginBusName)
			}
		})
	}
}

func TestGoEventFilterEmptyWorkspaceRejectsOrdinaryEvents(t *testing.T) {
	empty := GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{Known: true, Window: 0},
			Epoch:  2,
		},
	}
	filter := NewGoEventFilter(GoEventFilterConfig{Foreground: empty})

	ev := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.20",
		Path:               "/entry",
		Role:               "entry",
		ApplicationName:    "editor",
		ApplicationProcess: "gedit",
	})
	ev.Window = NewObjectID(":1.20", "/win")
	decision := filter.ClassifyEvent(ev)
	if decision.Allow {
		t.Fatalf("expected rejection on empty workspace, got allow (%s)", decision.Reason)
	}
	if filter.FilteredCount() != 1 {
		t.Fatalf("filtered count = %d, want 1", filter.FilteredCount())
	}

	// Announcement still passes on an empty workspace.
	ann := NewEvent(AnnouncementEvent, Snapshot{
		BusName:         ":1.20",
		Path:            "/ann",
		Role:            "panel",
		ApplicationName: "compositor",
	})
	if !filter.AllowEvent(ann) {
		t.Fatal("announcement rejected on empty workspace")
	}
}

func TestGoEventFilterNotificationsAndDaemons(t *testing.T) {
	filter := NewGoEventFilter(GoEventFilterConfig{Foreground: goTestForeground()})
	bgWin := NewObjectID(":1.77", "/win/notif")

	for _, role := range []string{"alert", "notification"} {
		t.Run("role_"+role, func(t *testing.T) {
			ev := NewEvent(ShowingStateEvent, Snapshot{
				BusName:         ":1.77",
				Path:            "/alert",
				Role:            role,
				ApplicationName: "other-app",
			})
			ev.Window = bgWin
			if d := filter.ClassifyEvent(ev); !d.Allow {
				t.Fatalf("role %s rejected: %s", role, d.Reason)
			}
		})
	}

	for _, daemon := range []string{
		"notification-daemon",
		"MATE-Notification-Daemon",
		"xfce4-notifyd",
		"notify-osd",
	} {
		t.Run("daemon_"+daemon, func(t *testing.T) {
			ev := NewEvent(TextInsertedEvent, Snapshot{
				BusName:         ":1.77",
				Path:            "/label",
				Role:            "label",
				ApplicationName: daemon,
			})
			ev.Window = bgWin
			if d := filter.ClassifyEvent(ev); !d.Allow {
				t.Fatalf("daemon %s rejected: %s", daemon, d.Reason)
			}
		})
	}

	webEv := NewEvent(ShowingStateEvent, Snapshot{
		BusName:         ":1.77",
		Path:            "/web",
		Role:            "label",
		ApplicationName: "browser",
	})
	webEv.Window = bgWin
	webEv.WebNotification = &webscripts.Notification{Text: "Hello"}
	if d := filter.ClassifyEvent(webEv); !d.Allow {
		t.Fatalf("web notification rejected: %s", d.Reason)
	}

	chatEv := NewEvent(TextInsertedEvent, Snapshot{
		BusName:         ":1.77",
		Path:            "/chat",
		Role:            "text",
		ApplicationName: "pidgin",
	})
	chatEv.Window = bgWin
	chatEv.ChatMessage = &messaging.Message{Text: "Hi"}
	if d := filter.ClassifyEvent(chatEv); !d.Allow {
		t.Fatalf("chat message rejected: %s", d.Reason)
	}
}

func TestGoEventFilterUnknownMetadataConservativeAllow(t *testing.T) {
	fgUnknown := GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{Known: false},
			Epoch:  1,
		},
	}
	f1 := NewGoEventFilter(GoEventFilterConfig{Foreground: fgUnknown})
	ev := NewEvent(TextInsertedEvent, Snapshot{
		BusName:         ":1.99",
		Path:            "/x",
		Role:            "label",
		ApplicationName: "bg-app",
	})
	ev.Window = NewObjectID(":1.99", "/w")
	if d := f1.ClassifyEvent(ev); !d.Allow {
		t.Fatalf("unknown foreground rejected: %s", d.Reason)
	}

	f2 := NewGoEventFilter(GoEventFilterConfig{Foreground: goTestForeground()})
	cases := []struct {
		name string
		ev   Event
	}{
		{
			name: "missing role",
			ev: func() Event {
				e := NewEvent(ShowingStateEvent, Snapshot{BusName: ":1.99", Path: "/x", ApplicationName: "bg-app"})
				e.Window = NewObjectID(":1.99", "/w")
				return e
			}(),
		},
		{
			name: "missing application name",
			ev: func() Event {
				e := NewEvent(ShowingStateEvent, Snapshot{BusName: ":1.99", Path: "/x", Role: "label"})
				e.Window = NewObjectID(":1.99", "/w")
				return e
			}(),
		},
		{
			name: "missing window ancestor",
			ev: NewEvent(TextInsertedEvent, Snapshot{
				BusName:         ":1.10",
				Path:            "/doc",
				Role:            "document web",
				ApplicationName: "chromium",
			}),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if d := f2.ClassifyEvent(tc.ev); !d.Allow {
				t.Fatalf("%s rejected: %s", tc.name, d.Reason)
			}
		})
	}
}

func TestGoEventFilterPanelMenusAndImpostorRejection(t *testing.T) {
	popupWin := NewObjectID(":1.50", "/popup")
	panelWin := NewObjectID(":1.50", "/panel")
	impostorWin := NewObjectID(":1.51", "/popup")
	cache := map[ObjectID]Snapshot{
		popupWin: {
			BusName:            ":1.50",
			Path:               "/popup",
			Role:               "window",
			ApplicationName:    "mate-panel",
			ApplicationProcess: "mate-panel",
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			ChildCount:         1,
			ChildCountKnown:    true,
		},
		panelWin: {
			BusName:            ":1.50",
			Path:               "/panel",
			Role:               "window",
			ApplicationName:    "mate-panel",
			ApplicationProcess: "mate-panel",
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
		},
		impostorWin: {
			BusName:            ":1.51",
			Path:               "/popup",
			Role:               "window",
			ApplicationName:    "mate-panel",
			ApplicationProcess: "impostor",
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			ChildCount:         1,
			ChildCountKnown:    true,
		},
	}
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			s, ok := cache[id]
			return s, ok
		},
	})

	// Active GTK panel menu popup passes.
	popupItem := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.50",
		Path:               "/popup/item1",
		Role:               "menu item",
		ApplicationName:    "mate-panel",
		ApplicationProcess: "mate-panel",
		StatesKnown:        true,
		Showing:            true,
		Focused:            true,
	})
	popupItem.Window = popupWin
	if d := filter.ClassifyEvent(popupItem); !d.Allow || d.Reason != "gtk panel menu" {
		t.Fatalf("panel menu = %+v, want allow/gtk panel menu", d)
	}

	// Attached showing panel menu reaching a menu bar passes.
	attachedItem := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.50",
		Path:               "/panel/menu/item1",
		Role:               "menu item",
		ApplicationName:    "mate-panel",
		ApplicationProcess: "mate-panel",
		StatesKnown:        true,
		Showing:            true,
		Selected:           true,
		BrailleContext: []Snapshot{
			{Role: "menu", StatesKnown: true, Showing: true, Selected: true},
			{Role: "menu item", StatesKnown: true, Showing: true, Selected: true},
			{Role: "menu bar", StatesKnown: true, Showing: true},
		},
	})
	attachedItem.Window = panelWin
	if d := filter.ClassifyEvent(attachedItem); !d.Allow || d.Reason != "attached panel menu" {
		t.Fatalf("attached menu = %+v, want allow/attached panel menu", d)
	}

	// Closed/hidden attached submenu is rejected.
	closedItem := attachedItem
	closedItem.Source.BrailleContext = []Snapshot{
		{Role: "menu", StatesKnown: true, Showing: false, Selected: true},
		{Role: "menu bar", StatesKnown: true, Showing: true},
	}
	if d := filter.ClassifyEvent(closedItem); d.Allow {
		t.Fatalf("closed attached submenu allowed: %+v", d)
	}

	// Arbitrary panel control is rejected.
	button := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.50",
		Path:               "/panel/clock",
		Role:               "push button",
		ApplicationName:    "mate-panel",
		ApplicationProcess: "mate-panel",
		StatesKnown:        true,
		Showing:            true,
		Focused:            true,
	})
	button.Window = panelWin
	if d := filter.ClassifyEvent(button); d.Allow {
		t.Fatalf("ordinary panel control allowed: %+v", d)
	}

	// Impostor claiming ApplicationName mate-panel is rejected.
	impostor := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.51",
		Path:               "/popup/item1",
		Role:               "menu item",
		ApplicationName:    "mate-panel",
		ApplicationProcess: "impostor",
		StatesKnown:        true,
		Showing:            true,
		Focused:            true,
	})
	impostor.Window = impostorWin
	if d := filter.ClassifyEvent(impostor); d.Allow {
		t.Fatalf("impostor panel menu allowed: %+v", d)
	}
}

func TestGoEventFilterWinePublisherBeforeCrossBusRejection(t *testing.T) {
	wineWin := NewObjectID(":1.60", "/wine/frame")
	inactiveWineWin := NewObjectID(":1.61", "/wine/inactive")
	outsideWineWin := NewObjectID(":1.62", "/wine/outside")
	otherWin := NewObjectID(":1.70", "/other/frame")

	cache := map[ObjectID]Snapshot{
		wineWin: {
			BusName:            ":1.60",
			Path:               "/wine/frame",
			Role:               "frame",
			ApplicationName:    "WineApp",
			ApplicationProcess: "wine64-preloader",
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			SoundGeometry: SoundGeometry{
				Object:      Rectangle{X: 100, Y: 100, Width: 400, Height: 300},
				ObjectKnown: true,
			},
		},
		inactiveWineWin: {
			BusName:            ":1.61",
			Path:               "/wine/inactive",
			Role:               "frame",
			ApplicationName:    "WineApp",
			ApplicationProcess: "wine64-preloader",
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
		},
		outsideWineWin: {
			BusName:            ":1.62",
			Path:               "/wine/outside",
			Role:               "frame",
			ApplicationName:    "WineApp",
			ApplicationProcess: "wine64-preloader",
			StatesKnown:        true,
			Active:             true,
			Showing:            true,
			SoundGeometry: SoundGeometry{
				Object:      Rectangle{X: 2000, Y: 2000, Width: 400, Height: 300},
				ObjectKnown: true,
			},
		},
	}

	var wineChecks []string
	var mu sync.Mutex
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			s, ok := cache[id]
			return s, ok
		},
		IsWinePublisher: func(busName string) bool {
			mu.Lock()
			wineChecks = append(wineChecks, busName)
			mu.Unlock()
			return busName == ":1.60" || busName == ":1.61" || busName == ":1.62"
		},
	})

	// Active Wine virtual desktop frame on another bus passes before cross-bus rejection.
	wineEv := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.60",
		Path:               "/wine/btn",
		Role:               "push button",
		ApplicationName:    "WineApp",
		ApplicationProcess: "wine64-preloader",
		Focused:            true,
	})
	wineEv.Window = wineWin
	d := filter.ClassifyEvent(wineEv)
	if !d.Allow || d.Reason != "wine publisher" {
		t.Fatalf("wine publisher = %+v, want allow/wine publisher", d)
	}
	if d.OriginBusName != ":1.60" {
		t.Fatalf("origin bus = %q, want :1.60", d.OriginBusName)
	}

	// Inactive Wine frame is still rejected.
	inactiveEv := NewEvent(TextInsertedEvent, Snapshot{
		BusName:            ":1.61",
		Path:               "/wine/text",
		Role:               "text",
		ApplicationName:    "WineApp",
		ApplicationProcess: "wine64-preloader",
	})
	inactiveEv.Window = inactiveWineWin
	if d := filter.ClassifyEvent(inactiveEv); d.Allow {
		t.Fatalf("inactive wine frame allowed: %+v", d)
	}

	// Active Wine frame outside virtual desktop bounds is rejected.
	outsideEv := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.62",
		Path:               "/wine/btn",
		Role:               "push button",
		ApplicationName:    "WineApp",
		ApplicationProcess: "wine64-preloader",
	})
	outsideEv.Window = outsideWineWin
	if d := filter.ClassifyEvent(outsideEv); d.Allow {
		t.Fatalf("outside wine frame allowed: %+v", d)
	}

	// Non-Wine cross-bus provider is rejected after checking Wine publisher.
	otherEv := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.70",
		Path:               "/other/btn",
		Role:               "push button",
		ApplicationName:    "other-app",
		ApplicationProcess: "other-app",
		Focused:            true,
	})
	otherEv.Window = otherWin
	if d := filter.ClassifyEvent(otherEv); d.Allow || d.Reason != "cross-bus background provider" {
		t.Fatalf("non-wine cross-bus = %+v, want reject/cross-bus background provider", d)
	}
	if len(wineChecks) == 0 {
		t.Fatal("IsWinePublisher was never consulted before cross-bus rejection")
	}
}

func TestGoEventFilterEmbeddedAppletPreservesOriginBus(t *testing.T) {
	filter := NewGoEventFilter(GoEventFilterConfig{Foreground: goTestForeground()})

	ev := NewEvent(FocusEvent, Snapshot{
		BusName:            ":1.55",
		Path:               "/applet/icon",
		Role:               "icon",
		ApplicationName:    "applet",
		ApplicationProcess: "applet",
		BrailleContext: []Snapshot{
			{BusName: ":1.55", Path: "/applet/plug", Role: "frame"},
			{BusName: ":1.10", Path: "/win/socket", Role: "panel"},
			{BusName: ":1.10", Path: "/win/main", Role: "frame"},
			{BusName: ":1.10", Path: "/app", Role: "application"},
		},
	})
	d := filter.ClassifyEvent(ev)
	if !d.Allow {
		t.Fatalf("embedded applet rejected: %+v", d)
	}
	if d.OriginBusName != ":1.55" {
		t.Fatalf("origin bus = %q, want preserved :1.55", d.OriginBusName)
	}
	if d.Window != NewObjectID(":1.10", "/win/main") {
		t.Fatalf("resolved window = %+v, want :1.10/win/main", d.Window)
	}
}

func TestGoEventFilterSteamOverlayAndPopupsAndFocusedMenuItem(t *testing.T) {
	steamOverlay := NewObjectID(":1.10", "/steam/overlay")
	popupWin := NewObjectID(":1.10", "/popup/win")
	entryID := NewObjectID(":1.10", "/win/main/address")
	cache := map[ObjectID]Snapshot{
		steamOverlay: {
			BusName:            ":1.10",
			Path:               "/steam/overlay",
			Role:               "frame",
			ApplicationName:    "Steam",
			ApplicationProcess: "steamwebhelper",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
		},
		popupWin: {
			BusName:            ":1.10",
			Path:               "/popup/win",
			Role:               "window",
			ApplicationName:    "chromium",
			ApplicationProcess: "chromium",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
		},
		entryID: {
			BusName:         ":1.10",
			Path:            "/win/main/address",
			Role:            "entry",
			ApplicationName: "chromium",
			Autocomplete:    true,
		},
	}
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			s, ok := cache[id]
			return s, ok
		},
	})

	// Steam overlay focus gain passes even without ACTIVE state on overlay frame.
	steamEv := NewEvent(FocusedStateEvent, Snapshot{
		BusName:            ":1.10",
		Path:               "/steam/overlay/btn",
		Role:               "push button",
		ApplicationName:    "Steam",
		ApplicationProcess: "steamwebhelper",
		Focused:            true,
	})
	steamEv.Detail1 = 1
	steamEv.Window = steamOverlay
	if d := filter.ClassifyEvent(steamEv); !d.Allow || d.Reason != "steam overlay focus" {
		t.Fatalf("steam overlay = %+v, want allow/steam overlay focus", d)
	}

	// Same-bus tooltip on showing event passes.
	tipEv := NewEvent(ShowingStateEvent, Snapshot{
		BusName:         ":1.10",
		Path:            "/popup/tip",
		Role:            "tool tip",
		ApplicationName: "chromium",
	})
	tipEv.Window = popupWin
	if d := filter.ClassifyEvent(tipEv); !d.Allow || d.Reason != "foreground tooltip" {
		t.Fatalf("tooltip = %+v, want allow/foreground tooltip", d)
	}

	// Autocomplete popup attached via same-bus POPUP_FOR relation passes.
	autoEv := NewEvent(SelectionChangedEvent, Snapshot{
		BusName:         ":1.10",
		Path:            "/popup/list_item",
		Role:            "list item",
		ApplicationName: "chromium",
	})
	autoEv.Window = popupWin
	autoEv.PopupFor = entryID
	if d := filter.ClassifyEvent(autoEv); !d.Allow || d.Reason != "autocomplete popup" {
		t.Fatalf("autocomplete popup = %+v, want allow/autocomplete popup", d)
	}

	// Cross-bus popup-for target is rejected.
	badAuto := autoEv
	badAuto.PopupFor = NewObjectID(":1.99", "/other/entry")
	if d := filter.ClassifyEvent(badAuto); d.Allow {
		t.Fatalf("cross-bus autocomplete popup allowed: %+v", d)
	}

	// Focused menu item in same-bus popup passes.
	menuEv := NewEvent(FocusEvent, Snapshot{
		BusName:         ":1.10",
		Path:            "/popup/menu_item",
		Role:            "menu item",
		ApplicationName: "chromium",
		Focused:         true,
	})
	menuEv.Window = popupWin
	if d := filter.ClassifyEvent(menuEv); !d.Allow || d.Reason != "focused menu item" {
		t.Fatalf("focused menu item = %+v, want allow/focused menu item", d)
	}
}

func TestGoEventFilterRejectsBackgroundFocusedAndSelectedNoise(t *testing.T) {
	siblingWin := NewObjectID(":1.10", "/win/sibling")
	cache := map[ObjectID]Snapshot{
		siblingWin: {
			BusName:            ":1.10",
			Path:               "/win/sibling",
			Role:               "frame",
			ApplicationName:    "chromium",
			ApplicationProcess: "chromium",
			ApplicationPID:     4200,
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
		},
	}
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			s, ok := cache[id]
			return s, ok
		},
	})

	cases := []struct {
		name string
		ev   Event
	}{
		{
			name: "other bus focused entry",
			ev: func() Event {
				e := NewEvent(FocusedStateEvent, Snapshot{
					BusName: ":1.88", Path: "/entry", Role: "entry", ApplicationName: "other", Focused: true,
				})
				e.Detail1 = 1
				e.Window = NewObjectID(":1.88", "/win")
				return e
			}(),
		},
		{
			name: "other bus selected item",
			ev: func() Event {
				e := NewEvent(SelectedStateEvent, Snapshot{
					BusName: ":1.88", Path: "/item", Role: "list item", ApplicationName: "other", Selected: true,
				})
				e.Detail1 = 1
				e.Window = NewObjectID(":1.88", "/win")
				return e
			}(),
		},
		{
			name: "same bus sibling focused entry",
			ev: func() Event {
				e := NewEvent(FocusedStateEvent, Snapshot{
					BusName: ":1.10", Path: "/win/sibling/entry", Role: "entry", ApplicationName: "chromium", Focused: true,
				})
				e.Detail1 = 1
				e.Window = siblingWin
				return e
			}(),
		},
		{
			name: "same bus sibling selected list item",
			ev: func() Event {
				e := NewEvent(SelectedStateEvent, Snapshot{
					BusName: ":1.10", Path: "/win/sibling/item", Role: "list item", ApplicationName: "chromium", Selected: true,
				})
				e.Detail1 = 1
				e.Window = siblingWin
				return e
			}(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if d := filter.ClassifyEvent(tc.ev); d.Allow {
				t.Fatalf("%s unexpectedly allowed: %+v", tc.name, d)
			}
		})
	}
	if filter.FilteredCount() != uint64(len(cases)) {
		t.Fatalf("filtered count = %d, want %d", filter.FilteredCount(), len(cases))
	}
}

func TestGoEventFilterSelectedTabCallbackOutsideLocksAndEpoch(t *testing.T) {
	tabs := NewGoSelectedBrowserTabs()
	fg := goTestForeground()
	var filter *GoEventFilter
	var callbackEpoch uint64
	var callbackCalls int

	filter = NewGoEventFilter(GoEventFilterConfig{
		Foreground: fg,
		OnSelectedTab: func(window, tab ObjectID) {
			callbackCalls++
			// Re-entering filter methods proves OnSelectedTab runs outside locks.
			callbackEpoch = filter.Epoch()
			_ = filter.Foreground()
			tabs.Remember(window, tab)
		},
	})

	tabID := NewObjectID(":1.10", "/win/main/tab2")
	ev := NewEvent(SelectedStateEvent, Snapshot{
		BusName:         ":1.10",
		Path:            "/win/main/tab2",
		Role:            "page tab",
		ApplicationName: "chromium",
		ToolkitName:     "Chromium",
		BrowserTab:      true,
		Selected:        true,
	})
	ev.Detail1 = 1
	ev.Window = fg.Window

	d := filter.ClassifyEvent(ev)
	if !d.Allow || !d.SelectedTab {
		t.Fatalf("selected tab decision = %+v, want allow with SelectedTab", d)
	}
	if callbackCalls != 1 || callbackEpoch != 1 {
		t.Fatalf("callbackCalls=%d callbackEpoch=%d, want 1/1", callbackCalls, callbackEpoch)
	}
	gotTab, ok := tabs.Lookup(fg.Window)
	if !ok || gotTab != tabID {
		t.Fatalf("remembered tab = (%v, %v), want (%v, true)", gotTab, ok, tabID)
	}

	// Gecko SelectionChangedEvent also triggers OnSelectedTab.
	geckoTab := NewObjectID(":1.10", "/win/main/tab3")
	geckoEv := NewEvent(SelectionChangedEvent, Snapshot{
		BusName:         ":1.10",
		Path:            "/win/main/tab3",
		Role:            "page tab",
		ApplicationName: "firefox",
		ToolkitName:     "Gecko",
		BrowserTab:      true,
		Selected:        true,
	})
	geckoEv.Window = fg.Window
	if d := filter.ClassifyEvent(geckoEv); !d.Allow || !d.SelectedTab {
		t.Fatalf("gecko selected tab = %+v, want allow with SelectedTab", d)
	}
	if gotTab, _ := tabs.Lookup(fg.Window); gotTab != geckoTab {
		t.Fatalf("remembered gecko tab = %v, want %v", gotTab, geckoTab)
	}

	// Rejected background tab event must NOT invoke OnSelectedTab.
	bgTab := NewEvent(SelectedStateEvent, Snapshot{
		BusName:         ":1.99",
		Path:            "/bg/tab",
		Role:            "page tab",
		ApplicationName: "chromium",
		BrowserTab:      true,
		Selected:        true,
	})
	bgTab.Detail1 = 1
	bgTab.Window = NewObjectID(":1.99", "/bg/win")
	if d := filter.ClassifyEvent(bgTab); d.Allow {
		t.Fatalf("background tab allowed: %+v", d)
	}
	if callbackCalls != 2 {
		t.Fatalf("callbackCalls = %d after rejected event, want 2", callbackCalls)
	}

	// Epoch advancement and foreground client transition bump.
	if got := filter.AdvanceEpoch(); got != 2 {
		t.Fatalf("AdvanceEpoch = %d, want 2", got)
	}
	if got := filter.Epoch(); got != 2 {
		t.Fatalf("Epoch = %d, want 2", got)
	}
	next := fg
	next.Foreground.Epoch = 0
	next.Foreground.Client.Window = 2002
	next.Window = NewObjectID(":1.20", "/win/next")
	if got := filter.SetForeground(next); got != 3 {
		t.Fatalf("SetForeground(new client) epoch = %d, want 3", got)
	}
	// Same client window does not bump epoch.
	same := next
	same.Foreground.Client.X = 50
	if got := filter.SetForeground(same); got != 3 {
		t.Fatalf("SetForeground(same client) epoch = %d, want 3", got)
	}
}

func TestGoEventFilterSetForegroundRejectsStaleExplicitEpoch(t *testing.T) {
	initial := goTestForeground()
	initial.Foreground.Epoch = 10
	filter := NewGoEventFilter(GoEventFilterConfig{Foreground: initial})

	stale := GoForegroundState{
		Foreground: ForegroundState{
			Client: xorg.Foreground{
				Known:  true,
				Window: 9999,
				PID:    8888,
			},
			Epoch: 9,
		},
		Window: NewObjectID(":1.99", "/win/stale"),
	}

	if got := filter.SetForeground(stale); got != 10 {
		t.Fatalf("SetForeground(stale) epoch = %d, want 10", got)
	}
	state := filter.Foreground()
	if state.Foreground.Epoch != 10 {
		t.Fatalf("filter epoch = %d, want 10", state.Foreground.Epoch)
	}
	if state.Foreground.Client.Window != initial.Foreground.Client.Window {
		t.Fatalf("filter client window = %d, want %d", state.Foreground.Client.Window, initial.Foreground.Client.Window)
	}
	if state.Window != initial.Window {
		t.Fatalf("filter window = %v, want %v", state.Window, initial.Window)
	}
}

func TestGoEventFilterRaceConcurrentAccess(t *testing.T) {
	tabs := NewGoSelectedBrowserTabs()
	fg := goTestForeground()
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: fg,
		OnSelectedTab: func(window, tab ObjectID) {
			tabs.Remember(window, tab)
		},
	})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if id%3 == 0 && j%10 == 0 {
					filter.AdvanceEpoch()
				}
				if id%2 == 0 {
					ev := NewEvent(SelectedStateEvent, Snapshot{
						BusName:         ":1.10",
						Path:            "/win/main/tab",
						Role:            "page tab",
						ApplicationName: "chromium",
						BrowserTab:      true,
						Selected:        true,
					})
					ev.Detail1 = 1
					ev.Window = fg.Window
					_ = filter.AllowEvent(ev)
				} else {
					ev := NewEvent(FocusEvent, Snapshot{
						BusName:         ":1.99",
						Path:            "/bg/btn",
						Role:            "push button",
						ApplicationName: "other",
						Focused:         true,
					})
					ev.Window = NewObjectID(":1.99", "/bg/win")
					_ = filter.AllowEvent(ev)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestGoEventFilterDropsNonSemanticPropertyChanges(t *testing.T) {
	// Even when foreground is unknown (conservative allow path), non-semantic
	// property-change noise must be dropped before queueing.
	filter := NewGoEventFilter(GoEventFilterConfig{})

	dropped := []string{
		"object:property-change",
		"object:property-change:accessible-parent",
		"object:property-change:accessible-description",
		"object:property-change:widget",
		"object:property-change:renderer",
	}
	for _, evType := range dropped {
		ev := NewEvent(evType, Snapshot{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"})
		d := filter.ClassifyEvent(ev)
		if d.Allow {
			t.Fatalf("%s unexpectedly allowed: %+v", evType, d)
		}
	}
	if filter.FilteredCount() != uint64(len(dropped)) {
		t.Fatalf("FilteredCount() = %d, want %d", filter.FilteredCount(), len(dropped))
	}

	allowed := []string{
		AccessibleNameEvent,
		AccessibleValueEvent,
		ValueChangedEvent,
	}
	for _, evType := range allowed {
		ev := NewEvent(evType, Snapshot{BusName: ":1.42", Path: "/org/a11y/atspi/accessible/67"})
		d := filter.ClassifyEvent(ev)
		if !d.Allow {
			t.Fatalf("%s unexpectedly rejected: %+v", evType, d)
		}
	}
}

func TestGoEventFilterSetForegroundWindowEpochGuard(t *testing.T) {
	var nilFilter *GoEventFilter
	if nilFilter.SetForegroundWindow(0, NewObjectID(":1.10", "/win")) {
		t.Fatal("nil filter SetForegroundWindow returned true")
	}

	initial := goTestForeground()
	initial.Foreground.Epoch = 5
	initial.Window = ObjectID{}
	filter := NewGoEventFilter(GoEventFilterConfig{Foreground: initial})

	win := NewObjectID(":1.10", "/win/main")
	if !filter.SetForegroundWindow(5, win) {
		t.Fatal("SetForegroundWindow(matching epoch) returned false")
	}
	got := filter.Foreground()
	if got.Foreground.Epoch != 5 {
		t.Fatalf("epoch drifted to %d, want 5", got.Foreground.Epoch)
	}
	if got.Window != win {
		t.Fatalf("window = %v, want %v", got.Window, win)
	}

	staleWin := NewObjectID(":1.99", "/win/stale")
	if filter.SetForegroundWindow(4, staleWin) {
		t.Fatal("SetForegroundWindow(stale epoch) returned true")
	}
	if filter.SetForegroundWindow(6, staleWin) {
		t.Fatal("SetForegroundWindow(future epoch) returned true")
	}
	got = filter.Foreground()
	if got.Foreground.Epoch != 5 || got.Window != win {
		t.Fatalf("stale update mutated state: %+v", got)
	}
}

func TestGoEventFilterDecisionMismatchAndCheckDiagnostics(t *testing.T) {
	bounds := Rectangle{X: 10, Y: 20, Width: 300, Height: 200}
	bgWin := NewObjectID(":1.88", "/win/bg")
	cache := map[ObjectID]Snapshot{
		bgWin: {
			BusName:            ":1.88",
			Path:               "/win/bg",
			Role:               "frame",
			ApplicationName:    "other",
			ApplicationProcess: "other",
			ApplicationPID:     7777,
			StatesKnown:        true,
			Active:             false,
			Showing:            true,
			SoundGeometry: SoundGeometry{
				Object:      bounds,
				ObjectKnown: true,
			},
		},
	}
	filter := NewGoEventFilter(GoEventFilterConfig{
		Foreground: goTestForeground(),
		LookupSnapshot: func(id ObjectID) (Snapshot, bool) {
			s, ok := cache[id]
			return s, ok
		},
	})

	// Cross-bus rejection sets Mismatch and Check diagnostics.
	bgEv := NewEvent(FocusedStateEvent, Snapshot{
		BusName:         ":1.88",
		Path:            "/win/bg/btn",
		Role:            "push button",
		ApplicationName: "other",
	})
	bgEv.Detail1 = 1
	bgEv.Window = bgWin
	d := filter.ClassifyEvent(bgEv)
	if d.Allow || !d.Mismatch {
		t.Fatalf("background decision = %+v, want Allow=false Mismatch=true", d)
	}
	if d.Check.Reason != d.Reason {
		t.Fatalf("Check.Reason = %q, want %q", d.Check.Reason, d.Reason)
	}
	if d.Check.AccessiblePID != 7777 {
		t.Fatalf("Check.AccessiblePID = %d, want 7777", d.Check.AccessiblePID)
	}
	if d.Check.Active || !d.Check.Showing {
		t.Fatalf("Check states = (active=%v, showing=%v), want (false, true)", d.Check.Active, d.Check.Showing)
	}
	if d.Check.Bounds != bounds {
		t.Fatalf("Check.Bounds = %+v, want %+v", d.Check.Bounds, bounds)
	}

	// Non-semantic property-change drop is NOT a foreground mismatch.
	propEv := NewEvent("object:property-change:widget", Snapshot{
		BusName: ":1.10",
		Path:    "/win/main/btn",
	})
	pd := filter.ClassifyEvent(propEv)
	if pd.Allow || pd.Mismatch {
		t.Fatalf("property-change decision = %+v, want Allow=false Mismatch=false", pd)
	}
	if pd.Check != (ForegroundCheck{}) {
		t.Fatalf("property-change Check = %+v, want empty", pd.Check)
	}
}
