// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import "strings"

// IsDocURLAttribute reports whether key names the document's address: Firefox's
// DocURL or Chromium's URI.
func IsDocURLAttribute(key string) bool {
	return key == "DocURL" || key == "URI"
}

// PageLanguage returns locale when it is a language tag a page supplied.
// Chromium reports its process locale for other objects, which says nothing
// about the text's language.
func PageLanguage(locale string) string {
	if locale == "" || locale == "C" || locale == "POSIX" ||
		strings.ContainsAny(locale, "._@") ||
		strings.EqualFold(locale, "x") ||
		strings.HasPrefix(locale, "x-") ||
		strings.HasPrefix(locale, "X-") {
		return ""
	}
	return locale
}

// EmbeddedChildInfo describes a child that an embedded object character in its
// parent's text may stand for.
type EmbeddedChildInfo struct {
	ID         ObjectID
	Role       string
	Tag        string
	ChildCount int
	Gone       bool
}

// IsChromiumTextLeaf reports whether info is a Chromium run of text, line break
// or list marker whose characters are already part of its parent's text.
// Firefox's unloaded images are images, which still stand for embedded objects.
func IsChromiumTextLeaf(info EmbeddedChildInfo) bool {
	return info.Role == "static" && info.ChildCount == 0 && info.Tag != "img"
}

// MayBeTextLeaf reports whether info may be a text leaf without consulting its
// role: it has no children and, being no element, no tag.
func MayBeTextLeaf(info EmbeddedChildInfo) bool {
	return info.ChildCount == 0 && info.Tag == ""
}

// EmbeddedChildren returns the IDs of the children that the embedded object
// characters in a parent's text stand for, in order. Children reported gone
// were removed after the parent's children and text were read, so they stand
// for no character. When Chromium supplies more children than embedded
// characters, its static text leaves are filtered out.
func EmbeddedChildren(children []EmbeddedChildInfo, embeddedCount int) []ObjectID {
	alive := make([]EmbeddedChildInfo, 0, len(children))
	for _, child := range children {
		if !child.Gone {
			alive = append(alive, child)
		}
	}
	ids := make([]ObjectID, 0, len(alive))
	if len(alive) <= embeddedCount {
		for _, child := range alive {
			ids = append(ids, child.ID)
		}
		return ids
	}
	for _, child := range alive {
		if !IsChromiumTextLeaf(child) {
			ids = append(ids, child.ID)
		}
	}
	return ids
}
