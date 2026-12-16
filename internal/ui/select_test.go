package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
)

// selecting opens the editor on a known body and records what a copy would put on
// the clipboard, so no test touches the real one.
func selecting(t *testing.T, body string) (*Model, *string) {
	t.Helper()
	m, _, _ := editingDraft(t, "占位")
	m.textarea.SetValue(body)
	// SetValue leaves the cursor at the end of the buffer, and CursorStart only
	// goes to the start of that line; the span tests need the very first cell.
	m.textarea, _ = m.textarea.Update(tea.KeyMsg{Type: tea.KeyCtrlHome})
	copied := ""
	m.writeClipboard = func(s string) error { copied = s; return nil }
	return m, &copied
}

func key(k string) tea.KeyMsg {
	switch k {
	case "shift+right":
		return tea.KeyMsg{Type: tea.KeyShiftRight}
	case "shift+left":
		return tea.KeyMsg{Type: tea.KeyShiftLeft}
	case "shift+down":
		return tea.KeyMsg{Type: tea.KeyShiftDown}
	case "right":
		return tea.KeyMsg{Type: tea.KeyRight}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "ctrl+@":
		return tea.KeyMsg{Type: tea.KeyCtrlAt}
	case "alt+a":
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("a"), Alt: true}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEsc}
	}
	return typed(k)
}

// The point of the whole feature: drag a span with the keyboard and get exactly
// those characters, not the line, not the buffer.
func TestShiftSelectCopiesTheExactSpan(t *testing.T) {
	m, copied := selecting(t, "hello world")
	for range 5 {
		m = sendKey(t, m, key("shift+right"), 4)
	}
	if m.editSel == nil {
		t.Fatal("shift+right did not start a selection")
	}
	m = sendKey(t, m, key("ctrl+c"), 4)
	if *copied != "hello" {
		t.Fatalf("copied %q, want %q", *copied, "hello")
	}
	if !strings.Contains(m.notice, "已复制 5") {
		t.Fatalf("notice = %q", m.notice)
	}
	if m.mode != modeEdit {
		t.Fatalf("copying left the editor: %v", m.mode)
	}
}

// Selecting backwards from the cursor has to copy the same span as forwards.
func TestBackwardSelectionCopiesTheSameText(t *testing.T) {
	m, copied := selecting(t, "hello world")
	m.textarea, _ = m.textarea.Update(tea.KeyMsg{Type: tea.KeyEnd})
	for range 5 {
		m = sendKey(t, m, key("shift+left"), 4)
	}
	m = sendKey(t, m, key("ctrl+c"), 4)
	if *copied != "world" {
		t.Fatalf("copied %q, want %q", *copied, "world")
	}
}

// The mark is the emacs way in, and it keeps ctrl+a meaning line start.
func TestMarkThenPlainMoveExtends(t *testing.T) {
	m, copied := selecting(t, "hello world")
	m = sendKey(t, m, key("ctrl+@"), 4)
	if m.editSel == nil || !m.editSel.marked {
		t.Fatal("ctrl+space did not set the mark")
	}
	for range 3 {
		m = sendKey(t, m, key("right"), 4)
	}
	m = sendKey(t, m, key("ctrl+c"), 4)
	if *copied != "hel" {
		t.Fatalf("copied %q, want %q", *copied, "hel")
	}
}

func TestSelectAllCopiesTheWholeBody(t *testing.T) {
	m, copied := selecting(t, "第一行\n第二行\n第三行")
	m = sendKey(t, m, key("alt+a"), 4)
	m = sendKey(t, m, key("ctrl+c"), 4)
	if *copied != "第一行\n第二行\n第三行" {
		t.Fatalf("copied %q", *copied)
	}
}

// A selection spans rows: the copy joins them the way they are drawn, which is
// what dragging over the same rows in a terminal would give.
func TestSelectionAcrossRows(t *testing.T) {
	m, copied := selecting(t, "abc\ndef\nghi")
	for range 4 { // past "abc" and the newline, onto the second row
		m = sendKey(t, m, key("shift+right"), 4)
	}
	m = sendKey(t, m, key("shift+down"), 4)
	m = sendKey(t, m, key("ctrl+c"), 4)
	if *copied != "abc\ndef\n" {
		t.Fatalf("copied %q, want %q", *copied, "abc\ndef\n")
	}
}

