// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	dbusPropertiesIface     = "org.freedesktop.DBus.Properties"
	dbusPropertiesGetMethod = dbusPropertiesIface + ".Get"

	atspiActionGetNameMethod      = ATSPIActionIface + ".GetName"
	atspiActionGetKeyBindMethod   = ATSPIActionIface + ".GetKeyBinding"
	atspiTableCellRowColSpanMeth  = ATSPITableCellIface + ".GetRowColumnSpan"
	maxSnapshotActionInspectCount = 64
	maxSnapshotAnchorChildInspect = 16
	maxSnapshotChildActionInspect = 16
	maxPooledDBusCallsCap         = 256
)

var dbusCallSlicePool = sync.Pool{
	New: func() any {
		s := make([]DBusCall, 0, 16)
		return &s
	},
}

func acquireDBusCalls(minCap int) *[]DBusCall {
	p := dbusCallSlicePool.Get().(*[]DBusCall)
	s := (*p)[:0]
	if cap(s) < minCap {
		s = make([]DBusCall, 0, minCap)
	}
	*p = s
	return p
}

func releaseDBusCalls(p *[]DBusCall) {
	if p == nil {
		return
	}
	s := *p
	clear(s[:len(s)])
	if cap(s) > maxPooledDBusCallsCap {
		*p = nil
		return
	}
	*p = s[:0]
	dbusCallSlicePool.Put(p)
}

// ErrSnapshotGenerationMismatch reports that a provider's bus owner changed
// before or during a Go snapshot capture.
var ErrSnapshotGenerationMismatch = errors.New("AT-SPI snapshot provider generation changed")

// GoSnapshotOptions controls which optional AT-SPI2 queries FetchNode executes.
type GoSnapshotOptions struct {
	SkipChildren            bool
	SkipApplicationMetadata bool
	IncludeBounds           bool
	IncludeDocumentMetadata bool
	IncludeActions          bool
	IncludeValue            bool
	IncludeTable            bool
	IncludeText             bool
	IgnoreCache             bool
	ExpectedGeneration      uint64
}

// GoApplicationMetadata holds cached per-provider-generation metadata queried
// from org.a11y.atspi.Accessible.GetApplication and org.a11y.atspi.Application.
type GoApplicationMetadata struct {
	Object             ObjectID
	ApplicationName    string
	ToolkitName        string
	ApplicationVersion string
	ApplicationPID     int
	ApplicationProcess string
}

type cachedAppMetadata struct {
	generation uint64
	meta       GoApplicationMetadata
}

// GoNodeCaptureResult holds the pure-Go AT-SPI2 capture for a single node.
// DocumentTextDigest and ApplicationVersion are returned separately until
// wired directly in the model layer.
type GoNodeCaptureResult struct {
	ID                  ObjectID
	Generation          uint64
	Snapshot            Snapshot
	ApplicationVersion  string
	Children            []ObjectID
	ChildrenUnavailable bool
	DocumentTextDigest  [32]byte
	Bounds              Rectangle
	BoundsValid         bool
	Interfaces          []string
}

// GoSnapshotFetcher builds immutable node snapshots using ProviderRegistry,
// optional ProviderCache hits, and bounded batched D-Bus calls.
type GoSnapshotFetcher struct {
	Registry        *ProviderRegistry
	BatchInFlight   int
	CallTimeout     time.Duration
	MaxFieldLength  int
	LookupCache     func(ObjectID) (CachedCacheItem, bool)
	PrepareBusCache func(ctx context.Context, busName string)

	appMu    sync.Mutex
	appCache map[string]cachedAppMetadata
}

// NewGoSnapshotFetcher returns a GoSnapshotFetcher configured with package
// defaults for concurrency, call timeout, and field truncation.
func NewGoSnapshotFetcher(registry *ProviderRegistry) *GoSnapshotFetcher {
	return &GoSnapshotFetcher{
		Registry:       registry,
		BatchInFlight:  DefaultBatchInFlight,
		CallTimeout:    DefaultDBusCallTimeout,
		MaxFieldLength: maxSnapshotFieldLength,
	}
}

func (fetcher *GoSnapshotFetcher) inFlight() int {
	if fetcher == nil || fetcher.BatchInFlight <= 0 {
		return DefaultBatchInFlight
	}
	return NormalizeBatchInFlight(fetcher.BatchInFlight)
}

func (fetcher *GoSnapshotFetcher) timeout() time.Duration {
	if fetcher == nil || fetcher.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return fetcher.CallTimeout
}

func (fetcher *GoSnapshotFetcher) maxFieldLength() int {
	if fetcher == nil || fetcher.MaxFieldLength <= 0 {
		return maxSnapshotFieldLength
	}
	return fetcher.MaxFieldLength
}

func (fetcher *GoSnapshotFetcher) sanitizeField(value string) string {
	sanitized := sanitizeSnapshotField(value)
	limit := fetcher.maxFieldLength()
	if len(sanitized) > limit {
		sanitized = sanitized[:limit]
		for len(sanitized) > 0 && !utf8.ValidString(sanitized) {
			sanitized = sanitized[:len(sanitized)-1]
		}
	}
	return sanitized
}

func (fetcher *GoSnapshotFetcher) lookupCachedItem(id ObjectID, opts GoSnapshotOptions) (CachedCacheItem, bool) {
	if opts.IgnoreCache || fetcher == nil {
		return CachedCacheItem{}, false
	}
	if fetcher.LookupCache != nil {
		return fetcher.LookupCache(id)
	}
	if fetcher.Registry != nil {
		if cache := fetcher.Registry.Cache(id.BusName); cache != nil {
			return cache.CachedItem(id)
		}
	}
	return CachedCacheItem{}, false
}

func (fetcher *GoSnapshotFetcher) applyGeneration(gen uint64, result *GoNodeCaptureResult, expectedGen uint64) error {
	if gen != 0 {
		if expectedGen != 0 && gen != expectedGen {
			result.Generation = gen
			return fmt.Errorf("%w: expected %d, got %d", ErrSnapshotGenerationMismatch, expectedGen, gen)
		}
		if result.Generation != 0 && gen != result.Generation {
			prev := result.Generation
			result.Generation = gen
			return fmt.Errorf("%w: changed from %d to %d", ErrSnapshotGenerationMismatch, prev, gen)
		}
		result.Generation = gen
	}
	return nil
}

func (fetcher *GoSnapshotFetcher) batch(ctx context.Context, busName string, calls []DBusCall, result *GoNodeCaptureResult, expectedGen uint64) ([]DBusBatchResult, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	if len(calls) == 1 {
		vals, gen, err := fetcher.Registry.CallProvider(ctx, busName, calls[0], fetcher.timeout())
		if genErr := fetcher.applyGeneration(gen, result, expectedGen); genErr != nil {
			return []DBusBatchResult{{Values: vals, Err: err}}, genErr
		}
		return []DBusBatchResult{{Values: vals, Err: err}}, nil
	}
	results, gen, err := fetcher.Registry.BatchProvider(ctx, busName, calls, fetcher.inFlight(), fetcher.timeout())
	if genErr := fetcher.applyGeneration(gen, result, expectedGen); genErr != nil {
		return results, genErr
	}
	if err != nil {
		return results, err
	}
	return results, nil
}

