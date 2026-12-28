// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package preferences

/*
#cgo pkg-config: atspi-2
#include <stdlib.h>
#include <atspi/atspi.h>
#include "native_applications.h"

typedef struct { char *name; unsigned int pid; } AccessibleApplication;

// Used only in the isolated preferences helper. The reader's AT-SPI loop
// and timeout remain untouched.
static AccessibleApplication *prefs_application_names(int *count) {
	*count = 0;
	if (atspi_init() != 0) return NULL;
	atspi_set_timeout(250, 250);
	AtspiAccessible *desktop = atspi_get_desktop(0);
	if (!desktop) { atspi_exit(); return NULL; }
	GError *error = NULL;
	int children = MIN(atspi_accessible_get_child_count(desktop, &error), 4096);
	g_clear_error(&error);
	AccessibleApplication *names = g_new0(AccessibleApplication, MAX(children, 1));
	for (int i = 0; i < children; i++) {
		AtspiAccessible *application = atspi_accessible_get_child_at_index(desktop, i, &error);
		g_clear_error(&error);
		if (!application) continue;
		char *name = atspi_accessible_get_name(application, &error);
		g_clear_error(&error);
		unsigned int pid = atspi_accessible_get_process_id(application, &error);
		g_clear_error(&error);
		if ((name && *name) || pid) names[(*count)++] = (AccessibleApplication){name, pid};
		else g_free(name);
		g_object_unref(application);
	}
	g_object_unref(desktop);
	atspi_exit();
	return names;
}

static void prefs_free_application_names(AccessibleApplication *names, int count) {
	for (int i = 0; i < count; i++) g_free(names[i].name);
	g_free(names);
}
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unsafe"

	"git.stormux.org/storm/cthulhu/internal/glibwake"
	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
)

type applicationIdentity struct {
	name string
	pid  int
}

func applicationChoices(accessible []applicationIdentity, windows []xorg.ApplicationWindow) []string {
	names := make(map[string]bool)
	byPID := make(map[int]string)
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !strings.HasPrefix(strings.ToLower(name), "cthulhu") {
			names[name] = true
		}
	}
	for _, application := range accessible {
		add(application.name)
		if application.pid != 0 {
			byPID[application.pid] = application.name
		}
	}
	for _, window := range windows {
		name := window.Application
		if !window.Wine && byPID[window.PID] != "" {
			name = byPID[window.PID]
		}
		add(name)
	}
	var choices []string
	for name := range names {
		choices = append(choices, name)
	}
	sort.Slice(choices, func(i, j int) bool { return strings.ToLower(choices[i]) < strings.ToLower(choices[j]) })
	return choices
}

func runningApplications() []string {
	var count C.int
	native := C.prefs_application_names(&count)
	defer C.prefs_free_application_names(native, count)
	var accessible []applicationIdentity
	for _, application := range unsafe.Slice(native, int(count)) {
		name := C.GoString(application.name)
		if strings.TrimSpace(name) == "" && application.pid != 0 {
			// Match the reader's process-name fallback for nameless providers.
			if content, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", application.pid)); err == nil {
				name = strings.TrimSpace(string(content))
			}
		}
		accessible = append(accessible, applicationIdentity{name, int(application.pid)})
	}
	reader := xorg.OpenForegroundReader()
	defer reader.Close()
	return applicationChoices(accessible, reader.ApplicationWindows())
}

// The chooser shares the preferences child and bounded pipe protocol. Cancel
// emits no request, so it cannot open a profile or submit settings.
func chooseApplication(ctx context.Context, loop *glibwake.Loop, updates <-chan Response, errorsIn <-chan error, output io.Writer) (Response, bool, error) {
	choices := runningApplications()
	if C.prefs_application_chooser_init() == 0 {
		return Response{}, false, errors.New("cannot open application chooser on this display")
	}
	defer C.prefs_application_chooser_close()
	for _, choice := range choices {
		name := C.CString(choice)
		C.prefs_application_chooser_add(name)
		C.free(unsafe.Pointer(name))
	}
	C.prefs_application_chooser_present()
	waitTimeout := time.Duration(-1)
	selected := false
	for {
		select {
		case <-ctx.Done():
			return Response{}, false, ctx.Err()
		case err := <-errorsIn:
			return Response{}, false, err
		case response := <-updates:
			waitTimeout = 0
			if response.Present {
				C.prefs_application_chooser_present()
			} else if selected {
				return response, true, nil
			}
		default:
			if err := loop.Wait(waitTimeout); err != nil {
				return Response{}, false, err
			}
			waitTimeout = -1
			C.prefs_application_chooser_iterate()
			switch C.prefs_application_chooser_action() {
			case 2:
				return Response{}, false, nil
			case 1:
				if selected {
					continue
				}
				name := C.prefs_application_chooser_selected()
				if name == nil {
					continue
				}
				application := C.GoString(name)
				C.free(unsafe.Pointer(name))
				if err := json.NewEncoder(output).Encode(Request{Application: application}); err != nil {
					return Response{}, false, err
				}
				selected = true
			}
		}
	}
}
