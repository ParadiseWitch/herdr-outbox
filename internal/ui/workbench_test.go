package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"herdr-outbox/internal/model"
)

func TestWorkbenchOpensOutboxAndUsesNumberKeysForStatus(t *testing.T) {
	m, _, _ := newTestModel(t, 80, 24)
	for i, want := range []filterMode{filterAll, filterDraft, filterQueued, filterScheduled, filterSent} {
		m.onKey(typed(fmt.Sprint(i + 1)))
		if m.filter.Status != want {
			t.Fatalf("key %d: got %v, want %v", i+1, m.filter.Status, want)
		}
		view := ansi.Strip(m.View())
		if !strings.Contains(view, "HERDR · 发信箱") || strings.Contains(view, "收信箱") {
			t.Fatalf("key %d opened a different page:\n%s", i+1, view)
		}
	}
}

func TestWorkbenchNavigationUsesWholeWidth(t *testing.T) {
	m, _, _ := newTestModel(t, 80, 24)
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	found := false
	for _, line := range lines {
		if strings.Contains(line, "全部 0") && strings.Contains(line, "草稿") && strings.Contains(line, "队列中") && strings.Contains(line, "定时中") && strings.Contains(line, "已发送") {
			found = true
		}
	}
	if !found {
		t.Fatalf("status navigation clipped in an 80-column terminal:\n%s", m.View())
	}
}

func TestWorkbenchTabCountsMatchTheFilteredList(t *testing.T) {
	m, _, _ := newTestModel(t, 100, 24)
	m.snapshot = twoSessions(t)
	m.msgs = []*model.Message{
		{ID: "draft", Content: "draft text", Target: at("note"), Status: model.StatusDraft},
	}
	m.filter.Status = filterDraft
	m.scopeFollow = true
	assertDraftCount := func(want int) {
		t.Helper()
		if got := len(m.visible()); got != want {
			t.Fatalf("draft list has %d entries, want %d", got, want)
		}
		if tabs := ansi.Strip(m.outboxTabsView(100)); !strings.Contains(tabs, fmt.Sprintf("草稿 %d", want)) {
			t.Fatalf("draft list has %d entries but tab bar reads %q", want, tabs)
		}
	}
	assertDraftCount(0)
	m.clearScope()
	assertDraftCount(1)
	m.filter.Query = "missing"
	assertDraftCount(0)
}

func TestWorkbenchLastSelectedMessageStaysVisible(t *testing.T) {
	m, st, _ := newTestModel(t, 120, 22)
	for i := range 18 {
		_, err := st.Create(&model.Message{Content: fmt.Sprintf("条目 %02d", i), Status: model.StatusDraft, Trigger: model.Trigger{Kind: model.TriggerManual}})
		if err != nil {
			t.Fatal(err)
		}
	}
	m.reload(t)
	m.cursor = len(m.visible()) - 1
	want := m.metaFor(m.selected())
	view := ansi.Strip(m.listView(48, 12))
	if !strings.Contains(view, want) || !strings.Contains(view, bodyPreview(m.selected().Content, 60)) {
		t.Fatalf("selected entry clipped:\n%s", view)
	}
}

func TestWorkbenchPreviewAvoidsDuplicateSummaryAndInternalID(t *testing.T) {
	m, st, _ := newTestModel(t, 120, 28)
	msg := newDraft(t, st, "唯一正文首行\n正文第二行")
	m.reload(t)
	preview := ansi.Strip(m.detailPanel(65, 20))
	if strings.Count(preview, "唯一正文首行") != 1 {
		t.Fatalf("summary repeated in preview:\n%s", preview)
	}
	if strings.Contains(preview, msg.ID) {
		t.Fatal("internal ID crowds the preview")
	}
}

func TestWorkbenchFramesFitAllModesAndSizes(t *testing.T) {
	h := newVimHarness(t, strings.Repeat("中文内容🙂 ", 40))
	for _, size := range [][2]int{{40, 8}, {48, 14}, {80, 24}, {100, 30}, {140, 40}} {
		for _, mode := range []mode{modeBrowse, modeEdit, modeHelp, modeRename, modeSearch, modeTargetPicker, modeWorkspaceFilter, modeTriggerPicker, modeLog, modeConfirmDelete} {
			h.m.mode = mode
			h.update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
			view := h.m.View()
			lines := strings.Split(view, "\n")
			if len(lines) > size[1] {
				t.Fatalf("%v mode %v: %d rows", size, mode, len(lines))
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("%v mode %v overflow: %q", size, mode, ansi.Strip(line))
				}
			}
		}
	}
}

func TestWorkbenchLongPreviewScrollRetainsTheFinalLine(t *testing.T) {
	m, st, _ := newTestModel(t, 80, 24)
	newDraft(t, st, strings.Repeat("长正文需要自动换行而不是截断。", 30)+"\n最后一行必须可读")
	m.reload(t)
	m.detailTop = 10000
	preview := ansi.Strip(m.detailPanel(80, 12))
	if !strings.Contains(preview, "最后一行必须可读") {
		t.Fatalf("last line lost while scrolling:\n%s", preview)
	}
	if !strings.Contains(preview, "ctrl+u/d") {
		t.Fatal("missing scroll affordance")
	}
}

func TestWorkbenchBuiltinEditorFitsSmallFrames(t *testing.T) {
	m, _, _ := editingDraft(t, "正文\n第二行")
	for _, size := range [][2]int{{40, 10}, {80, 24}, {120, 30}} {
		next, _ := m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		m = next.(*Model)
		lines := strings.Split(m.View(), "\n")
		if len(lines) > size[1] {
			t.Fatalf("%v: %d rows", size, len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatalf("%v: row overflow", size)
			}
		}
	}
}

func TestWorkbenchSmallWindowsKeepCompleteEntriesAndReadablePreview(t *testing.T) {
	for _, height := range []int{10, 11, 17, 18, 19, 20, 24} {
		m, st, _ := newTestModel(t, 80, height)
		newDraft(t, st, "正文首行\n正文第二行")
		m.reload(t)
		body := ansi.Strip(m.workbenchBody(80, m.contentHeight()))
		if !strings.Contains(body, "草稿 →") {
			t.Fatalf("height %d loses selected metadata:\n%s", height, body)
		}
		divider := strings.Repeat("─", 80) + "\n"
		if i := strings.Index(body, divider); i >= 0 {
			preview := body[i+len(divider):]
			if !strings.Contains(preview, "正文首行") || !strings.Contains(preview, "触发:") {
				t.Fatalf("height %d has unreadable preview:\n%s", height, preview)
			}
		}
	}
}

func TestVimCtrlSDoesNotSaveOrExit(t *testing.T) {
	h := newVimHarness(t, "original")
	h.keys("ichanged ")
	h.key(tea.KeyMsg{Type: tea.KeyCtrlS})
	if h.m.mode != modeEdit || h.m.vim == nil || h.m.vim.saving {
		t.Fatal("Ctrl+S still initiates save/exit")
	}
	stored, err := h.st.Get(h.id)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored.Content, "changed") {
		t.Fatal("Ctrl+S persisted the buffer")
	}
	h.key(tea.KeyMsg{Type: tea.KeyEsc})
	h.ex("wq")
	h.until(func() bool { return h.m.mode == modeBrowse })
	stored, err = h.st.Get(h.id)
	if err != nil || !strings.HasPrefix(stored.Content, "changed original") {
		t.Fatalf(":wq failed: %v %#v", err, stored)
	}
}
