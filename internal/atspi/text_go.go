// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	// DefaultMaxTextBytes bounds UTF-8 bytes returned by a single GoTextClient
	// text query.
	DefaultMaxTextBytes = maxReviewLineCharacters * utf8.UTFMax
	// DefaultMaxHypertextLinks bounds links fetched from one Hypertext node.
	DefaultMaxHypertextLinks = 256

	atspiHyperlinkGetObject  = ATSPIHyperlinkIface + ".GetObject"
	atspiHyperlinkStartIndex = "StartIndex"
	atspiHyperlinkEndIndex   = "EndIndex"
	atspiTextCharacterCount  = "CharacterCount"
	atspiTextCaretOffset     = "CaretOffset"
	goTextEllipsisRune       = '\u2026'
	goTextEllipsisBackWindow = 4095
)

// GoHypertextLink describes one AT-SPI Hyperlink entry fetched over D-Bus.
type GoHypertextLink struct {
	Index  int
	Start  int
	End    int
	Object ObjectID
}

// Valid reports whether link has non-negative ordered offsets and a valid target ID.
func (link GoHypertextLink) Valid() bool {
	return link.Index >= 0 && link.Start >= 0 && link.End >= link.Start && link.Object.Valid()
}

// GoLineBatchItem holds the result of reading one object's caret line in a
// ReadLinesBatch call.
type GoLineBatchItem struct {
	ID    ObjectID
	Range ATSPITextRange
	Err   error
}

// GoTextClient provides bounded, pure-Go AT-SPI2 Text and Hypertext helpers
// backed by a *ProviderRegistry or a direct DBusCaller.
type GoTextClient struct {
	Registry     *ProviderRegistry
	Caller       DBusCaller
	CallTimeout  time.Duration
	MaxTextBytes int
	MaxLinks     int
}

// NewGoTextClient returns a GoTextClient routing calls through registry.
func NewGoTextClient(registry *ProviderRegistry) *GoTextClient {
	return &GoTextClient{
		Registry:     registry,
		CallTimeout:  DefaultDBusCallTimeout,
		MaxTextBytes: DefaultMaxTextBytes,
		MaxLinks:     DefaultMaxHypertextLinks,
	}
}

// NewGoTextClientWithCaller returns a GoTextClient invoking calls directly on
// caller (useful for isolated tests or callers holding a resolved route).
func NewGoTextClientWithCaller(caller DBusCaller) *GoTextClient {
	return &GoTextClient{
		Caller:       caller,
		CallTimeout:  DefaultDBusCallTimeout,
		MaxTextBytes: DefaultMaxTextBytes,
		MaxLinks:     DefaultMaxHypertextLinks,
	}
}

func (c *GoTextClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoTextClient) maxTextBytes() int {
	if c == nil || c.MaxTextBytes <= 0 {
		return DefaultMaxTextBytes
	}
	return c.MaxTextBytes
}

func (c *GoTextClient) maxLinks() int {
	if c == nil || c.MaxLinks <= 0 {
		return DefaultMaxHypertextLinks
	}
	return c.MaxLinks
}

func (c *GoTextClient) call(ctx context.Context, id ObjectID, method string, args ...any) ([]any, error) {
	if c == nil {
		return nil, errors.New("AT-SPI text client is nil")
	}
	if !id.Valid() {
		return nil, fmt.Errorf("%w: invalid AT-SPI object ID (%q, %q)", ErrDBusInvalidArgs, id.BusName, id.Path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, WrapDBusError(err)
	}
	req := DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  method,
		Args:    args,
	}
	timeout := c.timeout()
	if c.Registry != nil {
		values, _, err := c.Registry.CallProvider(ctx, id.BusName, req, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return nil, WrapDBusError(ctx.Err())
			}
			return nil, WrapDBusError(err)
		}
		return values, nil
	}
	if c.Caller == nil {
		return nil, errors.New("AT-SPI text client has no D-Bus registry or caller")
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	values, err := c.Caller.Call(callCtx, req)
	callErr := callCtx.Err()
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return nil, WrapDBusError(ctx.Err())
		}
		if callErr != nil && !errors.Is(err, callErr) && ClassifyDBusError(err) == DBusErrorOther {
			return nil, WrapDBusError(errors.Join(ErrDBusUnanswered, err, callErr))
		}
		return nil, WrapDBusError(err)
	}
	if ctx.Err() != nil {
		return nil, WrapDBusError(ctx.Err())
	}
	return values, nil
}

