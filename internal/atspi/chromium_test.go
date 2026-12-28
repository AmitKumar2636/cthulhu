// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"slices"
	"testing"
)

func chromiumObjectID(path string) ObjectID {
	return NewObjectID(":1.1", path)
}

func TestDocURLAttribute(t *testing.T) {
	for _, key := range []string{"DocURL", "URI"} {
		if !IsDocURLAttribute(key) {
			t.Errorf("IsDocURLAttribute(%q) = false, want true", key)
		}
	}
	for _, key := range []string{"", "docurl", "DocUrl", "uri", "URI ", "url", "tag", "id"} {
		if IsDocURLAttribute(key) {
			t.Errorf("IsDocURLAttribute(%q) = true, want false", key)
		}
	}
}

func TestPageLanguage(t *testing.T) {
	for _, locale := range []string{"pl", "en-GB"} {
		if got := PageLanguage(locale); got != locale {
			t.Errorf("PageLanguage(%q) = %q, want %q", locale, got, locale)
		}
	}
	for _, locale := range []string{
		"",
		"C",
		"POSIX",
		"C.UTF-8",
		"pl_PL.UTF-8",
		"en_US",
		"sr_RS@latin",
		"x",
		"X",
		"x-western",
		"X-Western",
	} {
		if got := PageLanguage(locale); got != "" {
			t.Errorf("PageLanguage(%q) = %q, want empty", locale, got)
		}
	}
}

func TestEmbeddedChildrenSkipsTextLeavesOnlyWhenChildrenOutnumberCharacters(t *testing.T) {
	objects := map[string]EmbeddedChildInfo{
		"/a/2": {ID: chromiumObjectID("/a/2"), Role: "static"},
		"/a/3": {ID: chromiumObjectID("/a/3"), Role: "link", Tag: "a", ChildCount: 1},
		"/a/4": {ID: chromiumObjectID("/a/4"), Role: "static"},
		"/a/5": {ID: chromiumObjectID("/a/5"), Role: "static"},
		"/a/6": {ID: chromiumObjectID("/a/6"), Role: "static", Tag: "img"},
		"/a/7": {ID: chromiumObjectID("/a/7"), Role: "static", Tag: "::marker"},
	}
	children := func(paths ...string) []EmbeddedChildInfo {
		result := make([]EmbeddedChildInfo, 0, len(paths))
		for _, path := range paths {
			result = append(result, objects[path])
		}
		return result
	}
	ids := func(paths ...string) []ObjectID {
		result := make([]ObjectID, 0, len(paths))
		for _, path := range paths {
			result = append(result, chromiumObjectID(path))
		}
		return result
	}

	paragraph := children("/a/2", "/a/3", "/a/5", "/a/6")
	if got, want := EmbeddedChildren(paragraph, 2), ids("/a/3", "/a/6"); !slices.Equal(got, want) {
		t.Errorf("Chromium paragraph embedded children = %v, want %v", got, want)
	}

	item := children("/a/7", "/a/3")
	if got, want := EmbeddedChildren(item, 1), ids("/a/3"); !slices.Equal(got, want) {
		t.Errorf("list item embedded children = %v, want %v", got, want)
	}

	firefoxParagraph := children("/a/3", "/a/6")
	if got, want := EmbeddedChildren(firefoxParagraph, 2), ids("/a/3", "/a/6"); !slices.Equal(got, want) {
		t.Errorf("Firefox paragraph embedded children = %v, want %v", got, want)
	}
}

func TestEmbeddedChildrenSkipsGoneChild(t *testing.T) {
	objects := map[string]EmbeddedChildInfo{
		"/a/3": {ID: chromiumObjectID("/a/3"), Role: "link", Tag: "a"},
		"/a/6": {ID: chromiumObjectID("/a/6"), Role: "static", Tag: "img"},
		"/a/8": {ID: chromiumObjectID("/a/8"), Gone: true},
	}
	paragraph := []EmbeddedChildInfo{objects["/a/3"], objects["/a/8"], objects["/a/6"]}
	got := EmbeddedChildren(paragraph, 2)
	want := []ObjectID{chromiumObjectID("/a/3"), chromiumObjectID("/a/6")}
	if !slices.Equal(got, want) {
		t.Errorf("embedded children with gone child = %v, want %v", got, want)
	}
}

func TestChromiumTextLeaf(t *testing.T) {
	tests := []struct {
		name string
		info EmbeddedChildInfo
		want bool
	}{
		{
			name: "static leaf without tag",
			info: EmbeddedChildInfo{Role: "static"},
			want: true,
		},
		{
			name: "static list marker",
			info: EmbeddedChildInfo{Role: "static", Tag: "::marker"},
			want: true,
		},
		{
			name: "static image",
			info: EmbeddedChildInfo{Role: "static", Tag: "img"},
			want: false,
		},
		{
			name: "static with children",
			info: EmbeddedChildInfo{Role: "static", ChildCount: 1},
			want: false,
		},
		{
			name: "link without children",
			info: EmbeddedChildInfo{Role: "link", Tag: "a"},
			want: false,
		},
		{
			name: "empty child info",
			info: EmbeddedChildInfo{},
			want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := IsChromiumTextLeaf(test.info); got != test.want {
				t.Errorf("IsChromiumTextLeaf(%+v) = %t, want %t", test.info, got, test.want)
			}
		})
	}
}

func TestMayBeTextLeaf(t *testing.T) {
	tests := []struct {
		name string
		info EmbeddedChildInfo
		want bool
	}{
		{
			name: "no children and no tag",
			info: EmbeddedChildInfo{Role: "static"},
			want: true,
		},
		{
			name: "no children or tag without role",
			info: EmbeddedChildInfo{},
			want: true,
		},
		{
			name: "has children",
			info: EmbeddedChildInfo{Role: "paragraph", Tag: "p", ChildCount: 1},
			want: false,
		},
		{
			name: "element tag",
			info: EmbeddedChildInfo{Role: "static", Tag: "img"},
			want: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := MayBeTextLeaf(test.info); got != test.want {
				t.Errorf("MayBeTextLeaf(%+v) = %t, want %t", test.info, got, test.want)
			}
		})
	}
}