// FetchNode fetches a single AT-SPI2 node snapshot using cache presence flags
// to skip redundant calls and bounded BatchProvider calls for missing fields
// and supported optional interfaces.
func (fetcher *GoSnapshotFetcher) FetchNode(ctx context.Context, id ObjectID, opts GoSnapshotOptions) (GoNodeCaptureResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	result := GoNodeCaptureResult{
		ID: id,
		Snapshot: Snapshot{
			BusName: id.BusName,
			Path:    id.Path,
		},
	}
	if fetcher == nil || fetcher.Registry == nil {
		return result, errors.New("AT-SPI snapshot fetcher registry is nil")
	}
	if !id.Valid() {
		return result, fmt.Errorf("invalid AT-SPI object ID (%q, %q)", id.BusName, id.Path)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}

	path := dbus.ObjectPath(id.Path)
	if !opts.IgnoreCache && fetcher.PrepareBusCache != nil && id.BusName != "" && id.BusName != ATSPIRegistryBusName {
		fetcher.PrepareBusCache(ctx, id.BusName)
		if err := ctx.Err(); err != nil {
			return result, err
		}
	}
	cached, hasCache := fetcher.lookupCachedItem(id, opts)

	var (
		hasName       bool
		hasDesc       bool
		hasRole       bool
		hasStates     bool
		hasChildCount bool
		hasParent     bool
		hasInterfaces bool
		hasChildren   bool
		parentID      ObjectID
	)

	if hasCache {
		if cached.Has(CacheFieldName) {
			result.Snapshot.Name = fetcher.sanitizeField(cached.Item.Name)
			hasName = true
		}
		if cached.Has(CacheFieldDescription) {
			result.Snapshot.Description = fetcher.sanitizeField(cached.Item.Description)
			hasDesc = true
		}
		if cached.Has(CacheFieldRole) {
			result.Snapshot.Role = fetcher.sanitizeField(ATSPIRoleName(cached.Item.Role))
			hasRole = true
		}
		if cached.Has(CacheFieldStates) {
			applyStateSetToSnapshot(&result.Snapshot, NewATSPIStateSet(cached.Item.States))
			hasStates = true
		}
		if cached.Has(CacheFieldChildCount) && cached.Item.ChildCount >= 0 {
			result.Snapshot.ChildCount = int(cached.Item.ChildCount)
			result.Snapshot.ChildCountKnown = true
			hasChildCount = true
		}
		if cached.Has(CacheFieldParent) {
			hasParent = true
			pid := ObjectID{BusName: cached.Item.Parent.BusName, Path: string(cached.Item.Parent.Path)}
			if pid.Valid() {
				parentID = pid
			}
		}
		if cached.Has(CacheFieldInterfaces) {
			result.Interfaces = normalizeInterfaceList(cached.Item.Interfaces)
			hasInterfaces = true
		}
		if !opts.SkipChildren && !result.Snapshot.Defunct && len(cached.Item.Children) > 0 &&
			(!hasChildCount || int32(len(cached.Item.Children)) == cached.Item.ChildCount) {
			children := make([]ObjectID, 0, len(cached.Item.Children))
			allValid := true
			for _, ref := range cached.Item.Children {
				cid := ObjectID{BusName: ref.BusName, Path: string(ref.Path)}
				if !cid.Valid() {
					allValid = false
					break
				}
				children = append(children, cid)
			}
			if allValid {
				result.Children = children
				hasChildren = true
			}
		}
	}

	// Fast path: when role, states, and interfaces are all cached and the node
	// is live with no children to fetch, coalesce core (GetAttributes) and
	// optional interface queries into a single BatchProvider call instead of two.
	fetchChildren := !opts.SkipChildren && !result.Snapshot.Defunct && !hasChildren && !(hasChildCount && result.Snapshot.ChildCount == 0)
	if hasRole && hasStates && hasInterfaces && !fetchChildren && !result.Snapshot.Defunct {
		if result.Snapshot.Autocomplete && result.Snapshot.Role != "entry" {
			result.Snapshot.Autocomplete = false
		}
		ifaceAllowed := func(iface string) bool {
			return containsInterface(result.Interfaces, iface)
		}
		isPassword := result.Snapshot.Role == "password text"
		wantBounds := opts.IncludeBounds && ifaceAllowed(ATSPIComponentIface)
		wantTextCount := !isPassword &&
			(opts.IncludeText || (opts.IncludeDocumentMetadata && isDocumentMetricRole(result.Snapshot.Role))) &&
			ifaceAllowed(ATSPITextIface)
		wantActions := (opts.IncludeActions || opts.IncludeDocumentMetadata) && ifaceAllowed(ATSPIActionIface)
		wantValue := !isPassword && (opts.IncludeValue || isSnapshotValueRole(result.Snapshot.Role)) && ifaceAllowed(ATSPIValueIface)
		wantTable := (opts.IncludeTable || opts.IncludeDocumentMetadata) &&
			(result.Snapshot.Role == "table" || result.Snapshot.Role == "tree table") &&
			ifaceAllowed(ATSPITableIface)
		wantTableCell := (opts.IncludeTable || opts.IncludeDocumentMetadata) &&
			(result.Snapshot.Role == "table cell" || result.Snapshot.Role == "column header" || result.Snapshot.Role == "row header") &&
			ifaceAllowed(ATSPITableCellIface)

		type combinedKind uint8
		const (
			combAttributes combinedKind = iota
			combExtents
			combCharCount
			combNActions
			combValueCurrent
			combValueMin
			combValueMax
			combValueMinInc
			combValueText
			combTableRows
			combTableCols
			combTableCellSpan
		)
		var kindsBuf [12]combinedKind
		var callsBuf [12]DBusCall
		kinds := kindsBuf[:0]
		calls := callsBuf[:0]
		addComb := func(kind combinedKind, method string, args ...any) {
			kinds = append(kinds, kind)
			calls = append(calls, DBusCall{
				BusName: id.BusName,
				Path:    path,
				Method:  method,
				Args:    args,
			})
		}

		addComb(combAttributes, ATSPIAccessibleGetAttributes)
		if wantBounds {
			addComb(combExtents, ATSPIComponentGetExtents, ATSPICoordScreen)
		}
		if wantTextCount {
			addComb(combCharCount, dbusPropertiesGetMethod, ATSPITextIface, atspiTextCharacterCount)
		}
		if wantActions {
			addComb(combNActions, dbusPropertiesGetMethod, ATSPIActionIface, "NActions")
		}
		if wantValue {
			addComb(combValueCurrent, dbusPropertiesGetMethod, ATSPIValueIface, "CurrentValue")
			addComb(combValueMin, dbusPropertiesGetMethod, ATSPIValueIface, "MinimumValue")
			addComb(combValueMax, dbusPropertiesGetMethod, ATSPIValueIface, "MaximumValue")
			addComb(combValueMinInc, dbusPropertiesGetMethod, ATSPIValueIface, "MinimumIncrement")
			addComb(combValueText, dbusPropertiesGetMethod, ATSPIValueIface, "Text")
		}
		if wantTable {
			addComb(combTableRows, dbusPropertiesGetMethod, ATSPITableIface, "NRows")
			addComb(combTableCols, dbusPropertiesGetMethod, ATSPITableIface, "NColumns")
		}
		if wantTableCell {
			addComb(combTableCellSpan, atspiTableCellRowColSpanMeth)
		}

		results, err := fetcher.batch(ctx, id.BusName, calls, &result, opts.ExpectedGeneration)
		if err != nil {
			return result, err
		}

		var (
			attributes  map[string]string
			objectGone  error
			serviceGone error
			actionCount int32
			valCurOK    bool
			valMinOK    bool
			valMaxOK    bool
			valMinIncOK bool
			valCur      float64
			valMin      float64
			valMax      float64
			valMinInc   float64
			valText     string
			charCountOK bool
		)
		for i, kind := range kinds {
			res := results[i]
			if res.Err != nil {
				if kind == combAttributes {
					errKind := ClassifyDBusError(res.Err)
					if errKind == DBusErrorObjectMissing {
						objectGone = WrapDBusError(res.Err)
					} else if errKind == DBusErrorServiceGone {
						serviceGone = WrapDBusError(res.Err)
					}
				}
				continue
			}
			switch kind {
			case combAttributes:
				if len(res.Values) == 1 {
					if decoded, decErr := decodeAttributesReadOnly(res.Values[0]); decErr == nil {
						attributes = decoded
					}
				}
			case combExtents:
				if rect, decErr := DecodeExtentsValues(res.Values); decErr == nil && rect.Valid() {
					result.Bounds = rect.Rectangle()
					result.BoundsValid = true
				}
			case combCharCount:
				if count, ok := decodeInt32Property(res.Values); ok && count >= 0 {
					result.Snapshot.CharacterCount = int(count)
					charCountOK = true
				}
			case combNActions:
				if count, ok := decodeInt32Property(res.Values); ok && count > 0 {
					actionCount = count
				}
			case combValueCurrent:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valCur = v
					valCurOK = true
				}
			case combValueMin:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMin = v
					valMinOK = true
				}
			case combValueMax:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMax = v
					valMaxOK = true
				}
			case combValueMinInc:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMinInc = v
					valMinIncOK = true
				}
			case combValueText:
				if v, ok := decodeStringProperty(res.Values); ok {
					valText = v
				}
			case combTableRows:
				if v, ok := decodeInt32Property(res.Values); ok && v >= 0 {
					result.Snapshot.TableRowCount = int(v)
				}
			case combTableCols:
				if v, ok := decodeInt32Property(res.Values); ok && v >= 0 {
					result.Snapshot.TableColumnCount = int(v)
				}
			case combTableCellSpan:
				if row, col, rSpan, cSpan, ok := decodeRowColumnSpan(res.Values); ok {
					result.Snapshot.TableRowIndex = int(row)
					result.Snapshot.TableColumnIndex = int(col)
					result.Snapshot.TableRowSpan = int(rSpan)
					result.Snapshot.TableColumnSpan = int(cSpan)
					result.Snapshot.TablePositionKnown = row >= 0 && col >= 0 && rSpan > 0 && cSpan > 0
				}
			}
		}

		if objectGone != nil {
			result.Snapshot.Defunct = true
			result.ChildrenUnavailable = true
			return result, objectGone
		}
		if serviceGone != nil {
			return result, serviceGone
		}

		hasExplicitSetPos := fetcher.applyAttributes(&result.Snapshot, attributes)

		if !hasExplicitSetPos && (result.Snapshot.Role == "list item" || result.Snapshot.Role == "page tab") {
			if err := fetcher.populateSetPosition(ctx, id, parentID, &result); err != nil {
				return result, err
			}
		}

		if !opts.SkipApplicationMetadata {
			if err := fetcher.populateApplicationMetadata(ctx, id, &result); err != nil {
				return result, err
			}
		}

		if valText != "" && !isPassword {
			result.Snapshot.ValueText = fetcher.sanitizeField(valText)
		}
		if valCurOK && valMinOK && valMaxOK {
			result.Snapshot.CurrentValue = valCur
			result.Snapshot.MinimumValue = valMin
			result.Snapshot.MaximumValue = valMax
			result.Snapshot.ValueKnown = true
			if valMinIncOK {
				result.Snapshot.MinimumIncrement = valMinInc
			} else {
				result.Snapshot.MinimumIncrement = (valMax - valMin) / 100.0
			}
		}

		followUpText := charCountOK && fetcher.eligibleForUnnamedDocumentTextDigest(result)
		followUpActions := actionCount > 0
		if followUpText || followUpActions {
			if err := fetcher.fetchFollowUp(ctx, id, path, followUpText, followUpActions, actionCount, &result); err != nil {
				return result, err
			}
		}
		fetcher.populateTextChildren(ctx, id, opts, hasInterfaces, &result)
		if isPassword {
			redactPasswordSnapshot(&result)
		}
		return result, nil
	}

	// Build the core batch for all fields missing from the cache.
	type coreKind uint8
	const (
		coreName coreKind = iota
		coreDescription
		coreChildCount
		coreParent
		coreRole
		coreRoleName
		coreState
		coreAttributes
		coreInterfaces
		coreChildren
	)
	var coreKindsBuf [10]coreKind
	var coreCallsBuf [10]DBusCall
	coreKinds := coreKindsBuf[:0]
	coreCalls := coreCallsBuf[:0]
	addCore := func(kind coreKind, method string, args ...any) {
		coreKinds = append(coreKinds, kind)
		coreCalls = append(coreCalls, DBusCall{
			BusName: id.BusName,
			Path:    path,
			Method:  method,
			Args:    args,
		})
	}

	if !hasName {
		addCore(coreName, dbusPropertiesGetMethod, ATSPIAccessibleIface, "Name")
	}
	if !hasDesc {
		addCore(coreDescription, dbusPropertiesGetMethod, ATSPIAccessibleIface, "Description")
	}
	if !hasChildCount {
		addCore(coreChildCount, dbusPropertiesGetMethod, ATSPIAccessibleIface, "ChildCount")
	}
	if !hasParent {
		addCore(coreParent, dbusPropertiesGetMethod, ATSPIAccessibleIface, "Parent")
	}
	if !hasRole {
		addCore(coreRole, ATSPIAccessibleGetRole)
		addCore(coreRoleName, ATSPIAccessibleGetRoleName)
	}
	if !hasStates {
		addCore(coreState, ATSPIAccessibleGetState)
	}
	addCore(coreAttributes, ATSPIAccessibleGetAttributes)
	if !hasInterfaces {
		addCore(coreInterfaces, ATSPIAccessibleGetInterfaces)
	}
	if fetchChildren {
		addCore(coreChildren, ATSPIAccessibleGetChildren)
	}

	coreResults, err := fetcher.batch(ctx, id.BusName, coreCalls, &result, opts.ExpectedGeneration)
	if err != nil {
		return result, err
	}

	var (
		roleFromID   string
		roleFromName string
		attributes   map[string]string
		objectGone   error
		serviceGone  error
	)

	for i, reqKind := range coreKinds {
		res := coreResults[i]
		if res.Err != nil {
			kind := ClassifyDBusError(res.Err)
			if kind == DBusErrorObjectMissing {
				objectGone = WrapDBusError(res.Err)
			} else if kind == DBusErrorServiceGone {
				serviceGone = WrapDBusError(res.Err)
			}
			if reqKind == coreChildren {
				result.ChildrenUnavailable = true
			}
			continue
		}
		switch reqKind {
		case coreName:
			if v, ok := decodeStringProperty(res.Values); ok {
				result.Snapshot.Name = fetcher.sanitizeField(v)
			}
		case coreDescription:
			if v, ok := decodeStringProperty(res.Values); ok {
				result.Snapshot.Description = fetcher.sanitizeField(v)
			}
		case coreChildCount:
			if v, ok := decodeInt32Property(res.Values); ok && v >= 0 {
				result.Snapshot.ChildCount = int(v)
				result.Snapshot.ChildCountKnown = true
			}
		case coreParent:
			// Parent is validated when present; root nodes may return empty refs.
			if len(res.Values) == 1 {
				if ref, decErr := DecodeObjectReference(unwrapVariant(res.Values[0])); decErr == nil && ref.Valid() {
					parentID = ref.ObjectID()
				}
			}
		case coreRole:
			if len(res.Values) == 1 {
				if code, ok := res.Values[0].(uint32); ok {
					roleFromID = ATSPIRoleName(code)
				}
			}
		case coreRoleName:
			if len(res.Values) == 1 {
				if name, ok := res.Values[0].(string); ok && strings.TrimSpace(name) != "" {
					roleFromName = name
				}
			}
		case coreState:
			if stateSet, err := DecodeStateSetValues(res.Values); err == nil {
				applyStateSetToSnapshot(&result.Snapshot, stateSet)
			}
		case coreAttributes:
			if len(res.Values) == 1 {
				if decoded, err := decodeAttributesReadOnly(res.Values[0]); err == nil {
					attributes = decoded
				}
			}
		case coreInterfaces:
			if normalized, ok := normalizeInterfaceReply(res.Values); ok {
				result.Interfaces = normalized
				hasInterfaces = true
			}
		case coreChildren:
			if len(res.Values) == 1 {
				if isEmptySliceReply(res.Values[0]) {
					continue
				}
				if refs, err := DecodeObjectReferences(res.Values[0]); err == nil {
					if len(refs) > 0 {
						children := make([]ObjectID, 0, len(refs))
						for _, ref := range refs {
							if ref.Valid() {
								children = append(children, ref.ObjectID())
							}
						}
						if len(children) > 0 {
							result.Children = children
						}
					}
				} else {
					result.ChildrenUnavailable = true
				}
			} else {
				result.ChildrenUnavailable = true
			}
		}
	}

	if objectGone != nil {
		result.Snapshot.Defunct = true
		result.ChildrenUnavailable = true
		return result, objectGone
	}
	if serviceGone != nil {
		return result, serviceGone
	}

	// Resolve role name (preferring explicit GetRoleName over role table).
	if !hasRole {
		if roleFromName != "" {
			result.Snapshot.Role = fetcher.sanitizeField(roleFromName)
		} else if roleFromID != "" {
			result.Snapshot.Role = fetcher.sanitizeField(roleFromID)
		}
	}

	// Re-apply role-dependent autocomplete refinement once role is known.
	if result.Snapshot.Autocomplete && result.Snapshot.Role != "entry" {
		result.Snapshot.Autocomplete = false
	}

	// Apply semantic attributes (heading level, live region/atomic, tags, etc.).
	hasExplicitSetPos := fetcher.applyAttributes(&result.Snapshot, attributes)

	// Defunct objects skip all optional interface queries and never emit
	// application-metadata D-Bus calls, but may still reuse cached metadata.
	if result.Snapshot.Defunct {
		result.ChildrenUnavailable = true
		fetcher.applyCachedApplicationMetadata(id.BusName, &result)
		redactPasswordSnapshot(&result)
		return result, nil
	}

	if !hasExplicitSetPos && (result.Snapshot.Role == "list item" || result.Snapshot.Role == "page tab") {
		if err := fetcher.populateSetPosition(ctx, id, parentID, &result); err != nil {
			return result, err
		}
	}

	if !opts.SkipApplicationMetadata {
		if err := fetcher.populateApplicationMetadata(ctx, id, &result); err != nil {
			return result, err
		}
	}

	// Optional interfaces batch.
	// Only query an optional interface when the object's interface list (if known)
	// includes it, or when the provider registry has not marked it unsupported.
	ifaceAllowed := func(iface string) bool {
		if hasInterfaces {
			return containsInterface(result.Interfaces, iface)
		}
		return fetcher.Registry.InterfaceCapability(id.BusName, iface) != InterfaceCapabilityUnsupported
	}

	isPassword := result.Snapshot.Role == "password text"
	wantBounds := opts.IncludeBounds && ifaceAllowed(ATSPIComponentIface)
	wantTextCount := !isPassword &&
		(opts.IncludeText || (opts.IncludeDocumentMetadata && isDocumentMetricRole(result.Snapshot.Role))) &&
		ifaceAllowed(ATSPITextIface)
	wantActions := (opts.IncludeActions || opts.IncludeDocumentMetadata) && ifaceAllowed(ATSPIActionIface)
	wantValue := !isPassword && (opts.IncludeValue || isSnapshotValueRole(result.Snapshot.Role)) && ifaceAllowed(ATSPIValueIface)
	wantTable := (opts.IncludeTable || opts.IncludeDocumentMetadata) &&
		(result.Snapshot.Role == "table" || result.Snapshot.Role == "tree table") &&
		ifaceAllowed(ATSPITableIface)
	wantTableCell := (opts.IncludeTable || opts.IncludeDocumentMetadata) &&
		(result.Snapshot.Role == "table cell" || result.Snapshot.Role == "column header" || result.Snapshot.Role == "row header") &&
		ifaceAllowed(ATSPITableCellIface)

	type optKind uint8
	const (
		optExtents optKind = iota
		optCharCount
		optNActions
		optValueCurrent
		optValueMin
		optValueMax
		optValueMinInc
		optValueText
		optTableRows
		optTableCols
		optTableCellSpan
	)
	var optKindsBuf [11]optKind
	var optCallsBuf [11]DBusCall
	optKinds := optKindsBuf[:0]
	optCalls := optCallsBuf[:0]
	addOpt := func(kind optKind, method string, args ...any) {
		optKinds = append(optKinds, kind)
		optCalls = append(optCalls, DBusCall{
			BusName: id.BusName,
			Path:    path,
			Method:  method,
			Args:    args,
		})
	}

	if wantBounds {
		addOpt(optExtents, ATSPIComponentGetExtents, ATSPICoordScreen)
	}
	if wantTextCount {
		addOpt(optCharCount, dbusPropertiesGetMethod, ATSPITextIface, atspiTextCharacterCount)
	}
	if wantActions {
		addOpt(optNActions, dbusPropertiesGetMethod, ATSPIActionIface, "NActions")
	}
	if wantValue {
		addOpt(optValueCurrent, dbusPropertiesGetMethod, ATSPIValueIface, "CurrentValue")
		addOpt(optValueMin, dbusPropertiesGetMethod, ATSPIValueIface, "MinimumValue")
		addOpt(optValueMax, dbusPropertiesGetMethod, ATSPIValueIface, "MaximumValue")
		addOpt(optValueMinInc, dbusPropertiesGetMethod, ATSPIValueIface, "MinimumIncrement")
		addOpt(optValueText, dbusPropertiesGetMethod, ATSPIValueIface, "Text")
	}
	if wantTable {
		addOpt(optTableRows, dbusPropertiesGetMethod, ATSPITableIface, "NRows")
		addOpt(optTableCols, dbusPropertiesGetMethod, ATSPITableIface, "NColumns")
	}
	if wantTableCell {
		addOpt(optTableCellSpan, atspiTableCellRowColSpanMeth)
	}

	if len(optCalls) > 0 {
		optResults, err := fetcher.batch(ctx, id.BusName, optCalls, &result, result.Generation)
		if err != nil {
			return result, err
		}

		var (
			actionCount  int32
			valCurOK     bool
			valMinOK     bool
			valMaxOK     bool
			valMinIncOK  bool
			valCur       float64
			valMin       float64
			valMax       float64
			valMinInc    float64
			valText      string
			charCountOK  bool
			tableRowRead bool
			tableColRead bool
		)

		for i, reqKind := range optKinds {
			res := optResults[i]
			if res.Err != nil {
				// InvalidArgs / UnknownProperty are per-call misses; never poison
				// the interface capability for them.
				continue
			}
			switch reqKind {
			case optExtents:
				if rect, err := DecodeExtentsValues(res.Values); err == nil && rect.Valid() {
					result.Bounds = rect.Rectangle()
					result.BoundsValid = true
				}
			case optCharCount:
				if count, ok := decodeInt32Property(res.Values); ok && count >= 0 {
					result.Snapshot.CharacterCount = int(count)
					charCountOK = true
				}
			case optNActions:
				if count, ok := decodeInt32Property(res.Values); ok && count > 0 {
					actionCount = count
				}
			case optValueCurrent:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valCur = v
					valCurOK = true
				}
			case optValueMin:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMin = v
					valMinOK = true
				}
			case optValueMax:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMax = v
					valMaxOK = true
				}
			case optValueMinInc:
				if v, ok := decodeFloat64Property(res.Values); ok {
					valMinInc = v
					valMinIncOK = true
				}
			case optValueText:
				if v, ok := decodeStringProperty(res.Values); ok {
					valText = v
				}
			case optTableRows:
				if v, ok := decodeInt32Property(res.Values); ok && v >= 0 {
					result.Snapshot.TableRowCount = int(v)
					tableRowRead = true
				}
			case optTableCols:
				if v, ok := decodeInt32Property(res.Values); ok && v >= 0 {
					result.Snapshot.TableColumnCount = int(v)
					tableColRead = true
				}
			case optTableCellSpan:
				if row, col, rSpan, cSpan, ok := decodeRowColumnSpan(res.Values); ok {
					result.Snapshot.TableRowIndex = int(row)
					result.Snapshot.TableColumnIndex = int(col)
					result.Snapshot.TableRowSpan = int(rSpan)
					result.Snapshot.TableColumnSpan = int(cSpan)
					result.Snapshot.TablePositionKnown = row >= 0 && col >= 0 && rSpan > 0 && cSpan > 0
				}
			}
		}

		_ = tableRowRead
		_ = tableColRead

		if valText != "" && !isPassword {
			result.Snapshot.ValueText = fetcher.sanitizeField(valText)
		}
		if valCurOK && valMinOK && valMaxOK {
			result.Snapshot.CurrentValue = valCur
			result.Snapshot.MinimumValue = valMin
			result.Snapshot.MaximumValue = valMax
			result.Snapshot.ValueKnown = true
			if valMinIncOK {
				result.Snapshot.MinimumIncrement = valMinInc
			} else {
				result.Snapshot.MinimumIncrement = (valMax - valMin) / 100.0
			}
		}

		followUpText := charCountOK && fetcher.eligibleForUnnamedDocumentTextDigest(result)
		followUpActions := actionCount > 0
		if followUpText || followUpActions {
			if err := fetcher.fetchFollowUp(ctx, id, path, followUpText, followUpActions, actionCount, &result); err != nil {
				return result, err
			}
		}
	}

	fetcher.populateTextChildren(ctx, id, opts, hasInterfaces, &result)
	if isPassword {
		redactPasswordSnapshot(&result)
	}
	return result, nil
}

