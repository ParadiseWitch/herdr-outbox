package ui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"herdr-outbox/internal/config"
	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
)

func (m *Model) View() string { return m.workbenchView() }

func (m *Model) leftWidth() int { return min(52, max(38, m.width*42/100)) }

func (m *Model) detailHeight() int {
	h := m.contentHeight()
	if top := stackedListHeight(h); m.width < 100 && top > 0 {
		h = h - top - 1
	}
	return max(1, h-5)
}

func (m *Model) headerView(width int) string { return m.workbenchHeader(width) }

func joinParts(parts []string) string { return strings.Join(parts, " ") }

func (m *Model) noticeView(width int) string { return m.workbenchNotice(width) }

func (m *Model) listView(width, height int) string { return m.workbenchList(width, height) }

type window struct{ start, end int }

// listWindow keeps the cursor in view, showing a continuation marker when the list
// scrolls past either end.
func listWindow(cursor, n, height int) window {
	if height < 1 {
		height = 1
	}
	if n <= height {
		return window{0, n}
	}
	start := cursor - height/2
	if start < 0 {
		start = 0
	}
	if start > n-height {
		start = n - height
	}
	return window{start, start + height}
}

func (m *Model) listRows(msg *model.Message, width int, selected bool) []string {
	// The queue badge replaces the leading gutter (never adds a column) so every
	// row keeps the exact width the frame math assumes; unranked rows keep a blank.
	badge := " "
	if r := m.queueRank(msg); r > 0 {
		badge = circled(r)
	}
	glyph := statusMark(msg.Status)
	fav := " "
	if msg.Favorite {
		fav = "★"
	}
	title := msg.Title
	if title == "" {
		title = bodyPreview(msg.Content, 60)
	}
	if title == "" {
		title = "(新消息)"
	}
	// A rank past 50 is wider than one cell, and the gutter is where that shows:
	// both the title's budget and the meta line's indent follow the badge, or the
	// two rows of one entry start at different columns and the panel divider lands
	// a column off.
	badgeW := ansi.StringWidth(badge)
	title = truncateWidth(title, width-6-badgeW)
	row := badge + glyph + fav + " " + title
	if selected {
		row = stSelected.Render(pad(row, width-1))
	} else {
		row = styleByStatus(msg.Status).Render(pad(row, width-1))
	}
	// Both rows of an entry must come out exactly as wide as each other, or the
	// divider between the panels lands a column off on one of them.
	meta := pad(strings.Repeat(" ", badgeW+2)+
		truncateWidth(m.metaFor(msg), width-3-badgeW), width-1)
	return []string{row, stDim.Render(meta)}
}

// queueRank is a message's 1-based position in its pane's completion queue, or 0
// if it is not queued. It ranks by QueuePos so the badge matches send order.
func (m *Model) queueRank(msg *model.Message) int {
	if msg.Trigger.Kind != model.TriggerAfterCompletion ||
		(msg.Status != model.StatusWaiting && msg.Status != model.StatusFailed) {
		return 0
	}
	key := queueKeyOf(msg.Target)
	rank := 1
	for _, other := range m.msgs {
		if other.ID == msg.ID {
			continue
		}
		if other.Trigger.Kind == model.TriggerAfterCompletion &&
			(other.Status == model.StatusWaiting || other.Status == model.StatusFailed) &&
			queueKeyOf(other.Target) == key && beforeInQueue(other, msg) {
			rank++
		}
	}
	return rank
}

// queueKeyOf and beforeInQueue mirror the scheduler's unexported helpers so the
// badge and the engine's send order agree without the ui importing internals.
func queueKeyOf(t model.Target) string { return herdr.Qualify(t.Session, t.Pane) }

func beforeInQueue(a, b *model.Message) bool {
	switch {
	case a.QueuePos != b.QueuePos:
		return a.QueuePos < b.QueuePos
	case !a.CreatedAt.Equal(b.CreatedAt):
		return a.CreatedAt.Before(b.CreatedAt)
	default:
		return a.ID < b.ID
	}
}

