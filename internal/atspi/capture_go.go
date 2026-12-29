// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	defaultGoPrefetchWorkers = 16
	maxGoPrefetchWorkers     = 32
)

// ErrProviderGenerationChanged indicates that an AT-SPI provider's ownership
// generation changed while a tree capture was in progress, invalidating the
// in-flight walk.
var ErrProviderGenerationChanged = errors.New("AT-SPI provider generation changed during capture")

type goCaptureClipKey struct{}

type goCaptureClip struct {
	rect    Rectangle
	clipped bool
}

func withGoCaptureClip(ctx context.Context, rect Rectangle, clipped bool) context.Context {
	if !clipped {
		return ctx
	}
	return context.WithValue(ctx, goCaptureClipKey{}, goCaptureClip{rect: rect, clipped: true})
}

func goCaptureClipFrom(ctx context.Context) (Rectangle, bool) {
	if ctx == nil {
		return Rectangle{}, false
	}
	clip, ok := ctx.Value(goCaptureClipKey{}).(goCaptureClip)
	return clip.rect, ok && clip.clipped
}

func effectiveGoNodeClip(parentClip Rectangle, parentClipped bool, geom Geometry, role string) (Rectangle, bool) {
	clip, clipped := parentClip, parentClipped
	if geom.BoundsKnown {
		if clipped {
			clip, _ = clip.Intersection(geom.Bounds)
		} else {
			clip = geom.Bounds
			clipped = true
		}
	} else if geom.VisibilityKnown && (!geom.Visible || !geom.Showing) && role != "application" && role != "desktop frame" {
		clip, clipped = Rectangle{}, true
	}
	return clip, clipped
}

// GoNodeData holds the pure-Go metadata for a single accessible node returned
// by a GoNodeFetcher.
type GoNodeData struct {
	ID                  ObjectID
	Generation          uint64
	Snapshot            Snapshot
	Children            []ObjectID
	ChildrenUnavailable bool
	Geometry            Geometry
	Text                VisibleText
}

// GoNodeFetcher reads accessible node state from a pure-Go provider backend.
type GoNodeFetcher interface {
	FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error)
	ProviderGeneration(busName string) uint64
}

// GoCachedNode carries a previously captured node and its per-field
// invalidation flags for incremental recapture.
type GoCachedNode struct {
	Node                GoNodeData
	SnapshotInvalid     bool
	TextInvalid         bool
	GeometryInvalid     bool
	ChildrenInvalid     bool
	ChildrenUnavailable bool
	ChildrenTrimmed     bool
}

// GoCaptureOptions configures one bounded iterative DFS tree capture.
type GoCaptureOptions struct {
	Root              ObjectID
	ReviewBusName     string
	Document          bool
	DocumentText      bool
	MaxNodes          int
	PrefetchWorkers   int
	PrepareCache      func(ctx context.Context, root ObjectID) error
	IsChildrenSettled func(ObjectID) bool
	RecordStage       func(stage string, id ObjectID, duration time.Duration)
}

// GoCaptureResult is the owned output of one GoTreeCapturer.Capture call.
type GoCaptureResult struct {
	Root         ObjectID
	Nodes        []TreeNode
	Cached       map[ObjectID]GoCachedNode
	Generation   uint64
	Partial      bool
	Retried      bool
	StaleParents []ObjectID
}

// GoTreeCapturer builds validated, cycle-free AccessibleTree node slices via
// bounded iterative DFS with optional bounded frontier-pipelined prefetching,
// incremental cache reuse, a single stale-parent retry, and honest
// partial-prefix reporting for semantic document captures.
type GoTreeCapturer struct {
	Fetcher         GoNodeFetcher
	PrefetchWorkers int
}

// NewGoTreeCapturer constructs a GoTreeCapturer backed by fetcher.
func NewGoTreeCapturer(fetcher GoNodeFetcher) *GoTreeCapturer {
	return &GoTreeCapturer{Fetcher: fetcher}
}

// GoSnapshotNodeFetcher adapts a *GoSnapshotFetcher to GoNodeFetcher for
// GoTreeCapturer.
type GoSnapshotNodeFetcher struct {
	Fetcher    *GoSnapshotFetcher
	TextClient *GoTextClient
}

// NewGoSnapshotNodeFetcher wraps fetcher as a GoNodeFetcher.
func NewGoSnapshotNodeFetcher(fetcher *GoSnapshotFetcher) *GoSnapshotNodeFetcher {
	return &GoSnapshotNodeFetcher{Fetcher: fetcher}
}

func (a *GoSnapshotNodeFetcher) textClient() *GoTextClient {
	if a.TextClient != nil {
		return a.TextClient
	}
	client := NewGoTextClient(a.Fetcher.Registry)
	if a.Fetcher.CallTimeout > 0 {
		client.CallTimeout = a.Fetcher.CallTimeout
	}
	return client
}

