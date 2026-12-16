package ui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"herdr-outbox/internal/clip"
	"herdr-outbox/internal/model"
	"herdr-outbox/internal/store"
)

var pastePNG = append([]byte("\x89PNG\r\n\x1a\n"), []byte("screenshot")...)

// withClipboard hands the editor a payload instead of letting it read the real
// clipboard, so these tests neither depend on nor disturb what the person running
// the suite happens to have copied.
func withClipboard(m *Model, p clip.Payload, err error) *Model {
	m.readClipboard = func(context.Context) (clip.Payload, error) { return p, err }
	return m
}

func editingDraft(t *testing.T, body string) (*Model, *store.Store, *model.Message) {
	t.Helper()
	m, st, _ := newTestModel(t, 100, 30)
	created := newDraft(t, st, body)
	m.reload(t)
	m = sendKey(t, m, typed("e"), 8)
	if m.mode != modeEdit {
		t.Fatalf("mode = %v, want modeEdit", m.mode)
	}
	return m, st, created
}

// A screenshot has no path until it is written down. What the agent receives is
// text, so the paste has to store the picture and insert somewhere to open it —
// and it must not save the message, which is still ctrl+s's job.
func TestPasteImageStoresItAndInsertsThePath(t *testing.T) {
	m, st, created := editingDraft(t, "看这张图")
	m = withClipboard(m, clip.Payload{Image: pastePNG}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	body := m.textarea.Value()
	var path string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasSuffix(strings.TrimSpace(line), ".png") {
			path = strings.TrimSpace(line)
		}
	}
	if path == "" {
		t.Fatalf("no image path in the buffer: %q", body)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("inserted path %q is not absolute; the agent runs in its own project", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pasted image was not stored: %v", err)
	}
	if string(data) != string(pastePNG) {
		t.Fatal("stored image differs from what was pasted")
	}
	if !strings.Contains(m.notice, "已插入图片") {
		t.Fatalf("notice = %q", m.notice)
	}
	if m.mode != modeEdit {
		t.Fatalf("a paste left the editor: mode = %v", m.mode)
	}
	stored, err := st.Get(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Content, ".png") {
		t.Fatalf("paste saved the body behind the user's back: %q", stored.Content)
	}
}

// Copied files already exist and belong to the user: the paste names them, it does
// not copy them into the outbox.
func TestPasteFilesInsertsTheirOwnPaths(t *testing.T) {
	m, st, _ := editingDraft(t, "参考这两个文件")
	files := []string{filepath.Join(t.TempDir(), "one.md"), filepath.Join(t.TempDir(), "two.go")}
	m = withClipboard(m, clip.Payload{Files: files}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	body := m.textarea.Value()
	for _, f := range files {
		if !strings.Contains(body, f) {
			t.Fatalf("path %q missing from %q", f, body)
		}
	}
	if !strings.Contains(m.notice, "2 个文件路径") {
		t.Fatalf("notice = %q", m.notice)
	}
	if _, err := os.Stat(st.AttachmentDir()); err == nil {
		t.Fatal("pasting files created an attachments directory; files are not copied")
	}
}

// Prose is inserted exactly as copied: a paste that added or trimmed newlines
// would quietly rewrite the body the user is composing.
func TestPasteTextIsByteExact(t *testing.T) {
	m, _, _ := editingDraft(t, "")
	text := "第一行\n\n第三行\n"
	m = withClipboard(m, clip.Payload{Text: text}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	if got := m.textarea.Value(); got != text {
		t.Fatalf("buffer = %q, want %q", got, text)
	}
}

// A path glued to the end of a sentence reads as part of it, and the agent would
// be handed a filename with prose stuck to its front.
func TestPastePathStartsItsOwnLine(t *testing.T) {
	m, _, _ := editingDraft(t, "看这张图")
	m = withClipboard(m, clip.Payload{Image: pastePNG}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	body := m.textarea.Value()
	if !strings.HasPrefix(body, "看这张图\n") {
		t.Fatalf("path was glued to the sentence: %q", body)
	}
	if strings.Count(body, "\n") != 1 {
		t.Fatalf("expected exactly one new line, got %q", body)
	}
}

func TestPasteEmptyClipboardSaysSo(t *testing.T) {
	m, _, _ := editingDraft(t, "原文")
	before := m.textarea.Value()
	m = withClipboard(m, clip.Payload{}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	if got := m.textarea.Value(); got != before {
		t.Fatalf("buffer changed from %q to %q", before, got)
	}
	if !strings.Contains(m.notice, "没有可粘贴") {
		t.Fatalf("notice = %q", m.notice)
	}
}

// A helper that fails must say so. Silence would look like an empty clipboard and
// send the user off copying the thing again.
func TestPasteFailureIsReported(t *testing.T) {
	m, _, _ := editingDraft(t, "原文")
	before := m.textarea.Value()
	m = withClipboard(m, clip.Payload{}, errors.New("powershell missing"))

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	if got := m.textarea.Value(); got != before {
		t.Fatalf("buffer changed from %q to %q", before, got)
	}
	if !strings.Contains(m.notice, "粘贴失败") || !strings.Contains(m.notice, "powershell missing") {
		t.Fatalf("notice = %q; want the failure and its reason", m.notice)
	}
}

// A path names a file on this machine. An agent on a saved SSH machine cannot open
// it, and the moment of the paste is the only point where the user can still act.
func TestPasteWarnsWhenTheTargetIsRemote(t *testing.T) {
	m, st, _ := newTestModel(t, 100, 30)
	snap := remoteSnapshot(t)
	m.snapshot = snap
	created, err := st.Create(&model.Message{
		Content: "远端看图\n",
		Target:  model.Target{Session: "ssh:d2a66", Workspace: "w1", Pane: "w1:p1"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	for i, msg := range m.msgs {
		if msg.ID == created.ID {
			m.cursor = i
		}
	}
	m = sendKey(t, m, typed("e"), 8)
	if m.mode != modeEdit {
		t.Fatalf("mode = %v, want modeEdit", m.mode)
	}
	m = withClipboard(m, clip.Payload{Image: pastePNG}, nil)

	m = sendKey(t, m, tea.KeyMsg{Type: tea.KeyCtrlV}, 8)

	if !strings.Contains(m.notice, "远程机器 192.168.6.153") {
		t.Fatalf("notice = %q; want the remote caveat", m.notice)
	}
	if !strings.Contains(m.notice, "远端读不到本机路径") {
		t.Fatalf("notice = %q; want it to say the path is unreadable there", m.notice)
	}
}