func (fetcher *GoSnapshotFetcher) populateTextChildren(ctx context.Context, id ObjectID, opts GoSnapshotOptions, hasInterfaces bool, result *GoNodeCaptureResult) {
	if opts.SkipChildren || (!opts.IncludeDocumentMetadata && !opts.IncludeText) {
		return
	}
	if result.Snapshot.Defunct || result.Snapshot.Role == "password text" {
		return
	}
	if result.Snapshot.CharacterCount <= 0 {
		return
	}
	hasChildren := len(result.Children) > 0 || (result.Snapshot.ChildCountKnown && result.Snapshot.ChildCount > 0)
	if !hasChildren || !hasInterfaces || !containsInterface(result.Interfaces, ATSPIHypertextIface) {
		return
	}
	textClient := NewGoTextClient(fetcher.Registry)
	textClient.CallTimeout = fetcher.timeout()
	links, err := textClient.FetchHypertextLinks(ctx, id)
	if err != nil || len(links) == 0 {
		return
	}
	result.Snapshot.TextChildren = BuildTextChildren(links)
}

func (fetcher *GoSnapshotFetcher) fetchFollowUp(ctx context.Context, id ObjectID, path dbus.ObjectPath, followUpText, followUpActions bool, actionCount int32, result *GoNodeCaptureResult) error {
	var (
		callsBuf    [4]DBusCall
		followCalls = callsBuf[:0]
		textCallIdx = -1
		actionStart = -1
		actionLimit int
	)
	needed := 0
	if followUpText {
		needed++
	}
	if followUpActions {
		actionLimit = int(actionCount)
		if actionLimit > maxSnapshotActionInspectCount {
			actionLimit = maxSnapshotActionInspectCount
		}
		needed += actionLimit
	}
	if needed > len(callsBuf) {
		pooled := acquireDBusCalls(needed)
		defer releaseDBusCalls(pooled)
		followCalls = (*pooled)[:0]
	}
	if followUpText {
		textCallIdx = len(followCalls)
		followCalls = append(followCalls, DBusCall{
			BusName: id.BusName,
			Path:    path,
			Method:  ATSPITextGetText,
			Args:    []any{int32(0), int32(result.Snapshot.CharacterCount)},
		})
	}
	if followUpActions {
		actionStart = len(followCalls)
		for i := 0; i < actionLimit; i++ {
			followCalls = append(followCalls, DBusCall{
				BusName: id.BusName,
				Path:    path,
				Method:  atspiActionGetNameMethod,
				Args:    []any{int32(i)},
			})
		}
	}

	followResults, err := fetcher.batch(ctx, id.BusName, followCalls, result, result.Generation)
	if err != nil {
		return err
	}

	if textCallIdx >= 0 && followResults[textCallIdx].Err == nil && len(followResults[textCallIdx].Values) == 1 {
		if content, ok := followResults[textCallIdx].Values[0].(string); ok {
			if utf8.ValidString(content) && utf8.RuneCountInString(content) == result.Snapshot.CharacterCount {
				result.DocumentTextDigest = computeUnnamedDocumentTextDigest(content)
				if result.Snapshot.Role == "heading" {
					result.Snapshot.Text = fetcher.sanitizeField(content)
				}
			}
		}
	}

	if followUpActions {
		isAnchor := result.Snapshot.HTMLTag == "a"
		sawDoDefault := false
		for i := 0; i < actionLimit; i++ {
			res := followResults[actionStart+i]
			if res.Err != nil || len(res.Values) != 1 {
				continue
			}
			name, ok := res.Values[0].(string)
			if !ok {
				continue
			}
			if priority := documentActionDirectPriority(name, isAnchor); priority > 0 {
				result.Snapshot.SupportsClick = true
				break
			}
			if isAnchor && strings.EqualFold(name, "doDefault") {
				sawDoDefault = true
			}
		}
		if !result.Snapshot.SupportsClick && sawDoDefault && len(result.Children) > 0 {
			labelled, err := fetcher.anchorHasClickLabel(ctx, id.BusName, result.Children, result)
			if err != nil {
				return err
			}
			result.Snapshot.SupportsClick = labelled
		}
	}
	return nil
}

