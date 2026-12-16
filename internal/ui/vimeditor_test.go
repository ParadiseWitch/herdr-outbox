package ui

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"herdr-outbox/internal/clip"
	"herdr-outbox/internal/config"
	"herdr-outbox/internal/dataprovider"
	"herdr-outbox/internal/model"
	"herdr-outbox/internal/store"
)

// GoEditor listens for signals in a command. Run commands concurrently like the
// real runtime, with all model updates remaining on this test's goroutine.
type vimHarness struct {
	t      *testing.T
	m      *Model
	st     *store.Store
	id     string
	events chan tea.Msg
	done   chan struct{}
	wg     sync.WaitGroup
}

func newVimHarness(t *testing.T, body string) *vimHarness {
	t.Helper()
	m, st, _ := newTestModel(t, 100, 30)
	m.editorMode = config.EditorMode("vim")
	created := newDraft(t, st, body)
	m.reload(t)
	h := &vimHarness{t: t, m: m, st: st, id: created.ID, events: make(chan tea.Msg, 256), done: make(chan struct{})}
	t.Cleanup(func() {
		if h.m.vim != nil {
			h.m.closeEditor()
		}
		close(h.done)
		finished := make(chan struct{})
		go func() { h.wg.Wait(); close(finished) }()
		select {
		case <-finished:
		case <-time.After(2 * time.Second):
			t.Error("Vim commands did not stop after closing the editor")
		}
	})
	h.key(typed("e"))
	h.until(func() bool { return h.m.vim != nil })
	return h
}

func (h *vimHarness) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	h.wg.Add(1)
	go func() {
		defer h.wg.Done()
		msg := cmd()
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				h.run(sub)
			}
			return
		}
		if msg != nil {
			select {
			case h.events <- msg:
			case <-h.done:
			}
		}
	}()
}

func (h *vimHarness) update(msg tea.Msg) {
	next, cmd := h.m.Update(msg)
	h.m = next.(*Model)
	h.run(cmd)
}

func (h *vimHarness) key(msg tea.KeyMsg) { h.t.Helper(); h.update(msg) }

func (h *vimHarness) keys(s string) {
	for _, r := range s {
		h.key(typed(string(r)))
	}
}

func (h *vimHarness) ex(s string) {
	h.keys(":" + s)
	h.key(tea.KeyMsg{Type: tea.KeyEnter})
}

func (h *vimHarness) until(check func() bool) {
	h.t.Helper()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for !check() {
		select {
		case msg := <-h.events:
			h.update(msg)
		case <-deadline.C:
			h.t.Fatalf("timed out; mode=%v notice=%q", h.m.mode, h.m.notice)
		}
	}
}

func TestVimModesUnicodeAndUndo(t *testing.T) {
	h := newVimHarness(t, "hello world")
	if !h.m.vim.editor.IsNormalMode() {
		t.Fatal("editor should open in Normal mode")
	}
	original := h.m.vim.editor.GetCurrentContent()
	h.keys("i")
	h.key(typed("中文🙂"))
	if got := h.m.vim.editor.GetCurrentContent(); !strings.HasPrefix(got, "中文🙂hello") {
		t.Fatalf("Unicode input = %q", got)
	}
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	if h.m.mode != modeEdit || !h.m.vim.editor.IsNormalMode() {
		t.Fatal("Esc should return to Normal without closing")
	}
	h.keys("u")
	if got := h.m.vim.editor.GetCurrentContent(); got != original {
		t.Fatalf("undo = %q, want %q", got, original)
	}
	h.key(tea.KeyMsg{Type: tea.KeyCtrlR})
	if !strings.HasPrefix(h.m.vim.editor.GetCurrentContent(), "中文🙂") {
		t.Fatal("redo lost Unicode input")
	}
}

func TestVimWriteThenWriteQuit(t *testing.T) {
	h := newVimHarness(t, "original")
	h.keys("iadded ")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.ex("w")
	h.until(func() bool { return h.m.notice == "已保存" })
	if h.m.mode != modeEdit {
		t.Fatal(":w should keep editing")
	}
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.Content, "added original") {
		t.Fatalf("saved body = %q", stored.Content)
	}
	h.ex("wq")
	h.until(func() bool { return h.m.mode == modeBrowse })
	if h.m.byID(h.id) == nil {
		t.Fatal("saved message disappeared")
	}
}

func TestVimQuitGuardsDirtyBuffer(t *testing.T) {
	h := newVimHarness(t, "keep me")
	h.keys("ix")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.ex("q")
	if h.m.mode != modeEdit {
		t.Fatal(":q discarded unsaved edits")
	}
	h.ex("q!")
	if h.m.mode != modeBrowse {
		t.Fatal(":q! should close")
	}
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(stored.Content) != "keep me" {
		t.Fatalf("discard leaked edits: %q", stored.Content)
	}
}

type failingVimProvider struct{ dataprovider.DataProvider }

func (p failingVimProvider) UpdateContent(context.Context, string, string) (*model.Message, error) {
	return nil, errors.New("offline")
}

func TestVimSaveFailureKeepsBuffer(t *testing.T) {
	h := newVimHarness(t, "original")
	h.m.provider = failingVimProvider{h.m.provider}
	h.keys("ix")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	body := h.m.vim.editor.GetCurrentContent()
	h.ex("wq")
	h.until(func() bool { return strings.Contains(h.m.notice, "offline") })
	if h.m.mode != modeEdit || h.m.vim.editor.GetCurrentContent() != body {
		t.Fatal("failed save closed or lost the buffer")
	}
	h.ex("q")
	if h.m.mode != modeEdit {
		t.Fatal("failed save marked buffer clean")
	}
}

