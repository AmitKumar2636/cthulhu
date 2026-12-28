// Copyright (c) 2026 Storm Dragon
// Authors: Storm Dragon, Angus Kola
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build atspi_purego

package preferences

import (
	"context"
	"errors"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"testing"

	"git.stormux.org/storm/cthulhu/internal/platform/xorg"
	"github.com/godbus/dbus/v5"
)

type fakeA11yClient struct {
	children    []atspiObjectRef
	childrenErr error
	names       map[atspiObjectRef]string
	nameErrs    map[atspiObjectRef]error
	pids        map[string]int
	pidErrs     map[string]error
	pidCalls    map[string]int
	onGetName   func(ctx context.Context, ref atspiObjectRef)
	closed      bool
}

func (f *fakeA11yClient) GetChildren(ctx context.Context) ([]atspiObjectRef, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if f.childrenErr != nil {
		return nil, f.childrenErr
	}
	return f.children, nil
}

func (f *fakeA11yClient) GetName(ctx context.Context, ref atspiObjectRef) (string, error) {
	if f.onGetName != nil {
		f.onGetName(ctx, ref)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := f.nameErrs[ref]; err != nil {
		return "", err
	}
	return f.names[ref], nil
}

func (f *fakeA11yClient) GetPID(ctx context.Context, busName string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if f.pidCalls != nil {
		f.pidCalls[busName]++
	}
	if err := f.pidErrs[busName]; err != nil {
		return 0, err
	}
	return f.pids[busName], nil
}

func (f *fakeA11yClient) Close() error {
	f.closed = true
	return nil
}

func TestListAccessibleApplicationsSortingDedupAndSkip(t *testing.T) {
	refAlpha := atspiObjectRef{BusName: ":1.10", Path: "/org/a11y/atspi/accessible/root"}
	refZeta := atspiObjectRef{BusName: ":1.11", Path: "/org/a11y/atspi/accessible/root"}
	refError := atspiObjectRef{BusName: ":1.12", Path: "/org/a11y/atspi/accessible/root"}
	refEmpty := atspiObjectRef{BusName: ":1.13", Path: "/org/a11y/atspi/accessible/root"}
	refComm := atspiObjectRef{BusName: ":1.14", Path: "/org/a11y/atspi/accessible/root"}
	refDup := atspiObjectRef{BusName: ":1.15", Path: "/org/a11y/atspi/accessible/root"}
	refCthulhu := atspiObjectRef{BusName: ":1.16", Path: "/org/a11y/atspi/accessible/root"}
	refInvalid := atspiObjectRef{BusName: "", Path: "/org/a11y/atspi/accessible/root"}
	refNoPath := atspiObjectRef{BusName: ":1.17", Path: ""}

	client := &fakeA11yClient{
		children: []atspiObjectRef{
			refZeta, refError, refEmpty, refComm, refAlpha, refDup, refCthulhu, refInvalid, refNoPath,
		},
		names: map[atspiObjectRef]string{
			refZeta:    "  Zeta Editor  ",
			refEmpty:   "   ",
			refComm:    "",
			refAlpha:   "alpha browser",
			refDup:     "Zeta Editor",
			refCthulhu: "Cthulhu Preferences",
		},
		nameErrs: map[atspiObjectRef]error{
			refError: errors.New("app unresponsive"),
		},
		pids: map[string]int{
			":1.10": 100,
			":1.11": 200,
			":1.14": 300,
			":1.15": 200,
			":1.16": 400,
		},
		pidErrs: map[string]error{
			":1.12": errors.New("no pid"),
			":1.13": errors.New("no pid"),
		},
		pidCalls: make(map[string]int),
	}

	readComm := func(pid int) string {
		if pid == 300 {
			return "  FallbackTerm\n"
		}
		return ""
	}

	accessible, err := listAccessibleApplications(context.Background(), client, readComm)
	if err != nil {
		t.Fatalf("listAccessibleApplications() error = %v", err)
	}

	wantAccessible := []applicationIdentity{
		{name: "Zeta Editor", pid: 200},
		{name: "FallbackTerm", pid: 300},
		{name: "alpha browser", pid: 100},
		{name: "Zeta Editor", pid: 200},
		{name: "Cthulhu Preferences", pid: 400},
	}
	if !reflect.DeepEqual(accessible, wantAccessible) {
		t.Fatalf("accessible = %v, want %v", accessible, wantAccessible)
	}

	windows := []xorg.ApplicationWindow{
		{Application: "zeta-window", PID: 200},
		{Application: "Game.exe", PID: 200, Wine: true},
		{Application: "Beta Notes", PID: 500},
	}
	gotChoices := applicationChoices(accessible, windows)
	wantChoices := []string{"alpha browser", "Beta Notes", "FallbackTerm", "Game.exe", "Zeta Editor"}
	if !reflect.DeepEqual(gotChoices, wantChoices) {
		t.Fatalf("choices = %v, want %v", gotChoices, wantChoices)
	}
}

func TestListAccessibleApplicationsErrorHandlingAndCachesPID(t *testing.T) {
	t.Run("nil client", func(t *testing.T) {
		if _, err := listAccessibleApplications(context.Background(), nil, nil); err == nil {
			t.Fatal("expected error for nil client")
		}
	})

	t.Run("children error", func(t *testing.T) {
		wantErr := errors.New("registry unavailable")
		client := &fakeA11yClient{childrenErr: wantErr}
		_, err := listAccessibleApplications(context.Background(), client, nil)
		if !errors.Is(err, wantErr) {
			t.Fatalf("err = %v, want %v", err, wantErr)
		}
	})

	t.Run("caches pid per bus name", func(t *testing.T) {
		ref1 := atspiObjectRef{BusName: ":1.42", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/root")}
		ref2 := atspiObjectRef{BusName: ":1.42", Path: dbus.ObjectPath("/org/a11y/atspi/accessible/2")}
		client := &fakeA11yClient{
			children: []atspiObjectRef{ref1, ref2},
			names: map[atspiObjectRef]string{
				ref1: "First App",
				ref2: "Second App",
			},
			pids:     map[string]int{":1.42": 42},
			pidCalls: make(map[string]int),
		}
		got, err := listAccessibleApplications(context.Background(), client, nil)
		if err != nil {
			t.Fatalf("listAccessibleApplications() error = %v", err)
		}
		if len(got) != 2 {
			t.Fatalf("len(got) = %d, want 2", len(got))
		}
		if client.pidCalls[":1.42"] != 1 {
			t.Fatalf("GetPID calls = %d, want 1", client.pidCalls[":1.42"])
		}
	})
}

func TestListAccessibleApplicationsCancellation(t *testing.T) {
	t.Run("pre-canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		client := &fakeA11yClient{}
		_, err := listAccessibleApplications(ctx, client, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("canceled mid-iteration", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ref1 := atspiObjectRef{BusName: ":1.1", Path: "/org/a11y/atspi/accessible/root"}
		ref2 := atspiObjectRef{BusName: ":1.2", Path: "/org/a11y/atspi/accessible/root"}
		client := &fakeA11yClient{
			children: []atspiObjectRef{ref1, ref2},
			names:    map[atspiObjectRef]string{ref1: "App 1", ref2: "App 2"},
			onGetName: func(_ context.Context, ref atspiObjectRef) {
				if ref == ref1 {
					cancel()
				}
			},
		}
		_, err := listAccessibleApplications(ctx, client, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func TestApplicationsGoHasNoCGOImport(t *testing.T) {
	for _, filename := range []string{"applications_go.go", "applications_go_test.go"} {
		file, err := parser.ParseFile(token.NewFileSet(), filename, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", filename, err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import %q in %s: %v", imp.Path.Value, filename, err)
			}
			if path == "C" {
				t.Fatalf("%s must not import \"C\"", filename)
			}
		}
	}
}