// circled renders a queue rank as a badge: ①..⑳ while a single round rune exists
// for the number, and a pointed ‹21› beyond that. The round set stops at 20 by
// Unicode's own design — ㉑..㊿ do exist, but they are East-Asian *Wide*: two cells
// where ① is one. Using them would shift every title after rank 20 by a column,
// which is the fault being fixed here. The pointed form instead admits the number
// no longer fits one cell, and listRows widens the gutter to match it.
func circled(n int) string {
	if n >= 1 && n <= 20 {
		return string(rune(0x2460 + n - 1))
	}
	return "‹" + strconv.Itoa(n) + "›"
}

// panePath is the one formatter behind every place a target is shown, so the
// list, the detail panel, the picker and the status bar can never disagree about
// a pane's name. withSession adds the leading session segment: full surfaces carry
// it, the narrow ones spend their width on the levels that differ between panes.
func (m *Model) panePath(t model.Target, withSession bool) string {
	segs := m.snapshot.PanePathSegments(t, withSession)
	if len(segs) == 0 {
		return "无目标"
	}
	return strings.Join(segs, " / ")
}

// targetDisplay is the narrow form used in the list's meta line and the search
// haystack: workspace / tab / pane, no session.
func (m *Model) targetDisplay(msg *model.Message) string {
	if msg == nil {
		return "无目标"
	}
	return m.panePath(msg.Target, false)
}

// targetLabel is the full form used where there is room and the session matters:
// the notice after a pick and the scope headline. It names the pane the same way
// the list does, only with the session in front.
func (m *Model) targetLabel(t model.Target) string {
	return m.panePath(t, true)
}

// metaFor is the quiet second line under each entry: where it goes and when.
func (m *Model) metaFor(msg *model.Message) string {
	target := m.targetDisplay(msg)
	switch msg.Status {
	case model.StatusSent:
		when := ""
		if msg.SentAt != nil {
			when = " " + msg.SentAt.Format("15:04")
		}
		return "已发送" + when + " → " + target
	case model.StatusScheduled:
		if msg.Trigger.SendAt != nil {
			return msg.Trigger.SendAt.Format("01-02 15:04") + " → " + target
		}
		return "定时 → " + target
	case model.StatusWaiting:
		// A waiting message can be blocked on something that will never happen, so
		// whatever the scheduler recorded is more useful than the bare status.
		if msg.LastError != "" {
			return "等待中: " + truncate(msg.LastError, 46)
		}
		pane, ok := m.paneFor(msg)
		if !ok {
			return "等待中: 目标已消失"
		}
		if pane.AgentStatus == herdr.StatusWorking {
			return "代理工作中，完成后发送 → " + target
		}
		return "等待代理开始工作（" + herdr.StatusLabel(pane.AgentStatus) + "）→ " + target
	case model.StatusFailed:
		return "失败: " + truncate(msg.LastError, 24)
	case model.StatusDraft:
		if msg.Target.Pane == "" {
			return "草稿 · 无目标"
		}
		return "草稿 → " + target
	default:
		return string(msg.Status) + " → " + target
	}
}

func styleByStatus(s model.Status) lipgloss.Style {
	switch s {
	case model.StatusSent:
		return stDim
	case model.StatusFailed:
		return stAlert
	case model.StatusSending:
		return lipgloss.NewStyle().Foreground(colWorking)
	case model.StatusWaiting, model.StatusScheduled:
		return lipgloss.NewStyle().Foreground(colAccent)
	case model.StatusPending, model.StatusDraft:
		return lipgloss.NewStyle().Foreground(colText)
	default:
		return stDim
	}
}

func (m *Model) detailPanel(width, height int) string { return m.workbenchPreview(width, height) }

// targetLine is the detail panel's headline: the full session / workspace / tab /
// pane path. It carries the session, so an identically named pane in another
// server is already distinguishable and the raw id adds nothing.
func (m *Model) targetLine(msg *model.Message) string {
	line := "目标: " + m.panePath(msg.Target, true)
	if msg.Target.Pane != "" {
		if _, ok := m.paneFor(msg); !ok {
			line += "  (面板未找到)"
		}
	}
	return line
}