// ProviderGeneration returns the current ownership generation for busName.
// If the provider has not yet been registered, EnsureProvider initializes it
// at generation 1 without issuing D-Bus traffic so Capture records a stable
// baseline before its first BatchProvider call.
func (a *GoSnapshotNodeFetcher) ProviderGeneration(busName string) uint64 {
	if a == nil || a.Fetcher == nil || a.Fetcher.Registry == nil || busName == "" {
		return 0
	}
	if gen, ok := a.Fetcher.Registry.Generation(busName); ok {
		return gen
	}
	info, err := a.Fetcher.Registry.EnsureProvider(busName)
	if err != nil {
		return 0
	}
	return info.Generation
}

// FetchNode delegates to the underlying GoSnapshotFetcher and projects the
// result into GoNodeData, including Snapshot.DocumentTextDigest and Geometry.
func (a *GoSnapshotNodeFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoCaptureOptions) (GoNodeData, error) {
	if a == nil || a.Fetcher == nil {
		return GoNodeData{}, errors.New("AT-SPI Go snapshot fetcher is nil")
	}
	reviewOnly := !opts.Document && opts.ReviewBusName != ""
	wantText := !opts.Document || opts.DocumentText
	snapOpts := GoSnapshotOptions{
		IncludeBounds:           wantText,
		IncludeDocumentMetadata: opts.Document,
		IncludeText:             wantText,
	}
	res, err := a.Fetcher.FetchNode(ctx, id, snapOpts)
	snap := res.Snapshot
	snap.DocumentTextDigest = res.DocumentTextDigest
	data := GoNodeData{
		ID:                  res.ID,
		Generation:          res.Generation,
		Snapshot:            snap,
		Children:            append([]ObjectID(nil), res.Children...),
		ChildrenUnavailable: res.ChildrenUnavailable,
	}
	if snap.StatesKnown {
		geom := Geometry{
			VisibilityKnown: true,
			Visible:         snap.Visible,
			Showing:         snap.Showing,
		}
		if res.BoundsValid && snap.Visible && snap.Showing && res.Bounds.Valid() {
			geom.Bounds = res.Bounds
			geom.BoundsKnown = true
		}
		data.Geometry = geom
	}
	if err != nil {
		if errors.Is(err, ErrSnapshotGenerationMismatch) {
			return data, fmt.Errorf("%w: %w", ErrProviderGenerationChanged, err)
		}
		return data, err
	}
	if snapOpts.IncludeText && !snap.Defunct && snap.Role != "password text" && snap.CharacterCount > 0 &&
		data.Geometry.BoundsKnown && data.Geometry.Bounds.Valid() &&
		(!reviewOnly || (data.Geometry.VisibilityKnown && data.Geometry.Visible && data.Geometry.Showing)) {
		parentClip, parentClipped := goCaptureClipFrom(ctx)
		clip, _ := effectiveGoNodeClip(parentClip, parentClipped, data.Geometry, snap.Role)
		if clip.Valid() {
			data.Text = a.captureNodeVisibleText(ctx, id, snap, clip)
			if ctx.Err() != nil {
				return data, ctx.Err()
			}
		}
	}
	return data, nil
}

func (a *GoSnapshotNodeFetcher) captureNodeVisibleText(ctx context.Context, id ObjectID, snap Snapshot, clip Rectangle) VisibleText {
	if err := ctx.Err(); err != nil {
		return VisibleText{}
	}
	client := a.textClient()
	source := goReviewText{
		client:      client,
		id:          id,
		terminal:    snap.Role == "terminal",
		knownCount:  snap.CharacterCount,
		boundsCache: make(map[[2]int]Rectangle),
	}
	result, err := captureVisibleText(ctx, source, clip)
	if err != nil {
		if ctx.Err() != nil {
			return VisibleText{}
		}
		return VisibleText{Limited: true, Issue: TextProviderFailure}
	}
	if result.Known && ctx.Err() == nil {
		if offset, caretErr := client.GetCaretOffset(ctx, id); caretErr == nil && offset >= 0 {
			result.CaretKnown = true
			result.CaretOffset = offset
		}
	}
	return result
}

type goReviewText struct {
	client      *GoTextClient
	id          ObjectID
	terminal    bool
	knownCount  int
	boundsCache map[[2]int]Rectangle
}

func (source goReviewText) count(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	count := source.knownCount
	if source.terminal && count > 0 {
		return terminalCharacterCount(ctx, count, source.characterExists)
	}
	return count, ctx.Err()
}

func (source goReviewText) characterExists(ctx context.Context, offset int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	value, err := source.client.GetText(ctx, source.id, offset, offset+1)
	if err != nil {
		return false, err
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) > 1 {
		return false, errors.New("invalid terminal review character")
	}
	return len(value) != 0, ctx.Err()
}