// GetCharacterCount returns the Text.CharacterCount property for id.
func (c *GoTextClient) GetCharacterCount(ctx context.Context, id ObjectID) (int, error) {
	values, err := c.call(ctx, id, dbusPropertiesGetMethod, ATSPITextIface, atspiTextCharacterCount)
	if err != nil {
		return 0, err
	}
	count, err := goTextDecodeInt32Prop(values, "character count")
	if err != nil {
		return 0, err
	}
	if count < 0 {
		return 0, fmt.Errorf("%w: negative character count %d", ErrWireMalformed, count)
	}
	return int(count), nil
}

// GetCaretOffset returns the Text.CaretOffset property for id.
func (c *GoTextClient) GetCaretOffset(ctx context.Context, id ObjectID) (int, error) {
	values, err := c.call(ctx, id, dbusPropertiesGetMethod, ATSPITextIface, atspiTextCaretOffset)
	if err != nil {
		return 0, err
	}
	offset, err := goTextDecodeInt32Prop(values, "caret offset")
	if err != nil {
		return 0, err
	}
	return int(offset), nil
}

// SetCaretOffset invokes Text.SetCaretOffset on id and reports whether the
// provider accepted the new caret position.
func (c *GoTextClient) SetCaretOffset(ctx context.Context, id ObjectID, offset int) (bool, error) {
	if offset < 0 || offset > math.MaxInt32 {
		return false, fmt.Errorf("%w: caret offset %d out of range", ErrDBusInvalidArgs, offset)
	}
	values, err := c.call(ctx, id, ATSPITextSetCaretOffset, int32(offset))
	if err != nil {
		return false, err
	}
	if len(values) != 1 {
		return false, fmt.Errorf("%w: SetCaretOffset reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	ok, valid := values[0].(bool)
	if !valid {
		return false, fmt.Errorf("%w: SetCaretOffset reply has type %T, want bool", ErrWireMalformed, values[0])
	}
	return ok, nil
}

// GetText returns valid UTF-8 text in [start, end), bounded by MaxTextBytes.
// When end is -1, it queries the character count first and reads up to the
// MaxTextBytes character cap.
func (c *GoTextClient) GetText(ctx context.Context, id ObjectID, start, end int) (string, error) {
	if start < 0 || end < -1 || (end >= 0 && end < start) || start > math.MaxInt32 || end > math.MaxInt32 {
		return "", fmt.Errorf("%w: invalid text range [%d, %d)", ErrDBusInvalidArgs, start, end)
	}
	if start == end {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return "", WrapDBusError(err)
			}
		}
		return "", nil
	}
	limit := c.maxTextBytes()
	if end == -1 {
		count, err := c.GetCharacterCount(ctx, id)
		if err != nil {
			return "", err
		}
		if start >= count {
			return "", nil
		}
		end = count
	}
	if end-start > limit {
		end = start + limit
	}
	values, err := c.call(ctx, id, ATSPITextGetText, int32(start), int32(end))
	if err != nil {
		return "", err
	}
	if len(values) != 1 {
		return "", fmt.Errorf("%w: GetText reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	text, ok := values[0].(string)
	if !ok {
		return "", fmt.Errorf("%w: GetText reply has type %T, want string", ErrWireMalformed, values[0])
	}
	return goTextClampUTF8(text, limit), nil
}

// ReadPasswordRedacted returns text in [start, end) unless isPassword is true,
// in which case it returns an empty string without querying the provider.
func (c *GoTextClient) ReadPasswordRedacted(ctx context.Context, id ObjectID, isPassword bool, start, end int) (string, error) {
	if isPassword {
		return "", nil
	}
	return c.GetText(ctx, id, start, end)
}

// GetTextAtOffset invokes Text.GetTextAtOffset with Chromium AXText invalid
// end-of-text retry matching adapter_capture.c.
func (c *GoTextClient) GetTextAtOffset(ctx context.Context, id ObjectID, offset int, boundary uint32) (ATSPITextRange, error) {
	return c.getRangeWithRetry(ctx, id, ATSPITextGetTextAtOffset, offset, boundary)
}

// GetStringAtOffset invokes Text.GetStringAtOffset with Chromium AXText
// invalid end-of-text retry matching adapter_capture.c.
func (c *GoTextClient) GetStringAtOffset(ctx context.Context, id ObjectID, offset int, granularity uint32) (ATSPITextRange, error) {
	return c.getRangeWithRetry(ctx, id, ATSPITextGetStringAtOffset, offset, granularity)
}

func (c *GoTextClient) getRangeWithRetry(ctx context.Context, id ObjectID, method string, offset int, mode uint32) (ATSPITextRange, error) {
	if offset < 0 || offset > math.MaxInt32 {
		return ATSPITextRange{}, fmt.Errorf("%w: text offset %d out of range", ErrDBusInvalidArgs, offset)
	}
	values, err := c.call(ctx, id, method, int32(offset), mode)
	if err != nil {
		return ATSPITextRange{}, err
	}
	rng, err := DecodeTextRange(values)
	if err != nil {
		return ATSPITextRange{}, err
	}
	// Mirror adapter_capture.c's AXText end-of-text retry: Chromium can return
	// start > offset, (-1, -1), or an empty (0, 0) range when queried at
	// offset == characterCount. Valid empty lines must stay empty.
	if offset > 0 && c.shouldRetryEndOfText(ctx, id, offset, rng) {
		retryValues, retryErr := c.call(ctx, id, method, int32(offset-1), mode)
		if retryErr != nil {
			return ATSPITextRange{}, retryErr
		}
		rng, err = DecodeTextRange(retryValues)
		if err != nil {
			return ATSPITextRange{}, err
		}
	}
	rng.Text = goTextClampUTF8(rng.Text, c.maxTextBytes())
	return rng, nil
}

func (c *GoTextClient) shouldRetryEndOfText(ctx context.Context, id ObjectID, offset int, rng ATSPITextRange) bool {
	if int(rng.Start) > offset {
		return true
	}
	invalidBounds := rng.Start == -1 && rng.End == -1
	emptyZeroRange := rng.Text == "" && rng.Start == 0 && rng.End == 0
	if !invalidBounds && !emptyZeroRange {
		return false
	}
	count, err := c.GetCharacterCount(ctx, id)
	if err != nil {
		return false
	}
	return offset == count
}

// GetTextBeforeOffset invokes Text.GetTextBeforeOffset for id.
func (c *GoTextClient) GetTextBeforeOffset(ctx context.Context, id ObjectID, offset int, boundary uint32) (ATSPITextRange, error) {
	return c.getDirectionalRange(ctx, id, ATSPITextGetTextBeforeOffset, offset, boundary)
}

// GetTextAfterOffset invokes Text.GetTextAfterOffset for id.
func (c *GoTextClient) GetTextAfterOffset(ctx context.Context, id ObjectID, offset int, boundary uint32) (ATSPITextRange, error) {
	return c.getDirectionalRange(ctx, id, ATSPITextGetTextAfterOffset, offset, boundary)
}

func (c *GoTextClient) getDirectionalRange(ctx context.Context, id ObjectID, method string, offset int, boundary uint32) (ATSPITextRange, error) {
	if offset < 0 || offset > math.MaxInt32 {
		return ATSPITextRange{}, fmt.Errorf("%w: text offset %d out of range", ErrDBusInvalidArgs, offset)
	}
	values, err := c.call(ctx, id, method, int32(offset), boundary)
	if err != nil {
		return ATSPITextRange{}, err
	}
	rng, err := DecodeTextRange(values)
	if err != nil {
		return ATSPITextRange{}, err
	}
	rng.Text = goTextClampUTF8(rng.Text, c.maxTextBytes())
	return rng, nil
}

// GetCharacterExtents returns the bounding rectangle for the character at offset.
func (c *GoTextClient) GetCharacterExtents(ctx context.Context, id ObjectID, offset int, coordType uint32) (ATSPIRect, error) {
	if offset < 0 || offset > math.MaxInt32 {
		return ATSPIRect{}, fmt.Errorf("%w: character offset %d out of range", ErrDBusInvalidArgs, offset)
	}
	values, err := c.call(ctx, id, ATSPITextGetCharacterExtents, int32(offset), coordType)
	if err != nil {
		return ATSPIRect{}, err
	}
	return DecodeExtentsValues(values)
}

// GetRangeExtents returns the bounding rectangle for [start, end).
func (c *GoTextClient) GetRangeExtents(ctx context.Context, id ObjectID, start, end int, coordType uint32) (ATSPIRect, error) {
	if start < 0 || end < start || start > math.MaxInt32 || end > math.MaxInt32 {
		return ATSPIRect{}, fmt.Errorf("%w: invalid extents range [%d, %d)", ErrDBusInvalidArgs, start, end)
	}
	values, err := c.call(ctx, id, ATSPITextGetRangeExtents, int32(start), int32(end), coordType)
	if err != nil {
		return ATSPIRect{}, err
	}
	return DecodeExtentsValues(values)
}

// GetNSelections returns the number of active text selections on id.
func (c *GoTextClient) GetNSelections(ctx context.Context, id ObjectID) (int, error) {
	values, err := c.call(ctx, id, ATSPITextGetNSelections)
	if err != nil {
		return 0, err
	}
	count, err := goTextDecodeInt32Reply(values, "selection count")
	if err != nil {
		return 0, err
	}
	if count < 0 {
		return 0, fmt.Errorf("%w: negative selection count %d", ErrWireMalformed, count)
	}
	return int(count), nil
}

// GetSelection returns the [start, end) offsets of selectionNum.
func (c *GoTextClient) GetSelection(ctx context.Context, id ObjectID, selectionNum int) (int, int, error) {
	if selectionNum < 0 || selectionNum > math.MaxInt32 {
		return 0, 0, fmt.Errorf("%w: selection index %d out of range", ErrDBusInvalidArgs, selectionNum)
	}
	values, err := c.call(ctx, id, ATSPITextGetSelection, int32(selectionNum))
	if err != nil {
		return 0, 0, err
	}
	if len(values) != 2 {
		return 0, 0, fmt.Errorf("%w: GetSelection reply has %d values, want 2", ErrWireMalformed, len(values))
	}
	start, err := int32At(values, 0, "selection start")
	if err != nil {
		return 0, 0, err
	}
	end, err := int32At(values, 1, "selection end")
	if err != nil {
		return 0, 0, err
	}
	return int(start), int(end), nil
}

// GetAttributeRun returns the text attribute run covering offset.
func (c *GoTextClient) GetAttributeRun(ctx context.Context, id ObjectID, offset int, includeDefaults bool) (ATSPITextAttributeRun, error) {
	if offset < 0 || offset > math.MaxInt32 {
		return ATSPITextAttributeRun{}, fmt.Errorf("%w: attribute offset %d out of range", ErrDBusInvalidArgs, offset)
	}
	values, err := c.call(ctx, id, ATSPITextGetAttributeRun, int32(offset), includeDefaults)
	if err != nil {
		return ATSPITextAttributeRun{}, err
	}
	return DecodeTextAttributeRun(values)
}

// GetDefaultAttributes returns the default text attributes map for id.
func (c *GoTextClient) GetDefaultAttributes(ctx context.Context, id ObjectID) (map[string]string, error) {
	values, err := c.call(ctx, id, ATSPITextGetDefaultAttributes)
	if err != nil {
		return nil, err
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%w: GetDefaultAttributes reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeAttributes(values[0])
}

// FetchHypertextLinks reads up to MaxLinks hyperlinks from id using
// Hypertext.GetNLinks, Hypertext.GetLink, and Hyperlink StartIndex/EndIndex/GetObject.
func (c *GoTextClient) FetchHypertextLinks(ctx context.Context, id ObjectID) ([]GoHypertextLink, error) {
	values, err := c.call(ctx, id, ATSPIHypertextGetNLinks)
	if err != nil {
		return nil, err
	}
	nLinks32, err := goTextDecodeInt32Reply(values, "hypertext link count")
	if err != nil {
		return nil, err
	}
	if nLinks32 <= 0 {
		return nil, nil
	}
	limit := int(nLinks32)
	if capLimit := c.maxLinks(); limit > capLimit {
		limit = capLimit
	}
	links := make([]GoHypertextLink, 0, limit)
	for i := 0; i < limit; i++ {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return links, WrapDBusError(err)
			}
		}
		linkVals, err := c.call(ctx, id, ATSPIHypertextGetLink, int32(i))
		if err != nil {
			return links, err
		}
		linkRef, err := DecodeObjectReferenceValues(linkVals)
		if err != nil {
			return links, err
		}
		if !linkRef.Valid() {
			continue
		}
		linkID := linkRef.ObjectID()
		startVals, err := c.call(ctx, linkID, dbusPropertiesGetMethod, ATSPIHyperlinkIface, atspiHyperlinkStartIndex)
		if err != nil {
			return links, err
		}
		start, err := goTextDecodeInt32Prop(startVals, atspiHyperlinkStartIndex)
		if err != nil {
			return links, err
		}
		endVals, err := c.call(ctx, linkID, dbusPropertiesGetMethod, ATSPIHyperlinkIface, atspiHyperlinkEndIndex)
		if err != nil {
			return links, err
		}
		end, err := goTextDecodeInt32Prop(endVals, atspiHyperlinkEndIndex)
		if err != nil {
			return links, err
		}
		objVals, err := c.call(ctx, linkID, atspiHyperlinkGetObject, int32(0))
		if err != nil {
			return links, err
		}
		objRef, err := DecodeObjectReferenceValues(objVals)
		if err != nil {
			return links, err
		}
		if !objRef.Valid() || start < 0 || end < start {
			continue
		}
		links = append(links, GoHypertextLink{
			Index:  i,
			Start:  int(start),
			End:    int(end),
			Object: objRef.ObjectID(),
		})
	}
	return links, nil
}

// BuildTextChildren converts strictly ordered, unique, single-character
// embedded-object hyperlinks into []TextChild matching model.go and
// document_hypertext_native.go. It returns nil if links is empty or any entry
// violates the single-placeholder invariant.
func BuildTextChildren(links []GoHypertextLink) []TextChild {
	if len(links) == 0 {
		return nil
	}
	result := make([]TextChild, 0, len(links))
	seen := make(map[ObjectID]struct{}, len(links))
	previous := -1
	for _, link := range links {
		if link.Start < 0 || link.Start <= previous || link.End != link.Start+1 || !link.Object.Valid() {
			return nil
		}
		if _, dup := seen[link.Object]; dup {
			return nil
		}
		seen[link.Object] = struct{}{}
		result = append(result, TextChild{
			Offset: link.Start,
			Child:  link.Object,
		})
		previous = link.Start
	}
	return result
}

// ReadLineAtCaret reads the line containing offset (or the current caret when
// offset < 0). It handles end-of-text trailing newlines, Chromium's trailing
// U+2026 line-boundary crash, invalid end-of-text retries, and UTF-8 bounds.
func (c *GoTextClient) ReadLineAtCaret(ctx context.Context, id ObjectID, offset int) (ATSPITextRange, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return ATSPITextRange{}, WrapDBusError(err)
	}
	count, err := c.GetCharacterCount(ctx, id)
	if err != nil {
		return ATSPITextRange{}, err
	}
	if count == 0 {
		return ATSPITextRange{}, nil
	}
	if offset < 0 {
		caret, err := c.GetCaretOffset(ctx, id)
		if err != nil {
			return ATSPITextRange{}, err
		}
		offset = caret
	}
	if offset < 0 {
		offset = 0
	}
	if offset > count {
		offset = count
	}
	if offset == count {
		last, err := c.GetText(ctx, id, count-1, count)
		if err != nil {
			return ATSPITextRange{}, err
		}
		// A trailing newline places the caret on an empty final line.
		if strings.HasSuffix(last, "\n") {
			return ATSPITextRange{Start: int32(count), End: int32(count)}, nil
		}
		offset--
	}
	// Guard Chromium's crash when querying LINE granularity on a trailing
	// U+2026 ellipsis (mirrors adapter_text_boundary.c).
	if offset == count-1 {
		lastChar, err := c.getCharacterAtOffset(ctx, id, offset)
		if err == nil && lastChar == goTextEllipsisRune {
			return c.readTrailingEllipsisLine(ctx, id, offset)
		}
		if ctx.Err() != nil {
			return ATSPITextRange{}, WrapDBusError(ctx.Err())
		}
	}
	return c.GetStringAtOffset(ctx, id, offset, ATSPITextGranularityLine)
}