func (fetcher *GoSnapshotFetcher) applyAppMetadata(result *GoNodeCaptureResult, meta GoApplicationMetadata) {
	if meta.ApplicationName != "" {
		result.Snapshot.ApplicationName = fetcher.sanitizeField(meta.ApplicationName)
	}
	if meta.ToolkitName != "" {
		result.Snapshot.ToolkitName = fetcher.sanitizeField(meta.ToolkitName)
	}
	if meta.ApplicationVersion != "" {
		result.ApplicationVersion = fetcher.sanitizeField(meta.ApplicationVersion)
	}
	if meta.ApplicationPID > 0 {
		result.Snapshot.ApplicationPID = meta.ApplicationPID
	}
	if meta.ApplicationProcess != "" {
		result.Snapshot.ApplicationProcess = fetcher.sanitizeField(meta.ApplicationProcess)
	}
}

func (fetcher *GoSnapshotFetcher) applyCachedApplicationMetadata(busName string, result *GoNodeCaptureResult) bool {
	if fetcher == nil || result.Generation == 0 {
		return false
	}
	fetcher.appMu.Lock()
	entry, ok := fetcher.appCache[busName]
	fetcher.appMu.Unlock()
	if !ok || entry.generation != result.Generation {
		return false
	}
	fetcher.applyAppMetadata(result, entry.meta)
	return true
}

