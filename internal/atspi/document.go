// Cthulhu screen reader.
// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
//
// This program is free software: you can redistribute it and/or modify it
// under the terms of the GNU General Public License as published by the Free
// Software Foundation, either version 3 of the License, or (at your option)
// any later version.
//
// This program is distributed in the hope that it will be useful, but WITHOUT
// ANY WARRANTY; without even the implied warranty of MERCHANTABILITY or
// FITNESS FOR A PARTICULAR PURPOSE. See the GNU General Public License for
// more details.
//
// You should have received a copy of the GNU General Public License along with
// this program. If not, see <https://www.gnu.org/licenses/gpl-3.0.html>.

package atspi

import (
	"context"
	"errors"
)

var ErrNotInDocument = errors.New("accessible is outside web document content")

// ErrProviderHung reports that an application's accessible provider just
// stalled a document capture past its deadline. Captures for that bus fail
// fast with this error for a short cooldown instead of queueing behind
// the stuck provider on every keypress.
var ErrProviderHung = errors.New("accessible provider is not responding")

// DocumentContext identifies both the innermost document and the outermost
// document containing an object. Ancestors run from the object to the tree
// root. All data is copied under one tree lock; no native references escape.
type DocumentContext struct {
	Document  ObjectReference
	TopLevel  ObjectReference
	Ancestors []Snapshot
}

// DocumentPage identifies a page within its native browser tab for restoring
// a reading position after the browser creates a new accessibility tree.
// The digest keeps the page URI out of retained reading state.
type DocumentPage struct {
	Tab ObjectID
	URI [32]byte
}

func (tree *AccessibleTree) DocumentPage() DocumentPage {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.page
}

// SetDocumentPage records the native browser tab and page URI digest for the
// current tree root. It is cleared automatically when Replace installs a
// different root or when the root is invalidated. Changing the page drops
// cached document views and advances the tree revision so views from a prior
// page are never retained or served by the validation fast path.
func (tree *AccessibleTree) SetDocumentPage(page DocumentPage) {
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if tree.page == page {
		return
	}
	tree.page = page
	tree.revision++
	tree.documents = nil
}

// IsWebDocumentRole follows the shared Python web script's document roles.
// Generic text/spreadsheet documents must not enable browser key handling.
func IsWebDocumentRole(role string) bool {
	return role == "document web" || role == "document frame" || role == "embedded"
}

func (tree *AccessibleTree) DocumentContext(reference ObjectReference) (DocumentContext, error) {
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	return tree.documentContextLocked(reference)
}

func (tree *AccessibleTree) documentContextLocked(reference ObjectReference) (DocumentContext, error) {
	entry, err := tree.resolveLocked(reference)
	if err != nil {
		return DocumentContext{}, err
	}
	var result DocumentContext
	for {
		if entry.snapshotInvalid {
			return DocumentContext{}, ErrStaleSnapshot
		}
		result.Ancestors = append(result.Ancestors, entry.snapshot)
		if IsWebDocumentRole(entry.snapshot.Role) {
			if !result.Document.Valid() {
				result.Document = reference
			}
			result.TopLevel = reference
		}
		if !entry.hasParent {
			break
		}
		id := entry.parent
		entry = tree.nodes[id]
		reference = newObjectReference(id, entry)
	}
	if !result.Document.Valid() {
		return DocumentContext{}, ErrNotInDocument
	}
	return result, nil
}

// DocumentNode is one owned semantic object in document tree order. Visible
// does not mean on-screen: document navigation must include offscreen content.
type DocumentNode struct {
	Reference ObjectReference
	Parent    ObjectID
	Snapshot  Snapshot
	Geometry  Geometry
	Text      VisibleText
	Hidden    bool
	// ParentEditable is captured with the node so entry matching stays
	// constant-time instead of rescanning the complete document per candidate.
	ParentEditable bool
	Children       []ObjectID
}

type DocumentSnapshot struct {
	Context DocumentContext
	Nodes   []DocumentNode
	// Complete is false for a partial capture prefix: some subtree in
	// this snapshot arrived with an unavailable child list, so absence
	// of an element here proves nothing about the full document.
	// Consumers that search the whole document must treat a miss as
	// "recapture", never as "not present".
	Complete bool
	data     *documentData
}

// Document copies the top-level document, including embedded documents but
// excluding browser chrome and other tabs. A stale/incomplete capture fails
// atomically. It does not use flat review's viewport-limited text ranges.
func (tree *AccessibleTree) Document(ctx context.Context, reference ObjectReference) (DocumentSnapshot, error) {
	view, err := tree.DocumentView(ctx, reference)
	if err != nil {
		return DocumentSnapshot{}, err
	}
	view.Nodes = append([]DocumentNode(nil), view.Nodes...)
	view.data = nil
	return view, nil
}