func (c *GoTextClient) getCharacterAtOffset(ctx context.Context, id ObjectID, offset int) (rune, error) {
	values, err := c.call(ctx, id, ATSPITextGetCharacterAtOffset, int32(offset))
	if err != nil {
		return 0, err
	}
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: GetCharacterAtOffset reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	switch v := values[0].(type) {
	case int32:
		return rune(v), nil
	case uint32:
		return rune(v), nil
	default:
		return 0, fmt.Errorf("%w: GetCharacterAtOffset reply has type %T, want int32/uint32", ErrWireMalformed, values[0])
	}
}

func (c *GoTextClient) readTrailingEllipsisLine(ctx context.Context, id ObjectID, offset int) (ATSPITextRange, error) {
	start := max(0, offset-goTextEllipsisBackWindow)
	content, err := c.GetText(ctx, id, start, offset+1)
	if err != nil {
		return ATSPITextRange{}, err
	}
	lineStartRune := start
	lineText := content
	if idx := strings.LastIndexByte(content, '\n'); idx >= 0 {
		lineStartRune = start + utf8.RuneCountInString(content[:idx+1])
		lineText = content[idx+1:]
	}
	return ATSPITextRange{
		Text:  goTextClampUTF8(lineText, c.maxTextBytes()),
		Start: int32(lineStartRune),
		End:   int32(offset + 1),
	}, nil
}