func (m *Model) metaBlock(sel *model.Message, width int) []string {
	trigger := "触发: " + sel.Trigger.Kind.Label()
	switch sel.Trigger.Kind {
	case model.TriggerScheduled:
		if sel.Trigger.SendAt != nil {
			trigger += " @ " + sel.Trigger.SendAt.Format("2006-01-02 15:04")
		}
	case model.TriggerAfterCompletion:
		trigger += fmt.Sprintf(" (稳定 %d秒)", int(sel.SettleWindow()/time.Second))
	}
	out := []string{
		stDim.Render(truncateWidth(trigger, width)),
		styleByStatus(sel.Status).Render("状态: " + sel.Status.Label()),
	}
	if !sel.CreatedAt.IsZero() {
		out = append(out, stDim.Render(truncateWidth("创建: "+sel.CreatedAt.Format("2006-01-02 15:04:05"), width)))
	}
	if !sel.UpdatedAt.IsZero() && !sel.UpdatedAt.Equal(sel.CreatedAt) {
		out = append(out, stDim.Render(truncateWidth("修改: "+sel.UpdatedAt.Format("2006-01-02 15:04:05"), width)))
	}
	if sel.SentAt != nil {
		out = append(out, stDim.Render(truncateWidth("发送: "+sel.SentAt.Format("2006-01-02 15:04:05"), width)))
	}
	if sel.SentVia != "" {
		out = append(out, stDim.Render(truncateWidth("发送方式: "+sel.SentVia, width)))
	}
	if sel.LastError != "" {
		out = append(out, stAlert.Render(truncateWidth("错误: "+sel.LastError, width)))
	}
	return out
}

func renderMarkdownLine(line string, width int) string {
	trimmed := strings.TrimRight(line, " \t")
	switch {
	case strings.HasPrefix(trimmed, "#"):
		level := 0
		for _, r := range trimmed {
			if r != '#' {
				break
			}
			level++
		}
		text := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		prefix := strings.Repeat("  ", min(level, 3))
		if level >= 2 {
			return prefix + stHeading.Render(truncateWidth(text, width-len(prefix)))
		}
		return stHeading.Render(truncateWidth(text, width))
	case strings.HasPrefix(trimmed, "```"):
		return "  " + stDim.Render(truncateWidth(trimmed, width-2))
	case trimmed == "":
		return ""
	default:
		return "  " + truncateWidth(trimmed, width-2)
	}
}

func (m *Model) statusView(width int) string { return m.workbenchFooter(width) }

func (m *Model) overlayView(width, bodyHeight int) string {
	switch m.mode {
	case modeEdit:
		return m.editOverlay(bodyHeight)
	case modeHelp:
		return padBlock(strings.Split(m.helpView(width), "\n"), width, bodyHeight)
	case modeLog:
		return padBlock(strings.Split(m.logOverlay(width, bodyHeight), "\n"), width, bodyHeight)
	case modeTargetPicker:
		return m.treePickerSplitView(width, bodyHeight)
	case modeTriggerPicker:
		return padBlock(strings.Split(m.pickerOverlay(width, bodyHeight), "\n"), width, bodyHeight)
	case modeWorkspaceFilter:
		return m.workspaceFilterSplitView(width, bodyHeight)
	case modeConfirmDelete:
		return padBlock(strings.Split(m.confirmOverlay(width), "\n"), width, bodyHeight)
	case modeRename:
		return padBlock(strings.Split(m.renameOverlay(width), "\n"), width, bodyHeight)
	}
	return ""
}

