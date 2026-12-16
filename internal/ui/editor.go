package ui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"herdr-outbox/internal/config"
)

// newTextarea builds the in-TUI editor. The prompt marks each row so a wrapped
// body stays readable without a border that would eat two columns.
func newTextarea() textarea.Model {
	ta := textarea.New()
	ta.Prompt = "│ "
	ta.ShowLineNumbers = false
	ta.Placeholder = "在此输入消息内容"
	ta.CharLimit = 0
	ta.BlurredStyle.Base = lipgloss.NewStyle().Foreground(colDim)
	ta.FocusedStyle.Base = lipgloss.NewStyle()
	return ta
}

// The editing surface is chosen by config: `builtin` keeps the user inside the
// TUI, `external` hands the terminal to $EDITOR for full editor power.
func (m *Model) editCmd(id string) tea.Cmd {
	if m.editorMode == config.EditorBuiltin || m.editorMode == config.EditorVim {
		return m.openBuiltinEditor(id)
	}
	path, err := m.provider.FilePath(id)
	if err != nil {
		// Remote mode: download content to a temp file first.
		return m.downloadForEdit(id)
	}
	name, args := resolveEditor()
	cmd := execCommand(name, append(args, path)...)
	if cmd == nil {
		return func() tea.Msg {
			return noticeMsg{text: "未找到编辑器；请设置 $EDITOR（VISUAL 优先于 EDITOR）"}
		}
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg { return editorDoneMsg{id: id, err: err} })
}

// openBuiltinEditor loads the body through the provider so the in-TUI editor
// works the same whether the store is local or behind the server.
func (m *Model) openBuiltinEditor(id string) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		content, err := m.provider.GetContent(ctx, id)
		if err != nil {
			return noticeMsg{text: "加载内容失败: " + err.Error()}
		}
		return builtinEditReadyMsg{id: id, content: content}
	}
}

// sizeTextarea fits the editor to the body area, leaving a title row above and a
// key-hint row below.
func (m *Model) sizeTextarea() {
	if m.vim != nil {
		m.sizeVimEditor()
		return
	}
	// A selection is recorded in screen cells, so a new width re-flows every row
	// and the span would land on different text. Drop it rather than highlight a
	// lie.
	m.editSel = nil
	m.editScroll = 0
	w := m.width
	if w <= 0 {
		w = 80
	}
	h := m.contentHeight() - 1
	if h < 3 {
		h = 3
	}
	m.textarea.SetWidth(w - 4)
	m.textarea.SetHeight(h)
}

func (m *Model) onEditKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.vim != nil {
		return m.onVimKey(msg)
	}
	key := msg.String()
	// A shifted move extends the selection; with the mark set, a plain move does
	// too, which is how emacs' set-mark works and keeps ctrl+a meaning line start.
	if move, ok := selectionMove(key); ok {
		return m.extendSelection(move)
	}
	if m.editSel != nil && m.editSel.marked && isCursorMove(key) {
		return m.extendSelection(msg)
	}
	switch key {
	case "ctrl+@": // ctrl+space: set the mark here
		m.startSelection()
		return m, nil
	case "alt+a":
		m.selectAll()
		return m, nil
	case "ctrl+v":
		// Handled here rather than by the textarea: its own paste reads text only,
		// so a copied file or screenshot would arrive as nothing at all.
		m.editConfirmDiscard = false
		m.editSel = nil
		return m, m.pasteCmd()
	case "ctrl+s":
		return m.commitBuiltinEdit()
	case "ctrl+c":
		if m.editSel != nil {
			return m, m.copySelection()
		}
		m.closeEditor()
		return m, nil
	case "esc":
		if m.editSel != nil {
			m.editSel = nil
			return m, nil
		}
		if m.textarea.Value() != m.editOriginal && !m.editConfirmDiscard {
			m.editConfirmDiscard = true
			return m, nil
		}
		m.closeEditor()
		m.setNotice("已放弃修改")
		return m, nil
	}
	// Anything else edits or moves without extending, so the span is dropped:
	// keeping a highlight over text that has moved under it would be a lie.
	m.editSel = nil
	m.editConfirmDiscard = false
	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(msg)
	return m, cmd
}

func (m *Model) closeEditor() {
	m.stopVimEditor()
	m.mode = modeBrowse
	m.editID = ""
	m.editOriginal = ""
	m.editConfirmDiscard = false
	m.editSel = nil
	m.editScroll = 0
	m.textarea.Blur()
}

func (m *Model) commitBuiltinEdit() (tea.Model, tea.Cmd) {
	id, body, unchanged := m.editID, m.textarea.Value(), m.textarea.Value() == m.editOriginal
	m.closeEditor()
	if unchanged {
		return m, nil
	}
	return m, func() tea.Msg {
		ctx := context.Background()
		if _, err := m.provider.UpdateContent(ctx, id, body); err != nil {
			return noticeMsg{text: "保存失败: " + err.Error()}
		}
		// The rows and the preview render from the cached list, so the save has to
		// come back through the reload path rather than just reporting success.
		return editorDoneMsg{id: id, saved: true}
	}
}