// populateApplicationMetadata populates Snapshot.ApplicationName,
// Snapshot.ToolkitName, and GoNodeCaptureResult.ApplicationVersion once per
// provider generation, falling back to ATSPIRootPath when GetApplication is
// unavailable or returns a cross-bus/invalid reference.
func (fetcher *GoSnapshotFetcher) populateApplicationMetadata(ctx context.Context, id ObjectID, result *GoNodeCaptureResult) error {
	if fetcher.applyCachedApplicationMetadata(id.BusName, result) {
		return nil
	}

	appObj := ObjectID{BusName: id.BusName, Path: ATSPIRootPath}
	transientFailure := false

	if id.Path != ATSPIRootPath {
		var getAppCallBuf [1]DBusCall
		getAppCallBuf[0] = DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  ATSPIAccessibleGetApplication,
		}
		appRefResults, err := fetcher.batch(ctx, id.BusName, getAppCallBuf[:], result, result.Generation)
		if err != nil {
			if errors.Is(err, ErrSnapshotGenerationMismatch) || ctx.Err() != nil {
				return err
			}
			if errors.Is(err, ErrProviderHung) || errors.Is(err, ErrDBusUnanswered) {
				return nil
			}
			transientFailure = true
		} else if len(appRefResults) == 1 && appRefResults[0].Err == nil && len(appRefResults[0].Values) == 1 {
			if ref, decErr := DecodeObjectReference(unwrapVariant(appRefResults[0].Values[0])); decErr == nil && ref.Valid() && ref.BusName == id.BusName {
				appObj = ref.ObjectID()
			}
		} else if len(appRefResults) == 1 && appRefResults[0].Err != nil {
			kind := ClassifyDBusError(appRefResults[0].Err)
			if kind == DBusErrorServiceGone || kind == DBusErrorUnanswered {
				transientFailure = true
			}
		}
	}

	type appPropKind uint8
	const (
		appPropName appPropKind = iota
		appPropToolkitName
		appPropVersion
	)
	appPath := dbus.ObjectPath(appObj.Path)
	var kindsBuf [3]appPropKind
	var callsBuf [3]DBusCall
	kinds := kindsBuf[:0]
	calls := callsBuf[:0]
	addReq := func(kind appPropKind, iface, prop string) {
		kinds = append(kinds, kind)
		calls = append(calls, DBusCall{
			BusName: id.BusName,
			Path:    appPath,
			Method:  dbusPropertiesGetMethod,
			Args:    []any{iface, prop},
		})
	}

	meta := GoApplicationMetadata{Object: appObj}
	if id.Path == appObj.Path && result.Snapshot.Name != "" {
		meta.ApplicationName = result.Snapshot.Name
	} else {
		addReq(appPropName, ATSPIAccessibleIface, "Name")
	}
	addReq(appPropToolkitName, ATSPIApplicationIface, "ToolkitName")
	addReq(appPropVersion, ATSPIApplicationIface, "Version")

	propResults, err := fetcher.batch(ctx, id.BusName, calls, result, result.Generation)
	if err != nil {
		if errors.Is(err, ErrSnapshotGenerationMismatch) || ctx.Err() != nil {
			return err
		}
		return nil
	}

	for i, reqKind := range kinds {
		res := propResults[i]
		if res.Err != nil {
			kind := ClassifyDBusError(res.Err)
			if kind == DBusErrorServiceGone || kind == DBusErrorUnanswered {
				transientFailure = true
			}
			continue
		}
		val, ok := decodeStringProperty(res.Values)
		if !ok {
			continue
		}
		switch reqKind {
		case appPropName:
			meta.ApplicationName = val
		case appPropToolkitName:
			meta.ToolkitName = val
		case appPropVersion:
			meta.ApplicationVersion = val
		}
	}

	if shared := fetcher.Registry.sharedCaller(); shared != nil && id.BusName != "" && id.BusName != ATSPIRegistryBusName {
		pidCtx, pidCancel := context.WithTimeout(ctx, fetcher.timeout())
		pidVals, pidErr := shared.Call(pidCtx, DBusCall{
			BusName: DBusDaemonBusName,
			Path:    dbus.ObjectPath(DBusDaemonPath),
			Method:  DBusDaemonInterface + ".GetConnectionUnixProcessID",
			Args:    []any{id.BusName},
		})
		pidCancel()
		if pidErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			kind := ClassifyDBusError(pidErr)
			if kind == DBusErrorServiceGone || kind == DBusErrorUnanswered {
				transientFailure = true
			}
		} else if len(pidVals) == 1 {
			if pid, ok := unwrapVariant(pidVals[0]).(uint32); ok && pid > 0 {
				meta.ApplicationPID = int(pid)
				meta.ApplicationProcess = readProcessComm(meta.ApplicationPID)
			}
		}
	}

	if !transientFailure && result.Generation != 0 {
		fetcher.appMu.Lock()
		if fetcher.appCache == nil {
			fetcher.appCache = make(map[string]cachedAppMetadata)
		}
		if prev, ok := fetcher.appCache[id.BusName]; !ok || result.Generation >= prev.generation {
			fetcher.appCache[id.BusName] = cachedAppMetadata{
				generation: result.Generation,
				meta:       meta,
			}
		}
		fetcher.appMu.Unlock()
	}

	fetcher.applyAppMetadata(result, meta)
	return nil
}

