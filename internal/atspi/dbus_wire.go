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

	"github.com/godbus/dbus/v5"
)

// AT-SPI2 bus and interface constants verified against at-spi-constants.h and
// the installed at-spi2-core 2.62 interface introspection data.
const (
	ATSPIBusService = "org.a11y.Bus"
	ATSPIBusPath    = "/org/a11y/bus"
	ATSPIBusIface   = "org.a11y.Bus"

	ATSPIRegistryBusName = "org.a11y.atspi.Registry"
	ATSPIRegistryPath    = "/org/a11y/atspi/registry"
	ATSPIRegistryIface   = "org.a11y.atspi.Registry"

	ATSPIRootPath = "/org/a11y/atspi/accessible/root"

	ATSPIAccessibleIface    = "org.a11y.atspi.Accessible"
	ATSPIApplicationIface   = "org.a11y.atspi.Application"
	ATSPIComponentIface     = "org.a11y.atspi.Component"
	ATSPIActionIface        = "org.a11y.atspi.Action"
	ATSPITextIface          = "org.a11y.atspi.Text"
	ATSPIEditableTextIface  = "org.a11y.atspi.EditableText"
	ATSPIValueIface         = "org.a11y.atspi.Value"
	ATSPITableIface         = "org.a11y.atspi.Table"
	ATSPITableCellIface     = "org.a11y.atspi.TableCell"
	ATSPISelectionIface     = "org.a11y.atspi.Selection"
	ATSPIHypertextIface     = "org.a11y.atspi.Hypertext"
	ATSPIHyperlinkIface     = "org.a11y.atspi.Hyperlink"
	ATSPIDocumentIface      = "org.a11y.atspi.Document"
	ATSPIImageIface         = "org.a11y.atspi.Image"
	ATSPIRelationIface      = "org.a11y.atspi.Relation"
	ATSPISocketIface        = "org.a11y.atspi.Socket"
	ATSPIEventInterfaceBase = "org.a11y.atspi.Event."

	ATSPIRegistryRegisterEvent   = ATSPIRegistryIface + ".RegisterEvent"
	ATSPIRegistryDeregisterEvent = ATSPIRegistryIface + ".DeregisterEvent"
	ATSPIRegistryRegistered      = ATSPIRegistryIface + ".GetRegisteredEvents"

	ATSPIAccessibleGetChildren      = ATSPIAccessibleIface + ".GetChildren"
	ATSPIAccessibleGetChildAtIndex  = ATSPIAccessibleIface + ".GetChildAtIndex"
	ATSPIAccessibleGetIndexInParent = ATSPIAccessibleIface + ".GetIndexInParent"
	ATSPIAccessibleGetRole          = ATSPIAccessibleIface + ".GetRole"
	ATSPIAccessibleGetRoleName      = ATSPIAccessibleIface + ".GetRoleName"
	ATSPIAccessibleGetLocalizedRole = ATSPIAccessibleIface + ".GetLocalizedRoleName"
	ATSPIAccessibleGetState         = ATSPIAccessibleIface + ".GetState"
	ATSPIAccessibleGetAttributes    = ATSPIAccessibleIface + ".GetAttributes"
	ATSPIAccessibleGetRelationSet   = ATSPIAccessibleIface + ".GetRelationSet"
	ATSPIAccessibleGetApplication   = ATSPIAccessibleIface + ".GetApplication"
	ATSPIAccessibleGetInterfaces    = ATSPIAccessibleIface + ".GetInterfaces"
	ATSPIApplicationBusAddress      = ATSPIApplicationIface + ".GetApplicationBusAddress"
	ATSPIApplicationGetLocale       = ATSPIApplicationIface + ".GetLocale"
	ATSPIComponentGetExtents        = ATSPIComponentIface + ".GetExtents"
	ATSPIComponentGetPosition       = ATSPIComponentIface + ".GetPosition"
	ATSPIComponentGetSize           = ATSPIComponentIface + ".GetSize"
	ATSPIComponentContains          = ATSPIComponentIface + ".Contains"
	ATSPIComponentGetAtPoint        = ATSPIComponentIface + ".GetAccessibleAtPoint"
	ATSPIComponentGrabFocus         = ATSPIComponentIface + ".GrabFocus"
	ATSPIComponentScrollTo          = ATSPIComponentIface + ".ScrollTo"
	ATSPIComponentScrollToPoint     = ATSPIComponentIface + ".ScrollToPoint"
	ATSPITextGetText                = ATSPITextIface + ".GetText"
	ATSPITextGetStringAtOffset      = ATSPITextIface + ".GetStringAtOffset"
	ATSPITextGetTextAtOffset        = ATSPITextIface + ".GetTextAtOffset"
	ATSPITextGetTextBeforeOffset    = ATSPITextIface + ".GetTextBeforeOffset"
	ATSPITextGetTextAfterOffset     = ATSPITextIface + ".GetTextAfterOffset"
	ATSPITextGetCharacterCount      = ATSPITextIface + ".GetCharacterCount"
	ATSPITextGetCaretOffset         = ATSPITextIface + ".GetCaretOffset"
	ATSPITextSetCaretOffset         = ATSPITextIface + ".SetCaretOffset"
	ATSPITextGetCharacterAtOffset   = ATSPITextIface + ".GetCharacterAtOffset"
	ATSPITextGetAttributeValue      = ATSPITextIface + ".GetAttributeValue"
	ATSPITextGetAttributes          = ATSPITextIface + ".GetAttributes"
	ATSPITextGetDefaultAttributes   = ATSPITextIface + ".GetDefaultAttributes"
	ATSPITextGetCharacterExtents    = ATSPITextIface + ".GetCharacterExtents"
	ATSPITextGetRangeExtents        = ATSPITextIface + ".GetRangeExtents"
	ATSPITextGetOffsetAtPoint       = ATSPITextIface + ".GetOffsetAtPoint"
	ATSPITextGetNSelections         = ATSPITextIface + ".GetNSelections"
	ATSPITextGetSelection           = ATSPITextIface + ".GetSelection"
	ATSPITextAddSelection           = ATSPITextIface + ".AddSelection"
	ATSPITextRemoveSelection        = ATSPITextIface + ".RemoveSelection"
	ATSPITextSetSelection           = ATSPITextIface + ".SetSelection"
	ATSPITextGetBoundedRanges       = ATSPITextIface + ".GetBoundedRanges"
	ATSPITextGetAttributeRun        = ATSPITextIface + ".GetAttributeRun"
	ATSPITextGetDefaultAttributeSet = ATSPITextIface + ".GetDefaultAttributeSet"
	ATSPITextScrollSubstringTo      = ATSPITextIface + ".ScrollSubstringTo"
	ATSPITextScrollSubstringToPoint = ATSPITextIface + ".ScrollSubstringToPoint"
	ATSPIDocumentGetLocale          = ATSPIDocumentIface + ".GetLocale"
	ATSPIDocumentGetAttributeValue  = ATSPIDocumentIface + ".GetAttributeValue"
	ATSPIDocumentGetAttributes      = ATSPIDocumentIface + ".GetAttributes"
	ATSPIDocumentGetTextSelections  = ATSPIDocumentIface + ".GetTextSelections"
	ATSPIDocumentSetTextSelections  = ATSPIDocumentIface + ".SetTextSelections"
	ATSPIHypertextGetNLinks         = ATSPIHypertextIface + ".GetNLinks"
	ATSPIHypertextGetLink           = ATSPIHypertextIface + ".GetLink"
	ATSPIHypertextGetLinkIndex      = ATSPIHypertextIface + ".GetLinkIndex"
	ATSPITableGetAccessibleAt       = ATSPITableIface + ".GetAccessibleAt"
	ATSPITableGetIndexAt            = ATSPITableIface + ".GetIndexAt"
	ATSPITableGetRowAtIndex         = ATSPITableIface + ".GetRowAtIndex"
	ATSPITableGetColumnAtIndex      = ATSPITableIface + ".GetColumnAtIndex"
	ATSPITableGetRowDescription     = ATSPITableIface + ".GetRowDescription"
	ATSPITableGetColumnDescription  = ATSPITableIface + ".GetColumnDescription"
	ATSPITableGetRowExtentAt        = ATSPITableIface + ".GetRowExtentAt"
	ATSPITableGetColumnExtentAt     = ATSPITableIface + ".GetColumnExtentAt"
	ATSPITableGetRowHeader          = ATSPITableIface + ".GetRowHeader"
	ATSPITableGetColumnHeader       = ATSPITableIface + ".GetColumnHeader"
	ATSPITableGetSelectedRows       = ATSPITableIface + ".GetSelectedRows"
	ATSPITableGetSelectedColumns    = ATSPITableIface + ".GetSelectedColumns"
	ATSPITableIsRowSelected         = ATSPITableIface + ".IsRowSelected"
	ATSPITableIsColumnSelected      = ATSPITableIface + ".IsColumnSelected"
	ATSPITableIsSelected            = ATSPITableIface + ".IsSelected"
	ATSPITableAddRowSelection       = ATSPITableIface + ".AddRowSelection"
	ATSPITableAddColumnSelection    = ATSPITableIface + ".AddColumnSelection"
	ATSPITableRemoveRowSelection    = ATSPITableIface + ".RemoveRowSelection"
	ATSPITableRemoveColumnSelection = ATSPITableIface + ".RemoveColumnSelection"
	ATSPITableGetRowColumnExtents   = ATSPITableIface + ".GetRowColumnExtentsAtIndex"
	ATSPICacheAddAccessible         = CacheInterface + ".AddAccessible"
	ATSPICacheRemoveAccessible      = CacheInterface + ".RemoveAccessible"
	ATSPICacheReady                 = CacheInterface + ".Ready"
)