func TestEscClearsSelectionButKeepsEditing(t *testing.T) {
	m, _ := selecting(t, "hello")
	m = sendKey(t, m, key("shift+right"), 4)
	m = sendKey(t, m, key("esc"), 4)
	if m.editSel != nil {
		t.Fatal("esc left the selection in place")
	}
	if m.mode != modeEdit {
		t.Fatalf("esc closed the editor instead of clearing: %v", m.mode)
	}
}

// A highlight over text that has moved under it would be a lie, so an edit drops
// it rather than trying to follow the change.
func TestTypingDropsTheSelection(t *testing.T) {
	m, _ := selecting(t, "hello")
	m = sendKey(t, m, key("shift+right"), 4)
	m = sendKey(t, m, typed("X"), 4)
	if m.editSel != nil {
		t.Fatal("typing kept a stale selection")
	}
	if !strings.Contains(m.textarea.Value(), "X") {
		t.Fatalf("the keystroke did not reach the buffer: %q", m.textarea.Value())
	}
}

// ctrl+c has always closed the editor; it must keep doing that when nothing is
// selected, or the way out of the editor disappears.
func TestCtrlCWithoutSelectionStillCloses(t *testing.T) {
	m, copied := selecting(t, "hello")
	m = sendKey(t, m, key("ctrl+c"), 4)
	if m.mode != modeBrowse {
		t.Fatalf("mode = %v, want modeBrowse", m.mode)
	}
	if *copied != "" {
		t.Fatalf("closing the editor copied %q", *copied)
	}
}

// The selection is drawn by the editor rather than the textarea, so the two must
// lay the text out identically — otherwise starting a selection re-flows the body
// under the user's eyes.
func TestSelectionViewDoesNotReflowTheBody(t *testing.T) {
	body := strings.Repeat("以图搜图的图片选择器组件 ", 12) + "\n第二段"
	m, _ := selecting(t, body)
	plain := ansi.Strip(m.textarea.View())

	m = sendKey(t, m, key("shift+right"), 4)
	selected := ansi.Strip(m.editOverlay(30))

	for _, line := range strings.Split(plain, "\n") {
		trimmed := strings.TrimRight(strings.TrimPrefix(line, "│ "), " ")
		if trimmed == "" || strings.HasPrefix(trimmed, "~") {
			continue
		}
		if !strings.Contains(selected, trimmed) {
			t.Fatalf("row %q disappeared once selection was drawn", trimmed)
		}
	}
}

// A selection is recorded in screen cells; a new width re-flows every row, so it
// has to be dropped rather than left pointing at different text.
func TestResizeDropsTheSelection(t *testing.T) {
	m, _ := selecting(t, "hello world")
	m = sendKey(t, m, key("shift+right"), 4)
	m.width = 60
	m.sizeTextarea()
	if m.editSel != nil {
		t.Fatal("a resize kept a selection whose cells no longer mean the same text")
	}
}

// The highlight has to land on the selected characters themselves. Text surviving
// the render is not enough: a span drawn one cell over would look right and copy
// right while showing the user the wrong thing.
func TestHighlightCoversExactlyTheSelectedCells(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(termenv.Ascii)

	m, _ := selecting(t, "hello world")
	for range 5 {
		m = sendKey(t, m, key("shift+right"), 4)
	}
	out := m.editOverlay(12)

	// Collect the reversed runs: that is what the eye reads as the selection.
	var lit strings.Builder
	for _, part := range strings.Split(out, "\x1b[7m") {
		if end := strings.Index(part, "\x1b["); end >= 0 {
			lit.WriteString(part[:end])
		}
	}
	// The cursor sits just past the span and is drawn reversed too, so it is the
	// one extra cell: the space after "hello".
	if got := lit.String(); got != "hello " {
		t.Fatalf("highlighted %q, want the span plus the cursor cell %q", got, "hello ")
	}
}