func (source goReviewText) line(ctx context.Context, offset int) (TextRange, error) {
	if err := ctx.Err(); err != nil {
		return TextRange{}, err
	}
	rng, err := source.client.GetStringAtOffset(ctx, source.id, offset, ATSPITextGranularityLine)
	if err != nil {
		return TextRange{}, err
	}
	if rng.End-rng.Start > maxReviewLineCharacters {
		return TextRange{}, errReviewLineTooLong
	}
	return TextRange{Start: int(rng.Start), End: int(rng.End), Text: rng.Text}, ctx.Err()
}

func (source goReviewText) viewport(ctx context.Context, start, end int, clip Rectangle) ([]TextRange, error) {
	return pointReviewViewport(ctx, source, start, end, clip)
}

func (source goReviewText) offsetAtPoint(ctx context.Context, x, y int32) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	values, err := source.client.call(ctx, source.id, ATSPITextGetOffsetAtPoint, x, y, ATSPICoordScreen)
	if err != nil {
		return 0, err
	}
	offset, err := goTextDecodeInt32Reply(values, "offset at point")
	if err != nil {
		return 0, err
	}
	return int(offset), ctx.Err()
}

func (source goReviewText) textSpan(ctx context.Context, start, end int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if end <= start || end-start > maxReviewBoundsCharacters {
		return "", errors.New("invalid review span request")
	}
	value, err := source.client.GetText(ctx, source.id, start, end)
	if err != nil {
		return "", err
	}
	if !utf8.ValidString(value) || utf8.RuneCountInString(value) != end-start {
		return "", errors.New("invalid review span offsets or content")
	}
	return value, ctx.Err()
}

func (source goReviewText) bounds(ctx context.Context, start, end int) (Rectangle, error) {
	rect, err := boundedReviewBounds(ctx, start, end, source.rangeBounds)
	if err != nil {
		return Rectangle{}, err
	}
	return rect, ctx.Err()
}

func (source goReviewText) rangeBounds(ctx context.Context, start, end int) (Rectangle, error) {
	if err := ctx.Err(); err != nil {
		return Rectangle{}, err
	}
	key := [2]int{start, end}
	if bounds, known := source.boundsCache[key]; known {
		return bounds, nil
	}
	rect, err := source.client.GetRangeExtents(ctx, source.id, start, end, ATSPICoordScreen)
	if err != nil {
		return Rectangle{}, err
	}
	out := rect.Rectangle()
	if err := ctx.Err(); err != nil {
		return Rectangle{}, err
	}
	if source.boundsCache != nil {
		source.boundsCache[key] = out
	}
	return out, nil
}

// CachedNodesFromTree copies tree entries and their invalidation/trimmed flags
// into a GoCachedNode map for incremental GoTreeCapturer.Capture.
func CachedNodesFromTree(tree *AccessibleTree) map[ObjectID]GoCachedNode {
	if tree == nil {
		return nil
	}
	tree.mu.RLock()
	defer tree.mu.RUnlock()
	if len(tree.nodes) == 0 {
		return nil
	}
	out := make(map[ObjectID]GoCachedNode, len(tree.nodes))
	for id, entry := range tree.nodes {
		text := entry.text
		text.Ranges = append([]TextRange(nil), entry.text.Ranges...)
		out[id] = GoCachedNode{
			Node: GoNodeData{
				ID:                  id,
				Snapshot:            entry.snapshot,
				Children:            append([]ObjectID(nil), entry.children...),
				ChildrenUnavailable: entry.childrenUnavailable,
				Geometry:            entry.geometry,
				Text:                text,
			},
			SnapshotInvalid:     entry.snapshotInvalid,
			TextInvalid:         entry.textInvalid,
			GeometryInvalid:     entry.geometryInvalid,
			ChildrenInvalid:     entry.childrenInvalid,
			ChildrenUnavailable: entry.childrenUnavailable,
			ChildrenTrimmed:     entry.childrenTrimmed,
		}
	}
	return out
}

// IsChildrenSettledChecker returns a GoCaptureOptions.IsChildrenSettled
// predicate backed by tree.ChildrenSettled.
func IsChildrenSettledChecker(tree *AccessibleTree) func(ObjectID) bool {
	if tree == nil {
		return nil
	}
	return func(id ObjectID) bool {
		ref, err := tree.Reference(id)
		if err != nil {
			return false
		}
		return tree.ChildrenSettled(ref)
	}
}

func admitChild(scheduled map[ObjectID]struct{}, childID ObjectID) bool {
	if _, duplicate := scheduled[childID]; duplicate {
		return false
	}
	scheduled[childID] = struct{}{}
	return true
}

func (c *GoTreeCapturer) recordStage(opts GoCaptureOptions, stage string, id ObjectID, started time.Time) {
	if opts.RecordStage != nil {
		opts.RecordStage(stage, id, time.Since(started))
	}
}

