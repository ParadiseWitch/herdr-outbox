package ui

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	teav2 "charm.land/bubbletea/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/ionut-t/goeditor"
	"github.com/ionut-t/goeditor/core"
)

// Each open gets a fresh GoEditor and a lifetime token. Commands from a previous
// editor can finish after another message has been opened; they must be ignored.
type vimEditor struct {
	editor            goeditor.Model
	buffer            *vimBuffer
	done              chan struct{}
	saving            bool
	saved             bool
	closeAfterSave    bool
	ignoreLibraryQuit bool
	mu                sync.Mutex
	active            int
}

// GoEditor optimistically marks SaveContent before notifying its host. Keep
// the saved snapshot separately so a provider failure can restore it without
// replacing text or resetting GoEditor's recording buffer and undo history.
type vimBuffer struct {
	core.Buffer
	saved string
}

func (b *vimBuffer) SaveContent()            { b.saved = b.GetCurrentContent() }
func (b *vimBuffer) GetSavedContent() string { return b.saved }
func (b *vimBuffer) IsModified() bool        { return b.saved != b.GetCurrentContent() }

type vimEventMsg struct {
	owner *vimEditor
	msg   teav2.Msg
}

type vimSavedMsg struct {
	owner *vimEditor
	body  string
	close bool
	err   error
}

type vimClipboard struct{ m *Model }

func (c vimClipboard) Write(s string) error { return c.m.writeClipboard(s) }
func (c vimClipboard) Read() (string, error) {
	p, err := c.m.readClipboard(context.Background())
	return p.Text, err
}

func (m *Model) openVimEditor(content string) tea.Cmd {
	if m.vim != nil {
		m.stopVimEditor()
	}
	v := &vimEditor{editor: goeditor.New(80, 20, goeditor.WithClipboard(vimClipboard{m})), done: make(chan struct{})}
	v.editor.WithTheme(workbenchEditorTheme())
	v.buffer = &vimBuffer{Buffer: core.NewBufferFromBytes([]byte(content)), saved: content}
	v.editor.GetEditor().SetBuffer(v.buffer)
	v.editor.SetPlaceholder("按 i 输入消息内容")
	v.editor.Focus()
	m.vim = v
	m.sizeTextarea()
	return bridgeVimCmd(v, v.editor.Init())
}

func (m *Model) stopVimEditor() {
	v := m.vim
	if v == nil {
		return
	}
	close(v.done)
	v.editor.Blur()
	// A command that started just before close can reach the listener after
	// another listener consumed its wakeup. Keep waking until every command
	// already admitted by the lifetime gate has returned.
	go func() {
		for {
			v.mu.Lock()
			active := v.active
			v.mu.Unlock()
			if active == 0 {
				return
			}
			v.editor.GetEditor().DispatchSignal(core.QuitSignal{})
			time.Sleep(time.Millisecond)
		}
	}()
	m.vim = nil
}

// Commands execute in the v1 runtime, while their messages stay scoped to the
// editor. A v2 batch must be expanded before the v1 runtime can schedule it.
func bridgeVimCmd(v *vimEditor, cmd teav2.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	return func() tea.Msg {
		v.mu.Lock()
		select {
		case <-v.done:
			v.mu.Unlock()
			return nil
		default:
		}
		v.active++
		v.mu.Unlock()
		defer func() { v.mu.Lock(); v.active--; v.mu.Unlock() }()
		msg := cmd()
		if msg == nil {
			return nil
		}
		if batch, ok := msg.(teav2.BatchMsg); ok {
			out := make(tea.BatchMsg, 0, len(batch))
			for _, sub := range batch {
				if wrapped := bridgeVimCmd(v, sub); wrapped != nil {
					out = append(out, wrapped)
				}
			}
			return out
		}
		return vimEventMsg{owner: v, msg: msg}
	}
}

func (m *Model) updateVim(msg teav2.Msg) tea.Cmd {
	v := m.vim
	var cmd teav2.Cmd
	v.editor, cmd = v.editor.Update(msg)
	return bridgeVimCmd(v, cmd)
}