// DocumentView validates the complete document atomically and shares its
// immutable data. Like NavigationDocument, the returned Nodes are read-only.
func (tree *AccessibleTree) DocumentView(ctx context.Context, reference ObjectReference) (DocumentSnapshot, error) {
	tree.mu.Lock()
	defer tree.mu.Unlock()
	view, err := tree.navigationDocumentLocked(ctx, reference)
	if err != nil {
		return DocumentSnapshot{}, err
	}
	if view.data != nil && view.data.validated && view.data.validRevision == tree.revision {
		return view, nil
	}
	if err := tree.validateDocumentRangeLocked(ctx, view, 0, len(view.Nodes)-1); err != nil {
		return DocumentSnapshot{}, err
	}
	if view.data != nil && !view.data.trimmed {
		view.data.validated, view.data.validRevision = true, tree.revision
	}
	return view, nil
}

// NavigationDocument shares immutable document data until Replace changes
// that document's subtree or removal retires it; a Replace that leaves the
// subtree identical retains the view (see retainedDocumentsLocked).
// Callers must not modify Nodes or their nested slices. Dirty entries
// remain in the view: navigation validates the path it actually uses with
// ValidateDocumentRange rather than recapturing unrelated page updates.
func (tree *AccessibleTree) NavigationDocument(ctx context.Context, reference ObjectReference) (DocumentSnapshot, error) {
	tree.mu.Lock()
	defer tree.mu.Unlock()
	return tree.navigationDocumentLocked(ctx, reference)
}

func (tree *AccessibleTree) navigationDocumentLocked(ctx context.Context, reference ObjectReference) (DocumentSnapshot, error) {
	if err := ctx.Err(); err != nil {
		return DocumentSnapshot{}, err
	}
	owner, err := tree.documentContextLocked(reference)
	if err != nil {
		return DocumentSnapshot{}, err
	}
	if data := tree.documents[owner.TopLevel.ID()]; data != nil {
		return DocumentSnapshot{Context: owner, Nodes: data.nodes, Complete: data.complete, data: data}, nil
	}
	capacity := 128
	if owner.TopLevel.ID() == tree.root {
		capacity = len(tree.nodes)
	}
	result := DocumentSnapshot{Context: owner, Nodes: make([]DocumentNode, 0, capacity), Complete: true}
	clean := true
	trimmed := false
	type pendingNode struct {
		id     ObjectID
		hidden bool
	}
	pending := []pendingNode{{id: owner.TopLevel.ID()}}
	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return DocumentSnapshot{}, err
		}
		last := len(pending) - 1
		next := pending[last]
		pending = pending[:last]
		entry, present := tree.nodes[next.id]
		if !present {
			return DocumentSnapshot{}, ErrIncompleteTree
		}
		// A snapshot built from entirely clean entries is validated at
		// this revision by construction; any later write or invalidation
		// advances tree.revision and revokes that, exactly as DocumentView
		// records after its full validation pass. A trimmed child list
		// keeps clean false so ValidateDocumentCaretRange never skips its
		// lost-children crossing guard via the revision fast path.
		if entry.snapshotInvalid || entry.childrenInvalid || entry.textInvalid || entry.geometryInvalid || entry.childrenTrimmed {
			clean = false
		}
		if entry.childrenTrimmed {
			trimmed = true
		}
		if entry.childrenUnavailable {
			result.Complete = false
		}
		hidden := next.hidden || entry.geometry.VisibilityKnown && !entry.geometry.Visible
		parentEditable := false
		if entry.hasParent {
			parentEditable = tree.nodes[entry.parent].snapshot.Editable
		}
		result.Nodes = append(result.Nodes, DocumentNode{
			Parent:         entry.parent,
			Reference:      newObjectReference(next.id, entry),
			Snapshot:       entry.snapshot,
			Geometry:       entry.geometry,
			Text:           entry.text,
			Hidden:         hidden,
			ParentEditable: parentEditable,
			Children:       entry.children,
		})
		for i := len(entry.children) - 1; i >= 0; i-- {
			pending = append(pending, pendingNode{entry.children[i], hidden})
		}
	}
	result.data = newDocumentData(result.Nodes)
	result.data.complete = result.Complete
	result.data.page = tree.page
	result.data.trimmed = trimmed
	if clean {
		result.data.validated, result.data.validRevision = true, tree.revision
	}
	populateDocumentRows(&result)
	if tree.documents == nil {
		tree.documents = make(map[ObjectID]*documentData)
	}
	tree.documents[owner.TopLevel.ID()] = result.data
	return result, nil
}
