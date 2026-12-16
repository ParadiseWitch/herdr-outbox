package ui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
)

func (m *Model) contentHeight() int { return max(1, m.height-7) }

func stackedListHeight(height int) int {
	if height < 12 {
		return 0
	}
	// Reserve eight rows for destination, body, status and an optional error.
	return min(height/2, height-9)
}

func (m *Model) workbenchView() string {
	if !m.ready {
		return "正在启动 herdr-outbox…"
	}
	if m.width < 40 || m.height < 10 {
		return fit("窗口太小；请放大终端", m.width)
	}
	h := m.contentHeight()
	body := m.overlayView(m.width, h)
	if body == "" {
		body = m.workbenchBody(m.width, h)
	}
	return strings.Join([]string{
		m.headerView(m.width), fit("", m.width), m.outboxTabsView(m.width),
		stDim.Render(strings.Repeat("─", m.width)),
		padBlock(strings.Split(body, "\n"), m.width, h),
		stDim.Render(strings.Repeat("─", m.width)), m.noticeView(m.width), m.statusView(m.width),
	}, "\n")
}

func (m *Model) workbenchBody(width, height int) string {
	if height < 7 || len(m.visible()) == 0 {
		return m.listView(width, height)
	}
	if width >= 100 {
		left := m.leftWidth()
		divider := stDim.Render(strings.TrimSuffix(strings.Repeat("│\n", height), "\n"))
		return lipgloss.JoinHorizontal(lipgloss.Top, m.listView(left, height), divider, m.detailPanel(width-left-1, height))
	}
	top := stackedListHeight(height)
	if top == 0 {
		return m.listView(width, height)
	}
	return strings.Join([]string{m.listView(width, top), stDim.Render(strings.Repeat("─", width)), m.detailPanel(width, height-top-1)}, "\n")
}

func alignedRow(left, right string, width int) string {
	if right == "" {
		return fit(left, width)
	}
	right = truncateWidth(right, max(1, width-displayWidth(left)-3))
	gap := max(1, width-displayWidth(left)-displayWidth(right))
	return fit(left+strings.Repeat(" ", gap)+right, width)
}

func (m *Model) workbenchHeader(width int) string {
	if m.mode == modeSearch {
		return alignedRow(stTitle.Render(" / "+m.searchInput+"▏"), stDim.Render("enter 确认 · esc 清除"), width)
	}
	state := "● 已连接"
	style := stDim
	if m.snapshot == nil {
		state = "连接中…"
	}
	if m.snapErr != nil {
		state = "● 未连接"
		style = stAlert
	}
	scope := m.scopeLabel()
	if m.filter.Query != "" {
		scope += " · /" + m.filter.Query
	}
	title := " " + strings.ToUpper(m.backend) + " · 发信箱"
	left := stTitle.Render(title)
	right := stDim.Render(truncateWidth(scope, max(1, width-displayWidth(left)-displayWidth(state)-6))) + "  " + style.Render(state) + " "
	return alignedRow(left, right, width)
}

func (m *Model) outboxTabsView(width int) string {
	counts := map[filterMode]int{}
	for _, msg := range m.visibleInTab(filterAll) {
		counts[tabOf(msg)]++
		counts[filterAll]++
	}
	modes := []filterMode{filterAll, filterDraft, filterQueued, filterScheduled, filterSent}
	var items []string
	for i, tab := range modes {
		label := tab.Label()
		if width < 60 {
			label = []string{"全部", "草稿", "队列", "定时", "已发"}[i]
		} else {
			label += fmt.Sprintf(" %d", counts[tab])
		}
		if width >= 60 {
			label = " " + label + " "
		}
		if tab == m.filter.Status {
			items = append(items, stSelected.Render(label))
		} else {
			items = append(items, stDim.Render(label))
		}
	}
	return fit(" "+strings.Join(items, " "), width)
}

func (m *Model) workbenchList(width, height int) string {
	list := m.visible()
	title := fmt.Sprintf(" 消息 · %d", len(list))
	position := ""
	if len(list) > 0 {
		position = fmt.Sprintf("%d / %d ", m.cursor+1, len(list))
	}
	lines := []string{alignedRow(stDim.Render(title), stDim.Render(position), width)}
	if height >= 5 {
		lines = append(lines, "")
	}
	if len(list) == 0 {
		label, hint := "还没有消息", "n 新建一条消息"
		if m.snapErr != nil {
			label, hint = "暂时无法连接后端", "r 重新连接"
		} else if m.filter.Query != "" {
			label, hint = "没有匹配的消息", "/ 修改搜索条件"
		} else if m.scopePanes() != nil {
			label, hint = "当前面板没有消息", "c 查看全部消息"
		}
		lines = append(lines, "", stDim.Render("  "+label), "", stTitle.Render("  "+hint))
		return padBlock(lines, width, height)
	}
	capacity := max(1, (height-len(lines))/2)
	window := listWindow(m.cursor, len(list), capacity)
	for i := window.start; i < window.end; i++ {
		lines = append(lines, m.listRows(list[i], width, i == m.cursor)...)
	}
	return padBlock(lines, width, height)
}