// treePickerSplitView renders the target picker as a tree with a side-by-side layout.
func (m *Model) treePickerSplitView(width, bodyHeight int) string {
	leftW := treePanelWidth(width, 40, 30, 20)
	leftPanel := padBlock(treeRows(&m.picker, leftW, bodyHeight, false,
		"↑↓ 移动 · ←→/回车 展开 · 回车选择 · esc 返回"), leftW, bodyHeight)
	rightPanel := m.treePickerRightPanel(width-leftW-1, bodyHeight)
	return treeSplitJoin(leftPanel, rightPanel, bodyHeight)
}

// workspaceFilterSplitView renders the workspace filter picker as a tree with checkboxes.
func (m *Model) workspaceFilterSplitView(width, bodyHeight int) string {
	leftW := treePanelWidth(width, 50, 35, 15)
	leftPanel := padBlock(treeRows(&m.picker, leftW, bodyHeight, true,
		"空格选择(整组可全选) · y 复制本行 id · ↑↓ 移动 · ←→ 展开 · 回车确认 · esc 返回"), leftW, bodyHeight)
	rightPanel := m.workspaceFilterRightPanel(width-leftW-1, bodyHeight)
	return treeSplitJoin(leftPanel, rightPanel, bodyHeight)
}

func treePanelWidth(width, pct, minLeft, minRight int) int {
	leftW := width * pct / 100
	if leftW < minLeft {
		leftW = minLeft
	}
	if leftW > width-minRight {
		leftW = width - minRight
	}
	return leftW
}

func treeSplitJoin(leftPanel, rightPanel string, bodyHeight int) string {
	divider := stDim.Render(strings.TrimRight(strings.Repeat("│\n", bodyHeight), "\n"))
	return lipgloss.JoinHorizontal(lipgloss.Top, leftPanel, divider, rightPanel)
}

// treeRows renders the flattened session → workspace → tab → pane tree. Indent
// comes from the row depth, group rows carry the expand marker, and `checkbox`
// adds the filter's selection markers: a group row is checked only when every pane
// below it is, so it reads as the whole-subtree toggle it is.
func treeRows(p *picker, width, bodyHeight int, checkbox bool, hint string) []string {
	out := []string{stTitle.Render(p.title)}
	if len(p.treeItems) == 0 {
		return append(out, "", stDim.Render("  没有可用的工作区或面板"), stDim.Render("  esc 返回"))
	}
	window := listWindow(p.cursor, len(p.treeItems), max(bodyHeight-4, 3))
	if window.start > 0 {
		out = append(out, stDim.Render("  ↑ "+strconv.Itoa(window.start)+" 更多"))
	}
	for i := window.start; i < window.end; i++ {
		item := p.treeItems[i]
		indent := strings.Repeat("  ", item.depth)
		marker := "  "
		labelWidth := width - 6 - 2*item.depth
		if item.isParent {
			marker = "▸ "
			if item.expanded {
				marker = "▾ "
			}
			if checkbox {
				marker = paneMark(p, item.paneIDs) + " " + marker
				labelWidth -= 2
			}
		} else if checkbox {
			marker = paneMark(p, []string{item.key}) + " "
		}
		label := indent + marker + truncateWidth(item.label, max(labelWidth, 1))
		if i == p.cursor {
			out = append(out, stSelected.Render(pad(label, width-1)))
			continue
		}
		// A stopped session stays readable but recedes: it can still filter the
		// history aimed at it, so dropping the row would be the wrong signal.
		if item.unusable {
			out = append(out, stDim.Render(label+"  "+item.hint))
			continue
		}
		if item.isParent {
			out = append(out, stTitle.Render(label)+stDim.Render("  "+item.hint))
			continue
		}
		out = append(out, label+stDim.Render("  "+item.hint))
	}
	if window.end < len(p.treeItems) {
		out = append(out, stDim.Render("  ↓ "+strconv.Itoa(len(p.treeItems)-window.end)+" 更多"))
	}
	return append(out, "", stDim.Render(hint))
}

func paneMark(p *picker, ids []string) string {
	if len(ids) == 0 || p.selectedPanes == nil {
		return "○"
	}
	for _, id := range ids {
		if !p.selectedPanes[id] {
			return "○"
		}
	}
	return "●"
}

