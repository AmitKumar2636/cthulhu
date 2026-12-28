// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package review

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/atspi"
)

// sparseMathTree builds a document with a math object at each end and
// plain fillers between, so structural searches must traverse (and
// validate) many non-matching nodes.
func sparseMathTree(tb testing.TB, fillers int) *atspi.AccessibleTree {
	tb.Helper()
	node := func(path, role string, children ...string) atspi.TreeNode {
		snapshot := atspi.NewSnapshot(path, path, role, "", path)
		snapshot.BusName = webID(path).BusName
		result := atspi.TreeNode{Snapshot: snapshot}
		for _, child := range children {
			result.Children = append(result.Children, webID(child))
		}
		return result
	}
	children := []string{"/start"}
	for i := range fillers {
		children = append(children, fmt.Sprintf("/filler%d", i))
	}
	children = append(children, "/lastmath", "/end")
	nodes := []atspi.TreeNode{node("/doc", "document web", children...), node("/start", "math")}
	for i := range fillers {
		nodes = append(nodes, node(fmt.Sprintf("/filler%d", i), "static"))
	}
	nodes = append(nodes, node("/lastmath", "math"), node("/end", "static"))
	tree, err := atspi.NewAccessibleTree(webID("/doc"), nodes)
	if err != nil {
		tb.Fatal(err)
	}
	return tree
}

func TestDocumentMoveSparseTargetAndWrap(t *testing.T) {
	tree := sparseMathTree(t, 50)
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
		t.Fatal(err)
	}
	move, err := cursor.Move(ctx, DocumentMath, 0, false)
	if err != nil || !move.Moved || move.Wrapped || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("forward sparse move = %+v err=%v, want /lastmath unwrapped", move.Position.Object.ID(), err)
	}
	move, err = cursor.Move(ctx, DocumentMath, 0, true)
	if err != nil || !move.Moved || move.Wrapped || move.Position.Object.ID() != webID("/start") {
		t.Fatalf("backward sparse move = %+v err=%v, want /start unwrapped", move.Position.Object.ID(), err)
	}
	// Wrapping from the first match backward lands on the last.
	move, err = cursor.Move(ctx, DocumentMath, 0, true)
	if err != nil || !move.Moved || !move.Wrapped || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("backward wrap = %+v err=%v, want /lastmath wrapped", move.Position.Object.ID(), err)
	}
	// No landmark exists: no movement, position retained.
	move, err = cursor.Move(ctx, DocumentLandmark, 0, false)
	if err != nil || move.Moved || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("no-match move = %+v moved=%v err=%v, want retained /lastmath", move.Position.Object.ID(), move.Moved, err)
	}
}

func TestDocumentMoveDirtyTraversedNodeErrors(t *testing.T) {
	tree := sparseMathTree(t, 50)
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
		t.Fatal(err)
	}
	// A dirty node between the cursor and the only other match must error
	// for recapture, exactly as the former per-step scan did, even though
	// the cached index already knows where the match is.
	if tree.InvalidateSnapshot(webID("/filler25")) == 0 {
		t.Fatal("filler25 was not invalidated")
	}
	if _, err := cursor.Move(ctx, DocumentMath, 0, false); err == nil {
		t.Fatal("sparse move past a dirty node succeeded; want a stale-snapshot error")
	}
}

func TestDocumentMoveIgnoresDirtyNodeOutsideRange(t *testing.T) {
	tree := sparseMathTree(t, 50)
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
		t.Fatal(err)
	}
	// /end sits after the only forward match. Its dirtiness advances the
	// tree revision (so no validated-snapshot shortcut applies), but the
	// traversed range itself is clean and the move must still commit.
	if tree.InvalidateSnapshot(webID("/end")) == 0 {
		t.Fatal("/end was not invalidated")
	}
	move, err := cursor.Move(ctx, DocumentMath, 0, false)
	if err != nil || !move.Moved || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("move with dirty node beyond match = %+v err=%v, want /lastmath", move.Position.Object.ID(), err)
	}
}

func TestDocumentTargetIndicesRebuiltForNewSnapshot(t *testing.T) {
	tree := sparseMathTree(t, 10)
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
		t.Fatal(err)
	}
	move, err := cursor.Move(ctx, DocumentMath, 0, false)
	if err != nil || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("initial move = %+v err=%v, want /lastmath", move.Position.Object.ID(), err)
	}
	// Promote the first filler to math by replacing the tree contents:
	// Replace clears the shared document data, so the cursor's cached
	// index (keyed to the superseded snapshot identity) must not steer
	// the next search away from the new first match. Return the cursor
	// to /start first so the promoted filler is the next match forward.
	if _, err := cursor.Move(ctx, DocumentMath, 0, true); err != nil {
		t.Fatal(err)
	}
	doc, err := tree.NavigationDocument(ctx, mustReference(t, tree, webID("/start")))
	if err != nil {
		t.Fatal(err)
	}
	nodes := make([]atspi.TreeNode, len(doc.Nodes))
	for i, docNode := range doc.Nodes {
		nodes[i] = atspi.TreeNode{Snapshot: docNode.Snapshot, Children: docNode.Children, Geometry: docNode.Geometry, Text: docNode.Text}
		if docNode.Reference.ID() == webID("/filler0") {
			nodes[i].Snapshot.Role = "math"
		}
	}
	if err := tree.Replace(webID("/doc"), nodes); err != nil {
		t.Fatal(err)
	}
	move, err = cursor.Move(ctx, DocumentMath, 0, false)
	if err != nil || move.Position.Object.ID() != webID("/filler0") {
		t.Fatalf("move after replace = %+v err=%v, want promoted /filler0", move.Position.Object.ID(), err)
	}
}

