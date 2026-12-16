package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
)

// threeLevelModel is a snapshot with two workspaces, two tabs under the first and
// one labelled tab under the second: the shape the tree has to render.
func threeLevelModel(t *testing.T) *Model {
	t.Helper()
	m, st, fake := newTestModel(t, 120, 40)
	fake.Workspaces = []herdr.Workspace{
		{ID: "w1", Label: "研究"},
		{ID: "w2", Label: "app"},
	}
	fake.Tabs = []herdr.Tab{
		{ID: "w1:t1", WorkspaceID: "w1", Label: "代码"},
		{ID: "w1:t2", WorkspaceID: "w1"},
		{ID: "w2:t1", WorkspaceID: "w2", Label: "前端"},
	}
	fake.Panes = []herdr.Pane{
		{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Label: "p1", Agent: "qodercli", AgentStatus: herdr.StatusWorking},
		{ID: "w1:p2", WorkspaceID: "w1", TabID: "w1:t2", Label: "p2", AgentStatus: herdr.StatusUnknown},
		{ID: "w2:p1", WorkspaceID: "w2", TabID: "w2:t1", Label: "p1", Agent: "claude", AgentStatus: herdr.StatusIdle},
	}
	snap, err := fake.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m.snapshot = snap
	if _, err := st.Create(&model.Message{
		Content: "tree",
		Target:  model.Target{Workspace: "w1", Pane: "w1:p1"},
		Trigger: model.Trigger{Kind: model.TriggerManual},
		Status:  model.StatusPending,
	}); err != nil {
		t.Fatal(err)
	}
	m.reload(t)
	return m
}

// treeRowsOf renders the flattened tree as "depth:label" so a structure
// assertion reads like the panel itself.
func treeRowsOf(items []treeItem) string {
	rows := make([]string, 0, len(items))
	for _, it := range items {
		rows = append(rows, string(rune('0'+it.depth))+":"+it.label)
	}
	return strings.Join(rows, " ")
}

const targetTreeRows = "0:herdr 1:研究 2:代码 3:p1 2:标签 t2 1:app"

// press runs one keystroke and hands back the command Update produced. Update's
// second return is a tea.Cmd, not an error -- treating it as an error made every
// key that returns a command (clone, send, anything that reloads) fatal, so the
// helper only ever worked for no-op keys.
func press(t *testing.T, m *Model, msg tea.KeyMsg) tea.Cmd {
	t.Helper()
	_, cmd := m.Update(msg)
	return cmd
}