// AT-SPI coordinate types.
const (
	ATSPICoordScreen  uint32 = 0
	ATSPICoordWindow  uint32 = 1
	ATSPICoordParent  uint32 = 2
	ATSPICoordLastDef uint32 = 3
)

// AT-SPI text boundary types.
const (
	ATSPITextBoundaryChar          uint32 = 0
	ATSPITextBoundaryWordStart     uint32 = 1
	ATSPITextBoundaryWordEnd       uint32 = 2
	ATSPITextBoundarySentenceStart uint32 = 3
	ATSPITextBoundarySentenceEnd   uint32 = 4
	ATSPITextBoundaryLineStart     uint32 = 5
	ATSPITextBoundaryLineEnd       uint32 = 6
	ATSPITextBoundaryLastDefined   uint32 = 7
)

// AT-SPI text granularity values.
const (
	ATSPITextGranularityChar      uint32 = 0
	ATSPITextGranularityWord      uint32 = 1
	ATSPITextGranularitySentence  uint32 = 2
	ATSPITextGranularityLine      uint32 = 3
	ATSPITextGranularityParagraph uint32 = 4
)

// AT-SPI live region values.
const (
	ATSPILiveNone      uint32 = 0
	ATSPILivePolite    uint32 = 1
	ATSPILiveAssertive uint32 = 2
)

// AT-SPI object roles from atspi-constants.h (AtspiRole).
const (
	ATSPIRoleInvalid uint32 = iota
	ATSPIRoleAcceleratorLabel
	ATSPIRoleAlert
	ATSPIRoleAnimation
	ATSPIRoleArrow
	ATSPIRoleCalendar
	ATSPIRoleCanvas
	ATSPIRoleCheckBox
	ATSPIRoleCheckMenuItem
	ATSPIRoleColorChooser
	ATSPIRoleColumnHeader
	ATSPIRoleComboBox
	ATSPIRoleDateEditor
	ATSPIRoleDesktopIcon
	ATSPIRoleDesktopFrame
	ATSPIRoleDial
	ATSPIRoleDialog
	ATSPIRoleDirectoryPane
	ATSPIRoleDrawingArea
	ATSPIRoleFileChooser
	ATSPIRoleFiller
	ATSPIRoleFocusTraversable
	ATSPIRoleFontChooser
	ATSPIRoleFrame
	ATSPIRoleGlassPane
	ATSPIRoleHTMLContainer
	ATSPIRoleIcon
	ATSPIRoleImage
	ATSPIRoleInternalFrame
	ATSPIRoleLabel
	ATSPIRoleLayeredPane
	ATSPIRoleList
	ATSPIRoleListItem
	ATSPIRoleMenu
	ATSPIRoleMenuBar
	ATSPIRoleMenuItem
	ATSPIRoleOptionPane
	ATSPIRolePageTab
	ATSPIRolePageTabList
	ATSPIRolePanel
	ATSPIRolePasswordText
	ATSPIRolePopupMenu
	ATSPIRoleProgressBar
	ATSPIRoleButton
	ATSPIRoleRadioButton
	ATSPIRoleRadioMenuItem
	ATSPIRoleRootPane
	ATSPIRoleRowHeader
	ATSPIRoleScrollBar
	ATSPIRoleScrollPane
	ATSPIRoleSeparator
	ATSPIRoleSlider
	ATSPIRoleSpinButton
	ATSPIRoleSplitPane
	ATSPIRoleStatusBar
	ATSPIRoleTable
	ATSPIRoleTableCell
	ATSPIRoleTableColumnHeader
	ATSPIRoleTableRowHeader
	ATSPIRoleTearoffMenuItem
	ATSPIRoleTerminal
	ATSPIRoleText
	ATSPIRoleToggleButton
	ATSPIRoleToolBar
	ATSPIRoleToolTip
	ATSPIRoleTree
	ATSPIRoleTreeTable
	ATSPIRoleUnknown
	ATSPIRoleViewport
	ATSPIRoleWindow
	ATSPIRoleExtended
	ATSPIRoleHeader
	ATSPIRoleFooter
	ATSPIRoleParagraph
	ATSPIRoleRuler
	ATSPIRoleApplication
	ATSPIRoleAutocomplete
	ATSPIRoleEditbar
	ATSPIRoleEmbedded
	ATSPIRoleEntry
	ATSPIRoleChart
	ATSPIRoleCaption
	ATSPIRoleDocumentFrame
	ATSPIRoleHeading
	ATSPIRolePage
	ATSPIRoleSection
	ATSPIRoleRedundantObject
	ATSPIRoleForm
	ATSPIRoleLink
	ATSPIRoleInputMethodWindow
	ATSPIRoleTableRow
	ATSPIRoleTreeItem
	ATSPIRoleDocumentSpreadsheet
	ATSPIRoleDocumentPresentation
	ATSPIRoleDocumentText
	ATSPIRoleDocumentWeb
	ATSPIRoleDocumentEmail
	ATSPIRoleComment
	ATSPIRoleListBox
	ATSPIRoleGrouping
	ATSPIRoleImageMap
	ATSPIRoleNotification
	ATSPIRoleInfoBar
	ATSPIRoleLevelBar
	ATSPIRoleTitleBar
	ATSPIRoleBlockQuote
	ATSPIRoleAudio
	ATSPIRoleVideo
	ATSPIRoleDefinition
	ATSPIRoleArticle
	ATSPIRoleLandmark
	ATSPIRoleLog
	ATSPIRoleMarquee
	ATSPIRoleMath
	ATSPIRoleRating
	ATSPIRoleTimer
	ATSPIRoleStatic
	ATSPIRoleMathFraction
	ATSPIRoleMathRoot
	ATSPIRoleSubscript
	ATSPIRoleSuperscript
	ATSPIRoleDescriptionList
	ATSPIRoleDescriptionTerm
	ATSPIRoleDescriptionValue
	ATSPIRoleFootnote
	ATSPIRoleContentDeletion
	ATSPIRoleContentInsertion
	ATSPIRoleMark
	ATSPIRoleSuggestion
	ATSPIRolePushButtonMenu
	ATSPIRoleSwitch
	ATSPIRoleLastDefined
)

