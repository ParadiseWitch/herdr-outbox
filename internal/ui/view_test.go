package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
	"herdr-outbox/internal/scheduler"
	"herdr-outbox/internal/store"
)

func newTestModel(t *testing.T, width, height int) (*Model, *store.Store, *herdr.Fake) {
	t.Helper()
	// Tests run in whatever pane launched them, so a real HERDR_PANE_ID would
	// flip the default 当前 tab on and empty every list. HERDR_ENV would arm the
	// following scope, which restricts the list the same way. Pin both off; the
	// tests that care about either set them explicitly.
	t.Setenv("HERDR_PANE_ID", "")
	t.Setenv("HERDR_ENV", "")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	led, err := scheduler.OpenLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	fake := herdr.NewFake()
	fake.Workspaces = []herdr.Workspace{{ID: "w1", Label: "研究", Focused: true}}
	fake.AddPane(herdr.Pane{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Agent: "qodercli", AgentStatus: herdr.StatusWorking})
	eng := scheduler.NewEngine(st, fake, led)
	prov := &LocalProvider{Store: st, Engine: eng}
	m := New(Options{Provider: prov, NoTimer: true})
	m.width, m.height = width, height
	m.ready = true
	snap, err := fake.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.snapshot = snap
	return m, st, fake
}

func (m *Model) reload(t *testing.T) {
	t.Helper()
	msgs, err := m.provider.ListMessages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.msgs = msgs
	if len(msgs) > 0 {
		m.selectedID = msgs[m.cursor].ID
	}
}

func TestLastTabSurvivesARestart(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	m, _, _ := newTestModel(t, 100, 30)
	m.statePath = statePath
	m.filter.Status = filterSent
	m.persistTab()

	again, _, _ := newTestModel(t, 100, 30)
	again.statePath = statePath
	again.filter.Status = again.loadLastTab()
	if again.filter.Status != filterSent {
		t.Fatalf("restored tab = %v, want sent", again.filter.Status)
	}
}