// treePickerRightPanel previews the pane under the cursor; a group row instead
// lists what it contains, so collapsing a workspace still tells the user what is
// inside it.
func (m *Model) treePickerRightPanel(width, bodyHeight int) string {
	return m.treePreviewPanel(width, bodyHeight, false)
}

func (m *Model) workspaceFilterRightPanel(width, bodyHeight int) string {
	return m.treePreviewPanel(width, bodyHeight, true)
}

func (m *Model) treePreviewPanel(width, bodyHeight int, showSelection bool) string {
	p := &m.picker
	out := []string{stDim.Render(" 面板预览")}
	out = append(out, stDim.Render(strings.Repeat("─", max(width, 1))))

	if p.cursor >= len(p.treeItems) {
		return padBlock(append(out, "", stDim.Render("  选择面板以预览内容")), width, bodyHeight)
	}
	item := p.treeItems[p.cursor]
	if item.isParent {
		out = append(out, stTitle.Render("  "+truncateWidth(item.label, max(width-4, 1))))
		out = append(out, stDim.Render("  "+item.hint))
		return padBlock(out, width, bodyHeight)
	}
	// The pane's own title leads, then the full path under it. The path replaces
	// the old raw-id address line: it names every level by title and only falls
	// back to an id when a level genuinely has no name.
	out = append(out, stTitle.Render("  "+truncateWidth(item.label, max(width-4, 1))))
	out = append(out, stDim.Render("  路径: "+truncateWidth(m.panePath(item.target, true), max(width-10, 1))))
	if showSelection {
		if paneMark(p, []string{item.key}) == "●" {
			out = append(out, stOk.Render("  ● 已选择"))
		} else {
			out = append(out, stDim.Render("  ○ 未选择"))
		}
	}
	out = append(out, "")

	if p.panePreview == "" {
		return padBlock(append(out, stDim.Render("  加载中…")), width, bodyHeight)
	}
	lines := strings.Split(p.panePreview, "\n")
	if avail := max(bodyHeight-len(out)-2, 1); len(lines) > avail {
		lines = lines[:avail]
	}
	for _, line := range lines {
		out = append(out, "  "+truncateWidth(line, max(width-4, 1)))
	}
	return padBlock(out, width, bodyHeight)
}

func (m *Model) helpView(width int) string {
	// Grouped by intent so the eye finds a key by what it is trying to do, not by
	// alphabet. Descriptions lead with the verb and drop filler a regular user
	// already knows.
	sections := []struct {
		title string
		rows  [][2]string
	}{
		{"浏览", [][2]string{
			{"j k / g G", "上下移动 · 跳到首尾"},
			{"tab / ←→", "切换标签页"},
			{"1–5", "全部 · 草稿 · 队列中 · 定时中 · 已发送"},
			{"/", "搜索标题、内容、目标"},
			{"ctrl+d/u", "滚动详情"},
			{"L", "调度日志"},
		}},
		{"编辑", [][2]string{
			{"n", "新建（默认发给当前面板）"},
			{"e / Enter", "编辑内容"},
			{"i", "改标题（留空则预览正文）"},
			{"t", "改触发：手动 · 完成后 · 定时"},
			{"u", "存为草稿"},
			{"[ / ]", "完成后队列：上移 / 下移本面板发送顺序"},
			{"f / y / d", "收藏 · 克隆 · 删除"},
		}},
		{"目标与筛选", [][2]string{
			{"p", "选目标面板（会话/机器›工作区›标签›面板）"},
			{"x", "按面板筛选（可整组勾选，y 复制本行 id）"},
			{"c", "清除筛选，看所有会话"},
		}},
		{"发送", [][2]string{
			{"s", "立即发送到目标面板"},
			{"r / R", "刷新后端 · 跑一次调度"},
		}},
		{"其他", [][2]string{
			{"q / ?", "退出 · 本帮助"},
		}},
	}
	out := []string{stTitle.Render("快捷键")}
	for _, sec := range sections {
		out = append(out, "", stOk.Render(sec.title))
		for _, r := range sec.rows {
			out = append(out, "  "+stDim.Render(pad(r[0], 12))+r[1])
		}
	}
	editor := "内置编辑器：ctrl+s 保存 · 再按 esc 放弃 · ctrl+v 粘贴文本/文件/图片 · shift+方向 或 ctrl+空格 选择 · alt+a 全选 · ctrl+c 复制"
	switch m.editorMode {
	case config.EditorVim:
		editor = "Vim 编辑器：i 输入 · esc Normal · :w 保存 · :wq 保存退出 · :q! 放弃 · ctrl+v 粘贴文本/文件/图片"
	case config.EditorExternal:
		editor = "外部编辑器：$EDITOR / $VISUAL"
	}
	out = append(out, "", stDim.Render(editor+"；改法见 herdr-outbox config editor"))
	out = append(out, stDim.Render("消息以 Markdown 文件存储，无数据库"))
	return lipgloss.NewStyle().Width(max(width, 1)).Render(strings.Join(out, "\n"))
}

