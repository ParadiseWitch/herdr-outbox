package store

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"herdr-outbox/internal/model"
)

var pngBytes = append([]byte("\x89PNG\r\n\x1a\n"), []byte("image")...)

// A pasted picture has to land somewhere the message can still name it after a
// restart, and two pastes into one message must not overwrite each other.
func TestSaveAttachmentKeepsEveryPaste(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Create(&model.Message{Content: "看图\n", Trigger: model.Trigger{Kind: model.TriggerManual}})
	if err != nil {
		t.Fatal(err)
	}

	first, err := s.SaveAttachment(m.ID, pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.SaveAttachment(m.ID, append(pngBytes, 'x'))
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Fatalf("two pastes wrote the same path %q", first)
	}
	if !filepath.IsAbs(first) {
		t.Fatalf("path %q is not absolute; an agent runs in its own project directory", first)
	}
	if filepath.Dir(first) != s.AttachmentDir() {
		t.Fatalf("path %q is outside %q", first, s.AttachmentDir())
	}
	if !strings.Contains(filepath.Base(first), m.ID) {
		t.Fatalf("name %q does not say which message it belongs to", filepath.Base(first))
	}
	for _, p := range []string{first, second} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("stored image unreadable: %v", err)
		}
		if !bytes.HasPrefix(data, pngBytes) {
			t.Fatalf("stored bytes were altered: %q", data)
		}
	}
	data, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if data[len(data)-1] != 'x' {
		t.Fatalf("second paste lost its own bytes: %q", data)
	}
}

// The attachments directory lives inside the outbox directory, so listing
// messages must not trip over it or start reporting pictures as messages.
func TestAttachmentsDoNotBecomeMessages(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Create(&model.Message{Content: "一条\n", Trigger: model.Trigger{Kind: model.TriggerManual}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAttachment(m.ID, pngBytes); err != nil {
		t.Fatal(err)
	}
	msgs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0].ID != m.ID {
		t.Fatalf("list = %d entries, want just the message", len(msgs))
	}
}

func TestSaveAttachmentRejectsEmpty(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveAttachment("x", nil); err == nil {
		t.Fatal("an empty attachment was stored")
	}
	if _, err := os.Stat(s.AttachmentDir()); err == nil {
		t.Fatal("a rejected paste created the attachments directory")
	}
}

// An id from frontmatter can contain path separators; the file must still land
// inside the attachments directory rather than beside it.
func TestSaveAttachmentKeepsHostileIDInside(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "outbox"))
	if err != nil {
		t.Fatal(err)
	}
	path, err := s.SaveAttachment("../../escape", pngBytes)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(path) != s.AttachmentDir() {
		t.Fatalf("path %q escaped %q", path, s.AttachmentDir())
	}
}