func pressRune(t *testing.T, m *Model, r rune) tea.Cmd {
	t.Helper()
	return press(t, m, tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
}

func pressEnter(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	return press(t, m, tea.KeyMsg{Type: tea.KeyEnter})
}

func pressSpace(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	return press(t, m, tea.KeyMsg{Type: tea.KeySpace})
}

func putCursorOn(t *testing.T, m *Model, key string) {
	t.Helper()
	for i, item := range m.picker.treeItems {
		if item.key == key {
			m.picker.cursor = i
			return
		}
	}
	t.Fatalf("row %q missing from %q", key, treeRowsOf(m.picker.treeItems))
}

func TestTargetTreeShowsWorkspaceTabPane(t *testing.T) {
	m := threeLevelModel(t)
	m.openTargetPicker(context.Background(), m.selected())

	// The message's own session, workspace and tab start open, so its pane is on
	// screen; the sibling tab is listed but collapsed, other workspaces stay shut.
	if got := treeRowsOf(m.picker.treeItems); got != targetTreeRows {
		t.Fatalf("tree = %q", got)
	}
	leaf := m.picker.treeItems[m.picker.cursor]
	if leaf.key != "w1:p1" || leaf.depth != 3 || leaf.target.Pane != "w1:p1" ||
		leaf.tab != "w1:t1" || leaf.workspace != "w1" {
		t.Fatalf("cursor row = %+v", leaf)
	}
}

func TestSendReplacesAClosedOrMissingRexTargetBeforeDispatch(t *testing.T) {
	const host = "rex:host"
	for _, tc := range []struct {
		name   string
		status model.Status
		target model.Target
	}{
		{name: "closed popup", status: model.StatusFailed, target: model.Target{Session: host, Workspace: "w1", Tab: "w1:t1", Pane: "block:old-popup"}},
		{name: "no target", status: model.StatusDraft},
		{name: "own popup", status: model.StatusDraft, target: model.Target{Session: host, Workspace: "w1", Tab: "w1:t1", Pane: "block:outbox"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, st, fake := newTestModel(t, 100, 28)
			fake.Session = host
			fake.Panes = []herdr.Pane{
				{ID: "block:work", WorkspaceID: "w1", TabID: "w1:t1", Label: "Work"},
				{ID: "block:outbox", WorkspaceID: "w1", TabID: "w1:t1", Label: "Outbox", Focused: true},
			}
			m.provider.(*LocalProvider).Engine.Backend = rexPickerTestBackend{fake}
			m.snapshot, _ = fake.Snapshot(context.Background())
			m.popupPane = host + "/block:outbox"
			m.filter.Status = filterDraft
			msg := &model.Message{Content: "review me", Status: tc.status, Target: tc.target, Trigger: model.Trigger{Kind: model.TriggerManual}}
			if tc.status == model.StatusFailed {
				msg.LastError = "old pane closed"
			}
			draft, err := st.Create(msg)
			if err != nil {
				t.Fatal(err)
			}
			m.reload(t)
			pressRune(t, m, 's')
			if m.mode != modeTargetPicker || m.picker.target != draft.ID {
				t.Fatalf("first s should open the selected draft's picker, got mode %v and notice %q", m.mode, m.notice)
			}
			for _, item := range m.picker.treeItems {
				if item.key == m.popupPane {
					t.Fatal("the outbox popup is present as a destination")
				}
			}
			press(t, m, tea.KeyMsg{Type: tea.KeyEsc})
			if saved, err := st.Get(draft.ID); err != nil || saved.Target != tc.target {
				t.Fatalf("cancel changed the target: %+v, %v", saved, err)
			}
			pressRune(t, m, 's')
			putCursorOn(t, m, host+"/block:work")
			pressEnter(t, m)
			if got := m.selected(); got == nil || got.ID != draft.ID || got.Target.Pane != "block:work" || got.LastError != "" {
				t.Fatalf("replacement target row is no longer selected: %+v", got)
			}
			if len(fake.Sends()) != 0 {
				t.Fatal("selecting the target sent the draft")
			}
			cmd := pressRune(t, m, 's')
			if cmd == nil {
				t.Fatal("second s did not send")
			}
			m.Update(cmd())
			sends := fake.Sends()
			if len(sends) != 1 || sends[0].PaneID != "block:work" {
				t.Fatalf("dispatch = %+v, want one send to the replacement block", sends)
			}
		})
	}
}

type rexPickerTestBackend struct{ *herdr.Fake }

func (b rexPickerTestBackend) Send(ctx context.Context, qualified, text string) (herdr.SendResult, error) {
	host, pane := herdr.SplitQualified(qualified)
	if host != b.Session {
		return herdr.SendResult{}, fmt.Errorf("unexpected target host %q", host)
	}
	return b.Fake.Send(ctx, pane, text)
}

func TestTreeGroupToggleOpensTabsThenPanes(t *testing.T) {
	m := threeLevelModel(t)
	m.openTargetPicker(context.Background(), m.selected())

	// Enter on a group row opens or closes it instead of selecting it: a tab is
	// never a send target.
	putCursorOn(t, m, "w1:t1")
	pressEnter(t, m)
	if m.mode != modeTargetPicker {
		t.Fatalf("group enter left the picker: mode=%v", m.mode)
	}
	if got := treeRowsOf(m.picker.treeItems); got != "0:herdr 1:研究 2:代码 2:标签 t2 1:app" {
		t.Fatalf("collapsed tab = %q", got)
	}
	// Closing the workspace drops every row under it, leaving its own row.
	putCursorOn(t, m, "w1")
	pressEnter(t, m)
	if got := treeRowsOf(m.picker.treeItems); got != "0:herdr 1:研究 1:app" {
		t.Fatalf("collapsed workspace = %q", got)
	}
	// Reopening the workspace brings the tab rows back, and the tab the user
	// closed by hand stays closed.
	putCursorOn(t, m, "w1")
	pressEnter(t, m)
	if got := treeRowsOf(m.picker.treeItems); got != "0:herdr 1:研究 2:代码 2:标签 t2 1:app" {
		t.Fatalf("reopened workspace = %q", got)
	}
	// Reopening the tab shows its panes again.
	putCursorOn(t, m, "w1:t1")
	pressEnter(t, m)
	if got := treeRowsOf(m.picker.treeItems); got != targetTreeRows {
		t.Fatalf("reopened tab = %q", got)
	}
}

// The session row is the outermost group: closing it hides the whole topology of
// that session, which is how a stopped session gets out of the way.
func TestTreeSessionRowCollapsesWholeSession(t *testing.T) {
	m := threeLevelModel(t)
	m.openTargetPicker(context.Background(), m.selected())
	putCursorOn(t, m, "/")
	pressEnter(t, m)
	if got := treeRowsOf(m.picker.treeItems); got != "0:herdr" {
		t.Fatalf("collapsed session = %q", got)
	}
	pressEnter(t, m)
	if got := treeRowsOf(m.picker.treeItems); got != targetTreeRows {
		t.Fatalf("reopened session = %q", got)
	}
}

// h/l move through the tree by opening and closing groups, exactly like enter.
func TestTreeArrowsToggleGroups(t *testing.T) {
	m := threeLevelModel(t)
	m.openTargetPicker(context.Background(), m.selected())
	putCursorOn(t, m, "w1")
	pressRune(t, m, 'l')
	if got := treeRowsOf(m.picker.treeItems); got != "0:herdr 1:研究 1:app" {
		t.Fatalf("l did not collapse the workspace: %q", got)
	}
	pressRune(t, m, 'l')
	if got := treeRowsOf(m.picker.treeItems); got != targetTreeRows {
		t.Fatalf("l did not reopen the workspace: %q", got)
	}
	// A pane row has nothing to toggle, so the tree is left alone.
	putCursorOn(t, m, "w1:p1")
	pressRune(t, m, 'h')
	if got := treeRowsOf(m.picker.treeItems); got != targetTreeRows {
		t.Fatalf("h on a pane row changed the tree: %q", got)
	}
}

func TestFilterTreeOpensEveryLevel(t *testing.T) {
	m := threeLevelModel(t)
	m.openWorkspaceFilter()
	// w1:t2 has no label from `tab list`, so the row falls back to the id suffix.
	if got := treeRowsOf(m.picker.treeItems); got !=
		"0:herdr 1:研究 2:代码 3:p1 2:标签 t2 3:p2 1:app 2:前端 3:p1" {
		t.Fatalf("filter tree = %q", got)
	}
	// The quiet column on a pane row is the status plus the stable ordinal. The
	// row label already shows the pane title, so the hint must not repeat it.
	var hints []string
	for _, item := range m.picker.treeItems {
		if item.depth == 3 {
			hints = append(hints, item.hint)
		}
	}
	if strings.Join(hints, " ") != "working │ qodercli-1 shell │ w1:p2 idle │ claude-1" {
		t.Fatalf("pane hints = %v", hints)
	}
}

func TestFilterSpaceSelectsWholeTabOrWorkspace(t *testing.T) {
	m := threeLevelModel(t)
	m.openWorkspaceFilter()

	// A tab row selects only the panes under it.
	putCursorOn(t, m, "w1:t1")
	pressSpace(t, m)
	if len(m.picker.selectedPanes) != 1 || !m.picker.selectedPanes["w1:p1"] {
		t.Fatalf("tab selection = %v", m.picker.selectedPanes)
	}

	// A workspace row fills every pane under it, then clears them all.
	putCursorOn(t, m, "w1")
	pressSpace(t, m)
	if len(m.picker.selectedPanes) != 2 {
		t.Fatalf("workspace selection = %v", m.picker.selectedPanes)
	}
	pressSpace(t, m)
	if len(m.picker.selectedPanes) != 0 {
		t.Fatalf("workspace deselect = %v", m.picker.selectedPanes)
	}
	pressSpace(t, m)

	pressEnter(t, m)
	if m.mode != modeBrowse {
		t.Fatalf("mode after enter = %v", m.mode)
	}
	if len(m.filter.Panes) != 2 || !m.filter.Panes["w1:p1"] || !m.filter.Panes["w1:p2"] {
		t.Fatalf("applied filter = %v", m.filter.Panes)
	}
}

func TestTreePreviewLeadsWithPaneName(t *testing.T) {
	m := threeLevelModel(t)
	m.openWorkspaceFilter()

	// A pane row previews its title first, then the full path under it. The path
	// names every level by title and never shows a raw id when a title exists.
	for i, item := range m.picker.treeItems {
		if item.depth == 3 && item.workspace == "w2" {
			m.picker.cursor = i
		}
	}
	lines := strings.Split(ansi.Strip(m.treePreviewPanel(60, 24, true)), "\n")
	name, path := -1, -1
	for i, l := range lines {
		s := strings.TrimSpace(l)
		switch {
		case name < 0 && s == "p1":
			name = i
		case path < 0 && strings.HasPrefix(s, "路径:"):
			path = i
		}
	}
	if name < 0 || path < 0 || !(name < path) {
		t.Fatalf("preview order name=%d path=%d:\n%s", name, path, strings.Join(lines, "\n"))
	}
	if got := strings.TrimSpace(lines[path]); got != "路径: herdr / app / 前端 / p1" {
		t.Fatalf("preview path = %q", got)
	}

	// A group row previews its contents instead of refusing to show anything.
	putCursorOn(t, m, "w1")
	group := ansi.Strip(m.treePreviewPanel(60, 24, true))
	if !strings.Contains(group, "研究") || !strings.Contains(group, "个面板") {
		t.Fatalf("group preview = %q", group)
	}
}

// copyRowID copies the id of the highlighted row, at that row's own level: a
// session copies its name, the other three copy their qualified id. It follows the
// cursor, not the space-ticked set, because "what is this thing's id" is about the
// one row under the cursor.
func TestCopyRowIDPerLevel(t *testing.T) {
	m, _, _ := newTestModel(t, 120, 40)
	m.snapshot = twoSessions(t)
	m.scopeFollow = false
	m.openWorkspaceFilter()

	cases := []struct {
		row      string
		wantID   string
		wantKind string
	}{
		{"note/", "note", "会话"},
		{"note/w1", "note/w1", "工作区"},
		{"note/w1:t1", "note/w1:t1", "标签"},
		{"note/w1:p1", "note/w1:p1", "面板"},
	}
	for _, tc := range cases {
		putCursorOn(t, m, tc.row)
		id, kind := m.copyRowID()
		if id != tc.wantID || kind != tc.wantKind {
			t.Fatalf("row %q -> (%q, %q), want (%q, %q)", tc.row, id, kind, tc.wantID, tc.wantKind)
		}
	}

	// A cursor past the end yields nothing rather than panicking.
	m.picker.cursor = len(m.picker.treeItems)
	if id, _ := m.copyRowID(); id != "" {
		t.Fatalf("out-of-range cursor = %q, want empty", id)
	}
}

// The ambient single session has no name, so copying its session row yields
// nothing -- there is no id that means anything to hand the user.
func TestCopyRowIDAmbientSessionIsEmpty(t *testing.T) {
	m := threeLevelModel(t)
	m.openWorkspaceFilter()
	putCursorOn(t, m, "/") // the single, unnamed session
	if id, _ := m.copyRowID(); id != "" {
		t.Fatalf("ambient session id = %q, want empty", id)
	}
	// Its pane rows still copy, qualified only by the empty session (bare id).
	putCursorOn(t, m, "w1:p1")
	if id, kind := m.copyRowID(); id != "w1:p1" || kind != "面板" {
		t.Fatalf("pane = (%q, %q), want (w1:p1, 面板)", id, kind)
	}
}
