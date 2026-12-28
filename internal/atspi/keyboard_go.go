// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

package atspi

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/godbus/dbus/v5"
)

const (
	// ATSPIDeviceEventControllerPath is the D-Bus object path for AT-SPI2's
	// keyboard/device event synthesis controller.
	ATSPIDeviceEventControllerPath = "/org/a11y/atspi/registry/deviceeventcontroller"
	// ATSPIDeviceEventControllerIface is the AT-SPI2 interface used to
	// synthesize keyboard events without CGO.
	ATSPIDeviceEventControllerIface = "org.a11y.atspi.DeviceEventController"
	// ATSPIGenerateKeyboardEventMethod is the fully qualified D-Bus method
	// name for AT-SPI2 keyboard synthesis.
	ATSPIGenerateKeyboardEventMethod = ATSPIDeviceEventControllerIface + ".GenerateKeyboardEvent"

	// ATSPIKeyString matches AtspiKeySynthType::ATSPI_KEY_STRING.
	ATSPIKeyString uint32 = 4

	// DefaultMaxTypeTextRunes matches the native TypeText safety limit.
	DefaultMaxTypeTextRunes = 32
	defaultTypeTextPace     = 20 * time.Millisecond
)

var (
	// ErrInvalidTypingText reports empty, oversized, malformed UTF-8, or
	// control-character input passed to GoKeyboardClient.TypeText.
	ErrInvalidTypingText = errors.New("invalid typing text")
	// ErrScreenLockActive reports that typing was refused because secure input
	// or a screen lock is active.
	ErrScreenLockActive = errors.New("screen lock active")
)

// GoKeyboardClient synthesizes Unicode text input through pure-Go D-Bus calls
// to org.a11y.atspi.DeviceEventController.GenerateKeyboardEvent.
type GoKeyboardClient struct {
	Registry     *ProviderRegistry
	Caller       DBusCaller
	CallTimeout  time.Duration
	MaxTextRunes int
	// PaceDelay spaces consecutive character events so clients consume
	// temporary keymap updates before the next rune (mirrors nativeTypeText).
	// A zero value defaults to 20ms; a negative value disables pacing.
	PaceDelay time.Duration
	// Secure, when non-nil, is checked before each synthesized character.
	Secure func() bool
}

// NewGoKeyboardClient constructs a GoKeyboardClient backed directly by caller.
func NewGoKeyboardClient(caller DBusCaller) *GoKeyboardClient {
	return &GoKeyboardClient{
		Caller:       caller,
		CallTimeout:  DefaultDBusCallTimeout,
		MaxTextRunes: DefaultMaxTypeTextRunes,
	}
}

// NewGoKeyboardClientWithRegistry constructs a GoKeyboardClient routing calls
// through registry.
func NewGoKeyboardClientWithRegistry(registry *ProviderRegistry) *GoKeyboardClient {
	return &GoKeyboardClient{
		Registry:     registry,
		CallTimeout:  DefaultDBusCallTimeout,
		MaxTextRunes: DefaultMaxTypeTextRunes,
	}
}

func (c *GoKeyboardClient) timeout() time.Duration {
	if c == nil || c.CallTimeout <= 0 {
		return DefaultDBusCallTimeout
	}
	return c.CallTimeout
}

func (c *GoKeyboardClient) maxRunes() int {
	if c == nil || c.MaxTextRunes <= 0 {
		return DefaultMaxTypeTextRunes
	}
	return c.MaxTextRunes
}

func (c *GoKeyboardClient) paceDelay() time.Duration {
	if c == nil || c.PaceDelay == 0 {
		return defaultTypeTextPace
	}
	if c.PaceDelay < 0 {
		return 0
	}
	return c.PaceDelay
}

func (c *GoKeyboardClient) isSecure() bool {
	return c != nil && c.Secure != nil && c.Secure()
}

func validateTypingText(text string, maxRunes int) error {
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > maxRunes {
		return ErrInvalidTypingText
	}
	for _, r := range text {
		// Reject C0/C1/DEL control characters (including NUL, CR, LF, TAB),
		// while preserving invisible formatting runes such as ZWJ (U+200D) and
		// variation selectors (U+FE0F) used in emoji sequences.
		if unicode.IsControl(r) {
			return ErrInvalidTypingText
		}
	}
	return nil
}

// TypeText sends a validated UTF-8 string one rune at a time to the current
// focus via org.a11y.atspi.DeviceEventController.GenerateKeyboardEvent.
func (c *GoKeyboardClient) TypeText(ctx context.Context, text string) error {
	if c == nil {
		return errors.New("AT-SPI Go keyboard client is nil")
	}
	if err := validateTypingText(text, c.maxRunes()); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.isSecure() {
		return ErrScreenLockActive
	}

	delay := c.paceDelay()
	timeout := c.timeout()
	path := dbus.ObjectPath(ATSPIDeviceEventControllerPath)

	for _, character := range text {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.isSecure() {
			return ErrScreenLockActive
		}
		values, err := callProviderOrCaller(ctx, c.Registry, c.Caller, timeout, DBusCall{
			BusName: ATSPIRegistryBusName,
			Path:    path,
			Method:  ATSPIGenerateKeyboardEventMethod,
			Args:    []any{int32(0), string(character), ATSPIKeyString},
		})
		if err != nil {
			return err
		}
		// Standard AT-SPI2 GenerateKeyboardEvent has no out args; accept an
		// optional boolean reply for compatibility with libatspi-style fakes.
		if len(values) == 1 {
			ok, valid := unwrapVariant(values[0]).(bool)
			if !valid {
				return fmt.Errorf("%w: GenerateKeyboardEvent returned type %T, want bool or void", ErrWireMalformed, values[0])
			}
			if !ok {
				return errors.New("text typing failed")
			}
		} else if len(values) > 1 {
			return fmt.Errorf("%w: GenerateKeyboardEvent returned %d values, want 0 or 1", ErrWireMalformed, len(values))
		}

		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
	return nil
}
