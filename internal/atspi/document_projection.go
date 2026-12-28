// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// A DocumentProjection is a flat, read-oriented index over one immutable
// document snapshot: the text-bearing nodes in tree order, joined by single
// newline separators, with rune offsets back to the node each field came
// from. It follows the shape of Linda/NVDA's virtual buffer (a flat text
// with control fields) without replacing the snapshot as the source of
// truth: fields only ever point at snapshot nodes, and activation, native
// caret placement, and Braille routing must still resolve and validate
// through the live tree. The projection may describe a snapshot that a
// later recapture supersedes; consumers that act on a field revalidate
// its reference exactly as they do for snapshot nodes today.
//
// Field text is Snapshot.Text, the speech-normalized text. Password text
// never contributes, mirroring snapshot capture (and as defense in depth
// if a provider ever supplies it). Hidden nodes contribute no field.
type DocumentProjection struct {
	text   string
	fields []DocumentProjectionField
	byNode map[int]int
}

// DocumentProjectionField is one text-bearing snapshot node in a
// DocumentProjection. Start and End are rune offsets into the projection
// text; the newline separator after a field belongs to no field, so
// End == next field's Start-1.
type DocumentProjectionField struct {
	NodeIndex int
	Reference ObjectReference
	Role      string
	Start     int
	End       int
}

// Projection returns the flat projection for this snapshot. Snapshots that
// share immutable document data share one projection, built once; copied
// snapshots without shared data build an ephemeral equivalent.
func (document DocumentSnapshot) Projection() *DocumentProjection {
	if document.data != nil {
		document.data.projectionOnce.Do(func() {
			document.data.projection = buildDocumentProjection(document.data.nodes)
		})
		return document.data.projection
	}
	return buildDocumentProjection(document.Nodes)
}

func buildDocumentProjection(nodes []DocumentNode) *DocumentProjection {
	projection := &DocumentProjection{byNode: make(map[int]int)}
	var text strings.Builder
	runes := 0
	for index, node := range nodes {
		if node.Hidden {
			continue
		}
		fieldText := projectionFieldText(node.Snapshot)
		if fieldText == "" {
			continue
		}
		if len(projection.fields) > 0 {
			text.WriteByte('\n')
			runes++
		}
		count := utf8.RuneCountInString(fieldText)
		text.WriteString(fieldText)
		projection.byNode[index] = len(projection.fields)
		projection.fields = append(projection.fields, DocumentProjectionField{
			NodeIndex: index,
			Reference: node.Reference,
			Role:      node.Snapshot.Role,
			Start:     runes,
			End:       runes + count,
		})
		runes += count
	}
	projection.text = text.String()
	return projection
}

func projectionFieldText(snapshot Snapshot) string {
	if snapshot.Role == "password text" {
		return ""
	}
	return snapshot.Text
}

// Text returns the complete projected text, fields joined by newlines.
func (projection *DocumentProjection) Text() string {
	if projection == nil {
		return ""
	}
	return projection.text
}

// RuneCount returns the projection text length in runes.
func (projection *DocumentProjection) RuneCount() int {
	if projection == nil {
		return 0
	}
	if len(projection.fields) == 0 {
		return 0
	}
	return projection.fields[len(projection.fields)-1].End
}

// Fields returns the projection fields in tree order. The slice is shared
// and must not be modified.
func (projection *DocumentProjection) Fields() []DocumentProjectionField {
	if projection == nil {
		return nil
	}
	return projection.fields
}

// FieldForNode returns the field contributed by the snapshot node at
// nodeIndex, if that node bears projected text.
func (projection *DocumentProjection) FieldForNode(nodeIndex int) (DocumentProjectionField, bool) {
	if projection == nil {
		return DocumentProjectionField{}, false
	}
	fieldIndex, ok := projection.byNode[nodeIndex]
	if !ok {
		return DocumentProjectionField{}, false
	}
	return projection.fields[fieldIndex], true
}

// OffsetForNode returns the rune offset where the field for the snapshot
// node at nodeIndex starts.
func (projection *DocumentProjection) OffsetForNode(nodeIndex int) (int, bool) {
	field, ok := projection.FieldForNode(nodeIndex)
	return field.Start, ok
}

// FieldAtOffset returns the field containing the rune offset, plus the
// offset within that field's text. A separator offset attributes to the
// preceding field at its end; the offset at the very end of the text
// attributes to the last field likewise. Out-of-range offsets report
// false.
func (projection *DocumentProjection) FieldAtOffset(offset int) (DocumentProjectionField, int, bool) {
	if projection == nil || len(projection.fields) == 0 || offset < 0 || offset > projection.RuneCount() {
		return DocumentProjectionField{}, 0, false
	}
	// First field whose End >= offset: a separator after field i sits at
	// End(i), which is < Start(i+1), and still resolves to field i.
	index := sort.Search(len(projection.fields), func(i int) bool {
		return projection.fields[i].End >= offset
	})
	if index >= len(projection.fields) {
		index = len(projection.fields) - 1
	}
	field := projection.fields[index]
	within := offset - field.Start
	if within > field.End-field.Start {
		within = field.End - field.Start
	}
	return field, within, true
}