func (m *Model) logOverlay(width, bodyHeight int) string {
	records, logPath, _ := m.provider.LogRecords(context.Background(), 12)
	out := []string{stTitle.Render("调度日志  " + logPath), ""}
	if len(m.log) > 0 {
		out = append(out, stDim.Render("本次会话"))
		for _, ev := range m.log {
			if len(out) > bodyHeight-5 {
				break
			}
			out = append(out, "  "+ev.At.Format("15:04:05")+" "+eventStyle(string(ev.Kind)).Render(string(ev.Kind))+
				" "+truncate(ev.Title, 24)+stDim.Render(" "+ev.Detail))
		}
	}
	if len(records) > 0 {
		out = append(out, "", stDim.Render("日志"))
		for _, r := range records {
			if len(out) > bodyHeight-2 {
				break
			}
			out = append(out, "  "+r.TS.Format("15:04:05")+" "+eventStyle(string(r.Phase)).Render(string(r.Phase))+
				" "+truncate(r.ID, 22)+stDim.Render(" "+r.Reason+" → "+r.Pane))
		}
	}
	out = append(out, "", stDim.Render("esc 关闭"))
	return strings.Join(out, "\n")
}

func eventStyle(k string) lipgloss.Style {
	switch k {
	case "sent", "acked", "recovered":
		return stOk
	case "failed", "skipped":
		return stAlert
	case "deferred", "attempted", "missed":
		return stWarn
	default:
		return stDim
	}
}

func (m *Model) pickerOverlay(width, bodyHeight int) string {
	p := m.picker
	out := []string{stTitle.Render(p.title)}
	if p.awaitingTime {
		out = append(out, "  "+p.prompt, "  > "+p.input+"▏", "", stDim.Render("回车确认 · esc 返回"))
		return strings.Join(out, "\n")
	}
	avail := max(bodyHeight-4, 3)
	if len(p.items) == 0 {
		out = append(out, "", stDim.Render("  没有可选项"))
		return strings.Join(out, "\n")
	}
	window := listWindow(p.cursor, len(p.items), avail)
	if window.start > 0 {
		out = append(out, stDim.Render("  ↑ "+strconv.Itoa(window.start)+" 更多"))
	}
	labelW := 0
	for i := window.start; i < window.end; i++ {
		// Two columns of indent plus one of gap, so the widest label still has a
		// space between it and its hint.
		if w := displayWidth(p.items[i].label) + 3; w > labelW {
			labelW = w
		}
	}
	labelW = min(labelW, max(width-12, 8))
	hintW := max(width-labelW, 8)
	for i := window.start; i < window.end; i++ {
		item := p.items[i]
		label := pad(truncateWidth("  "+item.label, labelW), labelW)
		// The highlight covers the label column only: banding the whole row would
		// leave no room for the status hint, which is what the choice turns on.
		if i == p.cursor {
			out = append(out, stSelected.Render(label)+stDim.Render(truncateWidth(item.hint, hintW)))
		} else {
			out = append(out, label+stDim.Render(truncateWidth(item.hint, hintW)))
		}
	}
	if window.end < len(p.items) {
		out = append(out, stDim.Render("  ↓ "+strconv.Itoa(len(p.items)-window.end)+" 更多"))
	}
	out = append(out, stDim.Render("↑↓ 移动 · 回车选择 · esc 返回"))
	return strings.Join(out, "\n")
}