// anchorHasClickLabel implements Chromium's rule: only an anchor whose direct
// passive static/text child exposes clickAncestor establishes SupportsClick
// from a doDefault action.
func (fetcher *GoSnapshotFetcher) anchorHasClickLabel(ctx context.Context, busName string, children []ObjectID, result *GoNodeCaptureResult) (bool, error) {
	limit := len(children)
	if limit > maxSnapshotAnchorChildInspect {
		limit = maxSnapshotAnchorChildInspect
	}
	if limit == 0 {
		return false, nil
	}
	callsPooled := acquireDBusCalls(limit * 3)
	defer releaseDBusCalls(callsPooled)
	calls := (*callsPooled)[:0]
	for i := 0; i < limit; i++ {
		childPath := dbus.ObjectPath(children[i].Path)
		calls = append(calls,
			DBusCall{BusName: busName, Path: childPath, Method: ATSPIAccessibleGetRole},
			DBusCall{BusName: busName, Path: childPath, Method: ATSPIAccessibleGetState},
			DBusCall{BusName: busName, Path: childPath, Method: dbusPropertiesGetMethod, Args: []any{ATSPIActionIface, "NActions"}},
		)
	}
	results, err := fetcher.batch(ctx, busName, calls, result, result.Generation)
	if err != nil {
		return false, err
	}
	type anchorClickCandidate struct {
		id    ObjectID
		count int
	}
	var candBuf [maxSnapshotAnchorChildInspect]anchorClickCandidate
	candidates := candBuf[:0]
	totalNameCalls := 0
	for i := 0; i < limit; i++ {
		base := i * 3
		roleRes, stateRes, actRes := results[base], results[base+1], results[base+2]
		if roleRes.Err != nil || stateRes.Err != nil || actRes.Err != nil {
			continue
		}
		if len(roleRes.Values) != 1 {
			continue
		}
		roleCode, ok := roleRes.Values[0].(uint32)
		if !ok || (roleCode != ATSPIRoleStatic && roleCode != ATSPIRoleText) {
			continue
		}
		states, err := DecodeStateSetValues(stateRes.Values)
		if err != nil || states.Has(ATSPIStateFocusable) || states.Has(ATSPIStateEditable) {
			continue
		}
		nActions, ok := decodeInt32Property(actRes.Values)
		if !ok || nActions <= 0 {
			continue
		}
		n := int(nActions)
		if n > maxSnapshotChildActionInspect {
			n = maxSnapshotChildActionInspect
		}
		candidates = append(candidates, anchorClickCandidate{id: children[i], count: n})
		totalNameCalls += n
	}
	if len(candidates) == 0 {
		return false, nil
	}
	nameCallsPooled := acquireDBusCalls(totalNameCalls)
	defer releaseDBusCalls(nameCallsPooled)
	nameCalls := (*nameCallsPooled)[:0]
	for _, c := range candidates {
		childPath := dbus.ObjectPath(c.id.Path)
		for a := 0; a < c.count; a++ {
			nameCalls = append(nameCalls, DBusCall{
				BusName: busName,
				Path:    childPath,
				Method:  atspiActionGetNameMethod,
				Args:    []any{int32(a)},
			})
		}
	}
	nameResults, err := fetcher.batch(ctx, busName, nameCalls, result, result.Generation)
	if err != nil {
		return false, err
	}
	for _, res := range nameResults {
		if res.Err != nil || len(res.Values) != 1 {
			continue
		}
		if name, ok := res.Values[0].(string); ok && strings.EqualFold(name, "clickAncestor") {
			return true, nil
		}
	}
	return false, nil
}