// ReadLinesBatch reads the caret line for up to maxLines objects in order,
// stopping immediately when ctx is cancelled or its deadline expires.
func (c *GoTextClient) ReadLinesBatch(ctx context.Context, ids []ObjectID, maxLines int) ([]GoLineBatchItem, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if maxLines <= 0 {
		maxLines = maxReviewRanges
	}
	limit := len(ids)
	if limit > maxLines {
		limit = maxLines
	}
	items := make([]GoLineBatchItem, 0, limit)
	for i := 0; i < limit; i++ {
		if err := ctx.Err(); err != nil {
			return items, WrapDBusError(err)
		}
		id := ids[i]
		rng, err := c.ReadLineAtCaret(ctx, id, -1)
		items = append(items, GoLineBatchItem{
			ID:    id,
			Range: rng,
			Err:   err,
		})
		if ctx.Err() != nil {
			return items, WrapDBusError(ctx.Err())
		}
	}
	return items, nil
}

func goTextDecodeInt32Reply(values []any, field string) (int32, error) {
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: %s reply has %d values, want 1", ErrWireMalformed, field, len(values))
	}
	v, ok := values[0].(int32)
	if !ok {
		return 0, fmt.Errorf("%w: %s has type %T, want int32", ErrWireMalformed, field, values[0])
	}
	return v, nil
}

func goTextDecodeInt32Prop(values []any, field string) (int32, error) {
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: %s property reply has %d values, want 1", ErrWireMalformed, field, len(values))
	}
	raw := unwrapVariant(values[0])
	switch v := raw.(type) {
	case int32:
		return v, nil
	case uint32:
		if v > math.MaxInt32 {
			return 0, fmt.Errorf("%w: %s overflows int32 (%d)", ErrWireMalformed, field, v)
		}
		return int32(v), nil
	default:
		return 0, fmt.Errorf("%w: %s has type %T, want int32", ErrWireMalformed, field, raw)
	}
}

func goTextClampUTF8(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "\uFFFD")
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	truncated := s[:maxBytes]
	for len(truncated) > 0 && !utf8.ValidString(truncated) {
		truncated = truncated[:len(truncated)-1]
	}
	return truncated
}
