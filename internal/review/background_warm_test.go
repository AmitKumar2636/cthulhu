// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package review

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"git.stormux.org/storm/cthulhu/internal/atspi"
)

type countingDocumentCapturer struct {
	tree     *atspi.AccessibleTree
	captures atomic.Int32
	fail     atomic.Bool
}

func (capturer *countingDocumentCapturer) CaptureDocument(ctx context.Context, _ atspi.ObjectID) (*atspi.AccessibleTree, error) {
	capturer.captures.Add(1)
	if capturer.fail.Load() {
		return nil, errors.New("capture unavailable")
	}
	return capturer.tree, ctx.Err()
}

func (capturer *countingDocumentCapturer) CaptureDesktop(ctx context.Context) (*atspi.AccessibleTree, error) {
	return capturer.tree, ctx.Err()
}

func (capturer *countingDocumentCapturer) CaptureReviewWindow(ctx context.Context, _ atspi.ObjectID) (*atspi.AccessibleTree, error) {
	return capturer.tree, ctx.Err()
}

func (capturer *countingDocumentCapturer) CaptureDocumentText(ctx context.Context, _ atspi.ObjectID) (*atspi.AccessibleTree, error) {
	return capturer.tree, ctx.Err()
}

type countingCounterCapturer struct {
	*countingDocumentCapturer
	invalidations atomic.Uint64
}

func (capturer *countingCounterCapturer) TreeInvalidations() uint64 {
	return capturer.invalidations.Load()
}

func startBackgroundWarmWorker(t *testing.T, capturer TreeCapturer) (*Worker, context.CancelFunc) {
	t.Helper()
	worker, err := NewWorker(capturer, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	worker.backgroundRefreshInterval = 5 * time.Millisecond
	worker.backgroundWarmCooldown = 20 * time.Millisecond
	worker.backgroundWarmBudget = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	if err := worker.Start(ctx); err != nil {
		cancel()
		t.Fatal(err)
	}
	return worker, func() {
		cancel()
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer stopCancel()
		_ = worker.Stop(stopCtx)
	}
}

func waitForDocumentCaptures(t *testing.T, captures *atomic.Int32, want int32) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if captures.Load() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("document captures = %d, want at least %d", captures.Load(), want)
}

func backgroundWarmTree(t *testing.T) *atspi.AccessibleTree {
	t.Helper()
	nodes := webNodes()
	nodes[4].Geometry = atspi.Geometry{VisibilityKnown: true}
	nodes[5].Geometry = atspi.Geometry{VisibilityKnown: true, Visible: true}
	tree, err := atspi.NewAccessibleTree(webID("/root"), nodes)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func TestBackgroundWarmRefreshesAfterInvalidations(t *testing.T) {
	capturer := &countingCounterCapturer{countingDocumentCapturer: &countingDocumentCapturer{tree: backgroundWarmTree(t)}}
	worker, stop := startBackgroundWarmWorker(t, capturer)
	defer stop()

	worker.SyncFocus(webID("/first"))
	worker.WarmDocument()
	waitForDocumentCaptures(t, &capturer.captures, 1)

	// No invalidations since the warm: the ticker must not recapture.
	time.Sleep(80 * time.Millisecond)
	if got := capturer.captures.Load(); got != 1 {
		t.Fatalf("recaptured without invalidations: %d captures", got)
	}

	capturer.invalidations.Add(1)
	waitForDocumentCaptures(t, &capturer.captures, 2)

	time.Sleep(80 * time.Millisecond)
	if got := capturer.captures.Load(); got != 2 {
		t.Fatalf("recaptured again without new invalidations: %d captures", got)
	}
}

func TestBackgroundWarmSkipsWithoutInvalidationCounter(t *testing.T) {
	capturer := &countingDocumentCapturer{tree: backgroundWarmTree(t)}
	worker, stop := startBackgroundWarmWorker(t, capturer)
	defer stop()

	worker.SyncFocus(webID("/first"))
	worker.WarmDocument()
	waitForDocumentCaptures(t, &capturer.captures, 1)

	time.Sleep(100 * time.Millisecond)
	if got := capturer.captures.Load(); got != 1 {
		t.Fatalf("capturer without invalidation counter triggered refreshes: %d captures", got)
	}
}

func TestBackgroundWarmSkipsAfterFocusLeavesDocument(t *testing.T) {
	capturer := &countingCounterCapturer{countingDocumentCapturer: &countingDocumentCapturer{tree: backgroundWarmTree(t)}}
	worker, stop := startBackgroundWarmWorker(t, capturer)
	defer stop()

	worker.SyncFocus(webID("/first"))
	worker.WarmDocument()
	waitForDocumentCaptures(t, &capturer.captures, 1)

	worker.SyncFocus(webID("/chrome"))
	capturer.invalidations.Add(1)
	time.Sleep(100 * time.Millisecond)
	if got := capturer.captures.Load(); got != 1 {
		t.Fatalf("background warm ran for non-document focus: %d captures", got)
	}
}

func TestBackgroundWarmBacksOffAfterFailure(t *testing.T) {
	capturer := &countingCounterCapturer{countingDocumentCapturer: &countingDocumentCapturer{tree: backgroundWarmTree(t)}}
	worker, stop := startBackgroundWarmWorker(t, capturer)
	defer stop()

	worker.SyncFocus(webID("/first"))
	worker.WarmDocument()
	waitForDocumentCaptures(t, &capturer.captures, 1)

	capturer.fail.Store(true)
	capturer.invalidations.Add(1)
	waitForDocumentCaptures(t, &capturer.captures, 2)

	// The failed warm suppresses further attempts well past the cooldown.
	capturer.invalidations.Add(1)
	time.Sleep(100 * time.Millisecond)
	if got := capturer.captures.Load(); got != 2 {
		t.Fatalf("background warm retried during failure backoff: %d captures", got)
	}
}
