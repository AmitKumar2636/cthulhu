// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later
#include <gtk/gtk.h>
int prefs_application_chooser_init(void);
void prefs_application_chooser_add(const char *name);
void prefs_application_chooser_present(void);
void prefs_application_chooser_iterate(void);
int prefs_application_chooser_action(void);
char *prefs_application_chooser_selected(void);
void prefs_application_chooser_close(void);
