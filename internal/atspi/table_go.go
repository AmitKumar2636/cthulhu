// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/godbus/dbus/v5"
)

// GoTableSummary holds the dimensions and selected row/column indices of an
// org.a11y.atspi.Table accessible.
type GoTableSummary struct {
	Rows            int
	Columns         int
	SelectedRows    []int
	SelectedColumns []int
}

// GoTableCellInfo holds normalized coordinates, spans, and sanitized row/column
// header labels for a single table cell.
type GoTableCellInfo struct {
	Row          int
	Column       int
	RowSpan      int
	ColumnSpan   int
	RowHeader    string
	ColumnHeader string
}

// GoTableClient performs pure-Go org.a11y.atspi.Table and TableCell queries
// backed by a *ProviderRegistry or a direct DBusCaller.
type GoTableClient struct {
	Registry    *ProviderRegistry
	Caller      DBusCaller
	CallTimeout time.Duration
}

// NewGoTableClient constructs a GoTableClient with package defaults.
func NewGoTableClient(caller DBusCaller) *GoTableClient {
	return &GoTableClient{
		Caller:      caller,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

// NewGoTableClientWithRegistry constructs a GoTableClient routing calls
// through registry so P2P transports, capability caching, hung cooldowns, and
// generation tracking apply.
func NewGoTableClientWithRegistry(registry *ProviderRegistry) *GoTableClient {
	return &GoTableClient{
		Registry:    registry,
		CallTimeout: DefaultDBusCallTimeout,
	}
}

func (c *GoTableClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoTableClient) call(ctx context.Context, call DBusCall) ([]any, error) {
	if c == nil {
		return nil, errors.New("AT-SPI Go table client is nil")
	}
	return callProviderOrCaller(ctx, c.Registry, c.Caller, c.timeout(), call)
}

// ReadTableSummary reads NRows, NColumns, SelectedRows, and SelectedColumns
// for id.
//
// GTK TreeView quirk: when a widget with role "list" or "tree" exposes the
// Table interface, selection is read from Table.GetSelectedRows rather than
// counting selected cells or querying the Selection interface.
func (c *GoTableClient) ReadTableSummary(ctx context.Context, id ObjectID) (GoTableSummary, error) {
	if c == nil {
		return GoTableSummary{}, errors.New("AT-SPI Go table client is nil")
	}
	if !id.Valid() {
		return GoTableSummary{}, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	path := dbus.ObjectPath(id.Path)
	rows, err := c.readTableDim(ctx, id.BusName, path, "NRows")
	if err != nil {
		return GoTableSummary{}, err
	}
	cols, err := c.readTableDim(ctx, id.BusName, path, "NColumns")
	if err != nil {
		return GoTableSummary{}, err
	}

	// Probe role to detect GTK TreeView ("list"/"tree") exposing Table.
	// Regardless of role, Table.GetSelectedRows is the authoritative row
	// selection source and avoids enumerating potentially huge cell grids.
	gtkTreeView := false
	if roleValues, roleErr := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    path,
		Method:  ATSPIAccessibleGetRole,
	}); roleErr != nil {
		kind := ClassifyDBusError(roleErr)
		if kind != DBusErrorUnsupported && kind != DBusErrorInvalidArgs && kind != DBusErrorObjectMissing {
			return GoTableSummary{}, roleErr
		}
	} else if len(roleValues) == 1 {
		if roleCode, ok := roleValues[0].(uint32); ok {
			gtkTreeView = roleCode == ATSPIRoleList || roleCode == ATSPIRoleTree
		}
	}

	selectedRows, err := c.readSelectedIndices(ctx, id.BusName, path, ATSPITableGetSelectedRows, "Table.GetSelectedRows", rows)
	if err != nil {
		return GoTableSummary{}, err
	}
	var selectedCols []int
	if !gtkTreeView {
		selectedCols, err = c.readSelectedIndices(ctx, id.BusName, path, ATSPITableGetSelectedColumns, "Table.GetSelectedColumns", cols)
		if err != nil {
			return GoTableSummary{}, err
		}
	}

	return GoTableSummary{
		Rows:            rows,
		Columns:         cols,
		SelectedRows:    selectedRows,
		SelectedColumns: selectedCols,
	}, nil
}

func (c *GoTableClient) readTableDim(ctx context.Context, busName string, path dbus.ObjectPath, prop string) (int, error) {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPITableIface, prop},
	})
	if err != nil {
		return 0, err
	}
	dim, ok := decodeInt32Property(values)
	if !ok {
		return 0, fmt.Errorf("%w: Table.%s returned unexpected value", ErrWireMalformed, prop)
	}
	if dim < 0 {
		return 0, fmt.Errorf("%w: negative Table.%s %d", ErrWireMalformed, prop, dim)
	}
	return int(dim), nil
}