func TestDocumentListLabelsCachedPerSnapshot(t *testing.T) {
	tree, cursor := webCursor(t)
	ctx := context.Background()
	worker, err := NewWorker(&readAllCapturer{tree: tree}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	worker.SyncFocus(webID("/doc"))
	list, err := worker.listDocument(ctx, cursor, &documentListRequest{ctx: ctx, target: DocumentHeading})
	if err != nil || len(list.Entries) != 2 {
		t.Fatalf("heading list: %+v %v", list, err)
	}
	if worker.labelCache == nil {
		t.Fatal("labels were not cached")
	}
	cachedDoc := worker.labelDocument
	// An identical replacement retains the snapshot identity (Phase 2),
	// so the label cache survives and labels are unchanged.
	nodes := webNodes()
	nodes[4].Geometry = atspi.Geometry{VisibilityKnown: true}
	nodes[5].Geometry = atspi.Geometry{VisibilityKnown: true, Visible: true}
	if err := tree.Replace(webID("/root"), nodes); err != nil {
		t.Fatal(err)
	}
	list, err = worker.listDocument(ctx, cursor, &documentListRequest{ctx: ctx, target: DocumentHeading})
	if err != nil || len(list.Entries) != 2 || list.Entries[0].Label != "/first" {
		t.Fatalf("list after identical replace: %+v %v", list.Entries, err)
	}
	if !worker.labelDocument.SameContent(cachedDoc) {
		t.Fatal("label cache identity changed across an identical replacement")
	}
	// Renaming a heading changes the snapshot identity; labels must be
	// rebuilt rather than served stale from the cache.
	nodes = webNodes()
	nodes[4].Geometry = atspi.Geometry{VisibilityKnown: true}
	nodes[5].Geometry = atspi.Geometry{VisibilityKnown: true, Visible: true}
	nodes[3].Snapshot.Name = "Renamed first heading"
	if err := tree.Replace(webID("/root"), nodes); err != nil {
		t.Fatal(err)
	}
	list, err = worker.listDocument(ctx, cursor, &documentListRequest{ctx: ctx, target: DocumentHeading})
	if err != nil || len(list.Entries) != 2 || list.Entries[0].Label != "Renamed first heading" {
		t.Fatalf("list after rename: %+v %v", list.Entries, err)
	}
	if worker.labelDocument.SameContent(cachedDoc) {
		t.Fatal("label cache identity survived a changed snapshot")
	}
}

func TestDocumentMoveOnIncompleteSnapshot(t *testing.T) {
	nodes := sparseMathNodeList(10, "")
	nodes[0].ChildrenUnavailable = true // partial prefix: absence proves nothing
	tree, err := atspi.NewAccessibleTree(webID("/doc"), nodes)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
		t.Fatal(err)
	}
	// Matches inside the prefix still move normally.
	move, err := cursor.Move(ctx, DocumentMath, 0, false)
	if err != nil || !move.Moved || move.Position.Object.ID() != webID("/lastmath") {
		t.Fatalf("forward move in prefix = %+v err=%v, want /lastmath", move.Position.Object.ID(), err)
	}
	move, err = cursor.Move(ctx, DocumentMath, 0, true)
	if err != nil || !move.Moved || move.Position.Object.ID() != webID("/start") {
		t.Fatalf("backward move in prefix = %+v err=%v, want /start", move.Position.Object.ID(), err)
	}
	// No match in the prefix must not report a genuine no-move: the
	// caller recaptures instead.
	if _, err := cursor.Move(ctx, DocumentLandmark, 0, false); !errors.Is(err, atspi.ErrIncompleteTree) {
		t.Fatalf("no-match on incomplete snapshot err = %v, want ErrIncompleteTree", err)
	}
}