// downloadForEdit fetches the message content and writes it to a temp file so
// the editor can work on it. The returned message triggers the editor step.
func (m *Model) downloadForEdit(id string) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		content, err := m.provider.GetContent(ctx, id)
		if err != nil {
			return noticeMsg{text: "下载内容失败: " + err.Error()}
		}
		tmp, err := os.CreateTemp("", "herdr-outbox-edit-*.md")
		if err != nil {
			return noticeMsg{text: "创建临时文件失败: " + err.Error()}
		}
		tmpPath := tmp.Name()
		if _, err := tmp.WriteString(content); err != nil {
			tmp.Close()
			os.Remove(tmpPath)
			return noticeMsg{text: "写入临时文件失败: " + err.Error()}
		}
		tmp.Close()
		return remoteEditReadyMsg{id: id, tmpPath: tmpPath}
	}
}

// remoteEditReadyMsg carries the temp file path for the editor step of a remote
// edit. The Update handler opens the editor via tea.ExecProcess.
type remoteEditReadyMsg struct {
	id      string
	tmpPath string
}

// uploadAfterEdit reads the edited temp file, uploads the content back to the
// server, and cleans up the temp file.
func (m *Model) uploadAfterEdit(id, tmpPath string) tea.Cmd {
	return func() tea.Msg {
		edited, err := os.ReadFile(tmpPath)
		os.Remove(tmpPath)
		if err != nil {
			return editorDoneMsg{id: id, err: err}
		}
		ctx := context.Background()
		if _, err := m.provider.UpdateContent(ctx, id, string(edited)); err != nil {
			return editorDoneMsg{id: id, err: err}
		}
		return editorDoneMsg{id: id}
	}
}

func (m *Model) openEditor(id string) (tea.Model, tea.Cmd) { return m, m.editCmd(id) }

// resolveEditor picks the editor command from the environment. VISUAL wins over
// EDITOR the way git and sudo do.
func resolveEditor() (string, []string) {
	for _, key := range []string{"VISUAL", "EDITOR"} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			return splitCommand(raw)
		}
	}
	if runtime.GOOS == "windows" {
		return "notepad", nil
	}
	return "vi", nil
}