func (c *GoTableClient) readSelectedIndices(ctx context.Context, busName string, path dbus.ObjectPath, method, label string, limit int) ([]int, error) {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  method,
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs {
			return nil, nil
		}
		return nil, err
	}
	raw, err := decodeInt32SliceReply(values, label)
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]int, 0, len(raw))
	for _, v := range raw {
		if v < 0 {
			return nil, fmt.Errorf("%w: %s returned negative index %d", ErrWireMalformed, label, v)
		}
		idx := int(v)
		if limit > 0 && idx >= limit {
			continue
		}
		if limit == 0 {
			continue
		}
		out = append(out, idx)
	}
	if len(out) == 0 {
		return nil, nil
	}
	sort.Ints(out)
	dedup := out[:1]
	for _, idx := range out[1:] {
		if idx != dedup[len(dedup)-1] {
			dedup = append(dedup, idx)
		}
	}
	return dedup, nil
}

// GetCellAt returns the accessible ObjectID at (row, col) via
// Table.GetAccessibleAt. A null AT-SPI reference returns ErrObjectNotFound.
func (c *GoTableClient) GetCellAt(ctx context.Context, id ObjectID, row, col int) (ObjectID, error) {
	if c == nil {
		return ObjectID{}, errors.New("AT-SPI Go table client is nil")
	}
	if !id.Valid() {
		return ObjectID{}, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if row < 0 || row > math.MaxInt32 || col < 0 || col > math.MaxInt32 {
		return ObjectID{}, fmt.Errorf("%w: invalid cell coordinates (%d, %d)", ErrWireMalformed, row, col)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  ATSPITableGetAccessibleAt,
		Args:    []any{int32(row), int32(col)},
	})
	if err != nil {
		return ObjectID{}, err
	}
	return decodeNonNullObjectID(values, "Table.GetAccessibleAt")
}

// ReadCellInfo reads span coordinates and sanitized row/column header names
// for the cell at (row, col). It prefers TableCell.GetRowColumnSpan on cellID
// when valid, falling back to Table.GetRowExtentAt / GetColumnExtentAt.
func (c *GoTableClient) ReadCellInfo(ctx context.Context, tableID, cellID ObjectID, row, col int) (GoTableCellInfo, error) {
	if c == nil {
		return GoTableCellInfo{}, errors.New("AT-SPI Go table client is nil")
	}
	if !tableID.Valid() {
		return GoTableCellInfo{}, fmt.Errorf("%w: invalid table object ID %q/%q", ErrWireMalformed, tableID.BusName, tableID.Path)
	}
	if cellID != (ObjectID{}) && !cellID.Valid() {
		return GoTableCellInfo{}, fmt.Errorf("%w: invalid cell object ID %q/%q", ErrWireMalformed, cellID.BusName, cellID.Path)
	}
	if row < 0 || row > math.MaxInt32 || col < 0 || col > math.MaxInt32 {
		return GoTableCellInfo{}, fmt.Errorf("%w: invalid cell coordinates (%d, %d)", ErrWireMalformed, row, col)
	}
	if ctx == nil {
		ctx = context.Background()
	}

	info := GoTableCellInfo{
		Row:        row,
		Column:     col,
		RowSpan:    1,
		ColumnSpan: 1,
	}
	spanResolved := false
	if cellID.Valid() {
		spanValues, err := c.call(ctx, DBusCall{
			BusName: cellID.BusName,
			Path:    dbus.ObjectPath(cellID.Path),
			Method:  atspiTableCellRowColSpanMeth,
		})
		if err != nil {
			kind := ClassifyDBusError(err)
			if kind == DBusErrorServiceGone || kind == DBusErrorUnanswered || kind == DBusErrorMalformed {
				return GoTableCellInfo{}, err
			}
		} else {
			r, cc, rs, cs, ok := decodeRowColumnSpan(spanValues)
			if !ok {
				return GoTableCellInfo{}, fmt.Errorf("%w: TableCell.GetRowColumnSpan returned unexpected payload", ErrWireMalformed)
			}
			if r >= 0 && cc >= 0 && rs > 0 && cs > 0 {
				info.Row = int(r)
				info.Column = int(cc)
				info.RowSpan = int(rs)
				info.ColumnSpan = int(cs)
				spanResolved = true
			}
		}
	}

	tablePath := dbus.ObjectPath(tableID.Path)
	if !spanResolved {
		if extent, err := c.readExtent(ctx, tableID.BusName, tablePath, ATSPITableGetRowExtentAt, info.Row, info.Column); err != nil {
			return GoTableCellInfo{}, err
		} else if extent > 0 {
			info.RowSpan = extent
		}
		if extent, err := c.readExtent(ctx, tableID.BusName, tablePath, ATSPITableGetColumnExtentAt, info.Row, info.Column); err != nil {
			return GoTableCellInfo{}, err
		} else if extent > 0 {
			info.ColumnSpan = extent
		}
	}

	rowHeader, err := c.readHeaderName(ctx, tableID.BusName, tablePath, ATSPITableGetRowHeader, "Table.GetRowHeader", info.Row)
	if err != nil {
		return GoTableCellInfo{}, err
	}
	colHeader, err := c.readHeaderName(ctx, tableID.BusName, tablePath, ATSPITableGetColumnHeader, "Table.GetColumnHeader", info.Column)
	if err != nil {
		return GoTableCellInfo{}, err
	}
	info.RowHeader = rowHeader
	info.ColumnHeader = colHeader
	return info, nil
}

