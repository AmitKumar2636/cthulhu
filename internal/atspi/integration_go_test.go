// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

type fakeIntegrationNode struct {
	role     uint32
	roleName string
	name     string
	text     string
	states   []uint32
	children []ObjectID
	ifaces   []string
	err      error
}

func TestGoPipelineEndToEnd(t *testing.T) {
	const bus = ":1.99"
	docID := NewObjectID(bus, "/org/a11y/atspi/accessible/doc")
	keepID := NewObjectID(bus, "/org/a11y/atspi/accessible/keep")
	dropID := NewObjectID(bus, "/org/a11y/atspi/accessible/drop")
	replID := NewObjectID(bus, "/org/a11y/atspi/accessible/repl")

	const leafText = "Unnamed paragraph body"
	wantDigest := sha256.Sum256([]byte(leafText))

	var (
		mu      sync.Mutex
		nodes   = make(map[string]fakeIntegrationNode)
		fetches = make(map[string]int)
	)
	baseStates := encodeTestStateWords(ATSPIStateVisible, ATSPIStateShowing, ATSPIStateSensitive)
	nodes[docID.Path] = fakeIntegrationNode{
		role:     ATSPIRoleDocumentWeb,
		roleName: "document web",
		name:     "Example Page",
		states:   baseStates,
		children: []ObjectID{keepID, dropID},
		ifaces:   []string{ATSPIAccessibleIface, ATSPIDocumentIface},
	}
	nodes[keepID.Path] = fakeIntegrationNode{
		role:     ATSPIRoleParagraph,
		roleName: "paragraph",
		text:     leafText,
		states:   baseStates,
		ifaces:   []string{ATSPIAccessibleIface, ATSPITextIface},
	}
	nodes[dropID.Path] = fakeIntegrationNode{
		role:     ATSPIRoleParagraph,
		roleName: "paragraph",
		text:     "Old child",
		states:   baseStates,
		ifaces:   []string{ATSPIAccessibleIface, ATSPITextIface},
	}

	caller := &snapshotFakeCaller{
		handle: func(ctx context.Context, call DBusCall) ([]any, error) {
			path := string(call.Path)
			mu.Lock()
			node, ok := nodes[path]
			if call.Method == ATSPIAccessibleGetRole {
				fetches[path]++
			}
			mu.Unlock()
			if !ok {
				return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}
			}
			if node.err != nil {
				return nil, node.err
			}
			switch call.Method {
			case dbusPropertiesGetMethod:
				iface, _ := call.Args[0].(string)
				prop, _ := call.Args[1].(string)
				if iface == ATSPITextIface && prop == atspiTextCharacterCount {
					return []any{dbus.MakeVariant(int32(utf8.RuneCountInString(node.text)))}, nil
				}
				if iface == ATSPIAccessibleIface {
					switch prop {
					case "Name":
						return []any{dbus.MakeVariant(node.name)}, nil
					case "Description":
						return []any{dbus.MakeVariant("")}, nil
					case "ChildCount":
						return []any{dbus.MakeVariant(int32(len(node.children)))}, nil
					case "Parent":
						return []any{dbus.MakeVariant([]any{bus, dbus.ObjectPath(ATSPIRootPath)})}, nil
					}
				}
			case ATSPIAccessibleGetRole:
				return []any{node.role}, nil
			case ATSPIAccessibleGetRoleName:
				return []any{node.roleName}, nil
			case ATSPIAccessibleGetState:
				return []any{append([]uint32(nil), node.states...)}, nil
			case ATSPIAccessibleGetAttributes:
				return []any{map[string]string{}}, nil
			case ATSPIAccessibleGetInterfaces:
				return []any{append([]string(nil), node.ifaces...)}, nil
			case ATSPIAccessibleGetChildren:
				out := make([]any, 0, len(node.children))
				for _, child := range node.children {
					out = append(out, []any{child.BusName, dbus.ObjectPath(child.Path)})
				}
				return []any{out}, nil
			case ATSPITextGetCharacterCount, ATSPITextGetCaretOffset:
				t.Fatalf("legacy method %s must not be called; use Properties.Get", call.Method)
			case ATSPITextGetText:
				return []any{node.text}, nil
			}
			return nil, dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}
		},
	}

	fetcher, _ := newSnapshotTestFetcher(t, caller)
	adapter := NewGoSnapshotNodeFetcher(fetcher)
	capturer := NewGoTreeCapturer(adapter)
	ctx := context.Background()

	// 1. Initial capture through GoSnapshotFetcher -> GoSnapshotNodeFetcher -> GoTreeCapturer -> AccessibleTree.
	first, err := capturer.Capture(ctx, GoCaptureOptions{Root: docID, Document: true}, nil)
	if err != nil {
		t.Fatalf("initial capture failed: %v", err)
	}
	tree, err := NewAccessibleTree(first.Root, first.Nodes)
	if err != nil {
		t.Fatalf("NewAccessibleTree failed: %v", err)
	}
	page := NewGoDocumentPage(NewObjectID(bus, "/tab/1"), "https://example.test/page")
	tree.SetDocumentPage(page)
	if got := tree.DocumentPage(); got != page {
		t.Fatalf("DocumentPage = %+v, want %+v", got, page)
	}

	keepRef, err := tree.Reference(keepID)
	if err != nil {
		t.Fatalf("Reference(keep) failed: %v", err)
	}
	keepSnap, err := tree.Resolve(keepRef)
	if err != nil {
		t.Fatalf("Resolve(keep) failed: %v", err)
	}
	if keepSnap.DocumentTextDigest != wantDigest {
		t.Fatalf("DocumentTextDigest = %x, want %x", keepSnap.DocumentTextDigest, wantDigest)
	}

	// 2. ApplyMirrorEvent removes dropID, marking docID trimmed.
	tree.ApplyMirrorEvent(bus, MirrorEvent{
		Kind:      EventChildrenRemove,
		Path:      docID.Path,
		ChildPath: dropID.Path,
		Index:     1,
	})
	docRef, err := tree.Reference(docID)
	if err != nil {
		t.Fatalf("Reference(doc) failed: %v", err)
	}
	if tree.ChildrenSettled(docRef) {
		t.Fatal("expected docRef to be unsettled after child removal")
	}
	cached := CachedNodesFromTree(tree)
	if !cached[docID].ChildrenTrimmed {
		t.Fatal("expected CachedNodesFromTree to report docID ChildrenTrimmed=true")
	}

	// Provider now exposes replID instead of dropID.
	mu.Lock()
	docNode := nodes[docID.Path]
	docNode.children = []ObjectID{keepID, replID}
	nodes[docID.Path] = docNode
	nodes[replID.Path] = fakeIntegrationNode{
		role:     ATSPIRoleParagraph,
		roleName: "paragraph",
		text:     "Replacement child",
		states:   baseStates,
		ifaces:   []string{ATSPIAccessibleIface, ATSPITextIface},
	}
	delete(nodes, dropID.Path)
	clear(fetches)
	mu.Unlock()

	// 3. Recapture with CachedNodesFromTree + IsChildrenSettledChecker re-enumerates docID and fetches replID,
	// while reusing the clean settled keepID node.
	second, err := capturer.Capture(ctx, GoCaptureOptions{
		Root:              docID,
		Document:          true,
		IsChildrenSettled: IsChildrenSettledChecker(tree),
	}, cached)
	if err != nil {
		t.Fatalf("incremental capture failed: %v", err)
	}
	if err := tree.Replace(second.Root, second.Nodes); err != nil {
		t.Fatalf("tree.Replace failed: %v", err)
	}
	mu.Lock()
	docFetches := fetches[docID.Path]
	keepFetches := fetches[keepID.Path]
	replFetches := fetches[replID.Path]
	mu.Unlock()
	if docFetches != 1 {
		t.Fatalf("trimmed parent doc fetched %d times, want 1", docFetches)
	}
	if replFetches != 1 {
		t.Fatalf("replacement child fetched %d times, want 1", replFetches)
	}
	if keepFetches != 0 {
		t.Fatalf("clean settled sibling keep fetched %d times, want 0", keepFetches)
	}
	if _, err := tree.Reference(replID); err != nil {
		t.Fatalf("expected replacement child in installed tree: %v", err)
	}
	if _, err := tree.Reference(dropID); !errors.Is(err, ErrObjectNotFound) {
		t.Fatalf("expected removed child absent from installed tree, got %v", err)
	}

	// 4. Retired document root wraps ErrDocumentRetired (and ErrStaleObject).
	t.Run("retired missing root", func(t *testing.T) {
		mu.Lock()
		nodes[docID.Path] = fakeIntegrationNode{
			err: dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"},
		}
		mu.Unlock()
		_, err := capturer.Capture(ctx, GoCaptureOptions{Root: docID, Document: true}, nil)
		if !errors.Is(err, ErrDocumentRetired) || !errors.Is(err, ErrStaleObject) {
			t.Fatalf("missing document root err = %v, want ErrDocumentRetired wrapping ErrStaleObject", err)
		}
	})

	t.Run("retired defunct root", func(t *testing.T) {
		mu.Lock()
		nodes[docID.Path] = fakeIntegrationNode{
			role:     ATSPIRoleDocumentWeb,
			roleName: "document web",
			states:   encodeTestStateWords(ATSPIStateDefunct),
			ifaces:   []string{ATSPIAccessibleIface, ATSPIDocumentIface},
		}
		mu.Unlock()
		_, err := capturer.Capture(ctx, GoCaptureOptions{Root: docID, Document: true}, nil)
		if !errors.Is(err, ErrDocumentRetired) || !errors.Is(err, ErrStaleObject) {
			t.Fatalf("defunct document root err = %v, want ErrDocumentRetired wrapping ErrStaleObject", err)
		}
	})
}
