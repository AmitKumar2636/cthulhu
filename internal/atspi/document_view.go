// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync"
)

// Owned by AccessibleTree under its mutex. Published data is immutable and can
// outlive a replacement; ValidateDocumentRange rejects retired views. Dirty
// flags stay in treeEntry, so an unrelated invalidation need not rebuild this.
type documentData struct {
	nodes   []DocumentNode
	indices map[ObjectID]int
	ends    []int
	rows    map[ObjectID][]ObjectReference
	// complete is false when any node in the subtree arrived with an
	// unavailable child list (a partial capture prefix). Retained views
	// keep the flag they were built with; a later complete capture
	// builds new data instead of flipping it.
	complete bool
	// page records the tree's DocumentPage when this view was built.
	// Retention drops the view whenever the tree's DocumentPage changes.
	page DocumentPage
	// trimmed records that some node in this view's subtree had
	// childrenTrimmed set when the view was built. Retained views never
	// carry trimmed data, and validation never takes the revision fast
	// path for a trimmed view so the lost-children guard always runs.
	trimmed bool
	// validRevision is the tree revision at the last full validation.
	validRevision uint64
	validated     bool
	// projectionOnce builds the shared flat projection (see
	// document_projection.go) from nodes on first use. Nodes are complete
	// before newDocumentData returns, so lazy building is race-free.
	projectionOnce sync.Once
	projection     *DocumentProjection
}

// retainedDocumentsLocked keeps cached document views whose subtree is
// byte-for-byte identical in the freshly replaced tree. Recaptures are
// usually triggered by churn elsewhere (chrome, another document, a
// notification), and discarding every view forced the next navigation to
// rebuild indices, rows, the flat projection, and cursor target indexes
// for a document that did not change. A retained view keeps its identity
// (SameContent), so those caches survive; its entries in the new tree are
// clean by construction, so it is validated at the new revision. Any
// difference — identity, generation, snapshot, geometry, text, children,
// hidden or parent-editable derivation, DocumentPage, Complete flag, or any
// trimmed child list (childrenTrimmed on old view or new entries) — drops
// only that document.
// Called from Replace with the tree lock held and tree.nodes already
// pointing at the new entries.
func (tree *AccessibleTree) retainedDocumentsLocked() map[ObjectID]*documentData {
	if len(tree.documents) == 0 {
		return nil
	}
	var retained map[ObjectID]*documentData
	for topLevel, data := range tree.documents {
		if data == nil || len(data.nodes) == 0 || !tree.documentUnchangedLocked(topLevel, data) {
			continue
		}
		if retained == nil {
			retained = make(map[ObjectID]*documentData, len(tree.documents))
		}
		data.validated, data.validRevision = true, tree.revision
		retained[topLevel] = data
	}
	return retained
}

// documentUnchangedLocked walks the new tree's subtree at topLevel in the
// same pre-order navigationDocumentLocked built data.nodes from, comparing
// each rebuilt node against the retained one. It stops at the first
// difference.
func (tree *AccessibleTree) documentUnchangedLocked(topLevel ObjectID, data *documentData) bool {
	if data.trimmed || data.page != tree.page || data.nodes[0].Reference.ID() != topLevel {
		return false
	}
	type pendingNode struct {
		id     ObjectID
		hidden bool
	}
	pending := []pendingNode{{id: topLevel}}
	index := 0
	complete := true
	for len(pending) > 0 {
		if index >= len(data.nodes) {
			return false
		}
		last := len(pending) - 1
		next := pending[last]
		pending = pending[:last]
		entry, present := tree.nodes[next.id]
		if !present || entry.childrenTrimmed {
			return false
		}
		if entry.childrenUnavailable {
			complete = false
		}
		hidden := next.hidden || entry.geometry.VisibilityKnown && !entry.geometry.Visible
		parentEditable := false
		if entry.hasParent {
			parent, ok := tree.nodes[entry.parent]
			if !ok {
				return false
			}
			parentEditable = parent.snapshot.Editable
		}
		old := data.nodes[index]
		if old.Reference != newObjectReference(next.id, entry) ||
			old.Parent != entry.parent ||
			old.Geometry != entry.geometry ||
			old.Hidden != hidden ||
			old.ParentEditable != parentEditable ||
			!slices.Equal(old.Children, entry.children) ||
			!snapshotEqual(old.Snapshot, entry.snapshot) ||
			!visibleTextEqual(old.Text, entry.text) {
			return false
		}
		index++
		for i := len(entry.children) - 1; i >= 0; i-- {
			pending = append(pending, pendingNode{entry.children[i], hidden})
		}
	}
	return complete == data.complete && index == len(data.nodes)
}