// splitCommand honours quoted editor settings such as `code --wait`, without
// running anything through a shell.
func splitCommand(raw string) (string, []string) {
	var (
		out     []string
		cur     strings.Builder
		quote   rune
		inToken bool
	)
	for _, r := range raw {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inToken = true
		case r == ' ' || r == '\t':
			if inToken {
				out = append(out, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if cur.Len() > 0 || inToken {
		out = append(out, cur.String())
	}
	if len(out) == 0 {
		return "", nil
	}
	return out[0], out[1:]
}

// execCommand builds the command, routing Windows batch shims through cmd.exe
// because CreateProcess cannot start a .cmd directly.
func execCommand(name string, args ...string) *exec.Cmd {
	if strings.TrimSpace(name) == "" {
		return nil
	}
	resolved := name
	if found, err := exec.LookPath(name); err == nil {
		resolved = found
	} else if runtime.GOOS != "windows" {
		return nil
	}
	if runtime.GOOS == "windows" {
		switch strings.ToLower(filepath.Ext(resolved)) {
		case ".bat", ".cmd":
			full := append([]string{"/d", "/c", resolved}, args...)
			shell, err := exec.LookPath("cmd.exe")
			if err != nil {
				shell = "cmd.exe"
			}
			return exec.Command(shell, full...)
		}
	}
	return exec.Command(resolved, args...)
}

// editorPasteMsg is what one paste produced: the text to insert at the cursor and
// a notice saying what it was. block marks a path rather than prose, so it can be
// put on its own line instead of being glued to the end of a sentence.
type editorPasteMsg struct {
	id     string
	owner  *vimEditor
	insert string
	notice string
	block  bool
}

// pasteCmd reads the clipboard away from the UI goroutine — the platform helpers
// are subprocesses — and turns it into something insertable.
//
// Copied files keep the paths they already have: they are the user's files, on
// disk, and copying them into the outbox would duplicate work they did not ask
// for. An image has no path yet, so it is written beside the messages and its path
// is inserted: what reaches an agent is text, and the only useful thing text can
// say about a picture is where to open it.
func (m *Model) pasteCmd() tea.Cmd {
	id := m.editID
	owner := m.vim
	// Resolved here, on the Update goroutine: the closure below runs concurrently
	// and must not read the model's message list.
	remote := m.remoteTargetLabel(id)
	read := m.readClipboard
	return func() (result tea.Msg) {
		defer func() {
			if msg, ok := result.(editorPasteMsg); ok {
				msg.id, msg.owner = id, owner
				result = msg
			}
		}()
		ctx := context.Background()
		p, err := read(ctx)
		if err != nil {
			return editorPasteMsg{notice: "粘贴失败: " + err.Error()}
		}
		switch {
		case len(p.Files) > 0:
			return editorPasteMsg{
				insert: strings.Join(p.Files, "\n"),
				notice: remoteNote(fmt.Sprintf("已插入 %d 个文件路径", len(p.Files)), remote),
				block:  true,
			}
		case len(p.Image) > 0:
			path, err := m.provider.SaveAttachment(ctx, id, p.Image)
			if err != nil {
				return editorPasteMsg{notice: "图片保存失败: " + err.Error()}
			}
			return editorPasteMsg{
				insert: path,
				notice: remoteNote("已插入图片 "+path, remote),
				block:  true,
			}
		case p.Text != "":
			return editorPasteMsg{insert: p.Text}
		default:
			return editorPasteMsg{notice: "剪贴板里没有可粘贴的内容"}
		}
	}
}

// remoteTargetLabel names the saved machine a message is aimed at, or "" when it
// is aimed at this host.
func (m *Model) remoteTargetLabel(id string) string {
	msg := m.byID(id)
	if msg == nil || m.snapshot == nil {
		return ""
	}
	name := m.snapshot.SessionOf(msg.Target)
	for _, s := range m.snapshot.Sessions {
		if s.Name == name && s.Remote() {
			return s.Display()
		}
	}
	return ""
}

// remoteNote adds the one caveat a pasted path carries: it names a file on this
// machine, and an agent on a saved SSH machine cannot open it. Saying so at the
// moment of the paste is the only point where the user can still act on it.
func remoteNote(notice, remote string) string {
	if remote == "" {
		return notice
	}
	return notice + "（目标是远程机器 " + remote + "，远端读不到本机路径）"
}

// selectionMove maps a shifted arrow to the plain move the textarea understands.
// The textarea has no selection of its own, so the shift is consumed here and the
// movement is handed on unchanged.
func selectionMove(key string) (tea.KeyMsg, bool) {
	switch key {
	case "shift+left":
		return tea.KeyMsg{Type: tea.KeyLeft}, true
	case "shift+right":
		return tea.KeyMsg{Type: tea.KeyRight}, true
	case "shift+up":
		return tea.KeyMsg{Type: tea.KeyUp}, true
	case "shift+down":
		return tea.KeyMsg{Type: tea.KeyDown}, true
	case "shift+home":
		return tea.KeyMsg{Type: tea.KeyHome}, true
	case "shift+end":
		return tea.KeyMsg{Type: tea.KeyEnd}, true
	}
	return tea.KeyMsg{}, false
}

// isCursorMove lists the moves that extend a marked span. They are the textarea's
// own bindings, including the emacs ones, so the mark behaves the same whichever
// way the user moves.
func isCursorMove(key string) bool {
	switch key {
	case "left", "right", "up", "down", "home", "end",
		"ctrl+f", "ctrl+b", "ctrl+n", "ctrl+p", "ctrl+a", "ctrl+e",
		"alt+left", "alt+right", "alt+f", "alt+b",
		"ctrl+home", "ctrl+end", "alt+<", "alt+>":
		return true
	}
	return false
}

// editGeometry is the body laid out for the screen and the cursor's cell in it.
func (m *Model) editGeometry() ([]editRow, editPos) {
	grid := editGrid(m.textarea.Value(), m.textarea.Width())
	return grid, editCursorPos(m.textarea, grid)
}

func (m *Model) startSelection() {
	_, cur := m.editGeometry()
	m.editSel = &editSelection{anchor: cur, head: cur, marked: true}
	m.setNotice("已设标记：移动光标选择，ctrl+c 复制，esc 取消")
}

func (m *Model) selectAll() {
	grid, _ := m.editGeometry()
	last := len(grid) - 1
	m.editSel = &editSelection{
		anchor: editPos{},
		head:   editPos{row: last, col: len(grid[last].runes)},
	}
	// The cursor follows to the end so the next unshifted move collapses the span
	// where the user is looking, rather than back at the top.
	m.textarea, _ = m.textarea.Update(tea.KeyMsg{Type: tea.KeyCtrlEnd})
}

// extendSelection lets the textarea do the movement — it owns wrapping, wide
// runes and scrolling — and then reads back where the cursor landed.
func (m *Model) extendSelection(move tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.editSel == nil {
		_, cur := m.editGeometry()
		m.editSel = &editSelection{anchor: cur, head: cur}
	}
	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(move)
	_, cur := m.editGeometry()
	m.editSel.head = cur
	return m, cmd
}

// copySelection puts the span on the system clipboard. The write happens off the
// UI goroutine: on Windows it is a Win32 call that can block on another process
// holding the clipboard open.
func (m *Model) copySelection() tea.Cmd {
	grid, _ := m.editGeometry()
	text := selectedText(grid, *m.editSel)
	if text == "" {
		return func() tea.Msg { return noticeMsg{text: "没有选中内容"} }
	}
	write := m.writeClipboard
	return func() tea.Msg {
		if err := write(text); err != nil {
			return noticeMsg{text: "复制失败: " + err.Error()}
		}
		return noticeMsg{text: fmt.Sprintf("已复制 %d 个字符", len([]rune(text)))}
	}
}