// A state file written by an older build can still name the "current" tab that
// has since been removed. It must resolve to a real tab rather than crash or
// invent a filter that shows nothing; an unknown name falls back to 全部.
func TestOldSavedCurrentTabMigrates(t *testing.T) {
	t.Setenv("HERDR_PANE_ID", "")
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(statePath, []byte(`{"lastTab":"current"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	m, _, _ := newTestModel(t, 100, 30)
	m.statePath = statePath
	if got := m.loadLastTab(); got != filterAll {
		t.Fatalf("restored tab = %v, want the 全部 fallback", got)
	}
	// A first launch with no saved state opens on 全部: with the lifecycle split
	// across four tabs, no single one is the obvious default.
	if got := m.defaultTab(); got != filterAll {
		t.Fatalf("default tab = %v, want all", got)
	}
}

// The frame must never be taller than the terminal or wider than its right edge:
// one overflowing row makes the terminal wrap and the whole layout shifts.
func TestFrameFitsTheTerminal(t *testing.T) {
	m, st, _ := newTestModel(t, 100, 30)
	if _, err := st.Create(&model.Message{
		Content: "# 重构 API\n\n这是一段很长的中文正文，用来验证宽字符不会被截断到错误的位置。\n第二行\n",
		Target:  model.Target{Workspace: "w1", Pane: "w1:p1", PaneLabel: "qodercli-1"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)

	for _, tc := range []struct {
		name    string
		prepare func()
	}{
		{"browse", func() {}},
		{"help", func() { m.mode = modeHelp }},
		{"log", func() { m.mode = modeLog }},
		{"confirm", func() { m.mode = modeConfirmDelete; m.deleteHold = m.selected() }},
		{"target tree", func() { m.openTargetPicker(context.Background(), m.selected()) }},
		{"filter tree", func() { m.openWorkspaceFilter() }},
	} {
		tc.prepare()
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > m.height {
			t.Fatalf("%s: frame is %d lines, terminal has %d\n%s", tc.name, len(lines), m.height, view)
		}
		for i, l := range lines {
			if w := ansi.StringWidth(l); w > m.width {
				t.Fatalf("%s: line %d is %d columns wide in a %d column pane: %q", tc.name, i+1, w, m.width, ansi.Strip(l))
			}
		}
		m.mode = modeBrowse
		m.deleteHold = nil
		m.picker = picker{}
	}
}

func TestPanelsAreDividedOnEveryRow(t *testing.T) {
	m, st, _ := newTestModel(t, 100, 30)
	if _, err := st.Create(&model.Message{
		Content: "hello target pane",
		Target:  model.Target{Workspace: "w1", Pane: "w1:p1", PaneLabel: "qodercli-1"},
		Trigger: model.Trigger{Kind: model.TriggerAfterCompletion},
		Status:  model.StatusWaiting,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	lines := strings.Split(m.View(), "\n")
	if len(lines) < 8 {
		t.Fatalf("frame too short to judge: %d lines", len(lines))
	}
	divCol := m.leftWidth()
	bodyStart := -1
	for i, line := range lines {
		if ansi.Strip(line) == strings.Repeat("─", m.width) {
			bodyStart = i + 1
			break
		}
	}
	if bodyStart < 0 {
		t.Fatal("missing header separator")
	}
	bodyEnd := bodyStart + m.contentHeight()
	found := 0
	for _, l := range lines[bodyStart:bodyEnd] {
		plain := ansi.Strip(l)
		// Measure with the same function the layout pads with. Walking rune by rune
		// with runewidth disagrees about box drawing and symbols like ◎, and reports
		// a divider that is perfectly aligned as one column off.
		if i := strings.IndexRune(plain, '│'); i >= 0 && ansi.StringWidth(plain[:i]) == divCol {
			found++
		}
	}
	if found != bodyEnd-bodyStart {
		t.Fatalf("divider column present on %d of %d body rows", found, bodyEnd-bodyStart)
	}
}

func TestPreviewShowsLivePaneAndAgent(t *testing.T) {
	m, st, fake := newTestModel(t, 116, 30)
	if _, err := st.Create(&model.Message{
		Content: "ping",
		Target:  model.Target{Workspace: "w1", WorkspaceLabel: "研究", Pane: "w1:p1", PaneLabel: "qodercli-1", Agent: "qodercli"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	fake.SetStatus("w1:p1", herdr.StatusIdle)
	fake.Panes[0].Focused = true
	snap, err := m.provider.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.snapshot = snap

	status := ansi.Strip(m.View())
	// Live destination and agent now belong to the preview; the footer holds actions.
	for _, want := range []string{"研究 / 标签 t1 / qodercli-1", "qodercli · 空闲", "n 新建"} {
		if !strings.Contains(status, want) {
			t.Fatalf("status line %q lacks %q", status, want)
		}
	}
	if strings.Contains(status, "工作区:") || strings.Contains(status, "面板:") {
		t.Fatalf("status line still breaks the path into labelled fields: %q", status)
	}
}

func TestDetailListsTargetTriggerAndStatus(t *testing.T) {
	m, st, _ := newTestModel(t, 116, 30)
	sendAt := time.Now().Add(2 * time.Hour)
	if _, err := st.Create(&model.Message{
		Content: "# ship it\n\nbody line\n",
		Target:  model.Target{Workspace: "w1", WorkspaceLabel: "研究", Pane: "w1:p1", PaneLabel: "qodercli-1", Agent: "qodercli"},
		Trigger: model.Trigger{Kind: model.TriggerScheduled, SendAt: &sendAt},
		Status:  model.StatusScheduled,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	view := ansi.Strip(m.View())
	for _, want := range []string{"目标: herdr / 研究 / 标签 t1 / qodercli-1", "触发: 定时", "状态: 定时", "body line"} {
		if !strings.Contains(view, want) {
			t.Fatalf("detail is missing %q in:\n%s", want, view)
		}
	}
	if strings.Contains(view, "研究 / 研究") {
		t.Fatalf("target repeated the workspace:\n%s", view)
	}
}

// A pane herdr has renamed or retitled must be named by that live name, not by
// the label cached when the message was written.
func TestTargetNamePrefersLivePaneTitle(t *testing.T) {
	m, st, fake := newTestModel(t, 116, 34)
	fake.Panes[0].TerminalTitleClean = "重构支付模块"
	fake.Panes[0].Label = "支付"
	snap, err := fake.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.snapshot = snap
	if _, err := st.Create(&model.Message{
		Content: "hello",
		Target:  model.Target{Workspace: "w1", WorkspaceLabel: "研究", Pane: "w1:p1", PaneLabel: "qodercli-1", Agent: "qodercli"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)

	view := ansi.Strip(m.View())
	if !strings.Contains(view, "目标: herdr / 研究 / 标签 t1 / 重构支付模块") {
		t.Fatalf("detail does not use the live pane title:\n%s", view)
	}
	// The list row's second line names the target by the narrow path (no session),
	// and uses the live title, not the qodercli-1 label cached on the message. The
	// row truncates a long path, so it asserts on the leading levels.
	if !strings.Contains(view, "→ 研究 / 标签 t1 / 重构") {
		t.Fatalf("list row does not use the live pane title:\n%s", view)
	}
	if strings.Contains(view, "→ 研究 / qodercli-1") {
		t.Fatalf("list row still shows the stale cached label:\n%s", view)
	}

	// A pane that no longer exists keeps the stored label rather than going blank.
	m.snapshot = nil
	if got := m.targetDisplay(m.selected()); got != "研究 / qodercli-1" {
		t.Fatalf("offline target label = %q", got)
	}
}

// The destination decides a message, so it heads the preview panel: the target
// line must come before the body it describes.
func TestDetailPanelHeadsWithTarget(t *testing.T) {
	m, st, _ := newTestModel(t, 116, 34)
	if _, err := st.Create(&model.Message{
		Content: "# 标题\n\n第一行正文\n第二行正文\n",
		Target:  model.Target{Workspace: "w1", WorkspaceLabel: "研究", Pane: "w1:p1", PaneLabel: "qodercli-1", Agent: "qodercli"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	lines := strings.Split(ansi.Strip(m.View()), "\n")
	target, body := -1, -1
	for i, l := range lines {
		if target < 0 && strings.Contains(l, "目标: herdr / 研究 / 标签 t1 / qodercli-1") {
			target = i
		}
		if body < 0 && strings.Contains(l, "第一行正文") {
			body = i
		}
	}
	if target < 0 || body < 0 {
		t.Fatalf("detail missing target (%d) or body (%d):\n%s", target, body, strings.Join(lines, "\n"))
	}
	if target > body {
		t.Fatalf("target row %d is below body row %d", target, body)
	}
	// 触发/状态 stay in the footer block, below the body.
	trigger := -1
	for i, l := range lines {
		if trigger < 0 && strings.Contains(l, "触发: 手动") {
			trigger = i
		}
	}
	if trigger < 0 || trigger < body {
		t.Fatalf("触发 row should stay under the body, got line %d (body %d)", trigger, body)
	}
}

// A waiting message can be waiting on something that will never happen. The list
// has to say so rather than show a bare herdr status word.
func TestWaitingRowShowsWhy(t *testing.T) {
	m, st, _ := newTestModel(t, 116, 30)
	if _, err := st.Create(&model.Message{
		Content:   "to a shell",
		Target:    model.Target{Workspace: "w1", WorkspaceLabel: "研究", Pane: "w1:p2"},
		Trigger:   model.Trigger{Kind: model.TriggerAfterCompletion},
		Status:    model.StatusWaiting,
		LastError: "该面板没有可等待的代理",
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	view := ansi.Strip(m.View())
	if !strings.Contains(view, "等待中: 该面板没有可等待的代理") {
		t.Fatalf("waiting row hides the reason:\n%s", view)
	}
}

// tabOf is the contract behind the five tabs. Every lifecycle state lands in
// exactly one, and a message stays in the same tab as it moves Pending ->
// Sending -> Sent rather than hopping: the split between 队列中 and 定时中 is by
// trigger kind, not by the transient Sending status.
func TestTabOfClassifiesEveryStatus(t *testing.T) {
	withTrigger := func(s model.Status, k model.TriggerKind) *model.Message {
		return &model.Message{Status: s, Trigger: model.Trigger{Kind: k}}
	}
	cases := []struct {
		name string
		msg  *model.Message
		want filterMode
	}{
		{"draft", withTrigger(model.StatusDraft, model.TriggerManual), filterDraft},
		{"failed is a draft", withTrigger(model.StatusFailed, model.TriggerAfterCompletion), filterDraft},
		{"manual pending is queued", withTrigger(model.StatusPending, model.TriggerManual), filterQueued},
		{"manual sending stays queued", withTrigger(model.StatusSending, model.TriggerManual), filterQueued},
		{"after-completion waiting is queued", withTrigger(model.StatusWaiting, model.TriggerAfterCompletion), filterQueued},
		{"scheduled is timed", withTrigger(model.StatusScheduled, model.TriggerScheduled), filterScheduled},
		{"scheduled sending stays timed", withTrigger(model.StatusSending, model.TriggerScheduled), filterScheduled},
		{"sent", withTrigger(model.StatusSent, model.TriggerScheduled), filterSent},
	}
	for _, tc := range cases {
		if got := tabOf(tc.msg); got != tc.want {
			t.Errorf("%s: tabOf = %s, want %s", tc.name, got.Label(), tc.want.Label())
		}
	}
}

// The five tabs partition every message: a message shows under exactly the one
// tab tabOf assigns it, and under none other.
func TestTabsPartitionTheList(t *testing.T) {
	m, st, _ := newTestModel(t, 120, 40)
	msgs := []*model.Message{
		{Content: "d", Status: model.StatusDraft, Trigger: model.Trigger{Kind: model.TriggerManual}},
		{Content: "f", Status: model.StatusFailed, Trigger: model.Trigger{Kind: model.TriggerManual}},
		{Content: "q", Status: model.StatusPending, Trigger: model.Trigger{Kind: model.TriggerManual}},
		{Content: "s", Status: model.StatusScheduled, Trigger: model.Trigger{Kind: model.TriggerScheduled}},
		{Content: "x", Status: model.StatusSent, Trigger: model.Trigger{Kind: model.TriggerManual}},
	}
	for _, msg := range msgs {
		if _, err := st.Create(msg); err != nil {
			t.Fatal(err)
		}
	}
	m.reload(t)
	m.scopeFollow = false
	tabs := []filterMode{filterDraft, filterQueued, filterScheduled, filterSent}
	for _, tab := range tabs {
		m.filter.Status = tab
		seen := map[string]bool{}
		for _, msg := range m.visible() {
			seen[msg.Content] = true
			if tabOf(msg) != tab {
				t.Fatalf("tab %s showed %q which maps to %s", tab.Label(), msg.Content, tabOf(msg).Label())
			}
		}
		for _, msg := range m.msgs {
			if tabOf(msg) == tab && !seen[msg.Content] {
				t.Fatalf("tab %s hid %q which maps to it", tab.Label(), msg.Content)
			}
		}
	}
}