const (
	// ATSPIRoleCount includes the sentinel LAST_DEFINED entry.
	ATSPIRoleCount = ATSPIRoleLastDefined + 1
	// ATSPIRolePushButton is the historical alias for ATSPIRoleButton.
	ATSPIRolePushButton = ATSPIRoleButton
)

// AT-SPI states from atspi-constants.h (AtspiStateType).
const (
	ATSPIStateInvalid uint32 = iota
	ATSPIStateActive
	ATSPIStateArmed
	ATSPIStateBusy
	ATSPIStateChecked
	ATSPIStateCollapsed
	ATSPIStateDefunct
	ATSPIStateEditable
	ATSPIStateEnabled
	ATSPIStateExpandable
	ATSPIStateExpanded
	ATSPIStateFocusable
	ATSPIStateFocused
	ATSPIStateHasTooltip
	ATSPIStateHorizontal
	ATSPIStateIconified
	ATSPIStateModal
	ATSPIStateMultiLine
	ATSPIStateMultiselectable
	ATSPIStateOpaque
	ATSPIStatePressed
	ATSPIStateResizable
	ATSPIStateSelectable
	ATSPIStateSelected
	ATSPIStateSensitive
	ATSPIStateShowing
	ATSPIStateSingleLine
	ATSPIStateStale
	ATSPIStateTransient
	ATSPIStateVertical
	ATSPIStateVisible
	ATSPIStateManagesDescendants
	ATSPIStateIndeterminate
	ATSPIStateRequired
	ATSPIStateTruncated
	ATSPIStateAnimated
	ATSPIStateInvalidEntry
	ATSPIStateSupportsAutocompletion
	ATSPIStateSelectableText
	ATSPIStateIsDefault
	ATSPIStateVisited
	ATSPIStateCheckable
	ATSPIStateHasPopup
	ATSPIStateReadOnly
	ATSPIStateLastDefined
)

const (
	// ATSPIStateCount includes the sentinel LAST_DEFINED entry.
	ATSPIStateCount = ATSPIStateLastDefined + 1
	// ATSPIStateDefault is the historical alias for ATSPIStateIsDefault.
	ATSPIStateDefault = ATSPIStateIsDefault
)

// AT-SPI relations from atspi-constants.h (AtspiRelationType).
const (
	ATSPIRelationNull uint32 = iota
	ATSPIRelationLabelFor
	ATSPIRelationLabelledBy
	ATSPIRelationControllerFor
	ATSPIRelationControlledBy
	ATSPIRelationMemberOf
	ATSPIRelationTooltipFor
	ATSPIRelationNodeChildOf
	ATSPIRelationNodeParentOf
	ATSPIRelationExtended
	ATSPIRelationFlowsTo
	ATSPIRelationFlowsFrom
	ATSPIRelationSubwindowOf
	ATSPIRelationEmbeds
	ATSPIRelationEmbeddedBy
	ATSPIRelationPopupFor
	ATSPIRelationParentWindowOf
	ATSPIRelationDescriptionFor
	ATSPIRelationDescribedBy
	ATSPIRelationDetails
	ATSPIRelationDetailsFor
	ATSPIRelationErrorMessage
	ATSPIRelationErrorFor
	ATSPIRelationLastDefined
)

const (
	ATSPIRelationCount = ATSPIRelationLastDefined + 1
	// ATSPIRelationValidCount excludes the LAST_DEFINED sentinel.
	ATSPIRelationValidCount = ATSPIRelationLastDefined
)

// ATSPIRoleNames is indexed by AtspiRole values 0..131. The final entry is the
// LAST_DEFINED sentinel. Values outside the table degrade to "unknown".
var ATSPIRoleNames = [...]string{
	"invalid",
	"accelerator label",
	"alert",
	"animation",
	"arrow",
	"calendar",
	"canvas",
	"check box",
	"check menu item",
	"color chooser",
	"column header",
	"combo box",
	"date editor",
	"desktop icon",
	"desktop frame",
	"dial",
	"dialog",
	"directory pane",
	"drawing area",
	"file chooser",
	"filler",
	"focus traversable",
	"font chooser",
	"frame",
	"glass pane",
	"html container",
	"icon",
	"image",
	"internal frame",
	"label",
	"layered pane",
	"list",
	"list item",
	"menu",
	"menu bar",
	"menu item",
	"option pane",
	"page tab",
	"page tab list",
	"panel",
	"password text",
	"popup menu",
	"progress bar",
	"button",
	"radio button",
	"radio menu item",
	"root pane",
	"row header",
	"scroll bar",
	"scroll pane",
	"separator",
	"slider",
	"spin button",
	"split pane",
	"status bar",
	"table",
	"table cell",
	"table column header",
	"table row header",
	"tearoff menu item",
	"terminal",
	"text",
	"toggle button",
	"tool bar",
	"tool tip",
	"tree",
	"tree table",
	"unknown",
	"viewport",
	"window",
	"extended",
	"header",
	"footer",
	"paragraph",
	"ruler",
	"application",
	"autocomplete",
	"editbar",
	"embedded",
	"entry",
	"chart",
	"caption",
	"document frame",
	"heading",
	"page",
	"section",
	"redundant object",
	"form",
	"link",
	"input method window",
	"table row",
	"tree item",
	"document spreadsheet",
	"document presentation",
	"document text",
	"document web",
	"document email",
	"comment",
	"list box",
	"grouping",
	"image map",
	"notification",
	"info bar",
	"level bar",
	"title bar",
	"block quote",
	"audio",
	"video",
	"definition",
	"article",
	"landmark",
	"log",
	"marquee",
	"math",
	"rating",
	"timer",
	"static",
	"math fraction",
	"math root",
	"subscript",
	"superscript",
	"description list",
	"description term",
	"description value",
	"footnote",
	"content deletion",
	"content insertion",
	"mark",
	"suggestion",
	"push button menu",
	"switch",
	"last defined",
}

// ATSPIStateNickNames is indexed by AtspiStateType values 0..43. These are the
// spellings libatspi uses in event filter names and state-changed details.
var ATSPIStateNickNames = [...]string{
	"invalid",
	"active",
	"armed",
	"busy",
	"checked",
	"collapsed",
	"defunct",
	"editable",
	"enabled",
	"expandable",
	"expanded",
	"focusable",
	"focused",
	"has-tooltip",
	"horizontal",
	"iconified",
	"modal",
	"multi-line",
	"multiselectable",
	"opaque",
	"pressed",
	"resizable",
	"selectable",
	"selected",
	"sensitive",
	"showing",
	"single-line",
	"stale",
	"transient",
	"vertical",
	"visible",
	"manages-descendants",
	"indeterminate",
	"required",
	"truncated",
	"animated",
	"invalid-entry",
	"supports-autocompletion",
	"selectable-text",
	"is-default",
	"visited",
	"checkable",
	"has-popup",
	"read-only",
}