func TestDocumentListRejectsIncompleteSnapshot(t *testing.T) {
	nodes := webNodes()
	nodes[2].ChildrenUnavailable = true // /doc
	nodes[4].Geometry = atspi.Geometry{VisibilityKnown: true}
	nodes[5].Geometry = atspi.Geometry{VisibilityKnown: true, Visible: true}
	tree, err := atspi.NewAccessibleTree(webID("/root"), nodes)
	if err != nil {
		t.Fatal(err)
	}
	cursor, err := NewDocumentCursor(tree)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	worker, err := NewWorker(&readAllCapturer{tree: tree}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	worker.SyncFocus(webID("/doc"))
	if _, err := worker.listDocument(ctx, cursor, &documentListRequest{ctx: ctx, target: DocumentHeading}); !errors.Is(err, atspi.ErrIncompleteTree) {
		t.Fatalf("list on incomplete snapshot err = %v, want ErrIncompleteTree", err)
	}
}

func mustReference(t *testing.T, tree *atspi.AccessibleTree, id atspi.ObjectID) atspi.ObjectReference {
	t.Helper()
	ref, err := tree.Reference(id)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func sparseMathNodeList(fillers int, variant string) []atspi.TreeNode {
	node := func(path, role, name string, children ...string) atspi.TreeNode {
		snapshot := atspi.NewSnapshot(path, name, role, "", name)
		snapshot.BusName = webID(path).BusName
		result := atspi.TreeNode{Snapshot: snapshot}
		for _, child := range children {
			result.Children = append(result.Children, webID(child))
		}
		return result
	}
	children := []string{"/start"}
	for i := range fillers {
		children = append(children, fmt.Sprintf("/filler%d", i))
	}
	children = append(children, "/lastmath", "/end")
	nodes := []atspi.TreeNode{node("/doc", "document web", "", children...), node("/start", "math", "start")}
	for i := range fillers {
		name := fmt.Sprintf("filler %d", i)
		if variant != "" && i == fillers/2 {
			name = variant
		}
		nodes = append(nodes, node(fmt.Sprintf("/filler%d", i), "static", name))
	}
	nodes = append(nodes, node("/lastmath", "math", "last"), node("/end", "static", "end"))
	return nodes
}

// BenchmarkDocumentReplaceThenMove measures a recapture cycle followed by
// a sparse structural move. The unchanged scenario replaces the tree with
// identical nodes, so the retained document view keeps the cursor's
// target index and the validated fast path; the changed scenario renames
// a middle filler so retention fails and both rebuild — approximating the
// pre-retention cost plus the equality walk.
func BenchmarkDocumentReplaceThenMove(b *testing.B) {
	for _, fillers := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("fillers-%d", fillers), func(b *testing.B) {
			unchanged := sparseMathNodeList(fillers, "")
			changed := sparseMathNodeList(fillers, "changed middle")
			for _, scenario := range []string{"unchanged", "changed-middle"} {
				b.Run(scenario, func(b *testing.B) {
					tree, err := atspi.NewAccessibleTree(webID("/doc"), unchanged)
					if err != nil {
						b.Fatal(err)
					}
					cursor, err := NewDocumentCursor(tree)
					if err != nil {
						b.Fatal(err)
					}
					ctx := context.Background()
					if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
						b.Fatal(err)
					}
					installedChanged := false
					b.ReportAllocs()
					for b.Loop() {
						nodes := unchanged
						if scenario == "changed-middle" {
							if installedChanged {
								nodes = unchanged
							} else {
								nodes = changed
							}
							installedChanged = !installedChanged
						}
						if err := tree.Replace(webID("/doc"), nodes); err != nil {
							b.Fatal(err)
						}
						move, err := cursor.Move(ctx, DocumentMath, 0, false)
						if err != nil || !move.Moved || move.Position.Object.ID() != webID("/lastmath") {
							b.Fatalf("forward move after replace: %+v err=%v", move.Position.Object.ID(), err)
						}
						move, err = cursor.Move(ctx, DocumentMath, 0, true)
						if err != nil || !move.Moved || move.Position.Object.ID() != webID("/start") {
							b.Fatalf("backward move after replace: %+v err=%v", move.Position.Object.ID(), err)
						}
					}
				})
			}
		})
	}
}

// BenchmarkDocumentSparseNavigation measures a structural search whose
// matches sit at both ends of a large document: every repetition crosses
// (and validates) the whole filler range in one direction.
func BenchmarkDocumentSparseNavigation(b *testing.B) {
	for _, fillers := range []int{100, 1000, 10000} {
		b.Run(fmt.Sprintf("fillers-%d", fillers), func(b *testing.B) {
			tree := sparseMathTree(b, fillers)
			cursor, err := NewDocumentCursor(tree)
			if err != nil {
				b.Fatal(err)
			}
			ctx := context.Background()
			if _, err := cursor.SyncFocus(ctx, webID("/start")); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				move, err := cursor.Move(ctx, DocumentMath, 0, false)
				if err != nil || !move.Moved || move.Position.Object.ID() != webID("/lastmath") {
					b.Fatalf("forward move: %+v err=%v", move.Position.Object.ID(), err)
				}
				move, err = cursor.Move(ctx, DocumentMath, 0, true)
				if err != nil || !move.Moved || move.Position.Object.ID() != webID("/start") {
					b.Fatalf("backward move: %+v err=%v", move.Position.Object.ID(), err)
				}
			}
		})
	}
}