// snapshotEqual compares every Snapshot field without reflection.
// reflect.DeepEqual measured slower than the document rebuild retention
// exists to avoid. Fields that are not plainly comparable fall back to
// DeepEqual for just that field (LibreOffice context, attribute-run
// maps); context slices recurse. TestSnapshotEqualCoversAllFields fails
// if a new Snapshot field appears without updating this function —
// retention must fail safe (drop the view), never retain a stale one.
func snapshotEqual(a, b Snapshot) bool {
	if a.TextAttributeRun.Start != b.TextAttributeRun.Start ||
		a.TextAttributeRun.End != b.TextAttributeRun.End ||
		!maps.Equal(a.TextAttributeRun.Values, b.TextAttributeRun.Values) ||
		len(a.TextAttributeRuns) != len(b.TextAttributeRuns) {
		return false
	}
	for i := range a.TextAttributeRuns {
		ra, rb := a.TextAttributeRuns[i], b.TextAttributeRuns[i]
		if ra.Start != rb.Start || ra.End != rb.End || !maps.Equal(ra.Values, rb.Values) {
			return false
		}
	}
	if !snapshotSliceEqual(a.SpeechContext, b.SpeechContext) ||
		!snapshotSliceEqual(a.BrailleContext, b.BrailleContext) {
		return false
	}
	if (a.LibreOffice == nil) != (b.LibreOffice == nil) {
		return false
	}
	if a.LibreOffice != nil && !reflect.DeepEqual(a.LibreOffice, b.LibreOffice) {
		return false
	}
	return a.Mnemonic == b.Mnemonic &&
		a.Misspelled == b.Misspelled &&
		a.GrammarError == b.GrammarError &&
		a.Spreadsheet == b.Spreadsheet &&
		a.BrowserTab == b.BrowserTab &&
		a.ExplicitName == b.ExplicitName &&
		a.Autocomplete == b.Autocomplete &&
		a.AutocompletePopup == b.AutocompletePopup &&
		a.SupportsClick == b.SupportsClick &&
		a.LiveRegion == b.LiveRegion &&
		a.LivePoliteness == b.LivePoliteness &&
		a.LiveAtomic == b.LiveAtomic &&
		a.LayoutTable == b.LayoutTable &&
		a.ChildCount == b.ChildCount &&
		a.ChildCountKnown == b.ChildCountKnown &&
		a.TableRowCount == b.TableRowCount &&
		a.TableColumnCount == b.TableColumnCount &&
		a.TableName == b.TableName &&
		a.TablePath == b.TablePath &&
		a.TableRowIndex == b.TableRowIndex &&
		a.TableColumnIndex == b.TableColumnIndex &&
		a.TablePositionKnown == b.TablePositionKnown &&
		a.TableRowSpan == b.TableRowSpan &&
		a.TableColumnSpan == b.TableColumnSpan &&
		a.TableRowHeaders == b.TableRowHeaders &&
		a.TableRowText == b.TableRowText &&
		a.GUITable == b.GUITable &&
		a.CharacterCount == b.CharacterCount &&
		a.DocumentTextDigest == b.DocumentTextDigest &&
		a.EmbeddedObjectCount == b.EmbeddedObjectCount &&
		slices.Equal(a.TextChildren, b.TextChildren) &&
		a.SelectionStart == b.SelectionStart &&
		a.SelectionEnd == b.SelectionEnd &&
		a.SelectionText == b.SelectionText &&
		a.CompletionPrefixCharacter == b.CompletionPrefixCharacter &&
		a.CaretWord == b.CaretWord &&
		a.CaretWordStart == b.CaretWordStart &&
		a.CaretWordEnd == b.CaretWordEnd &&
		a.Visible == b.Visible &&
		a.Showing == b.Showing &&
		a.StatesKnown == b.StatesKnown &&
		a.Active == b.Active &&
		a.Focusable == b.Focusable &&
		a.Focused == b.Focused &&
		a.HasPopup == b.HasPopup &&
		a.HeadingLevel == b.HeadingLevel &&
		a.Checkable == b.Checkable &&
		a.Checked == b.Checked &&
		a.Defunct == b.Defunct &&
		a.Editable == b.Editable &&
		a.EditableRoot == b.EditableRoot &&
		a.ReadOnlyCombo == b.ReadOnlyCombo &&
		a.Expandable == b.Expandable &&
		a.Expanded == b.Expanded &&
		a.Indeterminate == b.Indeterminate &&
		a.Invalid == b.Invalid &&
		a.Multiselectable == b.Multiselectable &&
		a.ReadOnly == b.ReadOnly &&
		a.Required == b.Required &&
		a.Selected == b.Selected &&
		a.Sensitive == b.Sensitive &&
		a.SensitiveKnown == b.SensitiveKnown &&
		a.ValueKnown == b.ValueKnown &&
		a.Visited == b.Visited &&
		a.CurrentValue == b.CurrentValue &&
		a.MaximumValue == b.MaximumValue &&
		a.MinimumValue == b.MinimumValue &&
		a.MinimumIncrement == b.MinimumIncrement &&
		a.BusName == b.BusName &&
		a.Path == b.Path &&
		a.Name == b.Name &&
		a.Role == b.Role &&
		a.RadioGroupName == b.RadioGroupName &&
		a.Description == b.Description &&
		a.Text == b.Text &&
		a.BrailleLine == b.BrailleLine &&
		a.BrailleLineStart == b.BrailleLineStart &&
		a.BrailleCaret == b.BrailleCaret &&
		a.CaretCharacter == b.CaretCharacter &&
		a.TextBeforeCaret == b.TextBeforeCaret &&
		a.TextCaretKnown == b.TextCaretKnown &&
		a.ValueText == b.ValueText &&
		a.ApplicationName == b.ApplicationName &&
		a.ApplicationProcess == b.ApplicationProcess &&
		a.ApplicationPID == b.ApplicationPID &&
		a.ToolkitName == b.ToolkitName &&
		a.XMLRoles == b.XMLRoles &&
		a.HTMLTag == b.HTMLTag &&
		a.Display == b.Display &&
		a.ElementID == b.ElementID &&
		a.PositionInSet == b.PositionInSet &&
		a.SetSize == b.SetSize &&
		a.SoundGeometry == b.SoundGeometry
}