// ATSPIStateNames is the human-readable state name table. Values outside the
// table degrade to "invalid".
var ATSPIStateNames = [...]string{
	"invalid",
	"active",
	"armed",
	"busy",
	"checked",
	"collapsed",
	"defunct",
	"editable",
	"enabled",
	"expandable",
	"expanded",
	"focusable",
	"focused",
	"has tooltip",
	"horizontal",
	"iconified",
	"modal",
	"multi line",
	"multiselectable",
	"opaque",
	"pressed",
	"resizable",
	"selectable",
	"selected",
	"sensitive",
	"showing",
	"single line",
	"stale",
	"transient",
	"vertical",
	"visible",
	"manages descendants",
	"indeterminate",
	"required",
	"truncated",
	"animated",
	"invalid entry",
	"supports autocompletion",
	"selectable text",
	"is default",
	"visited",
	"checkable",
	"has popup",
	"read only",
}

// ATSPIRelationNames is indexed by AtspiRelationType values 0..22.
var ATSPIRelationNames = [...]string{
	"null",
	"label for",
	"labelled by",
	"controller for",
	"controlled by",
	"member of",
	"tooltip for",
	"node child of",
	"node parent of",
	"extended",
	"flows to",
	"flows from",
	"subwindow of",
	"embeds",
	"embedded by",
	"popup for",
	"parent window of",
	"description for",
	"described by",
	"details",
	"details for",
	"error message",
	"error for",
}

// ATSPIRoleName returns the display name for an AT-SPI role. Unknown roles
// safely degrade to "unknown".
func ATSPIRoleName(role uint32) string {
	if uint64(role) < uint64(len(ATSPIRoleNames)) {
		return ATSPIRoleNames[role]
	}
	return "unknown"
}

// ATSPIStateNickName returns libatspi's hyphenated state nick. Unknown states
// safely degrade to "invalid".
func ATSPIStateNickName(state uint32) string {
	if uint64(state) < uint64(len(ATSPIStateNickNames)) {
		return ATSPIStateNickNames[state]
	}
	return "invalid"
}

// ATSPIStateName returns a human-readable state name. Unknown states safely
// degrade to "invalid".
func ATSPIStateName(state uint32) string {
	if uint64(state) < uint64(len(ATSPIStateNames)) {
		return ATSPIStateNames[state]
	}
	return "invalid"
}

// ParseATSPIState resolves a state nick or display name (case-insensitive)
// to its AT-SPI state value. Unknown names report false.
func ParseATSPIState(name string) (uint32, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, false
	}
	for index, nick := range ATSPIStateNickNames {
		if strings.EqualFold(name, nick) {
			return uint32(index), true
		}
	}
	for index, display := range ATSPIStateNames {
		if strings.EqualFold(name, display) {
			return uint32(index), true
		}
	}
	return 0, false
}

// ATSPIRelationName returns the display name for an AT-SPI relation. Unknown
// relations safely degrade to an empty string.
func ATSPIRelationName(relation uint32) string {
	if uint64(relation) < uint64(len(ATSPIRelationNames)) {
		return ATSPIRelationNames[relation]
	}
	return ""
}

// ATSPIObjectReference is a strongly typed (so) AT-SPI object reference.
// It intentionally does not reuse ObjectReference, which is a generation-
// checked handle into an owned AccessibleTree.
type ATSPIObjectReference struct {
	BusName string
	Path    dbus.ObjectPath
}

func (reference ATSPIObjectReference) IsZero() bool {
	return reference.BusName == "" && reference.Path == ""
}

func (reference ATSPIObjectReference) Valid() bool {
	return reference.BusName != "" && validBusName(reference.BusName) &&
		reference.Path != "" && validObjectPath(string(reference.Path))
}

func (reference ATSPIObjectReference) ObjectID() ObjectID {
	return ObjectID{BusName: reference.BusName, Path: string(reference.Path)}
}

func objectReferenceFromID(id ObjectID) ATSPIObjectReference {
	return ATSPIObjectReference{BusName: id.BusName, Path: dbus.ObjectPath(id.Path)}
}

func (reference ATSPIObjectReference) dbusObjRef() DBusObjRef {
	return DBusObjRef{BusName: reference.BusName, Path: reference.Path}
}

// ATSPIRect is an AT-SPI (iiii) component extent.
type ATSPIRect struct {
	X, Y, Width, Height int32
}

// ATSPIExtents is an alias for ATSPIRect matching the wire signature naming.
type ATSPIExtents = ATSPIRect

func (rect ATSPIRect) Rectangle() Rectangle {
	return Rectangle{X: rect.X, Y: rect.Y, Width: rect.Width, Height: rect.Height}
}

func (rect ATSPIRect) Valid() bool {
	return Rectangle(rect).Valid()
}

// ATSPIRelation is one (ua(so)) relation entry.
type ATSPIRelation struct {
	Type    uint32
	Targets []ATSPIObjectReference
}

func (relation ATSPIRelation) Name() string {
	return ATSPIRelationName(relation.Type)
}

// ATSPITextRange is the (sii) result of a bounded text query.
type ATSPITextRange struct {
	Text  string
	Start int32
	End   int32
}

// ATSPITextSelection is one Document text selection: ((so)i(so)ib).
type ATSPITextSelection struct {
	StartObject   ATSPIObjectReference
	StartOffset   int32
	EndObject     ATSPIObjectReference
	EndOffset     int32
	StartIsActive bool
}

// ATSPITextAttributeRun is one a{ss}ii text attribute run.
type ATSPITextAttributeRun struct {
	Attributes  map[string]string
	StartOffset int32
	EndOffset   int32
}

// ATSPIStateSet is a bitset of AT-SPI state values. It supports state indices
// up to 127 across four 32-bit wire words; the current AT-SPI protocol defines
// values 0..43 across the first two words ([low32, high32]).
type ATSPIStateSet struct {
	words [2]uint64
}

// NewATSPIStateSet builds a state set from the au bitmask words ([low32,
// high32]) returned by Accessible.GetState and Cache.GetItems. Word w, bit b
// (0..31) corresponds to state index w*32 + b.
func NewATSPIStateSet(words []uint32) ATSPIStateSet {
	var set ATSPIStateSet
	for w, word := range words {
		if w >= len(set.words)*2 {
			break
		}
		if w%2 == 0 {
			set.words[w/2] |= uint64(word)
		} else {
			set.words[w/2] |= uint64(word) << 32
		}
	}
	return set
}

// Has reports whether state is set. Out-of-range or unknown state values
// safely report false.
func (set ATSPIStateSet) Has(state uint32) bool {
	if state >= ATSPIStateValidCount {
		return false
	}
	return set.words[state/64]&(1<<(state%64)) != 0
}

// ATSPIStateValidCount is the number of defined states before LAST_DEFINED.
const ATSPIStateValidCount = ATSPIStateLastDefined

// HasState is an alias for Has matching snapshot naming.
func (set ATSPIStateSet) HasState(state uint32) bool {
	return set.Has(state)
}

// Empty reports whether no state bit is set.
func (set ATSPIStateSet) Empty() bool {
	return set.words[0] == 0 && set.words[1] == 0
}

// ATSPIEvent is one decoded AT-SPI event signal. Type is the reader-facing
// event type assembled from the interface category, member, and detail1.
type ATSPIEvent struct {
	Interface          string
	Member             string
	Type               string
	Detail1            int32
	Detail2            int32
	AnyData            any
	Properties         map[string]any
	Source             ATSPIObjectReference
	HasSource          bool
	AppBusName         string
	TopLevelObjectPath dbus.ObjectPath
	PID                int32
	HasPID             bool
}

// Property returns a decoded event property value.
func (event ATSPIEvent) Property(name string) (any, bool) {
	value, ok := event.Properties[name]
	return value, ok
}