func (fetcher *GoSnapshotFetcher) eligibleForUnnamedDocumentTextDigest(result GoNodeCaptureResult) bool {
	s := result.Snapshot
	if s.Name != "" || s.Editable || s.CharacterCount <= 0 || s.CharacterCount > fetcher.maxFieldLength() {
		return false
	}
	if s.ChildCountKnown && s.ChildCount > 0 {
		return false
	}
	if len(result.Children) > 0 {
		return false
	}
	switch s.Role {
	case "paragraph", "static", "text", "heading":
		return true
	default:
		return false
	}
}

// computeUnnamedDocumentTextDigest matches origin/testing's SHA-256 digest
// contract over raw valid UTF-8 text of an unnamed non-editable document leaf.
func computeUnnamedDocumentTextDigest(text string) [32]byte {
	if text == "" || !utf8.ValidString(text) {
		return [32]byte{}
	}
	return sha256.Sum256([]byte(text))
}

// populateSetPosition derives PositionInSet and SetSize from the parent
// container for list items and page tabs when the provider omits explicit
// posinset/setsize attributes, matching cthulhu_capture_set_position.
func (fetcher *GoSnapshotFetcher) populateSetPosition(ctx context.Context, id, parentID ObjectID, result *GoNodeCaptureResult) error {
	if !parentID.Valid() {
		var parentCall [1]DBusCall
		parentCall[0] = DBusCall{
			BusName: id.BusName,
			Path:    dbus.ObjectPath(id.Path),
			Method:  dbusPropertiesGetMethod,
			Args:    []any{ATSPIAccessibleIface, "Parent"},
		}
		res, err := fetcher.batch(ctx, id.BusName, parentCall[:], result, result.Generation)
		if err != nil {
			if errors.Is(err, ErrSnapshotGenerationMismatch) || ctx.Err() != nil {
				return err
			}
			return nil
		}
		if len(res) != 1 || res[0].Err != nil || len(res[0].Values) != 1 {
			return nil
		}
		ref, decErr := DecodeObjectReference(unwrapVariant(res[0].Values[0]))
		if decErr != nil || !ref.Valid() {
			return nil
		}
		parentID = ref.ObjectID()
	}
	if !parentID.Valid() || parentID.BusName != id.BusName {
		return nil
	}
	parentPath := dbus.ObjectPath(parentID.Path)
	var calls [3]DBusCall
	calls[0] = DBusCall{BusName: id.BusName, Path: parentPath, Method: ATSPIAccessibleGetRole}
	calls[1] = DBusCall{BusName: id.BusName, Path: parentPath, Method: dbusPropertiesGetMethod, Args: []any{ATSPIAccessibleIface, "ChildCount"}}
	calls[2] = DBusCall{BusName: id.BusName, Path: dbus.ObjectPath(id.Path), Method: ATSPIAccessibleGetIndexInParent}
	results, err := fetcher.batch(ctx, id.BusName, calls[:], result, result.Generation)
	if err != nil {
		if errors.Is(err, ErrSnapshotGenerationMismatch) || ctx.Err() != nil {
			return err
		}
		return nil
	}
	if len(results) != 3 || results[0].Err != nil || results[1].Err != nil || results[2].Err != nil {
		return nil
	}
	if len(results[0].Values) != 1 {
		return nil
	}
	parentRoleCode, ok := results[0].Values[0].(uint32)
	if !ok {
		return nil
	}
	switch result.Snapshot.Role {
	case "list item":
		if parentRoleCode != ATSPIRoleList && parentRoleCode != ATSPIRoleListBox {
			return nil
		}
	case "page tab":
		if parentRoleCode != ATSPIRolePageTabList {
			return nil
		}
	default:
		return nil
	}
	count, ok := decodeInt32Property(results[1].Values)
	if !ok || count <= 0 {
		return nil
	}
	index, ok := decodeInt32Property(results[2].Values)
	if !ok || index < 0 || index >= count {
		return nil
	}
	result.Snapshot.PositionInSet = int(index) + 1
	result.Snapshot.SetSize = int(count)
	return nil
}

func (fetcher *GoSnapshotFetcher) applyAttributes(snapshot *Snapshot, attributes map[string]string) bool {
	if len(attributes) == 0 {
		return false
	}
	if tag, ok := attributes["tag"]; ok && tag != "" {
		snapshot.HTMLTag = fetcher.sanitizeField(tag)
	}
	if id, ok := attributes["id"]; ok && id != "" {
		snapshot.ElementID = fetcher.sanitizeField(id)
	}
	if xmlRoles, ok := attributes["xml-roles"]; ok && xmlRoles != "" {
		snapshot.XMLRoles = fetcher.sanitizeField(xmlRoles)
	}
	if display, ok := attributes["display"]; ok && display != "" {
		snapshot.Display = fetcher.sanitizeField(display)
	}
	if attributes["explicit-name"] == "true" {
		snapshot.ExplicitName = true
	}
	if attributes["layout-guess"] == "true" {
		snapshot.LayoutTable = true
	}
	if containerLive, ok := attributes["container-live"]; ok {
		switch containerLive {
		case "off", "polite", "assertive":
			snapshot.LiveRegion = true
			snapshot.LivePoliteness = containerLive
		}
	}
	// Chromium publishes atomic=false on ordinary descendants; only explicit
	// atomic=true marks a live container atomic.
	if attributes["atomic"] == "true" {
		snapshot.LiveAtomic = true
	} else if attributes["atomic"] == "false" {
		snapshot.LiveAtomic = false
	}
	if snapshot.Role == "heading" {
		if level := parsePositiveIntAttr(attributes["level"]); level >= 1 && level <= 9 {
			snapshot.HeadingLevel = level
		}
	}
	if hasSetPositionRole(snapshot.Role) {
		posStr, hasPos := attributes["posinset"]
		sizeStr, hasSize := attributes["setsize"]
		if hasPos || hasSize {
			pos := parsePositiveIntAttr(posStr)
			size := parsePositiveIntAttr(sizeStr)
			if pos > 0 && pos <= size {
				snapshot.PositionInSet = pos
				snapshot.SetSize = size
			}
			return true
		}
	}
	return false
}