// editOverlay is the in-TUI editor: a title row, the text area, and a hint row.
// It replaces the two panels so the buffer gets the whole body area.
func (m *Model) editOverlay(bodyHeight int) string {
	if m.vim != nil {
		return m.vimOverlay(bodyHeight)
	}
	title := stTitle.Render(" 编辑消息")
	if m.textarea.Value() != m.editOriginal {
		title += stWarn.Render(" ●")
	}

	// The scroll offset is tracked on every render, not only while selecting, so
	// the row the cursor is on does not jump when a selection begins.
	grid, cursor := m.editGeometry()
	height := m.textarea.Height()
	m.editScroll = editWindow(m.editScroll, height, cursor, len(grid))

	body := m.textarea.View()
	if m.editSel != nil {
		body = renderEditBody(grid, *m.editSel, cursor, m.editScroll, height,
			m.textarea.Width(), m.textarea.Prompt)
	}
	out := []string{title, body}
	if spare := bodyHeight - 1 - lipgloss.Height(body); spare > 0 {
		out = append(out, strings.Repeat("\n", spare))
	}
	return strings.Join(out, "\n")
}

func (m *Model) confirmOverlay(width int) string {
	if m.deleteHold == nil {
		return ""
	}
	return stAlert.Render("永久删除 \"" + truncate(m.deleteHold.Summary(), 40) + "\"？(y 确认，其他键取消)")
}

func (m *Model) renameOverlay(width int) string {
	out := []string{stTitle.Render("重命名")}
	if m.renameInput == "" {
		out = append(out, "  留空则显示内容预览")
	}
	out = append(out, "  > "+m.renameInput+"▏")
	out = append(out, "", stDim.Render("回车确认 · esc 取消"))
	return strings.Join(out, "\n")
}

func padBlock(lines []string, width, height int) string {
	for len(lines) < height {
		lines = append(lines, "")
	}
	if len(lines) > height {
		lines = lines[:height]
	}
	for i, l := range lines {
		lines[i] = fit(l, width)
	}
	return strings.Join(lines, "\n")
}

func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		// Truncate first: a line that reaches the pane's right edge would wrap and
		// push the rest of the layout down one row per overflow.
		lines[i] = pad(truncateWidth(strings.TrimRight(l, " "), width), width)
	}
	return strings.Join(lines, "\n")
}

func pad(s string, width int) string {
	w := displayWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

// displayWidth and truncateWidth count what the terminal draws, not bytes, and
// skip ANSI sequences, so a styled row is measured and cut like a plain one.
// lipgloss is the same measurer JoinHorizontal uses to size the two panels, so a
// row can never come out wider than the column it was fitted into.
func displayWidth(s string) int { return lipgloss.Width(s) }

func truncateWidth(s string, width int) string {
	if width <= 1 {
		return ""
	}
	if ansi.StringWidth(s) <= width {
		return s
	}
	return ansi.Truncate(s, width, "…")
}

// bodyPreview returns the first meaningful line of Markdown body text,
// stripping heading markers and other formatting.
func bodyPreview(content string, maxRunes int) string {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		t = strings.TrimSpace(strings.TrimLeft(t, "#"))
		t = strings.TrimPrefix(t, ">")
		t = strings.TrimSpace(t)
		t = strings.Trim(t, "*_`")
		if t == "" {
			continue
		}
		r := []rune(t)
		if len(r) > maxRunes {
			return string(r[:maxRunes-1]) + "…"
		}
		return t
	}
	return ""
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func max(a, b int) int {
	if a > b {
		return a
	}
	return b
}