// Error sentinels produced by D-Bus transport classification.
var (
	ErrDBusUnsupported   = errors.New("AT-SPI D-Bus method or interface unsupported")
	ErrDBusInvalidArgs   = errors.New("AT-SPI D-Bus invalid arguments or property access")
	ErrDBusObjectMissing = errors.New("AT-SPI D-Bus object missing or defunct")
	ErrDBusServiceGone   = errors.New("AT-SPI D-Bus service owner unavailable")
	ErrDBusMalformed     = errors.New("malformed AT-SPI D-Bus wire data")
	ErrWireMalformed     = errors.New("malformed AT-SPI wire value")
)

// DBusErrorKind classifies a D-Bus call failure without losing the original
// error or its D-Bus error name.
type DBusErrorKind int

const (
	DBusErrorOther DBusErrorKind = iota
	DBusErrorUnsupported
	DBusErrorInvalidArgs
	DBusErrorUnanswered
	DBusErrorObjectMissing
	DBusErrorServiceGone
	DBusErrorMalformed
)

func (kind DBusErrorKind) String() string {
	switch kind {
	case DBusErrorUnanswered:
		return "unanswered"
	case DBusErrorUnsupported:
		return "unsupported"
	case DBusErrorInvalidArgs:
		return "invalid-args"
	case DBusErrorObjectMissing:
		return "object-missing"
	case DBusErrorServiceGone:
		return "service-gone"
	case DBusErrorMalformed:
		return "malformed"
	default:
		return "other"
	}
}

// ClassifyDBusError classifies err using D-Bus error names first and a
// conservative free-text fallback for peers that emit generic errors.
func ClassifyDBusError(err error) DBusErrorKind {
	if err == nil {
		return DBusErrorOther
	}
	if errors.Is(err, ErrDBusUnanswered) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) {
		return DBusErrorUnanswered
	}
	if errors.Is(err, ErrInvalidCacheItem) || errors.Is(err, ErrDBusMalformed) ||
		errors.Is(err, ErrWireMalformed) {
		return DBusErrorMalformed
	}
	if errors.Is(err, ErrDBusUnsupported) {
		return DBusErrorUnsupported
	}
	if errors.Is(err, ErrDBusInvalidArgs) {
		return DBusErrorInvalidArgs
	}
	if errors.Is(err, ErrDBusObjectMissing) {
		return DBusErrorObjectMissing
	}
	if errors.Is(err, ErrDBusServiceGone) {
		return DBusErrorServiceGone
	}
	var dbusErr dbus.Error
	if errors.As(err, &dbusErr) {
		switch dbusErr.Name {
		case "org.freedesktop.DBus.Error.UnknownMethod",
			"org.freedesktop.DBus.Error.UnknownInterface",
			"org.freedesktop.DBus.Error.NotSupported",
			"org.a11y.atspi.Error.NotSupported":
			return DBusErrorUnsupported
		case "org.freedesktop.DBus.Error.InvalidArgs",
			"org.freedesktop.DBus.Error.UnknownProperty",
			"org.freedesktop.DBus.Error.PropertyReadOnly",
			"org.freedesktop.DBus.Error.PropertyWriteOnly":
			return DBusErrorInvalidArgs
		case "org.freedesktop.DBus.Error.UnknownObject",
			"org.freedesktop.DBus.Error.NoSuchObject",
			"org.freedesktop.DBus.Error.FileNotFound":
			return DBusErrorObjectMissing
		case "org.freedesktop.DBus.Error.ServiceUnknown",
			"org.freedesktop.DBus.Error.NameHasNoOwner",
			"org.freedesktop.DBus.Error.Disconnected",
			"org.freedesktop.DBus.Error.NoServer",
			"org.freedesktop.DBus.Error.Spawn.Failed",
			"org.freedesktop.DBus.Error.Spawn.ExecFailed",
			"org.freedesktop.DBus.Error.Spawn.ChildExited":
			return DBusErrorServiceGone
		case "org.freedesktop.DBus.Error.NoReply",
			"org.freedesktop.DBus.Error.Timeout",
			"org.freedesktop.DBus.Error.TimedOut":
			return DBusErrorUnanswered
		}
	}
	if errors.Is(err, dbus.ErrClosed) {
		return DBusErrorServiceGone
	}

	message := err.Error()
	for _, phrase := range dbusUnsupportedPhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorUnsupported
		}
	}
	for _, phrase := range dbusInvalidArgsPhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorInvalidArgs
		}
	}
	if containsFoldASCII(message, "could not be processed as object") &&
		containsFoldASCII(message, "does not exist") {
		return DBusErrorObjectMissing
	}
	for _, phrase := range dbusObjectMissingPhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorObjectMissing
		}
	}
	for _, phrase := range dbusServiceGonePhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorServiceGone
		}
	}
	for _, phrase := range dbusUnansweredPhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorUnanswered
		}
	}
	for _, phrase := range dbusMalformedPhrases {
		if containsFoldASCII(message, phrase) {
			return DBusErrorMalformed
		}
	}
	return DBusErrorOther
}

var (
	dbusUnsupportedPhrases = []string{
		"unknown method", "unknown interface", "not supported",
		"no such method", "does not implement",
	}
	dbusInvalidArgsPhrases = []string{
		"invalid signature", "invalid args", "invalid arguments",
		"property is read-only", "property is read only",
		"unknown property",
	}
	dbusObjectMissingPhrases = []string{
		"unknown object", "no such object", "object does not exist",
		"does not exist", "defunct",
	}
	dbusServiceGonePhrases = []string{
		"name has no owner", "service unknown", "not provided by any .service files",
		"connection closed", "disconnected", "name owner gone",
	}
	dbusUnansweredPhrases = []string{
		"timeout", "timed out", "no reply", "did not receive a reply",
	}
	dbusMalformedPhrases = []string{
		"malformed", "invalid cache item", "unexpected type", "invalid wire",
	}
)

