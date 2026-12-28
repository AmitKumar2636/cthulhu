// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package review

import (
	"context"
	"testing"

	"git.stormux.org/storm/cthulhu/internal/atspi"
)

func TestCaretNodeRangesSkipsChromiumStaticTextLeaves(t *testing.T) {
	paragraphID := webID("/p")
	leafID := webID("/p/static1")
	linkID := webID("/p/link")
	imageID := webID("/p/img")

	tree, err := atspi.NewAccessibleTree(webID("/doc"), []atspi.TreeNode{
		{
			Snapshot: atspi.Snapshot{BusName: ":1.73", Path: "/doc", Role: "document web"},
			Children: []atspi.ObjectID{paragraphID},
		},
		{
			Snapshot: atspi.Snapshot{
				BusName:        ":1.73",
				Path:           "/p",
				Role:           "paragraph",
				HTMLTag:        "p",
				Text:           "Read \ufffc \ufffc",
				CharacterCount: 8,
				TextChildren: []atspi.TextChild{
					{Offset: 5, Child: linkID},
					{Offset: 7, Child: imageID},
				},
			},
			Children: []atspi.ObjectID{leafID, linkID, imageID},
		},
		{
			Snapshot: atspi.Snapshot{
				BusName:        ":1.73",
				Path:           "/p/static1",
				Role:           "static",
				Text:           "Read ",
				CharacterCount: 5,
			},
		},
		{
			Snapshot: atspi.Snapshot{
				BusName:        ":1.73",
				Path:           "/p/link",
				Role:           "link",
				HTMLTag:        "a",
				Name:           "here",
				Text:           "here",
				CharacterCount: 4,
			},
		},
		{
			Snapshot: atspi.Snapshot{
				BusName:        ":1.73",
				Path:           "/p/img",
				Role:           "static",
				HTMLTag:        "img",
				Name:           "icon",
				Text:           "icon",
				CharacterCount: 4,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := tree.Root()
	if err != nil {
		t.Fatal(err)
	}
	document, err := tree.Document(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	ranges := caretNodeRanges(document.Nodes)
	for _, r := range ranges {
		if document.Nodes[r.index].Reference.ID() == leafID {
			t.Fatalf("caretNodeRanges duplicated Chromium static text leaf: %#v", ranges)
		}
	}
}
