// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"strings"
)

type fakeReviewText struct {
	characters int
	lines      map[int]TextRange
	rectangles map[[2]int]Rectangle
	failure    error
	cancel     context.CancelFunc
}

func (s fakeReviewText) count(ctx context.Context) (int, error) { return s.characters, s.failure }
func (s fakeReviewText) line(ctx context.Context, offset int) (TextRange, error) {
	if s.cancel != nil {
		s.cancel()
	}
	return s.lines[offset], s.failure
}
func (s fakeReviewText) bounds(ctx context.Context, start, end int) (Rectangle, error) {
	if bounds, ok := s.rectangles[[2]int{start, end}]; ok {
		return bounds, ctx.Err()
	}
	for span, bounds := range s.rectangles {
		if span[0] <= start && end <= span[1] {
			return bounds, ctx.Err()
		}
	}
	return Rectangle{}, ctx.Err()
}

type clippedReviewText struct{ rows, columns int }

func (s clippedReviewText) count(context.Context) (int, error) { return s.rows * s.columns, nil }
func (s clippedReviewText) line(_ context.Context, offset int) (TextRange, error) {
	start := offset / s.columns * s.columns
	return TextRange{Start: start, End: start + s.columns, Text: strings.Repeat("é", s.columns)}, nil
}
func (s clippedReviewText) bounds(_ context.Context, start, end int) (Rectangle, error) {
	return Rectangle{X: int32(start%s.columns*10 - 50), Y: int32(start / s.columns * 12), Width: int32((end - start) * 10), Height: 12}, nil
}

func documentTestNodes() []TreeNode {
	node := func(path, role string, children ...ObjectID) TreeNode {
		n := testNode(path, path, children...)
		n.Snapshot.Role = role
		return n
	}
	return []TreeNode{
		node("/root", "frame", testID("/chrome"), testID("/doc"), testID("/other")),
		node("/chrome", "entry"),
		node("/doc", "document web", testID("/heading"), testID("/inner")),
		node("/heading", "heading"),
		node("/inner", "document frame", testID("/link")),
		node("/link", "link"),
		node("/other", "document web"),
	}
}

func textNode() TreeNode {
	node := testNode("/root", "Text")
	node.Geometry = Geometry{Bounds: Rectangle{-10, 0, 20, 20}, BoundsKnown: true, VisibilityKnown: true, Visible: true, Showing: true}
	node.Text = VisibleText{Known: true, Ranges: []TextRange{{0, 2, "é猫", Rectangle{-10, 0, 20, 10}}}}
	return node
}