func applyStateSetToSnapshot(snapshot *Snapshot, states ATSPIStateSet) {
	snapshot.StatesKnown = true
	snapshot.Visible = states.Has(ATSPIStateVisible)
	snapshot.Showing = states.Has(ATSPIStateShowing)
	snapshot.Active = states.Has(ATSPIStateActive)
	snapshot.Autocomplete = states.Has(ATSPIStateSupportsAutocompletion) && states.Has(ATSPIStateSingleLine) &&
		(snapshot.Role == "" || snapshot.Role == "entry")
	snapshot.Focusable = states.Has(ATSPIStateFocusable)
	snapshot.Focused = states.Has(ATSPIStateFocused)
	snapshot.HasPopup = states.Has(ATSPIStateHasPopup)
	snapshot.Checkable = states.Has(ATSPIStateCheckable)
	snapshot.Checked = states.Has(ATSPIStateChecked) || states.Has(ATSPIStatePressed)
	snapshot.Defunct = states.Has(ATSPIStateDefunct)
	snapshot.Editable = states.Has(ATSPIStateEditable)
	snapshot.Expandable = states.Has(ATSPIStateExpandable) || states.Has(ATSPIStateExpanded)
	snapshot.Expanded = states.Has(ATSPIStateExpanded)
	snapshot.Indeterminate = states.Has(ATSPIStateIndeterminate)
	snapshot.Invalid = states.Has(ATSPIStateInvalidEntry) || states.Has(ATSPIStateInvalid)
	snapshot.Multiselectable = states.Has(ATSPIStateMultiselectable)
	snapshot.ReadOnly = states.Has(ATSPIStateReadOnly)
	snapshot.Required = states.Has(ATSPIStateRequired)
	snapshot.Selected = states.Has(ATSPIStateSelected)
	snapshot.Sensitive = states.Has(ATSPIStateSensitive)
	snapshot.SensitiveKnown = true
	snapshot.Visited = states.Has(ATSPIStateVisited)
}

func redactPasswordSnapshot(result *GoNodeCaptureResult) {
	result.Snapshot.Text = ""
	result.Snapshot.ValueText = ""
	result.Snapshot.SelectionText = ""
	result.Snapshot.CaretCharacter = ""
	result.Snapshot.TextBeforeCaret = ""
	result.Snapshot.BrailleLine = ""
	result.Snapshot.TextCaretKnown = false
	result.DocumentTextDigest = [32]byte{}
}

func documentActionDirectPriority(name string, anchor bool) int {
	switch {
	case strings.EqualFold(name, "click"):
		return 1
	case strings.EqualFold(name, "click-ancestor"):
		return 2
	case strings.EqualFold(name, "press"):
		return 3
	case strings.EqualFold(name, "jump"):
		return 4
	case strings.EqualFold(name, "open"):
		return 5
	case strings.EqualFold(name, "activate"):
		return 6
	case anchor && strings.EqualFold(name, "clickAncestor"):
		return 7
	default:
		return 0
	}
}

func isDocumentMetricRole(role string) bool {
	switch role {
	case "paragraph", "heading", "link", "list item", "math", "static",
		"column header", "row header", "table cell", "table row",
		"entry", "text", "section", "article",
		"description term", "description value",
		"document email", "document frame", "document presentation",
		"document spreadsheet", "document text", "document web",
		"block quote", "description list", "form", "footer", "header",
		"landmark", "log", "list", "marquee", "panel", "table", "tree", "tree table":
		return true
	default:
		return false
	}
}

func isSnapshotValueRole(role string) bool {
	switch role {
	case "dial", "progress bar", "scroll bar", "slider", "spin button", "split pane":
		return true
	default:
		return false
	}
}

func hasSetPositionRole(role string) bool {
	switch role {
	case "list item", "tree item", "menu item", "check menu item",
		"radio menu item", "page tab", "radio button":
		return true
	default:
		return false
	}
}

func parsePositiveIntAttr(raw string) int {
	if raw == "" || raw[0] < '0' || raw[0] > '9' {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

func normalizeInterfaceList(interfaces []string) []string {
	if len(interfaces) == 0 {
		return nil
	}
	if len(interfaces) <= 16 {
		out := make([]string, 0, len(interfaces))
		for _, iface := range interfaces {
			trimmed := strings.TrimSpace(iface)
			if trimmed == "" {
				continue
			}
			dup := false
			for _, prev := range out {
				if prev == trimmed {
					dup = true
					break
				}
			}
			if !dup {
				out = append(out, trimmed)
			}
		}
		return out
	}
	out := make([]string, 0, len(interfaces))
	seen := make(map[string]struct{}, len(interfaces))
	for _, iface := range interfaces {
		trimmed := strings.TrimSpace(iface)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func containsInterface(interfaces []string, target string) bool {
	for _, iface := range interfaces {
		if iface == target {
			return true
		}
	}
	return false
}

func decodeStringProperty(values []any) (string, bool) {
	if len(values) != 1 {
		return "", false
	}
	v, ok := unwrapVariant(values[0]).(string)
	return v, ok
}

func decodeInt32Property(values []any) (int32, bool) {
	if len(values) != 1 {
		return 0, false
	}
	return asInt32(unwrapVariant(values[0]))
}

func decodeFloat64Property(values []any) (float64, bool) {
	if len(values) != 1 {
		return 0, false
	}
	switch v := unwrapVariant(values[0]).(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int32:
		return float64(v), true
	case uint32:
		return float64(v), true
	case int64:
		return float64(v), true
	default:
		return 0, false
	}
}

func decodeAttributesReadOnly(raw any) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	switch attrs := raw.(type) {
	case map[string]string:
		if len(attrs) == 0 {
			return nil, nil
		}
		return attrs, nil
	case map[string]any:
		if len(attrs) == 0 {
			return nil, nil
		}
		return DecodeAttributes(raw)
	default:
		return DecodeAttributes(raw)
	}
}

func isEmptySliceReply(raw any) bool {
	switch list := raw.(type) {
	case nil:
		return true
	case []any:
		return len(list) == 0
	case [][]any:
		return len(list) == 0
	case []DBusObjRef:
		return len(list) == 0
	default:
		return false
	}
}

func normalizeInterfaceReply(values []any) ([]string, bool) {
	if len(values) != 1 {
		return nil, false
	}
	switch list := values[0].(type) {
	case []string:
		if len(list) == 0 {
			return nil, true
		}
		return normalizeInterfaceList(list), true
	case []any:
		if len(list) == 0 {
			return nil, true
		}
		var scratch [16]string
		var tmp []string
		if len(list) <= len(scratch) {
			tmp = scratch[:0]
		} else {
			tmp = make([]string, 0, len(list))
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			tmp = append(tmp, s)
		}
		return normalizeInterfaceList(tmp), true
	default:
		return nil, false
	}
}

func decodeStringSliceReply(values []any) ([]string, bool) {
	if len(values) != 1 {
		return nil, false
	}
	switch list := values[0].(type) {
	case []string:
		if len(list) == 0 {
			return nil, true
		}
		return append([]string(nil), list...), true
	case []any:
		if len(list) == 0 {
			return nil, true
		}
		out := make([]string, 0, len(list))
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func readProcessComm(pid int) string {
	if pid <= 0 {
		return ""
	}
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(content))
}

func decodeRowColumnSpan(values []any) (row, col, rowSpan, colSpan int32, ok bool) {
	if len(values) == 1 {
		if tuple, isTuple := values[0].([]any); isTuple {
			values = tuple
		}
	}
	switch len(values) {
	case 5:
		// AT-SPI2 TableCell.GetRowColumnSpan returns (biiii):
		// (success, row, column, row_extents, column_extents).
		success, isBool := values[0].(bool)
		if !isBool || !success {
			return 0, 0, 0, 0, false
		}
		r, rOK := asInt32(values[1])
		c, cOK := asInt32(values[2])
		rs, rsOK := asInt32(values[3])
		cs, csOK := asInt32(values[4])
		if !rOK || !cOK || !rsOK || !csOK {
			return 0, 0, 0, 0, false
		}
		return r, c, rs, cs, true
	case 4:
		r, rOK := asInt32(values[0])
		c, cOK := asInt32(values[1])
		rs, rsOK := asInt32(values[2])
		cs, csOK := asInt32(values[3])
		if !rOK || !cOK || !rsOK || !csOK {
			return 0, 0, 0, 0, false
		}
		return r, c, rs, cs, true
	default:
		return 0, 0, 0, 0, false
	}
}