// Capture walks the tree rooted at opts.Root using bounded iterative DFS.
// PrepareCache (when provided) runs before any node is visited and honors ctx
// cancellation. When previous is non-nil and a reused parent child list names
// a missing or defunct child, that parent is invalidated and retried once.
func (c *GoTreeCapturer) Capture(ctx context.Context, opts GoCaptureOptions, previous map[ObjectID]GoCachedNode) (GoCaptureResult, error) {
	if c == nil || c.Fetcher == nil {
		return GoCaptureResult{}, errors.New("AT-SPI Go node fetcher is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !opts.Root.Valid() {
		return GoCaptureResult{}, fmt.Errorf("%w: root identity is invalid", ErrInvalidTree)
	}
	if opts.MaxNodes <= 0 {
		opts.MaxNodes = maxTreeNodes
	}
	if err := ctx.Err(); err != nil {
		return GoCaptureResult{}, err
	}

	if opts.PrepareCache != nil {
		started := time.Now()
		err := opts.PrepareCache(ctx, opts.Root)
		c.recordStage(opts, "cache-preparation", opts.Root, started)
		if err != nil {
			return GoCaptureResult{}, err
		}
		if err := ctx.Err(); err != nil {
			return GoCaptureResult{}, err
		}
	}

	initialGens := map[string]uint64{
		opts.Root.BusName: c.Fetcher.ProviderGeneration(opts.Root.BusName),
	}

	var staleParents map[ObjectID]struct{}
	if len(previous) > 0 {
		staleParents = make(map[ObjectID]struct{})
	}
	first, err := c.walk(ctx, opts, previous, staleParents, initialGens)
	if err != nil {
		return GoCaptureResult{}, err
	}
	if first.Partial || len(staleParents) == 0 {
		return first, nil
	}

	// Validate the first pass before constructing the retry cache; match
	// origin/testing by returning the first pass if validation fails.
	if _, validateErr := validateTree(opts.Root, first.Nodes); validateErr != nil {
		return first, nil
	}

	retryCache := make(map[ObjectID]GoCachedNode, len(first.Cached))
	for id, entry := range first.Cached {
		retryCache[id] = entry
	}
	retriedParents := make([]ObjectID, 0, len(staleParents))
	for id := range staleParents {
		retriedParents = append(retriedParents, id)
		if entry, ok := retryCache[id]; ok {
			// Hypertext offsets of the parent change with its children.
			entry.ChildrenInvalid = true
			entry.SnapshotInvalid = true
			retryCache[id] = entry
		}
	}

	// Single retry pass (staleParents == nil prevents any further retry).
	second, err := c.walk(ctx, opts, retryCache, nil, initialGens)
	if err != nil {
		return GoCaptureResult{}, err
	}
	second.Retried = true
	second.StaleParents = retriedParents
	return second, nil
}

func (c *GoTreeCapturer) checkGeneration(busName string, nodeGen uint64, initialGens map[string]uint64) error {
	if busName == "" {
		return nil
	}
	current := c.Fetcher.ProviderGeneration(busName)
	expected, seen := initialGens[busName]
	if !seen {
		if nodeGen != 0 && current == 0 {
			initialGens[busName] = nodeGen
			return nil
		}
		initialGens[busName] = current
		expected = current
	} else if current != expected {
		return fmt.Errorf("%w: bus %q generation %d -> %d", ErrProviderGenerationChanged, busName, expected, current)
	}
	if nodeGen != 0 && expected != 0 && nodeGen != expected {
		return fmt.Errorf("%w: bus %q node generation %d != %d", ErrProviderGenerationChanged, busName, nodeGen, expected)
	}
	return nil
}

func (c *GoTreeCapturer) effectivePrefetchWorkers(opts GoCaptureOptions) int {
	w := opts.PrefetchWorkers
	if w <= 0 && c != nil {
		w = c.PrefetchWorkers
	}
	if w <= 0 {
		if _, ok := c.Fetcher.(*GoSnapshotNodeFetcher); ok {
			w = defaultGoPrefetchWorkers
		} else {
			return 1
		}
	}
	if w > maxGoPrefetchWorkers {
		w = maxGoPrefetchWorkers
	}
	if opts.MaxNodes > 0 && w > opts.MaxNodes {
		w = opts.MaxNodes
	}
	if w < 1 {
		return 1
	}
	return w
}

type goPrefetchResult struct {
	data     GoNodeData
	err      error
	duration time.Duration
}

type goPrefetchEntry struct {
	done chan struct{}
	res  goPrefetchResult
}

type goPrefetchJob struct {
	id      ObjectID
	clip    Rectangle
	clipped bool
	entry   *goPrefetchEntry
}

type goFrontierPrefetcher struct {
	ctx        context.Context
	cancel     context.CancelFunc
	fetcher    GoNodeFetcher
	opts       GoCaptureOptions
	workers    int
	maxPending int
	recordTime bool

	entries map[ObjectID]*goPrefetchEntry

	mu      sync.Mutex
	cond    *sync.Cond
	queue   []goPrefetchJob
	started bool
	closed  bool
	wg      sync.WaitGroup
}

func newGoFrontierPrefetcher(ctx context.Context, fetcher GoNodeFetcher, opts GoCaptureOptions, workers int) *goFrontierPrefetcher {
	pfCtx, pfCancel := context.WithCancel(ctx)
	maxPending := workers * 4
	if opts.MaxNodes > 0 && maxPending > opts.MaxNodes {
		maxPending = opts.MaxNodes
	}
	if maxPending < workers {
		maxPending = workers
	}
	pfOpts := opts
	pfOpts.PrepareCache = nil
	pfOpts.IsChildrenSettled = nil
	pfOpts.RecordStage = nil
	pf := &goFrontierPrefetcher{
		ctx:        pfCtx,
		cancel:     pfCancel,
		fetcher:    fetcher,
		opts:       pfOpts,
		workers:    workers,
		maxPending: maxPending,
		recordTime: opts.RecordStage != nil,
		entries:    make(map[ObjectID]*goPrefetchEntry, maxPending),
	}
	pf.cond = sync.NewCond(&pf.mu)
	return pf
}

func (pf *goFrontierPrefetcher) has(id ObjectID) bool {
	_, ok := pf.entries[id]
	return ok
}

func (pf *goFrontierPrefetcher) inflightCount() int {
	return len(pf.entries)
}

func (pf *goFrontierPrefetcher) submit(id ObjectID, clip Rectangle, clipped bool) bool {
	if _, exists := pf.entries[id]; exists || len(pf.entries) >= pf.maxPending {
		return false
	}
	entry := &goPrefetchEntry{done: make(chan struct{})}
	pf.mu.Lock()
	if pf.closed {
		pf.mu.Unlock()
		return false
	}
	if !pf.started {
		pf.started = true
		pf.wg.Add(pf.workers)
		for range pf.workers {
			go pf.runWorker()
		}
	}
	pf.queue = append(pf.queue, goPrefetchJob{id: id, clip: clip, clipped: clipped, entry: entry})
	pf.cond.Signal()
	pf.mu.Unlock()
	pf.entries[id] = entry
	return true
}

func (pf *goFrontierPrefetcher) take(id ObjectID) (*goPrefetchEntry, bool) {
	entry, ok := pf.entries[id]
	if !ok {
		return nil, false
	}
	delete(pf.entries, id)
	return entry, true
}

func (pf *goFrontierPrefetcher) runWorker() {
	defer pf.wg.Done()
	for {
		pf.mu.Lock()
		for len(pf.queue) == 0 && !pf.closed {
			pf.cond.Wait()
		}
		if pf.closed {
			pf.mu.Unlock()
			return
		}
		job := pf.queue[0]
		pf.queue[0] = goPrefetchJob{}
		pf.queue = pf.queue[1:]
		if len(pf.queue) == 0 {
			pf.queue = pf.queue[:0]
		}
		pf.mu.Unlock()

		if err := pf.ctx.Err(); err != nil {
			job.entry.res = goPrefetchResult{err: err}
			close(job.entry.done)
			continue
		}
		var started time.Time
		if pf.recordTime {
			started = time.Now()
		}
		data, err := pf.fetcher.FetchNode(withGoCaptureClip(pf.ctx, job.clip, job.clipped), job.id, pf.opts)
		var dur time.Duration
		if pf.recordTime {
			dur = time.Since(started)
		}
		job.entry.res = goPrefetchResult{
			data:     data,
			err:      err,
			duration: dur,
		}
		close(job.entry.done)
	}
}

func (pf *goFrontierPrefetcher) close() {
	pf.cancel()
	pf.mu.Lock()
	pf.closed = true
	pf.cond.Broadcast()
	pf.mu.Unlock()
	pf.wg.Wait()
}

func isLikelyDirtyNode(id ObjectID, previous map[ObjectID]GoCachedNode) bool {
	if len(previous) == 0 {
		return true
	}
	cached, hasPrev := previous[id]
	return !hasPrev ||
		cached.SnapshotInvalid ||
		cached.TextInvalid ||
		cached.GeometryInvalid ||
		cached.ChildrenInvalid ||
		cached.ChildrenUnavailable ||
		cached.ChildrenTrimmed
}

func (c *GoTreeCapturer) walk(
	ctx context.Context,
	opts GoCaptureOptions,
	previous map[ObjectID]GoCachedNode,
	staleParents map[ObjectID]struct{},
	initialGens map[string]uint64,
) (GoCaptureResult, error) {
	reviewOnly := !opts.Document && opts.ReviewBusName != ""
	allowPartial := opts.Document && !opts.DocumentText
	rootGen := initialGens[opts.Root.BusName]
	workers := c.effectivePrefetchWorkers(opts)

	type pendingItem struct {
		id          ObjectID
		parentIndex int
		clip        Rectangle
		clipped     bool
	}

	initCap := min(128, opts.MaxNodes)
	if len(previous) > 0 {
		initCap = min(len(previous), opts.MaxNodes)
	}
	pending := make([]pendingItem, 1, min(128, opts.MaxNodes))
	pending[0] = pendingItem{id: opts.Root, parentIndex: -1}
	scheduled := make(map[ObjectID]struct{}, initCap)
	scheduled[opts.Root] = struct{}{}
	nodes := make([]TreeNode, 0, initCap)
	var reusedChildren []bool
	if staleParents != nil {
		reusedChildren = make([]bool, 0, initCap)
	}
	captured := make(map[ObjectID]GoCachedNode, initCap)
	textBytes := 0

	var pf *goFrontierPrefetcher
	defer func() {
		if pf != nil {
			pf.close()
		}
	}()

	fillPrefetch := func() {
		if workers <= 1 || len(pending) <= 1 {
			return
		}
		if pf == nil {
			pf = newGoFrontierPrefetcher(ctx, c.Fetcher, opts, workers)
		}
		for i := len(pending) - 1; i >= 0 && pf.inflightCount() < pf.maxPending; i-- {
			candID := pending[i].id
			if pf.has(candID) {
				continue
			}
			if isLikelyDirtyNode(candID, previous) {
				pf.submit(candID, pending[i].clip, pending[i].clipped)
			}
		}
	}

	partialResult := func(ctxErr error) (GoCaptureResult, error) {
		if !allowPartial || len(nodes) == 0 {
			return GoCaptureResult{}, ctxErr
		}
		truncated, _ := partialTreeNodes(nodes)
		live := make(map[ObjectID]GoCachedNode, len(truncated))
		for _, node := range truncated {
			id := node.Snapshot.ID()
			if entry, ok := captured[id]; ok {
				entry.Node.Children = node.Children
				entry.Node.ChildrenUnavailable = node.ChildrenUnavailable
				entry.ChildrenUnavailable = node.ChildrenUnavailable
				live[id] = entry
			}
		}
		return GoCaptureResult{
			Root:       opts.Root,
			Nodes:      truncated,
			Cached:     live,
			Generation: rootGen,
			Partial:    true,
		}, nil
	}

	dropEdgeFromParent := func(parentIndex int, childID ObjectID) {
		children := nodes[parentIndex].Children
		for i, id := range children {
			if id == childID {
				nodes[parentIndex].Children = append(children[:i:i], children[i+1:]...)
				break
			}
		}
		parentID := nodes[parentIndex].Snapshot.ID()
		if entry, ok := captured[parentID]; ok {
			entry.Node.Children = nodes[parentIndex].Children
			captured[parentID] = entry
		}
		if staleParents != nil && reusedChildren[parentIndex] {
			staleParents[parentID] = struct{}{}
		}
	}

	for len(pending) > 0 {
		if err := ctx.Err(); err != nil {
			return partialResult(err)
		}
		if err := c.checkGeneration(opts.Root.BusName, 0, initialGens); err != nil {
			return GoCaptureResult{}, err
		}

		fillPrefetch()

		last := len(pending) - 1
		item := pending[last]
		pending = pending[:last]

		cached, hasPrev := previous[item.id]
		settled := opts.IsChildrenSettled == nil || opts.IsChildrenSettled(item.id)
		canReuseChildren := hasPrev &&
			!cached.ChildrenInvalid &&
			!cached.ChildrenUnavailable &&
			!cached.ChildrenTrimmed &&
			settled &&
			(!opts.Document || cached.Node.Snapshot.Role != "internal frame") &&
			(!reviewOnly || !cached.GeometryInvalid)
		if canReuseChildren {
			for _, childID := range cached.Node.Children {
				if _, ok := previous[childID]; !ok {
					canReuseChildren = false
					break
				}
			}
		}

		refresh := !hasPrev ||
			cached.SnapshotInvalid ||
			cached.TextInvalid ||
			cached.GeometryInvalid ||
			!canReuseChildren

		var data GoNodeData
		if refresh {
			var err error
			if pf != nil {
				if entry, ok := pf.take(item.id); ok {
					<-entry.done
					if opts.RecordStage != nil {
						opts.RecordStage("fetch-node", item.id, entry.res.duration)
					}
					data, err = entry.res.data, entry.res.err
				} else {
					started := time.Now()
					data, err = c.Fetcher.FetchNode(withGoCaptureClip(ctx, item.clip, item.clipped), item.id, opts)
					c.recordStage(opts, "fetch-node", item.id, started)
				}
			} else {
				started := time.Now()
				data, err = c.Fetcher.FetchNode(withGoCaptureClip(ctx, item.clip, item.clipped), item.id, opts)
				c.recordStage(opts, "fetch-node", item.id, started)
			}
			if err != nil {
				if ctx.Err() != nil {
					return partialResult(ctx.Err())
				}
				if errors.Is(err, ErrProviderGenerationChanged) {
					return GoCaptureResult{}, err
				}
				if opts.Document && item.parentIndex < 0 && IsDocumentObjectRetired(err, data.Snapshot) {
					return GoCaptureResult{}, fmt.Errorf("%w: %w", ErrDocumentRetired, err)
				}
				if isMissingOrDeadNodeError(err) {
					if (opts.Document || reviewOnly) && item.parentIndex >= 0 {
						dropEdgeFromParent(item.parentIndex, item.id)
						continue
					}
					if item.parentIndex < 0 {
						return GoCaptureResult{}, fmt.Errorf("%w: %w", ErrDeadObject, err)
					}
					return GoCaptureResult{}, err
				}
				if reviewOnly && item.parentIndex >= 0 {
					nodes[item.parentIndex].ChildrenUnavailable = true
					if entry, ok := captured[nodes[item.parentIndex].Snapshot.ID()]; ok {
						entry.ChildrenUnavailable = true
						entry.Node.ChildrenUnavailable = true
						captured[nodes[item.parentIndex].Snapshot.ID()] = entry
					}
					dropEdgeFromParent(item.parentIndex, item.id)
					continue
				}
				return GoCaptureResult{}, err
			}
		} else {
			if pf != nil {
				pf.take(item.id)
			}
			// Reuse immutable cached node slices; dropEdgeFromParent and
			// partialTreeNodes use copy-on-write and never mutate backing arrays.
			data = cached.Node
		}

		if err := c.checkGeneration(item.id.BusName, data.Generation, initialGens); err != nil {
			return GoCaptureResult{}, err
		}
		if refresh && item.id.BusName != opts.Root.BusName {
			if err := c.checkGeneration(opts.Root.BusName, 0, initialGens); err != nil {
				return GoCaptureResult{}, err
			}
		}

		nodeID := data.ID
		if nodeID != item.id && !isValidObjectID(nodeID) {
			nodeID = item.id
		}
		if snapID := data.Snapshot.ID(); snapID != nodeID {
			if !isValidObjectID(snapID) {
				data.Snapshot.BusName = nodeID.BusName
				data.Snapshot.Path = nodeID.Path
			} else {
				return GoCaptureResult{}, fmt.Errorf("%w: snapshot identity %s%s != %s%s",
					ErrInvalidTree, data.Snapshot.BusName, data.Snapshot.Path, nodeID.BusName, nodeID.Path)
			}
		}
		data.ID = nodeID

		if data.Snapshot.Defunct {
			if (opts.Document || reviewOnly) && item.parentIndex >= 0 {
				dropEdgeFromParent(item.parentIndex, item.id)
				continue
			}
			if opts.Document && item.parentIndex < 0 {
				return GoCaptureResult{}, fmt.Errorf("%w: bus %q path %q", ErrDocumentRetired, nodeID.BusName, nodeID.Path)
			}
			return GoCaptureResult{}, fmt.Errorf("%w: bus %q path %q", ErrDeadObject, nodeID.BusName, nodeID.Path)
		}

		text := VisibleText{Limited: true, Issue: TextTreeLimit}
		if !opts.Document || opts.DocumentText {
			size := 0
			for _, r := range data.Text.Ranges {
				size += len(r.Text)
			}
			if textBytes+size <= maxTreeTextBytes {
				text = data.Text
				if refresh && len(data.Text.Ranges) > 0 {
					text.Ranges = append([]TextRange(nil), data.Text.Ranges...)
				}
				textBytes += size
			}
		}
		data.Text = text

		captureChildren := !reviewOnly || !data.Geometry.VisibilityKnown ||
			(data.Geometry.Visible && data.Geometry.Showing) ||
			data.Snapshot.Role == "application" || data.Snapshot.Role == "desktop frame"

		var rawChildren []ObjectID
		if captureChildren {
			rawChildren = data.Children
		}
		var admitted []ObjectID
		childrenUnavailable := data.ChildrenUnavailable
		parentIndex := len(nodes)
		for i, childID := range rawChildren {
			if err := ctx.Err(); err != nil {
				if admitted == nil {
					admitted = rawChildren[:i:i]
				}
				nodes = append(nodes, TreeNode{
					Snapshot:            data.Snapshot,
					Children:            admitted,
					Geometry:            data.Geometry,
					Text:                text,
					ChildrenUnavailable: childrenUnavailable || len(admitted) < len(rawChildren),
				})
				captured[nodeID] = GoCachedNode{
					Node:                data,
					ChildrenUnavailable: childrenUnavailable || len(admitted) < len(rawChildren),
				}
				return partialResult(err)
			}
			if !isValidObjectID(childID) {
				return GoCaptureResult{}, fmt.Errorf("%w: child identity is invalid", ErrInvalidTree)
			}
			if opts.ReviewBusName != "" && childID.BusName != opts.ReviewBusName {
				if admitted == nil {
					admitted = make([]ObjectID, i, len(rawChildren)-1)
					copy(admitted, rawChildren[:i])
				}
				continue
			}
			if _, duplicate := scheduled[childID]; duplicate {
				// First-edge-wins cycle guard matching admitNativeChild.
				if admitted == nil {
					admitted = make([]ObjectID, i, len(rawChildren)-1)
					copy(admitted, rawChildren[:i])
				}
				continue
			}
			if len(scheduled) >= opts.MaxNodes {
				return GoCaptureResult{}, fmt.Errorf("%w: tree exceeds limit %d", ErrInvalidTree, opts.MaxNodes)
			}
			scheduled[childID] = struct{}{}
			if admitted != nil {
				admitted = append(admitted, childID)
			}
		}
		if admitted == nil && len(rawChildren) > 0 {
			// FetchNode returns an owned Children slice and walk only mutates
			// Children via copy-on-write (dropEdgeFromParent / partialTreeNodes).
			admitted = rawChildren
		}

		childClip, childClipped := effectiveGoNodeClip(item.clip, item.clipped, data.Geometry, data.Snapshot.Role)
		if data.Snapshot.Role == "page tab" && data.Geometry.Visible && data.Geometry.Showing {
			// A tab's bounds describe its header, while its accessible children
			// can be the displayed page below it. Preserve the parent viewport.
			childClip, childClipped = item.clip, item.clipped
		}

		// Push in reverse order so the LIFO stack visits children in forward order.
		for i := len(admitted) - 1; i >= 0; i-- {
			pending = append(pending, pendingItem{id: admitted[i], parentIndex: parentIndex, clip: childClip, clipped: childClipped})
		}

		data.Children = admitted
		data.ChildrenUnavailable = childrenUnavailable
		nodes = append(nodes, TreeNode{
			Snapshot:            data.Snapshot,
			Children:            admitted,
			Geometry:            data.Geometry,
			Text:                text,
			ChildrenUnavailable: childrenUnavailable,
		})
		if staleParents != nil {
			reusedChildren = append(reusedChildren, !refresh && canReuseChildren && captureChildren)
		}
		captured[nodeID] = GoCachedNode{
			Node:                data,
			ChildrenUnavailable: childrenUnavailable,
		}
	}

	if err := c.checkGeneration(opts.Root.BusName, 0, initialGens); err != nil {
		return GoCaptureResult{}, err
	}

	return GoCaptureResult{
		Root:       opts.Root,
		Nodes:      nodes,
		Cached:     captured,
		Generation: rootGen,
	}, nil
}

func isMissingOrDeadNodeError(err error) bool {
	if errors.Is(err, ErrDeadObject) || errors.Is(err, ErrObjectNotFound) {
		return true
	}
	kind := ClassifyDBusError(err)
	return kind == DBusErrorObjectMissing
}

func cloneGoNodeData(node GoNodeData) GoNodeData {
	node.Children = append([]ObjectID(nil), node.Children...)
	node.Text.Ranges = append([]TextRange(nil), node.Text.Ranges...)
	return node
}

func cloneGoCachedNode(entry GoCachedNode) GoCachedNode {
	entry.Node = cloneGoNodeData(entry.Node)
	return entry
}

// isValidObjectID matches ObjectID.Valid without allocating via strings.Split
// or strings.Fields. All accepted bytes are ASCII non-whitespace, so length
// bounds plus character checks imply id == NewObjectID(id.BusName, id.Path).
func isValidObjectID(id ObjectID) bool {
	return isValidBusNameNoAlloc(id.BusName) && isValidObjectPathNoAlloc(id.Path)
}

func isValidBusNameNoAlloc(name string) bool {
	if len(name) == 0 || len(name) > 255 || len(name) > maxSnapshotFieldLength {
		return false
	}
	unique := name[0] == ':'
	i := 0
	if unique {
		i = 1
	}
	dots := 0
	partLen := 0
	for ; i < len(name); i++ {
		c := name[i]
		if c == '.' {
			if partLen == 0 {
				return false
			}
			dots++
			partLen = 0
			continue
		}
		letter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		digit := c >= '0' && c <= '9'
		if !letter && !digit && c != '_' && c != '-' {
			return false
		}
		if partLen == 0 && !unique && digit {
			return false
		}
		partLen++
	}
	return dots >= 1 && partLen > 0
}

func isValidObjectPathNoAlloc(path string) bool {
	if len(path) == 0 || len(path) > maxSnapshotFieldLength {
		return false
	}
	if path == "/" {
		return true
	}
	if path[0] != '/' || path[len(path)-1] == '/' {
		return false
	}
	partLen := 0
	for i := 1; i < len(path); i++ {
		c := path[i]
		if c == '/' {
			if partLen == 0 {
				return false
			}
			partLen = 0
			continue
		}
		letter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
		digit := c >= '0' && c <= '9'
		if !letter && !digit && c != '_' {
			return false
		}
		partLen++
	}
	return partLen > 0
}