func previewRows(msg *model.Message, width int) []string {
	var rows []string
	for _, line := range msg.BodyLines() {
		wrapped := ansi.Hardwrap(ansi.Wordwrap(line, max(1, width-4), ""), max(1, width-4), true)
		for _, part := range strings.Split(wrapped, "\n") {
			rows = append(rows, renderMarkdownLine(part, width))
		}
	}
	return rows
}

func (m *Model) workbenchPreview(width, height int) string {
	sel := m.selected()
	if sel == nil {
		return padBlock([]string{stDim.Render(" 正文"), "", "  选中一条消息以预览内容"}, width, height)
	}
	title := "正文"
	if sel.Title != "" && sel.Title != model.DeriveTitle(sel.Content) {
		title = sel.Title
	}
	agent := ""
	if pane, ok := m.paneFor(sel); ok && pane.Agent != "" {
		agent = pane.Agent + " · " + herdr.StatusLabel(pane.AgentStatus)
	}
	lines := []string{alignedRow(stHeading.Render(" "+truncateWidth(title, max(1, width/2))), stDim.Render(agent+" "), width), " " + stDim.Render(truncateWidth(m.targetLine(sel), width-2)), ""}
	meta := m.metaBlock(sel, width)
	footer := []string{strings.Join(meta[:min(2, len(meta))], stDim.Render("  ·  "))}
	if sel.LastError != "" {
		footer = append(footer, stAlert.Render(" 错误: "+sel.LastError))
	}
	footer = append(footer, "")
	rows := previewRows(sel, width)
	avail := max(0, height-len(lines)-len(footer))
	top := max(0, min(m.detailTop, max(0, len(rows)-avail)))
	m.detailTop = top
	end := min(len(rows), top+avail)
	lines = append(lines, rows[top:end]...)
	for len(lines) < height-len(footer) {
		lines = append(lines, "")
	}
	if len(rows) > avail {
		footer[len(footer)-1] = stDim.Render(fmt.Sprintf(" %d–%d / %d 行 · ctrl+u/d 滚动", top+1, end, len(rows)))
	}
	lines = append(lines, footer...)
	return padBlock(lines, width, height)
}

func statusMark(status model.Status) string {
	switch status {
	case model.StatusSent:
		return "✓"
	case model.StatusFailed:
		return "!"
	case model.StatusWaiting, model.StatusScheduled:
		return "○"
	case model.StatusSending:
		return "~"
	default:
		return "·"
	}
}

func (m *Model) workbenchNotice(width int) string {
	if m.notice == "" || time.Since(m.noticeAt) > 6*time.Second {
		return fit("", width)
	}
	text := m.notice
	for _, entry := range [][2]string{{"message_created", "已创建消息"}, {"message_updated", "已更新消息"}, {"message_deleted", "已删除消息"}} {
		if strings.HasPrefix(text, entry[0]) {
			text = entry[1] + strings.TrimPrefix(text, entry[0])
			break
		}
	}
	return fit(stDim.Render(" "+text), width)
}

func (m *Model) workbenchFooter(width int) string {
	keys := "n 新建   e 编辑   s 发送   / 搜索   ? 帮助"
	switch m.mode {
	case modeEdit:
		keys = "ctrl+s 保存   esc 放弃   ctrl+v 粘贴"
		if m.vim != nil {
			keys = "i 输入   esc Normal   :w 保存   :wq 保存退出   :q! 放弃"
			if width < 60 {
				keys = ":wq 保存退出  i 输入  :q! 放弃"
			}
			if m.vim.editor.IsInsertMode() {
				keys = "INSERT   esc 返回 Normal   ctrl+v 粘贴文本 / 文件 / 图片"
			}
			if m.vim.editor.IsVisualMode() || m.vim.editor.IsVisualLineMode() {
				keys = "VISUAL   y 复制   d 删除   esc 取消选择"
			}
			if m.vim.editor.IsCommandMode() {
				keys = "enter 执行命令   esc 返回 Normal"
			}
			if m.vim.editor.IsSearchMode() {
				keys = "enter 搜索   esc 取消"
			}
			if m.vim.saving {
				keys = "保存中…"
			}
		} else if m.editConfirmDiscard {
			return fit(stAlert.Render(" 有未保存的修改；再按一次 esc 放弃"), width)
		} else if m.editSel != nil {
			keys = "ctrl+c 复制选中内容   esc 取消选择"
		}
	case modeSearch:
		keys = "enter 确认搜索   esc 清除"
	case modeTargetPicker, modeWorkspaceFilter:
		keys = "↑↓ 移动   ←→ 展开   enter 确认   esc 返回"
	case modeHelp, modeLog:
		keys = "esc 返回"
	case modeRename:
		keys = "enter 确认名称   esc 取消"
	case modeConfirmDelete:
		keys = "y 确认删除   其他键取消"
	case modeTriggerPicker:
		keys = "↑↓ 移动   enter 选择   esc 返回"
	}
	return fit(stDim.Render(" "+keys), width)
}
