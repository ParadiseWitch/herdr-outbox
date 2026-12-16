package server

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"herdr-outbox/internal/client"
	"herdr-outbox/internal/model"
)

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), []byte("screenshot")...)

// With a remote TUI the clipboard is on the user's machine but the store is here,
// so the image has to cross the wire and come back as a path on this host — the
// host a local session's agent runs on.
func TestAttachmentCrossesTheWire(t *testing.T) {
	srv, ctx, dir, _ := newTestServer(t)
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := client.New("http://" + srv.Addr())
	m, err := c.CreateMessage(ctx, &model.Message{
		Content: "看这张图\n",
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}

	path, err := c.SaveAttachment(ctx, m.ID, pngBytes)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("path %q is not absolute", path)
	}
	if !strings.HasPrefix(path, filepath.Join(dir, "attachments")) {
		t.Fatalf("path %q is not beside the messages in %q", path, dir)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("stored image unreadable: %v", err)
	}
	if !bytes.Equal(data, pngBytes) {
		t.Fatal("the image was altered in transit")
	}

	// The message itself is untouched: the editor saves the body on ctrl+s, and a
	// paste that rewrote the message would reload the list under the user.
	got, err := c.GetContent(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got != m.Content {
		t.Fatalf("content changed to %q; a paste must not save the body", got)
	}
}

// Anything that is not a PNG is refused rather than written to a .png the agent
// would then fail to open.
func TestAttachmentRejectsNonPNG(t *testing.T) {
	srv, ctx, _, _ := newTestServer(t)
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := client.New("http://" + srv.Addr())
	m, err := c.CreateMessage(ctx, &model.Message{
		Content: "x\n", Trigger: model.Trigger{Kind: model.TriggerManual}, Status: model.StatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SaveAttachment(ctx, m.ID, []byte("GIF89a nope")); err == nil {
		t.Fatal("a non-PNG body was accepted")
	}
}

func TestAttachmentNeedsARealMessage(t *testing.T) {
	srv, ctx, _, _ := newTestServer(t)
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	c := client.New("http://" + srv.Addr())
	if _, err := c.SaveAttachment(context.Background(), "no-such-message", pngBytes); err == nil {
		t.Fatal("an attachment was stored for a message that does not exist")
	}
}