// containsFoldASCII reports whether lowerSubstr (which must be lowercase ASCII)
// appears in s ignoring ASCII letter case, without allocating.
func containsFoldASCII(s, lowerSubstr string) bool {
	n := len(lowerSubstr)
	if n == 0 {
		return true
	}
	if len(s) < n {
		return false
	}
	first := lowerSubstr[0]
	for i := 0; i <= len(s)-n; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			cj := s[i+j]
			if cj >= 'A' && cj <= 'Z' {
				cj += 'a' - 'A'
			}
			if cj != lowerSubstr[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// classifiedError preserves the original error text while making sentinel
// classification visible to errors.Is.
type classifiedError struct {
	err  error
	kind DBusErrorKind
}

func (err *classifiedError) Error() string {
	return err.err.Error()
}

func (err *classifiedError) Unwrap() []error {
	return []error{err.err, err.sentinel()}
}

func (err *classifiedError) sentinel() error {
	switch err.kind {
	case DBusErrorUnsupported:
		return ErrDBusUnsupported
	case DBusErrorInvalidArgs:
		return ErrDBusInvalidArgs
	case DBusErrorUnanswered:
		return ErrDBusUnanswered
	case DBusErrorObjectMissing:
		return ErrDBusObjectMissing
	case DBusErrorServiceGone:
		return ErrDBusServiceGone
	case DBusErrorMalformed:
		return ErrDBusMalformed
	default:
		return err.err
	}
}

// IsInterfaceUnsupportedError reports whether err means the AT-SPI interface
// or method itself is absent or unsupported. Invalid arguments and property
// access failures are per-call errors and deliberately return false so they
// cannot disable an entire interface for the provider generation.
func IsInterfaceUnsupportedError(err error) bool {
	return ClassifyDBusError(err) == DBusErrorUnsupported
}

// WrapDBusError attaches the classified sentinel while preserving the exact
// original error text. An unclassified error is returned unchanged.
func WrapDBusError(err error) error {
	if err == nil {
		return nil
	}
	kind := ClassifyDBusError(err)
	if kind == DBusErrorOther {
		return err
	}
	if errors.Is(err, ErrDBusUnsupported) || errors.Is(err, ErrDBusInvalidArgs) ||
		errors.Is(err, ErrDBusObjectMissing) ||
		errors.Is(err, ErrDBusServiceGone) || errors.Is(err, ErrDBusMalformed) {
		return err
	}
	return &classifiedError{err: err, kind: kind}
}

// DecodeObjectReference decodes one (so) tuple.
func DecodeObjectReference(raw any) (ATSPIObjectReference, error) {
	tuple, ok := raw.([]any)
	if !ok {
		return ATSPIObjectReference{}, fmt.Errorf("%w: object reference has type %T, want tuple", ErrWireMalformed, raw)
	}
	if len(tuple) != atspiObjectReferenceField {
		return ATSPIObjectReference{}, fmt.Errorf("%w: object reference has %d fields, want %d", ErrWireMalformed, len(tuple), atspiObjectReferenceField)
	}
	busName, ok := tuple[0].(string)
	if !ok {
		return ATSPIObjectReference{}, fmt.Errorf("%w: object reference bus name has type %T, want string", ErrWireMalformed, tuple[0])
	}
	var path dbus.ObjectPath
	switch value := tuple[1].(type) {
	case dbus.ObjectPath:
		path = value
	case string:
		path = dbus.ObjectPath(value)
	default:
		return ATSPIObjectReference{}, fmt.Errorf("%w: object reference path has type %T, want dbus.ObjectPath", ErrWireMalformed, tuple[1])
	}
	return ATSPIObjectReference{BusName: busName, Path: path}, nil
}

// DecodeObjectReferences decodes an a(so) array.
func DecodeObjectReferences(raw any) ([]ATSPIObjectReference, error) {
	if raw == nil {
		return []ATSPIObjectReference{}, nil
	}
	switch values := raw.(type) {
	case []ATSPIObjectReference:
		return append([]ATSPIObjectReference(nil), values...), nil
	case []any:
		references := make([]ATSPIObjectReference, len(values))
		for index, value := range values {
			reference, err := DecodeObjectReference(value)
			if err != nil {
				return nil, fmt.Errorf("reference %d: %w", index, err)
			}
			references[index] = reference
		}
		return references, nil
	case [][]any:
		references := make([]ATSPIObjectReference, len(values))
		for index, value := range values {
			reference, err := DecodeObjectReference(value)
			if err != nil {
				return nil, fmt.Errorf("reference %d: %w", index, err)
			}
			references[index] = reference
		}
		return references, nil
	default:
		return nil, fmt.Errorf("%w: object reference array has type %T, want array", ErrWireMalformed, raw)
	}
}

// DecodeObjectReferenceValues decodes the single (so) return value of a
// method such as Accessible.GetChildAtIndex or GetApplication.
func DecodeObjectReferenceValues(values []any) (ATSPIObjectReference, error) {
	if len(values) != 1 {
		return ATSPIObjectReference{}, fmt.Errorf("%w: object reference reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeObjectReference(values[0])
}

// DecodeAttributes decodes an a{ss} map, preserving empty values as present.
func DecodeAttributes(raw any) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	switch attributes := raw.(type) {
	case map[string]string:
		if len(attributes) == 0 {
			return nil, nil
		}
		result := make(map[string]string, len(attributes))
		for key, value := range attributes {
			result[key] = value
		}
		return result, nil
	case map[string]any:
		if len(attributes) == 0 {
			return nil, nil
		}
		result := make(map[string]string, len(attributes))
		for key, value := range attributes {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%w: attribute %q has type %T, want string", ErrWireMalformed, key, value)
			}
			result[key] = text
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%w: attribute map has type %T, want map[string]string", ErrWireMalformed, raw)
	}
}

// DecodeStateSet decodes an au state bitmask ([low32, high32]).
func DecodeStateSet(raw any) (ATSPIStateSet, error) {
	if raw == nil {
		return ATSPIStateSet{}, nil
	}
	switch states := raw.(type) {
	case []uint32:
		return NewATSPIStateSet(states), nil
	case []any:
		var set ATSPIStateSet
		for index, value := range states {
			state, ok := value.(uint32)
			if !ok {
				return ATSPIStateSet{}, fmt.Errorf("%w: state %d has type %T, want uint32", ErrWireMalformed, index, value)
			}
			if index >= len(set.words)*2 {
				continue
			}
			if index%2 == 0 {
				set.words[index/2] |= uint64(state)
			} else {
				set.words[index/2] |= uint64(state) << 32
			}
		}
		return set, nil
	default:
		return ATSPIStateSet{}, fmt.Errorf("%w: state set has type %T, want []uint32", ErrWireMalformed, raw)
	}
}

// DecodeStateSetValues decodes the single au bitmask return value of GetState.
func DecodeStateSetValues(values []any) (ATSPIStateSet, error) {
	if len(values) != 1 {
		return ATSPIStateSet{}, fmt.Errorf("%w: state set reply has %d values, want 1", ErrWireMalformed, len(values))
	}
	return DecodeStateSet(values[0])
}

func int32At(values []any, index int, field string) (int32, error) {
	if index >= len(values) {
		return 0, fmt.Errorf("%w: missing %s", ErrWireMalformed, field)
	}
	value, ok := values[index].(int32)
	if !ok {
		return 0, fmt.Errorf("%w: %s has type %T, want int32", ErrWireMalformed, field, values[index])
	}
	return value, nil
}

// DecodeExtents decodes one (iiii) rectangle tuple.
func DecodeExtents(raw any) (ATSPIRect, error) {
	switch value := raw.(type) {
	case ATSPIRect:
		return value, nil
	case []any:
		if len(value) != 4 {
			return ATSPIRect{}, fmt.Errorf("%w: extents have %d fields, want 4", ErrWireMalformed, len(value))
		}
		x, err := int32At(value, 0, "x")
		if err != nil {
			return ATSPIRect{}, err
		}
		y, err := int32At(value, 1, "y")
		if err != nil {
			return ATSPIRect{}, err
		}
		width, err := int32At(value, 2, "width")
		if err != nil {
			return ATSPIRect{}, err
		}
		height, err := int32At(value, 3, "height")
		if err != nil {
			return ATSPIRect{}, err
		}
		return ATSPIRect{X: x, Y: y, Width: width, Height: height}, nil
	case [4]int32:
		return ATSPIRect{X: value[0], Y: value[1], Width: value[2], Height: value[3]}, nil
	default:
		return ATSPIRect{}, fmt.Errorf("%w: extents have type %T, want tuple", ErrWireMalformed, raw)
	}
}

// DecodeExtentsValues decodes either a single (iiii) tuple reply or the four
// flat int32 returns used by Text.GetCharacterExtents/GetRangeExtents.
func DecodeExtentsValues(values []any) (ATSPIRect, error) {
	if len(values) == 1 {
		return DecodeExtents(values[0])
	}
	if len(values) == 4 {
		x, err := int32At(values, 0, "x")
		if err != nil {
			return ATSPIRect{}, err
		}
		y, err := int32At(values, 1, "y")
		if err != nil {
			return ATSPIRect{}, err
		}
		width, err := int32At(values, 2, "width")
		if err != nil {
			return ATSPIRect{}, err
		}
		height, err := int32At(values, 3, "height")
		if err != nil {
			return ATSPIRect{}, err
		}
		return ATSPIRect{X: x, Y: y, Width: width, Height: height}, nil
	}
	return ATSPIRect{}, fmt.Errorf("%w: extents reply has %d values, want 1 or 4", ErrWireMalformed, len(values))
}

// DecodePositionValues decodes Component.GetPosition's (ii) return values.
func DecodePositionValues(values []any) (x, y int32, err error) {
	if len(values) != 2 {
		return 0, 0, fmt.Errorf("%w: position reply has %d values, want 2", ErrWireMalformed, len(values))
	}
	x, err = int32At(values, 0, "x")
	if err != nil {
		return 0, 0, err
	}
	y, err = int32At(values, 1, "y")
	if err != nil {
		return 0, 0, err
	}
	return x, y, nil
}

// DecodeSizeValues decodes Component.GetSize's (ii) return values.
func DecodeSizeValues(values []any) (width, height int32, err error) {
	return DecodePositionValues(values)
}

// DecodeRelation decodes one (ua(so)) relation entry.
func DecodeRelation(raw any) (ATSPIRelation, error) {
	fields, ok := raw.([]any)
	if !ok {
		return ATSPIRelation{}, fmt.Errorf("%w: relation has type %T, want tuple", ErrWireMalformed, raw)
	}
	if len(fields) != 2 {
		return ATSPIRelation{}, fmt.Errorf("%w: relation has %d fields, want 2", ErrWireMalformed, len(fields))
	}
	relationType, ok := fields[0].(uint32)
	if !ok {
		return ATSPIRelation{}, fmt.Errorf("%w: relation type has type %T, want uint32", ErrWireMalformed, fields[0])
	}
	targets, err := DecodeObjectReferences(fields[1])
	if err != nil {
		return ATSPIRelation{}, fmt.Errorf("relation targets: %w", err)
	}
	return ATSPIRelation{Type: relationType, Targets: targets}, nil
}

// DecodeRelationSet decodes the a(ua(so)) result of GetRelationSet.
func DecodeRelationSet(raw any) ([]ATSPIRelation, error) {
	if raw == nil {
		return []ATSPIRelation{}, nil
	}
	switch typed := raw.(type) {
	case []any:
		relations := make([]ATSPIRelation, len(typed))
		for index, value := range typed {
			relation, err := DecodeRelation(value)
			if err != nil {
				return nil, fmt.Errorf("relation %d: %w", index, err)
			}
			relations[index] = relation
		}
		return relations, nil
	case [][]any:
		relations := make([]ATSPIRelation, len(typed))
		for index, value := range typed {
			relation, err := DecodeRelation(value)
			if err != nil {
				return nil, fmt.Errorf("relation %d: %w", index, err)
			}
			relations[index] = relation
		}
		return relations, nil
	case []ATSPIRelation:
		return append([]ATSPIRelation(nil), typed...), nil
	default:
		return nil, fmt.Errorf("%w: relation set has type %T, want array", ErrWireMalformed, raw)
	}
}

// DecodeTextRange decodes the (sii) return values of Text boundary methods.
func DecodeTextRange(values []any) (ATSPITextRange, error) {
	if len(values) == 1 {
		if tuple, ok := values[0].([]any); ok {
			values = tuple
		}
	}
	if len(values) != 3 {
		return ATSPITextRange{}, fmt.Errorf("%w: text range has %d values, want 3", ErrWireMalformed, len(values))
	}
	text, ok := values[0].(string)
	if !ok {
		return ATSPITextRange{}, fmt.Errorf("%w: text range text has type %T, want string", ErrWireMalformed, values[0])
	}
	start, err := int32At(values, 1, "start offset")
	if err != nil {
		return ATSPITextRange{}, err
	}
	end, err := int32At(values, 2, "end offset")
	if err != nil {
		return ATSPITextRange{}, err
	}
	return ATSPITextRange{Text: text, Start: start, End: end}, nil
}

// DecodeTextSelection decodes one ((so)i(so)ib) selection.
func DecodeTextSelection(raw any) (ATSPITextSelection, error) {
	fields, ok := raw.([]any)
	if !ok {
		return ATSPITextSelection{}, fmt.Errorf("%w: text selection has type %T, want tuple", ErrWireMalformed, raw)
	}
	if len(fields) != 5 {
		return ATSPITextSelection{}, fmt.Errorf("%w: text selection has %d fields, want 5", ErrWireMalformed, len(fields))
	}
	startObject, err := DecodeObjectReference(fields[0])
	if err != nil {
		return ATSPITextSelection{}, fmt.Errorf("selection start object: %w", err)
	}
	startOffset, err := int32At(fields, 1, "selection start offset")
	if err != nil {
		return ATSPITextSelection{}, err
	}
	endObject, err := DecodeObjectReference(fields[2])
	if err != nil {
		return ATSPITextSelection{}, fmt.Errorf("selection end object: %w", err)
	}
	endOffset, err := int32At(fields, 3, "selection end offset")
	if err != nil {
		return ATSPITextSelection{}, err
	}
	startIsActive, ok := fields[4].(bool)
	if !ok {
		return ATSPITextSelection{}, fmt.Errorf("%w: selection active flag has type %T, want bool", ErrWireMalformed, fields[4])
	}
	return ATSPITextSelection{
		StartObject:   startObject,
		StartOffset:   startOffset,
		EndObject:     endObject,
		EndOffset:     endOffset,
		StartIsActive: startIsActive,
	}, nil
}

// DecodeTextSelections decodes an a((so)i(so)ib) array.
func DecodeTextSelections(raw any) ([]ATSPITextSelection, error) {
	if raw == nil {
		return []ATSPITextSelection{}, nil
	}
	switch typed := raw.(type) {
	case []any:
		selections := make([]ATSPITextSelection, len(typed))
		for index, value := range typed {
			selection, err := DecodeTextSelection(value)
			if err != nil {
				return nil, fmt.Errorf("selection %d: %w", index, err)
			}
			selections[index] = selection
		}
		return selections, nil
	case [][]any:
		selections := make([]ATSPITextSelection, len(typed))
		for index, value := range typed {
			selection, err := DecodeTextSelection(value)
			if err != nil {
				return nil, fmt.Errorf("selection %d: %w", index, err)
			}
			selections[index] = selection
		}
		return selections, nil
	default:
		return nil, fmt.Errorf("%w: text selections have type %T, want array", ErrWireMalformed, raw)
	}
}

// DecodeTextAttributeRun decodes one a{ss}ii return of Text.GetAttributes or
// Text.GetAttributeRun.
func DecodeTextAttributeRun(values []any) (ATSPITextAttributeRun, error) {
	if len(values) != 3 {
		return ATSPITextAttributeRun{}, fmt.Errorf("%w: text attribute run has %d values, want 3", ErrWireMalformed, len(values))
	}
	attributes, err := DecodeAttributes(values[0])
	if err != nil {
		return ATSPITextAttributeRun{}, err
	}
	start, err := int32At(values, 1, "attribute run start")
	if err != nil {
		return ATSPITextAttributeRun{}, err
	}
	end, err := int32At(values, 2, "attribute run end")
	if err != nil {
		return ATSPITextAttributeRun{}, err
	}
	return ATSPITextAttributeRun{Attributes: attributes, StartOffset: start, EndOffset: end}, nil
}

func unwrapVariant(value any) any {
	for {
		variant, ok := value.(dbus.Variant)
		if !ok {
			return value
		}
		value = variant.Value()
	}
}

// DecodeEventProperties decodes an a{sv} event property map, unwrapping
// godbus variants into ordinary Go values.
func DecodeEventProperties(raw any) (map[string]any, error) {
	if raw == nil {
		return nil, nil
	}
	switch properties := raw.(type) {
	case map[string]any:
		if len(properties) == 0 {
			return nil, nil
		}
		result := make(map[string]any, len(properties))
		for key, value := range properties {
			result[key] = unwrapVariant(value)
		}
		return result, nil
	case map[string]dbus.Variant:
		if len(properties) == 0 {
			return nil, nil
		}
		result := make(map[string]any, len(properties))
		for key, value := range properties {
			result[key] = unwrapVariant(value)
		}
		return result, nil
	default:
		return nil, fmt.Errorf("%w: event properties have type %T, want a{sv}", ErrWireMalformed, raw)
	}
}

// convertDBusEventName mirrors libatspi's convert_name_from_dbus: uppercase
// letters become a hyphen followed by the lowercase letter, and an optional
// slash becomes a colon.
func convertDBusEventName(name string, slashToColon bool) string {
	var builder strings.Builder
	for _, character := range name {
		switch {
		case character >= 'A' && character <= 'Z':
			if builder.Len() > 0 {
				builder.WriteByte('-')
			}
			builder.WriteRune(character - 'A' + 'a')
		case character == '/' && slashToColon:
			builder.WriteByte(':')
		default:
			builder.WriteRune(character)
		}
	}
	return builder.String()
}

// EventInterfaceName maps an event type category (for example "object") to
// the org.a11y.atspi.Event.<Category> interface libatspi listens on.
func EventInterfaceName(eventType string) (string, error) {
	category := eventType
	if index := strings.IndexByte(category, ':'); index >= 0 {
		category = category[:index]
	}
	category = strings.TrimSpace(category)
	if category == "" {
		return "", fmt.Errorf("%w: event type %q has no category", ErrWireMalformed, eventType)
	}
	suffixes := map[string]string{
		"object":        "Object",
		"focus":         "Focus",
		"window":        "Window",
		"document":      "Document",
		"terminal":      "Terminal",
		"mouse":         "Mouse",
		"keyboard":      "Keyboard",
		"screen-reader": "ScreenReader",
	}
	if suffix, ok := suffixes[strings.ToLower(category)]; ok {
		return ATSPIEventInterfaceBase + suffix, nil
	}
	parts := strings.Split(category, "-")
	for index, part := range parts {
		if part == "" {
			continue
		}
		parts[index] = strings.ToUpper(part[:1]) + part[1:]
	}
	return ATSPIEventInterfaceBase + strings.Join(parts, ""), nil
}

// ATSPIEventMatchRule returns the D-Bus AddMatch rule libatspi uses for an
// event type's category interface.
func ATSPIEventMatchRule(eventType string) (string, error) {
	iface, err := EventInterfaceName(eventType)
	if err != nil {
		return "", err
	}
	return "type='signal',interface='" + iface + "'", nil
}

// ATSPIEventType assembles the canonical event type from an event interface,
// signal member, and first detail string.
func ATSPIEventType(interfaceName, member, detail string) string {
	category := strings.TrimPrefix(interfaceName, ATSPIEventInterfaceBase)
	category = convertDBusEventName(category, false)
	convertedMember := convertDBusEventName(member, false)
	convertedDetail := convertDBusEventName(detail, true)
	if strings.EqualFold(category, convertedMember) {
		return category + ":" + convertedDetail
	}
	eventType := category + ":" + convertedMember
	if convertedDetail != "" {
		eventType += ":" + convertedDetail
	}
	return eventType
}

// DecodeEvent decodes the five-argument AT-SPI event signal body:
// (s detail1_name, i detail1, i detail2, v any_data, a{sv} properties) or the
// older fifth (so) source reference layout. sender and path identify the
// emitting object on the accessibility bus.
func DecodeEvent(interfaceName, member, sender string, path dbus.ObjectPath, body []any) (ATSPIEvent, error) {
	if !strings.HasPrefix(interfaceName, ATSPIEventInterfaceBase) {
		return ATSPIEvent{}, fmt.Errorf("%w: event interface %q is not an AT-SPI event interface", ErrWireMalformed, interfaceName)
	}
	if member == "" {
		return ATSPIEvent{}, fmt.Errorf("%w: event member is empty", ErrWireMalformed)
	}
	if len(body) != 5 {
		return ATSPIEvent{}, fmt.Errorf("%w: event body has %d fields, want 5", ErrWireMalformed, len(body))
	}
	detail, ok := body[0].(string)
	if !ok {
		return ATSPIEvent{}, fmt.Errorf("%w: event detail name has type %T, want string", ErrWireMalformed, body[0])
	}
	detail1, err := int32At(body, 1, "event detail1")
	if err != nil {
		return ATSPIEvent{}, err
	}
	detail2, err := int32At(body, 2, "event detail2")
	if err != nil {
		return ATSPIEvent{}, err
	}
	event := ATSPIEvent{
		Interface: interfaceName,
		Member:    member,
		Type:      ATSPIEventType(interfaceName, member, detail),
		Detail1:   detail1,
		Detail2:   detail2,
		AnyData:   unwrapVariant(body[3]),
	}

	var source ATSPIObjectReference
	switch fifth := body[4].(type) {
	case []any:
		reference, err := DecodeObjectReference(fifth)
		if err != nil {
			return ATSPIEvent{}, fmt.Errorf("event source: %w", err)
		}
		source = reference
	case dbus.ObjectPath:
		// Some synthetic tests use a bare path as the old source argument.
		source.Path = fifth
	case map[string]dbus.Variant, map[string]any:
		properties, err := DecodeEventProperties(fifth)
		if err != nil {
			return ATSPIEvent{}, err
		}
		event.Properties = properties
	default:
		return ATSPIEvent{}, fmt.Errorf("%w: event source/properties have type %T, want tuple or map", ErrWireMalformed, body[4])
	}

	if source.IsZero() {
		source.BusName = sender
		source.Path = path
	}
	if rawBus, ok := event.Properties["app-dbus-name"]; ok {
		if busName, ok := rawBus.(string); ok && busName != "" {
			event.AppBusName = busName
			if source.BusName == "" {
				source.BusName = busName
			}
		}
	}
	if rawPath, ok := event.Properties["toplevel-object-path"]; ok {
		if pathText, ok := rawPath.(string); ok && pathText != "" {
			event.TopLevelObjectPath = dbus.ObjectPath(pathText)
		}
	}
	if rawPID, ok := event.Properties["pid"]; ok {
		if pid, ok := asInt32(rawPID); ok {
			event.PID = pid
			event.HasPID = true
		}
	}
	if event.AppBusName == "" && source.BusName != "" {
		event.AppBusName = source.BusName
	}
	event.Source = source
	event.HasSource = !source.IsZero()
	return event, nil
}

// DecodeEventSignal decodes a godbus signal carrying an AT-SPI event.
func DecodeEventSignal(signal *dbus.Signal) (ATSPIEvent, error) {
	if signal == nil {
		return ATSPIEvent{}, fmt.Errorf("%w: nil event signal", ErrWireMalformed)
	}
	separator := strings.LastIndexByte(signal.Name, '.')
	if separator <= 0 || separator == len(signal.Name)-1 {
		return ATSPIEvent{}, fmt.Errorf("%w: event signal name %q is not qualified", ErrWireMalformed, signal.Name)
	}
	return DecodeEvent(signal.Name[:separator], signal.Name[separator+1:], signal.Sender, signal.Path, signal.Body)
}

func asInt32(value any) (int32, bool) {
	switch number := value.(type) {
	case int32:
		return number, true
	case int:
		if number < math.MinInt32 || number > math.MaxInt32 {
			return 0, false
		}
		return int32(number), true
	case uint32:
		if number > math.MaxInt32 {
			return 0, false
		}
		return int32(number), true
	case int64:
		if number < math.MinInt32 || number > math.MaxInt32 {
			return 0, false
		}
		return int32(number), true
	case uint64:
		if number > math.MaxInt32 {
			return 0, false
		}
		return int32(number), true
	default:
		return 0, false
	}
}