func snapshotSliceEqual(a, b []Snapshot) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !snapshotEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func visibleTextEqual(a, b VisibleText) bool {
	return a.Known == b.Known &&
		a.Limited == b.Limited &&
		a.Issue == b.Issue &&
		slices.Equal(a.Ranges, b.Ranges) &&
		a.CaretKnown == b.CaretKnown &&
		a.CaretOffset == b.CaretOffset
}

func newDocumentData(nodes []DocumentNode) *documentData {
	data := &documentData{nodes: nodes, indices: make(map[ObjectID]int, len(nodes)), ends: make([]int, len(nodes)), complete: true}
	for index, node := range nodes {
		data.indices[node.Reference.ID()] = index
		data.ends[index] = index
	}
	for index := len(nodes) - 1; index > 0; index-- {
		parent := data.indices[nodes[index].Parent]
		data.ends[parent] = max(data.ends[parent], data.ends[index])
	}
	return data
}

// SameContent identifies a shared immutable view, not merely matching object
// paths. A replacement with surviving identities still has different content.
func (document DocumentSnapshot) SameContent(other DocumentSnapshot) bool {
	return document.data != nil && document.data == other.data
}

func (document DocumentSnapshot) Index(id ObjectID) (int, bool) {
	if document.data != nil {
		index, ok := document.data.indices[id]
		return index, ok
	}
	for index, node := range document.Nodes {
		if node.Reference.ID() == id {
			return index, true
		}
	}
	return 0, false
}