func TestVimClipboardPasteAndUndo(t *testing.T) {
	h := newVimHarness(t, "abc")
	original := h.m.vim.editor.GetCurrentContent()
	h.m = withClipboard(h.m, clip.Payload{Text: "中文\n:quit!\n"}, nil)
	h.key(tea.KeyMsg{Type: tea.KeyCtrlV})
	h.until(func() bool { return strings.Contains(h.m.vim.editor.GetCurrentContent(), ":quit!") })
	if h.m.mode != modeEdit {
		t.Fatal("pasted text executed a command")
	}
	h.keys("u")
	if got := h.m.vim.editor.GetCurrentContent(); got != original {
		t.Fatalf("paste undo = %q, want %q", got, original)
	}
}

func TestVimSearchVisualAndResize(t *testing.T) {
	h := newVimHarness(t, "hello target\n中文末尾")
	h.keys("/target")
	h.key(tea.KeyMsg{Type: tea.KeyEnter})
	if col := h.m.vim.editor.GetCursorPosition().Col; col != 6 {
		t.Fatalf("search column = %d, want 6", col)
	}
	h.keys("vll")
	if !h.m.vim.editor.IsVisualMode() {
		t.Fatal("v did not enter Visual mode")
	}
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.update(tea.WindowSizeMsg{Width: 45, Height: 12})
	view := h.m.View()
	if !strings.Contains(view, "NORMAL") {
		t.Fatalf("mode missing from view: %q", view)
	}
}

func TestVimImagePasteKeepsPathsOnTheirOwnLines(t *testing.T) {
	h := newVimHarness(t, "original")
	h.m = withClipboard(h.m, clip.Payload{Image: pastePNG}, nil)
	h.key(tea.KeyMsg{Type: tea.KeyCtrlV})
	h.until(func() bool { return strings.Contains(h.m.vim.editor.GetCurrentContent(), ".png") })
	body := h.m.vim.editor.GetCurrentContent()
	path := strings.Split(body, "\n")[0]
	if !strings.HasSuffix(path, ".png") {
		t.Fatalf("path glued to prose: %q", body)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("attachment: %v", err)
	}
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Content, ".png") {
		t.Fatal("pasting saved the message without :w")
	}
}

func TestVimOldEventsCannotChangeAnotherEditor(t *testing.T) {
	h := newVimHarness(t, "first")
	old := h.m.vim
	h.ex("q!")
	h.key(typed("e"))
	h.until(func() bool { return h.m.vim != nil && h.m.vim != old })
	body := h.m.vim.editor.GetCurrentContent()
	h.update(editorPasteMsg{id: h.id, owner: old, insert: "stale paste"})
	h.update(vimSavedMsg{owner: old, body: "stale save", close: true})
	if h.m.mode != modeEdit || h.m.vim.editor.GetCurrentContent() != body {
		t.Fatal("stale event changed the new editor")
	}
}

func TestVimBracketedPasteIsLiteralInNormalMode(t *testing.T) {
	h := newVimHarness(t, "original")
	paste := typed(":q!\n中文")
	paste.Paste = true
	h.key(paste)
	if h.m.mode != modeEdit || !strings.Contains(h.m.vim.editor.GetCurrentContent(), ":q!\n中文") {
		t.Fatal("bracketed paste was treated as commands")
	}
}

func TestVimVisualYankUsesInjectedClipboard(t *testing.T) {
	h := newVimHarness(t, "hello world")
	copied := ""
	h.m.writeClipboard = func(s string) error { copied = s; return nil }
	h.keys("vlly")
	if copied != "hel" {
		t.Fatalf("visual yank = %q, want hel", copied)
	}
}

func TestVimWriteThenQuitAdoptsPendingQueueTrigger(t *testing.T) {
	h := newVimHarness(t, "new message")
	h.m.pendingTrigger = model.TriggerAfterCompletion
	h.m.pendingTriggerID = h.id
	h.keys("iadded ")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.ex("w")
	h.until(func() bool { return h.m.notice == "已保存" })
	h.ex("wq")
	h.until(func() bool { return h.m.mode == modeBrowse })
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Trigger.Kind != model.TriggerAfterCompletion {
		t.Fatalf("trigger = %q, want after_completion", stored.Trigger.Kind)
	}
}

func TestVimMappedWriteQuitSavesBeforeClosing(t *testing.T) {
	h := newVimHarness(t, "original")
	h.ex("nnoremap Q :wq<CR>")
	h.keys("iadded ")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.keys("Q")
	h.until(func() bool { return h.m.mode == modeBrowse })
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.Content, "added original") {
		t.Fatalf("mapped :wq did not save: %q", stored.Content)
	}
}

func TestVimMappedXCanRetryAfterSaveFailure(t *testing.T) {
	h := newVimHarness(t, "original")
	provider := h.m.provider
	h.m.provider = failingVimProvider{provider}
	h.ex("nnoremap Q :x<CR>")
	h.keys("iadded ")
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.keys("Q")
	h.until(func() bool { return strings.Contains(h.m.notice, "offline") })
	if !h.m.vim.editor.HasChanges() {
		t.Fatal("failed mapped save marked GoEditor clean")
	}
	h.m.provider = provider
	h.keys("Q")
	h.until(func() bool { return h.m.mode == modeBrowse })
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored.Content, "added original") {
		t.Fatalf("retry lost edits: %q", stored.Content)
	}
}

func TestVimHelpDescribesTheVimEditor(t *testing.T) {
	m, _, _ := newTestModel(t, 100, 30)
	m.editorMode = config.EditorVim
	view := m.helpView(100)
	if !strings.Contains(view, "Vim") || strings.Contains(view, "外部编辑器：") {
		t.Fatalf("incorrect editor help: %q", view)
	}
}