func (m *Model) onVimEvent(msg vimEventMsg) (tea.Model, tea.Cmd) {
	if m.mode != modeEdit || m.vim != msg.owner {
		return m, nil
	}
	switch event := msg.msg.(type) {
	case goeditor.ErrorMsg:
		m.setNotice("编辑器：" + event.Error.Error())
	case goeditor.QuitMsg:
		if m.vim.ignoreLibraryQuit {
			m.vim.ignoreLibraryQuit = false
			return m, nil
		}
		// :wq is intercepted before GoEditor marks the buffer saved. A quit
		// originating in a mapping still receives the host's unsaved guard.
		if m.vim.saving {
			m.vim.closeAfterSave = true
			return m, nil
		}
		return m.quitVim(m.vim.editor.HasChanges())
	case goeditor.SaveMsg:
		state := m.vim.editor.GetEditor().GetState()
		closeAfter := state.Quit
		if closeAfter {
			// :x/:wq produce Save then Quit before the provider finishes.
			// Let the save result decide whether to close, and consume that
			// paired Quit even if it arrives after a failed save.
			m.vim.ignoreLibraryQuit = true
			state.Quit = false
			m.vim.editor.GetEditor().SetState(state)
		}
		_, cmd := m.saveVim(closeAfter)
		if m.vim == nil {
			return m, cmd
		}
		return m, tea.Batch(cmd, bridgeVimCmd(m.vim, m.vim.editor.Init()))
	}
	return m, m.updateVim(msg.msg)
}

func (m *Model) onVimKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.vim.saving {
		return m, nil
	}
	if msg.Paste {
		return m, m.insertVim(string(msg.Runes), false)
	}
	switch msg.String() {
	case "ctrl+s":
		return m, nil
	case "ctrl+v":
		// Reuse the application's image/file clipboard handler. Ctrl+V is
		// deliberately reserved for it in both Normal and Insert modes.
		return m, m.pasteCmd()
	case "enter":
		if m.vim.editor.IsCommandMode() {
			line := strings.TrimSpace(strings.TrimPrefix(m.vim.editor.GetEditor().GetState().CommandLine, ":"))
			if handled, next, cmd := m.vimCommand(line); handled {
				return next, cmd
			}
		}
	}
	var cmds []tea.Cmd
	for _, key := range vimKeys(msg) {
		cmds = append(cmds, m.updateVim(key))
	}
	return m, tea.Batch(cmds...)
}

func (m *Model) vimCommand(line string) (bool, tea.Model, tea.Cmd) {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false, m, nil
	}
	// File commands belong to the provider, never to GoEditor's filesystem.
	switch fields[0] {
	case "w", "write", "w!", "write!", "wq", "wq!", "x", "xit", "q", "quit", "q!", "quit!":
		m.vim.editor.SetNormalMode()
		if len(fields) > 1 {
			m.setNotice("请使用 :w 保存当前消息，不支持另存为文件")
			return true, m, nil
		}
		switch fields[0] {
		case "q", "quit":
			next, cmd := m.quitVim(false)
			return true, next, cmd
		case "q!", "quit!":
			next, cmd := m.quitVim(true)
			return true, next, cmd
		}
		next, cmd := m.saveVim(fields[0] != "w" && fields[0] != "write" && fields[0] != "w!" && fields[0] != "write!")
		return true, next, cmd
	}
	return false, m, nil
}

func (m *Model) quitVim(force bool) (tea.Model, tea.Cmd) {
	if !force && m.vim.editor.GetCurrentContent() != m.editOriginal {
		m.setNotice("有未保存的修改；:w 保存，:q! 放弃")
		return m, nil
	}
	return m.finishVimEdit()
}

func (m *Model) finishVimEdit() (tea.Model, tea.Cmd) {
	id, saved := m.editID, m.vim.saved
	m.closeEditor()
	if saved {
		return m.afterEdit(editorDoneMsg{id: id, saved: true})
	}
	if m.pendingTriggerID == id {
		m.pendingTrigger, m.pendingTriggerID = "", ""
	}
	return m, nil
}

func (m *Model) saveVim(closeAfter bool) (tea.Model, tea.Cmd) {
	v := m.vim
	if v.saving {
		return m, nil
	}
	body := v.editor.GetCurrentContent()
	if body == m.editOriginal {
		if closeAfter {
			return m.finishVimEdit()
		} else {
			m.setNotice("已保存")
		}
		return m, nil
	}
	v.saving = true
	provider, id := m.provider, m.editID
	return m, func() tea.Msg {
		_, err := provider.UpdateContent(context.Background(), id, body)
		return vimSavedMsg{owner: v, body: body, close: closeAfter, err: err}
	}
}

func (m *Model) onVimSaved(msg vimSavedMsg) (tea.Model, tea.Cmd) {
	if m.mode != modeEdit || m.vim != msg.owner {
		return m, nil
	}
	m.vim.saving = false
	if msg.err != nil {
		m.vim.buffer.saved = m.editOriginal
		m.vim.closeAfterSave = false
		m.setNotice("保存失败: " + msg.err.Error())
		return m, nil
	}
	m.editOriginal = msg.body
	m.vim.saved = true
	m.vim.editor.GetEditor().GetBuffer().SaveContent()
	if msg.close || m.vim.closeAfterSave {
		return m.finishVimEdit()
	}
	m.setNotice("已保存")
	return m, m.loadMsg()
}