func (c *GoTableClient) readExtent(ctx context.Context, busName string, path dbus.ObjectPath, method string, row, col int) (int, error) {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  method,
		Args:    []any{int32(row), int32(col)},
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs || kind == DBusErrorObjectMissing {
			return 0, nil
		}
		return 0, err
	}
	if len(values) != 1 {
		return 0, fmt.Errorf("%w: %s returned %d values, want 1", ErrWireMalformed, method, len(values))
	}
	extent, ok := asInt32(unwrapVariant(values[0]))
	if !ok {
		return 0, fmt.Errorf("%w: %s returned type %T, want int32", ErrWireMalformed, method, values[0])
	}
	if extent < 0 {
		return 0, fmt.Errorf("%w: %s returned negative extent %d", ErrWireMalformed, method, extent)
	}
	return int(extent), nil
}

func (c *GoTableClient) readHeaderName(ctx context.Context, busName string, path dbus.ObjectPath, method, label string, index int) (string, error) {
	values, err := c.call(ctx, DBusCall{
		BusName: busName,
		Path:    path,
		Method:  method,
		Args:    []any{int32(index)},
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs || kind == DBusErrorObjectMissing {
			return "", nil
		}
		return "", err
	}
	headerID, err := decodeNonNullObjectID(values, label)
	if err != nil {
		if errors.Is(err, ErrObjectNotFound) {
			return "", nil
		}
		return "", err
	}
	nameValues, err := c.call(ctx, DBusCall{
		BusName: headerID.BusName,
		Path:    dbus.ObjectPath(headerID.Path),
		Method:  dbusPropertiesGetMethod,
		Args:    []any{ATSPIAccessibleIface, "Name"},
	})
	if err != nil {
		kind := ClassifyDBusError(err)
		if kind == DBusErrorUnsupported || kind == DBusErrorInvalidArgs || kind == DBusErrorObjectMissing {
			return "", nil
		}
		return "", err
	}
	name, ok := decodeStringProperty(nameValues)
	if !ok {
		return "", fmt.Errorf("%w: %s Accessible.Name returned unexpected value", ErrWireMalformed, label)
	}
	return sanitizeSnapshotField(name), nil
}

// IsRowSelected reports whether row is selected via Table.IsRowSelected.
func (c *GoTableClient) IsRowSelected(ctx context.Context, id ObjectID, row int) (bool, error) {
	return c.callIndexBool(ctx, id, ATSPITableIsRowSelected, "Table.IsRowSelected", row)
}

// IsColumnSelected reports whether col is selected via Table.IsColumnSelected.
func (c *GoTableClient) IsColumnSelected(ctx context.Context, id ObjectID, col int) (bool, error) {
	return c.callIndexBool(ctx, id, ATSPITableIsColumnSelected, "Table.IsColumnSelected", col)
}

func (c *GoTableClient) callIndexBool(ctx context.Context, id ObjectID, method, label string, index int) (bool, error) {
	if c == nil {
		return false, errors.New("AT-SPI Go table client is nil")
	}
	if !id.Valid() {
		return false, fmt.Errorf("%w: invalid object ID %q/%q", ErrWireMalformed, id.BusName, id.Path)
	}
	if index < 0 || index > math.MaxInt32 {
		return false, fmt.Errorf("%w: invalid table index %d", ErrWireMalformed, index)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	values, err := c.call(ctx, DBusCall{
		BusName: id.BusName,
		Path:    dbus.ObjectPath(id.Path),
		Method:  method,
		Args:    []any{int32(index)},
	})
	if err != nil {
		return false, err
	}
	return decodeBoolReply(values, label)
}

// FilterVisibleTableColumns returns the indices of table columns visible for
// GUI reading. Qt keeps hidden columns in org.a11y.atspi.Table; matching
// Orca's get_showing_cells_in_same_row and Cthulhu's table capture, only
// columns whose showing flag is true (and, when headers is non-empty, whose
// header presence flag is true) are included.
func FilterVisibleTableColumns(headers, showing []bool) []int {
	if len(showing) == 0 {
		return nil
	}
	limit := len(showing)
	hasHeaders := len(headers) > 0
	if hasHeaders && len(headers) < limit {
		limit = len(headers)
	}
	visible := make([]int, 0, limit)
	for i := 0; i < limit; i++ {
		if !showing[i] {
			continue
		}
		if hasHeaders && !headers[i] {
			continue
		}
		visible = append(visible, i)
	}
	return visible
}