func (document DocumentSnapshot) Node(id ObjectID) (DocumentNode, bool) {
	index, ok := document.Index(id)
	if !ok {
		return DocumentNode{}, false
	}
	return document.Nodes[index], true
}

func (document DocumentSnapshot) SubtreeEnd(index int) int {
	if document.data != nil {
		return document.data.ends[index]
	}
	end := index
	for next := index + 1; next < len(document.Nodes); next++ {
		parent, ok := document.Index(document.Nodes[next].Parent)
		if !ok || parent < index {
			break
		}
		end = next
	}
	return end
}

// documentEntryErrorTolerating optionally ignores text, geometry, and
// child-order staleness. Caret movement reads text and line bounds live
// from the provider and generation-checks every endpoint, so captured
// staleness of those cannot make its result wrong: at worst a just-inserted
// sibling is skipped until the next capture. Identity and semantics are
// checked either way.
func documentEntryErrorTolerating(entry treeEntry, tolerateText bool) error {
	switch {
	case entry.snapshotInvalid:
		return ErrStaleSnapshot
	case entry.childrenInvalid && !tolerateText:
		return ErrIncompleteTree
	case entry.textInvalid && !tolerateText:
		return fmt.Errorf("%w: text of %s %s changed", ErrStaleText, entry.snapshot.Role, entry.snapshot.Path)
	case entry.geometryInvalid && !tolerateText:
		return ErrStaleGeometry
	}
	return nil
}

// ValidateDocumentRange checks traversed objects, including skipped/hidden
// candidates, before committing a move. Ancestor metadata always matters;
// ancestor child order matters when crossing objects. A character move within
// one live leaf therefore survives insertions elsewhere in its parent.
func (tree *AccessibleTree) ValidateDocumentRange(ctx context.Context, document DocumentSnapshot, from, to int) error {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.validateDocumentRangeLocked(ctx, document, from, to)
}

// ValidateDocumentCaretRange is ValidateDocumentRange for caret movement,
// whose text and line bounds are read live from the provider during the
// move. Text and geometry staleness along the path therefore does not force
// a recapture first; on constantly ticking pages some traversed counter is
// always mid-update. Child-order staleness is tolerated on endpoints with
// intact child lists and on containers that hold the starting point, but not
// on an object the move enters or steps over: its unknown children could hold
// text the move would skip. ValidateDocumentCaretRangeLive tolerates order
// changes when the old child list is still available. Endpoints remain
// generation-checked, and structural navigation keeps strict validation.
func (tree *AccessibleTree) ValidateDocumentCaretRange(ctx context.Context, document DocumentSnapshot, from, to int) error {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.validateDocumentPathLocked(ctx, document, from, to, from != to, true)
}

// ValidateDocumentCaretRangeLive is the last resort after a fresh capture
// is already marked changed again: a page rewriting text on every frame. It
// keeps identity and semantic checks but no longer requires settled text or
// hypertext offsets; the move reads every endpoint live from the provider.
// Refusing to move at all would strand the reader on such a page.
func (tree *AccessibleTree) ValidateDocumentCaretRangeLive(ctx context.Context, document DocumentSnapshot, from, to int) error {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.validateDocumentPathLocked(ctx, document, from, to, false, true)
}

// ValidateDocumentOrder also checks ancestor child order when a structural
// search or a document-boundary jump will leave its current object.
func (tree *AccessibleTree) ValidateDocumentOrder(ctx context.Context, document DocumentSnapshot, index int) error {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.validateDocumentPathLocked(ctx, document, index, index, true, false)
}

func (tree *AccessibleTree) validateDocumentRangeLocked(ctx context.Context, document DocumentSnapshot, from, to int) error {
	return tree.validateDocumentPathLocked(ctx, document, from, to, from != to, false)
}

