// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"testing"
)

func projectionTestTree(t *testing.T) (*AccessibleTree, []ObjectID) {
	t.Helper()
	textNode := func(path, role, text string) TreeNode {
		node := testNode(path, path)
		node.Snapshot.Role = role
		node.Snapshot.Text = text
		return node
	}
	doc := textNode("/doc", "document web", "")
	doc.Children = []ObjectID{testID("/heading"), testID("/first"), testID("/hidden"), testID("/password"), testID("/second")}
	hidden := textNode("/hidden", "static", "Hidden words")
	hidden.Geometry = Geometry{VisibilityKnown: true, Visible: false}
	password := textNode("/password", "password text", "must never project")
	root := testNode("/root", "/root", testID("/doc"))
	root.Snapshot.Role = "frame"
	tree, err := NewAccessibleTree(testID("/root"), []TreeNode{
		root, doc,
		textNode("/heading", "heading", "Heading one"),
		textNode("/first", "static", "First paragraph"),
		hidden, password,
		textNode("/second", "static", "Second café"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return tree, []ObjectID{testID("/heading"), testID("/first"), testID("/second")}
}

func TestDocumentProjectionFieldsAndOffsets(t *testing.T) {
	tree, _ := projectionTestTree(t)
	ref, err := tree.Reference(testID("/heading"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := tree.DocumentView(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	projection := doc.Projection()
	if got, want := projection.Text(), "Heading one\nFirst paragraph\nSecond café"; got != want {
		t.Fatalf("projection text = %q, want %q", got, want)
	}
	if got, want := projection.RuneCount(), 39; got != want {
		t.Fatalf("projection runes = %d, want %d", got, want)
	}
	fields := projection.Fields()
	if len(fields) != 3 {
		t.Fatalf("projection fields = %d, want 3 (hidden and password excluded)", len(fields))
	}
	// Node order in the snapshot: /doc, /heading, /first, /hidden,
	// /password, /second.
	for _, tc := range []struct {
		nodeIndex  int
		path       string
		start, end int
	}{
		{1, "/heading", 0, 11},
		{2, "/first", 12, 27},
		{5, "/second", 28, 39},
	} {
		field, ok := projection.FieldForNode(tc.nodeIndex)
		if !ok || field.Reference.ID().Path != tc.path || field.Start != tc.start || field.End != tc.end {
			t.Fatalf("field for node %d = %+v ok=%v, want %s [%d,%d)", tc.nodeIndex, field, ok, tc.path, tc.start, tc.end)
		}
		if offset, ok := projection.OffsetForNode(tc.nodeIndex); !ok || offset != tc.start {
			t.Fatalf("offset for node %d = %d ok=%v, want %d", tc.nodeIndex, offset, ok, tc.start)
		}
	}
	for _, nodeIndex := range []int{0, 3, 4} {
		if _, ok := projection.FieldForNode(nodeIndex); ok {
			t.Fatalf("node %d unexpectedly has a projection field", nodeIndex)
		}
	}
	for _, tc := range []struct {
		offset int
		path   string
		within int
		ok     bool
	}{
		{0, "/heading", 0, true},
		{5, "/heading", 5, true},
		{11, "/heading", 11, true}, // separator attributes to preceding field
		{12, "/first", 0, true},
		{27, "/first", 15, true},
		{39, "/second", 11, true}, // end of textattributes to last field
		{-1, "", 0, false},
		{40, "", 0, false},
	} {
		field, within, ok := projection.FieldAtOffset(tc.offset)
		if ok != tc.ok || within != tc.within || ok && field.Reference.ID().Path != tc.path {
			t.Fatalf("FieldAtOffset(%d) = %s within=%d ok=%v, want %s within=%d ok=%v",
				tc.offset, field.Reference.ID().Path, within, ok, tc.path, tc.within, tc.ok)
		}
	}
}

func TestDocumentProjectionSharedAndCopied(t *testing.T) {
	tree, _ := projectionTestTree(t)
	ctx := context.Background()
	ref, err := tree.Reference(testID("/first"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := tree.DocumentView(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	second, err := tree.DocumentView(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if first.Projection() != second.Projection() {
		t.Fatal("shared snapshot data should share one projection")
	}
	copied, err := tree.Document(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if copied.Projection().Text() != first.Projection().Text() {
		t.Fatalf("copied projection = %q, want %q", copied.Projection().Text(), first.Projection().Text())
	}
}

func TestReplaceRetainsOnlyUnchangedDocumentViews(t *testing.T) {
	ctx := context.Background()
	setup := func(t *testing.T) (*AccessibleTree, DocumentSnapshot, ObjectReference) {
		t.Helper()
		tree, err := NewAccessibleTree(testID("/root"), documentTestNodes())
		if err != nil {
			t.Fatal(err)
		}
		ref, err := tree.Reference(testID("/heading"))
		if err != nil {
			t.Fatal(err)
		}
		view, err := tree.NavigationDocument(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		_ = view.Projection() // retained views keep their projection too
		return tree, view, ref
	}
	retainedAfter := func(t *testing.T, mutate func([]TreeNode) []TreeNode) bool {
		t.Helper()
		tree, view, ref := setup(t)
		nodes := mutate(documentTestNodes())
		if err := tree.Replace(testID("/root"), nodes); err != nil {
			t.Fatal(err)
		}
		fresh, err := tree.NavigationDocument(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		return fresh.SameContent(view) && fresh.Projection() == view.Projection()
	}
	changeSnapshot := func(path, name string) func([]TreeNode) []TreeNode {
		return func(nodes []TreeNode) []TreeNode {
			for i := range nodes {
				if nodes[i].Snapshot.ID() == testID(path) {
					nodes[i].Snapshot.Name = name
				}
			}
			return nodes
		}
	}
	if !retainedAfter(t, changeSnapshot("/chrome", "Changed chrome")) {
		t.Fatal("unrelated change outside the document dropped its view")
	}
	if !retainedAfter(t, func(nodes []TreeNode) []TreeNode { return nodes }) {
		t.Fatal("identical replacement dropped the view")
	}
	if retainedAfter(t, changeSnapshot("/link", "Changed link")) {
		t.Fatal("changed document node retained the old view")
	}
	if retainedAfter(t, func(nodes []TreeNode) []TreeNode {
		extra := testNode("/extra", "/extra")
		for i := range nodes {
			if nodes[i].Snapshot.ID() == testID("/doc") {
				nodes[i].Children = append(nodes[i].Children, testID("/extra"))
			}
		}
		return append(nodes, extra)
	}) {
		t.Fatal("added document child retained the old view")
	}
	if retainedAfter(t, func(nodes []TreeNode) []TreeNode {
		filtered := nodes[:0]
		for _, node := range nodes {
			if node.Snapshot.ID() == testID("/link") {
				continue
			}
			if node.Snapshot.ID() == testID("/inner") {
				node.Children = nil
			}
			filtered = append(filtered, node)
		}
		return filtered
	}) {
		t.Fatal("removed document child retained the old view")
	}
}

func TestDocumentProjectionEmpty(t *testing.T) {
	node := testNode("/doc", "/doc")
	node.Snapshot.Role = "document web"
	child := testNode("/only", "/only")
	child.Snapshot.Role = "section"
	node.Children = []ObjectID{testID("/only")}
	tree, err := NewAccessibleTree(testID("/doc"), []TreeNode{node, child})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := tree.Reference(testID("/only"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := tree.DocumentView(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	projection := doc.Projection()
	if projection.Text() != "" || projection.RuneCount() != 0 || len(projection.Fields()) != 0 {
		t.Fatalf("empty projection = %q runes=%d fields=%d", projection.Text(), projection.RuneCount(), len(projection.Fields()))
	}
	if _, _, ok := projection.FieldAtOffset(0); ok {
		t.Fatal("empty projection resolved offset 0")
	}
	var nilProjection *DocumentProjection
	if nilProjection.Text() != "" || nilProjection.RuneCount() != 0 {
		t.Fatal("nil projection should read as empty")
	}
}

// TestSnapshotEqualCoversAllFields guards the hand-written equality used
// for view retention: if a Snapshot or VisibleText field is added,
// renamed, or removed without updating snapshotEqual/visibleTextEqual,
// this fails. Retention must never silently ignore a field.
func TestSnapshotEqualCoversAllFields(t *testing.T) {
	assertCoverage := func(name string, sample any, handled []string) {
		t.Helper()
		typ := reflect.TypeOf(sample)
		var fields []string
		for i := range typ.NumField() {
			fields = append(fields, typ.Field(i).Name)
		}
		sort.Strings(fields)
		sorted := append([]string(nil), handled...)
		sort.Strings(sorted)
		if fmt.Sprint(fields) != fmt.Sprint(sorted) {
			t.Fatalf("%s fields = %v, snapshotEqual handles %v; update the equality function and this list together", name, fields, sorted)
		}
	}
	assertCoverage("Snapshot", Snapshot{}, []string{
		"TextAttributeRun", "TextAttributeRuns", "Mnemonic", "Misspelled", "GrammarError",
		"SpeechContext", "BrailleContext", "Spreadsheet", "LibreOffice", "BrowserTab",
		"ExplicitName", "Autocomplete", "AutocompletePopup", "SupportsClick", "LiveRegion",
		"LivePoliteness", "LiveAtomic", "LayoutTable", "ChildCount", "ChildCountKnown",
		"TableRowCount", "TableColumnCount", "TableName", "TablePath", "TableRowIndex",
		"TableColumnIndex", "TablePositionKnown", "TableRowSpan", "TableColumnSpan",
		"TableRowHeaders", "TableColumnHeaders", "TableRowText", "GUITable", "CharacterCount",
		"DocumentTextDigest", "EmbeddedObjectCount", "TextChildren", "SelectionStart", "SelectionEnd", "SelectionText",
		"CompletionPrefixCharacter", "CaretWord", "CaretWordStart", "CaretWordEnd", "Visible",
		"Showing", "StatesKnown", "Active", "Focusable", "Focused", "HasPopup", "HeadingLevel",
		"Checkable", "Checked", "Defunct", "Editable", "EditableRoot", "ReadOnlyCombo",
		"Expandable", "Expanded", "Indeterminate", "Invalid", "Multiselectable", "ReadOnly",
		"Required", "Selected", "Sensitive", "SensitiveKnown", "ValueKnown", "Visited",
		"CurrentValue", "MaximumValue", "MinimumValue", "MinimumIncrement", "BusName",
		"Path", "Name", "Role", "RadioGroupName", "Description", "Text", "BrailleLine",
		"BrailleLineStart", "BrailleCaret", "CaretCharacter", "TextBeforeCaret", "TextCaretKnown",
		"ValueText", "ApplicationName", "ApplicationProcess", "ApplicationPID", "ToolkitName",
		"XMLRoles", "HTMLTag", "Display", "ElementID", "PositionInSet", "SetSize", "SoundGeometry",
	})
	assertCoverage("VisibleText", VisibleText{}, []string{
		"Known", "Limited", "Issue", "Ranges", "CaretKnown", "CaretOffset",
	})
}

func TestSnapshotEqualDetectsDifferences(t *testing.T) {
	base := NewSnapshot("/node", "Name", "static", "desc", "text")
	base.CharacterCount = 4
	base.TextChildren = []TextChild{{Offset: 1, Child: testID("/kid")}}
	base.TextAttributeRun.Values = map[string]string{"weight": "bold"}
	base.SpeechContext = []Snapshot{NewSnapshot("/parent", "Parent", "section", "", "")}
	if !snapshotEqual(base, base) {
		t.Fatal("identical snapshots compared unequal")
	}
	mutations := []struct {
		name   string
		mutate func(*Snapshot)
	}{
		{"scalar", func(s *Snapshot) { s.HeadingLevel = 2 }},
		{"float", func(s *Snapshot) { s.CurrentValue++ }},
		{"text child", func(s *Snapshot) { s.TextChildren[0].Offset = 2 }},
		{"attribute map", func(s *Snapshot) { s.TextAttributeRun.Values["weight"] = "normal" }},
		{"context slice", func(s *Snapshot) { s.SpeechContext[0].Name = "Other" }},
		{"libreoffice nil", func(s *Snapshot) { s.LibreOffice = &LibreOfficeContext{CellText: "x"} }},
		{"geometry", func(s *Snapshot) { s.SoundGeometry.ObjectKnown = !s.SoundGeometry.ObjectKnown }},
	}
	for _, tc := range mutations {
		changed := base
		changed.TextChildren = append([]TextChild(nil), base.TextChildren...)
		changed.TextAttributeRun.Values = map[string]string{"weight": "bold"}
		changed.SpeechContext = append([]Snapshot(nil), base.SpeechContext...)
		tc.mutate(&changed)
		if snapshotEqual(base, changed) {
			t.Fatalf("%s mutation compared equal", tc.name)
		}
	}
	changedText := VisibleText{Known: true, Ranges: []TextRange{{Start: 0, End: 1, Text: "a"}}}
	if visibleTextEqual(changedText, VisibleText{Known: true, Ranges: []TextRange{{Start: 0, End: 1, Text: "b"}}}) {
		t.Fatal("visible text range mutation compared equal")
	}
}

func TestPartialTreeNodesTruncatesToCapturedPrefix(t *testing.T) {
	node := func(path string, children ...string) TreeNode {
		result := testNode(path, path)
		for _, child := range children {
			result.Children = append(result.Children, testID(child))
		}
		return result
	}
	nodes := []TreeNode{
		node("/root", "/a", "/b"),
		node("/a", "/a1", "/a2"),
		node("/a1"),
	}
	partial, changed := partialTreeNodes(nodes)
	if !changed {
		t.Fatal("truncation was not detected")
	}
	if len(partial) != 3 {
		t.Fatalf("partial nodes = %d, want 3", len(partial))
	}
	if len(partial[0].Children) != 1 || partial[0].Children[0] != testID("/a") || !partial[0].ChildrenUnavailable {
		t.Fatalf("root = %+v, want only /a and unavailable", partial[0])
	}
	if len(partial[1].Children) != 1 || partial[1].Children[0] != testID("/a1") || !partial[1].ChildrenUnavailable {
		t.Fatalf("a = %+v, want only /a1 and unavailable", partial[1])
	}
	if partial[2].ChildrenUnavailable {
		t.Fatal("leaf with a complete (empty) child list marked unavailable")
	}
	// The truncated prefix is a valid rooted tree.
	if _, err := NewAccessibleTree(testID("/root"), partial); err != nil {
		t.Fatalf("partial prefix does not validate: %v", err)
	}
	// Input slices were not mutated.
	if len(nodes[0].Children) != 2 || nodes[0].ChildrenUnavailable {
		t.Fatal("partialTreeNodes mutated its input")
	}
	complete := []TreeNode{node("/root", "/a"), node("/a")}
	if _, changed := partialTreeNodes(complete); changed {
		t.Fatal("complete tree reported as truncated")
	}
	if partial, changed := partialTreeNodes(nil); changed || partial != nil {
		t.Fatalf("empty input = %v changed=%v, want nil,false", partial, changed)
	}
}

func TestDocumentSnapshotCompleteFlag(t *testing.T) {
	build := func(unavailable bool) *AccessibleTree {
		doc := testNode("/doc", "/doc")
		doc.Snapshot.Role = "document web"
		doc.Children = []ObjectID{testID("/heading")}
		doc.ChildrenUnavailable = unavailable
		heading := testNode("/heading", "/heading")
		heading.Snapshot.Role = "heading"
		tree, err := NewAccessibleTree(testID("/doc"), []TreeNode{doc, heading})
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	for _, tc := range []struct {
		name         string
		unavailable  bool
		wantComplete bool
	}{
		{"complete", false, true},
		{"partial", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree := build(tc.unavailable)
			ref, err := tree.Reference(testID("/heading"))
			if err != nil {
				t.Fatal(err)
			}
			doc, err := tree.NavigationDocument(context.Background(), ref)
			if err != nil {
				t.Fatal(err)
			}
			if doc.Complete != tc.wantComplete {
				t.Fatalf("Complete = %v, want %v", doc.Complete, tc.wantComplete)
			}
			// The cached shared-data path agrees with the build path.
			again, err := tree.NavigationDocument(context.Background(), ref)
			if err != nil || again.Complete != tc.wantComplete {
				t.Fatalf("cached Complete = %v err=%v, want %v", again.Complete, err, tc.wantComplete)
			}
		})
	}
}

// BenchmarkReplaceDocumentRecapture measures one recapture cycle
// (Replace plus the next NavigationDocument) for a large document. The
// unchanged scenario exercises view retention; the changed scenario
// renames the last node, so retention fails only after walking the whole
// document and the view rebuilds — approximating the pre-retention cost
// plus the equality walk.
func BenchmarkReplaceDocumentRecapture(b *testing.B) {
	for _, children := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("children-%d", children), func(b *testing.B) {
			build := func(lastName string) []TreeNode {
				doc := testNode("/doc", "/doc")
				doc.Snapshot.Role = "document web"
				nodes := []TreeNode{doc}
				for i := range children {
					id := testID(fmt.Sprintf("/node%d", i))
					doc.Children = append(doc.Children, id)
					node := testNode(id.Path, fmt.Sprintf("Node %d", i))
					node.Snapshot.Role = "static"
					node.Snapshot.Text = fmt.Sprintf("Text %d", i)
					if i == children-1 {
						node.Snapshot.Name = lastName
					}
					nodes = append(nodes, node)
				}
				nodes[0] = doc
				return nodes
			}
			unchangedNodes := build("Last")
			changedNodes := build("Changed")
			for _, scenario := range []string{"unchanged", "changed-last"} {
				b.Run(scenario, func(b *testing.B) {
					tree, err := NewAccessibleTree(testID("/doc"), unchangedNodes)
					if err != nil {
						b.Fatal(err)
					}
					ref, err := tree.Reference(testID("/node0"))
					if err != nil {
						b.Fatal(err)
					}
					ctx := context.Background()
					installedUnchanged := true
					b.ReportAllocs()
					for b.Loop() {
						nodes := unchangedNodes
						wantLast := "Last"
						if scenario == "changed-last" {
							// Alternate so every replacement really differs.
							if installedUnchanged {
								nodes, wantLast = changedNodes, "Changed"
							} else {
								nodes, wantLast = unchangedNodes, "Last"
							}
							installedUnchanged = !installedUnchanged
						}
						if err := tree.Replace(testID("/doc"), nodes); err != nil {
							b.Fatal(err)
						}
						doc, err := tree.NavigationDocument(ctx, ref)
						if err != nil {
							b.Fatal(err)
						}
						if doc.Nodes[len(doc.Nodes)-1].Snapshot.Name != wantLast {
							b.Fatalf("last node = %q, want %q", doc.Nodes[len(doc.Nodes)-1].Snapshot.Name, wantLast)
						}
					}
				})
			}
		})
	}
}
