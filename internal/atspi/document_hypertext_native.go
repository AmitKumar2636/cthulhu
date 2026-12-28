// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !atspi_purego

package atspi

/*
#include <atspi/atspi.h>
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"unsafe"
)

// Capture only single-character embedded children. Chromium's ordinary text
// descendants share their parent's offset domain and need no extra ranges.
// Require every child to occupy one placeholder, avoiding duplicate text from
// containers which also expose their plain text through static children.
// All handles stay on the GLib owner and are released before returning.
func nativeTextChildren(ctx context.Context, source *C.AtspiAccessible, count int, children []ObjectID) []TextChild {
	if count <= 0 || len(children) == 0 {
		return nil
	}
	hypertext := C.atspi_accessible_get_hypertext_iface(source)
	if hypertext == nil {
		return nil
	}
	defer C.g_object_unref(C.gpointer(hypertext))
	links := int(C.atspi_hypertext_get_n_links(hypertext, nil))
	if links <= 0 || links > len(children) {
		return nil
	}
	// Chromium/Electron include static text leaf children alongside embedded
	// objects while hypertext only indexes embedded-object placeholders.
	// Filter out verified static text leaves before matching link targets.
	allowed := children
	if links < len(children) {
		infos := make([]EmbeddedChildInfo, 0, len(children))
		for index, id := range children {
			if ctx.Err() != nil {
				return nil
			}
			info := EmbeddedChildInfo{ID: id}
			child := C.atspi_accessible_get_child_at_index(source, C.gint(index), nil)
			if child == nil {
				info.Gone = true
				infos = append(infos, info)
				continue
			}
			childID := nativeObjectID(child)
			if !childID.Valid() || childID != id {
				C.g_object_unref(C.gpointer(child))
				return nil
			}
			roleName := C.atspi_accessible_get_role_name(child, nil)
			if roleName != nil {
				info.Role = C.GoString(roleName)
				C.g_free(C.gpointer(roleName))
			}
			info.ChildCount = int(C.atspi_accessible_get_child_count(child, nil))
			if info.Role == "static" && info.ChildCount == 0 {
				var attrErr *C.GError
				attrs := C.atspi_accessible_get_attributes(child, &attrErr)
				if attrErr != nil {
					C.g_error_free(attrErr)
				}
				if attrs != nil {
					key := C.CString("tag")
					if tag := C.g_hash_table_lookup(attrs, C.gconstpointer(key)); tag != nil {
						info.Tag = C.GoString((*C.char)(tag))
					}
					C.free(unsafe.Pointer(key))
					C.g_hash_table_unref(attrs)
				}
			}
			C.g_object_unref(C.gpointer(child))
			infos = append(infos, info)
		}
		allowed = EmbeddedChildren(infos, links)
		if len(allowed) != links {
			return nil
		}
	}
	text := C.atspi_accessible_get_text_iface(source)
	if text == nil {
		return nil
	}
	defer C.g_object_unref(C.gpointer(text))
	known := make(map[ObjectID]bool, len(allowed))
	for _, child := range allowed {
		known[child] = true
	}
	var result []TextChild
	previous := -1
	for index := 0; index < links; index++ {
		if ctx.Err() != nil {
			return nil
		}
		link := C.atspi_hypertext_get_link(hypertext, C.gint(index), nil)
		if link == nil {
			return nil
		}
		start := int(C.atspi_hyperlink_get_start_index(link, nil))
		end := int(C.atspi_hyperlink_get_end_index(link, nil))
		child := C.atspi_hyperlink_get_object(link, 0, nil)
		var id ObjectID
		if child != nil {
			id = nativeObjectID(child)
			C.g_object_unref(C.gpointer(child))
		}
		C.g_object_unref(C.gpointer(link))
		if start <= previous || end != start+1 || start < 0 || end > count || !known[id] {
			return nil
		}
		value := C.atspi_text_get_text(text, C.gint(start), C.gint(end), nil)
		placeholder := value != nil && C.GoString(value) == "\ufffc"
		if value != nil {
			C.g_free(C.gpointer(value))
		}
		if !placeholder {
			return nil
		}
		delete(known, id)
		result = append(result, TextChild{Offset: start, Child: id})
		previous = start
	}
	return result
}