// Insert through GoEditor's recording buffer: a paste is literal, supports
// arbitrary Unicode/newlines, and remains a single undoable host edit.
func (m *Model) insertVim(text string, block bool) tea.Cmd {
	v := m.vim
	if text == "" || v.saving {
		return nil
	}
	pos := v.editor.GetCursorPosition()
	buffer := v.editor.GetEditor().GetBuffer()
	if block && pos.Col < buffer.LineRuneCount(pos.Row) {
		text += "\n"
	}
	if block && pos.Col > 0 {
		text = "\n" + text
	}
	if err := buffer.InsertRunesAt(pos.Row, pos.Col, []rune(text)); err != nil {
		m.setNotice("粘贴失败: " + err.Error())
		return nil
	}
	if idx := strings.LastIndexByte(text, '\n'); idx >= 0 {
		pos.Row += strings.Count(text, "\n")
		pos.Col = utf8.RuneCountInString(text[idx+1:])
	} else {
		pos.Col += utf8.RuneCountInString(text)
	}
	cursor := buffer.GetCursor()
	cursor.Position = pos
	cursor.Preferred = pos.Col
	buffer.SetCursor(cursor)
	// Public SetSize rebuilds layout after a host-side edit without resetting
	// content, cursor, selection or undo history.
	m.sizeVimEditor()
	return nil
}

func (m *Model) sizeVimEditor() {
	width := m.width
	if width <= 0 {
		width = 80
	}
	m.vim.editor.SetSize(max(12, width-2), max(2, m.contentHeight()-1))
}

func (m *Model) vimOverlay(bodyHeight int) string {
	title := stTitle.Render(" 编辑消息") + stDim.Render("  Vim")
	if m.vim.editor.GetCurrentContent() != m.editOriginal {
		title += stWarn.Render(" ●")
	}
	body := m.vim.editor.View()
	if spare := bodyHeight - 1 - lipgloss.Height(body); spare > 0 {
		body += strings.Repeat("\n", spare)
	}
	return strings.Join([]string{title, body}, "\n")
}

// v1 and v2 use different key codes. Translate by meaning rather than casting
// numeric codes; Text preserves CJK, emoji and multi-rune input events.
func vimKeys(msg tea.KeyMsg) []teav2.Msg {
	mod := teav2.KeyMod(0)
	if msg.Alt {
		mod |= teav2.ModAlt
	}
	key := func(code rune, text string) teav2.Msg {
		return teav2.KeyPressMsg(teav2.Key{Code: code, Text: text, Mod: mod})
	}
	if msg.Type == tea.KeyRunes {
		out := make([]teav2.Msg, 0, len(msg.Runes))
		for _, r := range msg.Runes {
			switch r {
			case '\n', '\r':
				out = append(out, key(teav2.KeyEnter, ""))
			case '\t':
				out = append(out, key(teav2.KeyTab, ""))
			default:
				out = append(out, key(r, string(r)))
			}
		}
		return out
	}
	name := strings.TrimPrefix(msg.String(), "alt+")
	if strings.HasPrefix(name, "shift+") {
		mod |= teav2.ModShift
		name = strings.TrimPrefix(name, "shift+")
	}
	codes := map[string]rune{"esc": teav2.KeyEscape, "enter": teav2.KeyEnter, "tab": teav2.KeyTab, "backspace": teav2.KeyBackspace, "delete": teav2.KeyDelete, "up": teav2.KeyUp, "down": teav2.KeyDown, "left": teav2.KeyLeft, "right": teav2.KeyRight, "home": teav2.KeyHome, "end": teav2.KeyEnd, "pgup": teav2.KeyPgUp, "pgdown": teav2.KeyPgDown, " ": teav2.KeySpace}
	if code, ok := codes[name]; ok {
		text := ""
		if code == teav2.KeySpace {
			text = " "
		}
		return []teav2.Msg{key(code, text)}
	}
	if strings.HasPrefix(name, "ctrl+") {
		mod |= teav2.ModCtrl
		base := strings.TrimPrefix(name, "ctrl+")
		if code, ok := codes[base]; ok {
			return []teav2.Msg{key(code, "")}
		}
		if len([]rune(base)) == 1 {
			return []teav2.Msg{key([]rune(base)[0], "")}
		}
	}
	return nil
}