func (tree *AccessibleTree) validateDocumentPathLocked(ctx context.Context, document DocumentSnapshot, from, to int, requireOrder, tolerateText bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if document.data == nil || tree.documents[document.Context.TopLevel.ID()] != document.data {
		return ErrStaleObject
	}
	if from < 0 || to < 0 || from >= len(document.Nodes) || to >= len(document.Nodes) {
		return ErrStaleObject
	}
	// Fast path: this exact snapshot data was fully validated (or built
	// from entirely clean entries) at the current tree revision, and
	// every entry write or invalidation since then would have advanced
	// the revision. DocumentView's cache relies on the same invariant.
	// Trimmed views never take this shortcut so the lost-children guard
	// below is always evaluated.
	if document.data.validated && document.data.validRevision == tree.revision && !document.data.trimmed {
		return nil
	}
	// Ancestor checks depend only on the ancestor and this call's flags, and
	// any failure returns immediately. Once an ancestor passes, its own
	// ancestors have passed too, so later nodes sharing it can stop there.
	var validatedAncestors map[ObjectID]struct{}
	if from != to {
		validatedAncestors = make(map[ObjectID]struct{})
	}
	for index := min(from, to); index <= max(from, to); index++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		node := document.Nodes[index]
		entry, err := tree.resolveLocked(node.Reference)
		if err != nil {
			return err
		}
		if err := documentEntryErrorTolerating(entry, tolerateText); err != nil {
			return err
		}
		crossed := index != from && index != to
		lostChildren := entry.childrenTrimmed && len(entry.children) == 0 && index < max(from, to)
		if tolerateText && (lostChildren || entry.childrenInvalid && crossed && (requireOrder || len(entry.children) == 0)) {
			// A caret move may step over text that changed, but never over
			// a container whose children are unknown: a feed whose posts were
			// all replaced has none in this view, and crossing it would skip
			// every post. The live fallback, which runs only after a fresh
			// capture is already changed again, tolerates unsettled order only
			// when the captured child list still exists.
			return fmt.Errorf("%w: children of %s %s changed", ErrIncompleteTree, entry.snapshot.Role, entry.snapshot.Path)
		}
		if err := tree.validateDocumentRowLocked(document, node.Reference.ID(), tolerateText); err != nil {
			return err
		}
		for entry.hasParent {
			if _, done := validatedAncestors[entry.parent]; done {
				break
			}
			ancestorID := entry.parent
			entry = tree.nodes[ancestorID]
			if entry.snapshotInvalid {
				return ErrStaleSnapshot
			}
			if entry.geometryInvalid && !tolerateText {
				return ErrStaleGeometry
			}
			if requireOrder && !tolerateText && entry.childrenInvalid {
				return ErrIncompleteTree
			}
			// Hypertext ranges interleave parent-owned text with embedded
			// children. An insertion can change those ranges without changing
			// the accessible child list. Refresh before crossing objects, while
			// allowing movement within an unchanged child to remain local.
			// Even caret movement keeps this check: captured embedded-object
			// offsets decide which ranges exist, so tolerating a hypertext
			// insertion would silently skip the inserted text.
			if requireOrder && entry.textInvalid && len(entry.snapshot.TextChildren) != 0 {
				return fmt.Errorf("%w: hypertext of %s %s changed", ErrStaleText, entry.snapshot.Role, ancestorID.Path)
			}
			if err := tree.validateDocumentRowLocked(document, entry.snapshot.ID(), tolerateText); err != nil {
				return err
			}
			if validatedAncestors != nil {
				validatedAncestors[ancestorID] = struct{}{}
			}
		}
	}
	return nil
}

func (tree *AccessibleTree) validateDocumentRowLocked(document DocumentSnapshot, id ObjectID, tolerateText bool) error {
	for _, reference := range document.data.rows[id] {
		entry, err := tree.resolveLocked(reference)
		if err != nil {
			return err
		}
		if err := documentEntryErrorTolerating(entry, tolerateText); err != nil {
			return err
		}
	}
	return nil
}
