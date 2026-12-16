package main

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

func TestHerdrLaunchContextFollowsFocusInAPopup(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("HERDR_ENV", "1")
	ctx := context.Background()
	launch, err := launchContext(ctx, globalOptions{Backend: "herdr"})
	if err != nil || !launch.FollowFocus || launch.Pinned || launch.Pane != "" {
		t.Fatalf("launch context in Herdr popup = %+v, %v", launch, err)
	}
	t.Setenv("HERDR_PANE_ID", "w1:p1")
	launch, err = launchContext(ctx, globalOptions{Backend: "herdr"})
	if err != nil || !launch.FollowFocus || launch.Pane != "w1:p1" {
		t.Fatalf("launch context in Herdr pane = %+v, %v", launch, err)
	}
	t.Setenv("HERDR_ENV", "")
	t.Setenv("HERDR_PANE_ID", "")
	launch, err = launchContext(ctx, globalOptions{Backend: "herdr"})
	if err != nil || launch.FollowFocus || launch.Pane != "" {
		t.Fatalf("launch context outside Herdr = %+v, %v", launch, err)
	}
}

func TestRexSelectionAndDataDirectories(t *testing.T) {
	t.Setenv("REX_BLOCK", "")
	t.Setenv("HERDR_OUTBOX_DIR", "")
	herdr := globalOptions{}
	if err := herdr.selectBackend(); err != nil || herdr.Backend != "herdr" {
		t.Fatalf("default backend = %q, %v", herdr.Backend, err)
	}
	herdrDir, err := resolveDir(herdr)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("REX_BLOCK", "block:current")
	rex := globalOptions{}
	if err := rex.selectBackend(); err != nil || rex.Backend != "rex" {
		t.Fatalf("Rex pane backend = %q, %v", rex.Backend, err)
	}
	if dir, err := resolveDir(rex); err != nil || dir != herdrDir+"-rex" {
		t.Fatalf("Rex default directory = %q, %v", dir, err)
	}
	if err := herdr.selectBackend(); err != nil || herdr.Backend != "herdr" {
		t.Fatalf("explicit Herdr backend = %q, %v", herdr.Backend, err)
	}
	custom := filepath.Join(t.TempDir(), "custom")
	t.Setenv("HERDR_OUTBOX_DIR", custom)
	if dir, err := resolveDir(rex); err != nil || dir != custom {
		t.Fatalf("Rex custom directory = %q, %v", dir, err)
	}
}

func TestRexServerSelectorCanMatchACommandName(t *testing.T) {
	t.Setenv("REX_BLOCK", "")
	var opts globalOptions
	tail := parseGlobalFlags([]string{"--rex-server", "server", "panes"}, &opts)
	if err := opts.selectBackend(); err != nil || opts.Backend != "rex" || opts.RexServer != "server" || !reflect.DeepEqual(tail, []string{"panes"}) {
		t.Fatalf("backend options = %+v, command = %v, error = %v", opts, tail, err)
	}
}
