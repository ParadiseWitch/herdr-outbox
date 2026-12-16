package ui

import (
	"strings"
	"testing"

	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
)

// remoteSnapshot is one local session plus one saved machine: the shape a herdr
// with a `machine add`ed host produces, and the shape the tree used to be unable to
// draw at all, because `session list` cannot name a remote.
func remoteSnapshot(t *testing.T) *herdr.Snapshot {
	t.Helper()
	machine := herdr.MachineSessionName("d2a66")
	local := herdr.BuildSession("default",
		[]herdr.Workspace{{ID: "w1", Label: "本机"}},
		nil,
		[]herdr.Pane{{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Agent: "qodercli", AgentStatus: herdr.StatusWorking}},
		nil)
	remote := herdr.BuildSession(machine,
		[]herdr.Workspace{{ID: "w1", Label: "gei-app"}},
		nil,
		[]herdr.Pane{
			{ID: "w1:p1", WorkspaceID: "w1", TabID: "w1:t1", Agent: "qodercli", AgentStatus: herdr.StatusIdle},
			{ID: "w1:p3", WorkspaceID: "w1", TabID: "w1:t1", AgentStatus: herdr.StatusUnknown},
		},
		nil)
	return &herdr.Snapshot{
		Primary:    "default",
		Workspaces: append(append([]herdr.Workspace{}, local.Workspaces...), remote.Workspaces...),
		Tabs:       append(append([]herdr.Tab{}, local.Tabs...), remote.Tabs...),
		Panes:      append(append([]herdr.Pane{}, local.Panes...), remote.Panes...),
		Sessions: []herdr.Session{
			{Name: "default", Running: true, Default: true},
			{Name: machine, Label: "192.168.6.153", Machine: "d2a66", Running: true},
		},
	}
}

// The tree must show a saved machine as its own session row, labelled by host, with
// its panes reachable underneath it.
func TestTreeRendersRemoteMachineRows(t *testing.T) {
	m, _, _ := newTestModel(t, 120, 40)
	m.snapshot = remoteSnapshot(t)
	m.scopeFollow = false
	m.openWorkspaceFilter() // the filter opens every group, so all rows are listed

	rows := treeRowsOf(m.picker.treeItems)
	if !strings.Contains(rows, "0:192.168.6.153") {
		t.Fatalf("tree = %q; want the machine row labelled by host", rows)
	}
	if strings.Contains(rows, "ssh:d2a66") {
		t.Fatalf("tree = %q; want the routing id kept off the display", rows)
	}
	// The pane carries its own session in the target it would store: a remote
	// `w1:p3` picked without that stamp would resolve against the local session.
	putCursorOn(t, m, "ssh:d2a66/w1:p3")
	leaf := m.picker.treeItems[m.picker.cursor]
	if leaf.depth != 3 || leaf.target.Session != "ssh:d2a66" || leaf.pane.ID != "w1:p3" {
		t.Fatalf("remote leaf = %+v", leaf)
	}
	// The same id counted out in both sessions stays two distinct rows.
	putCursorOn(t, m, "default/w1:p1")
	putCursorOn(t, m, "ssh:d2a66/w1:p1")
}

// A reachable machine's pane is a send target like any other. When its read fails
// the row is refused with the reason the user can act on, not a generic 未运行 that
// would tell them to start something that is already running.
func TestRemotePanePicksAndUnreachableRefuses(t *testing.T) {
	m := threeLevelModel(t)
	m.snapshot = remoteSnapshot(t)
	m.scopeFollow = false
	m.picker = picker{}
	m.buildWorkspaceFilterTree()
	putCursorOn(t, m, "ssh:d2a66/w1:p1")
	if m.picker.treeItems[m.picker.cursor].unusable {
		t.Fatal("a reachable machine row is unusable")
	}

	before := m.selected().ID
	for i, s := range m.snapshot.Sessions {
		if s.Remote() {
			m.snapshot.Sessions[i].Err = "远程机器仍在重试等待中"
		}
	}
	m.rebuildTreeItems()
	m.picker.target = before
	putCursorOn(t, m, "ssh:d2a66/w1:p1")
	if !m.picker.treeItems[m.picker.cursor].unusable {
		t.Fatal("an unreadable machine row is still selectable")
	}
	_, _ = m.onTargetPickerKey("enter")
	if !strings.Contains(m.notice, "读不到") {
		t.Fatalf("notice = %q; want the read-failure reason", m.notice)
	}
	if got := m.byID(before); got == nil || got.Target.Pane != "w1:p1" || got.Target.Session != "" {
		t.Fatalf("the refused pick changed the target to %+v", got.Target)
	}
}

// Copying a remote row yields an address `target` accepts back, without handing the
// user a profile id they would never type.
func TestCopyRowIDUsesMachineLabel(t *testing.T) {
	m, _, _ := newTestModel(t, 120, 40)
	m.snapshot = remoteSnapshot(t)
	m.scopeFollow = false
	m.openWorkspaceFilter()

	cases := []struct{ row, want string }{
		{"ssh:d2a66/", "192.168.6.153"},
		{"ssh:d2a66/w1", "192.168.6.153/w1"},
		{"ssh:d2a66/w1:t1", "192.168.6.153/w1:t1"},
		{"ssh:d2a66/w1:p1", "192.168.6.153/w1:p1"},
	}
	for _, tc := range cases {
		putCursorOn(t, m, tc.row)
		id, kind := m.copyRowID()
		if id != tc.want {
			t.Fatalf("row %q copied %q; want %q", tc.row, id, tc.want)
		}
		if kind == "" {
			t.Fatalf("row %q copied with no level name", tc.row)
		}
	}
	// A local session copies unchanged.
	putCursorOn(t, m, "default/w1:p1")
	if id, _ := m.copyRowID(); id != "default/w1:p1" {
		t.Fatalf("local pane copied %q", id)
	}
	// The copied address resolves back to the same remote pane, and to nothing
	// else's.
	if pane, ok := m.snapshot.Resolve(model.Target{Session: "192.168.6.153", Pane: "w1:p1"}); !ok ||
		pane.Session != "ssh:d2a66" || pane.ID != "w1:p1" {
		t.Fatalf("copied address resolved to %+v, ok=%v", pane, ok)
	}
}

// A remote host has its own focused pane. Following it would narrow the list to a
// terminal the user is not sitting in, so the scope follows the primary session
// only — which is why a machine must never become primary. Here only the remote
// reports focus, and the scope has to fall back to "no limit" rather than follow it.
func TestScopeNeverFollowsARemoteFocusedPane(t *testing.T) {
	m, _, _ := newTestModel(t, 120, 40)
	snap := remoteSnapshot(t)
	for i := range snap.Panes {
		snap.Panes[i].Focused = snap.Panes[i].Session == "ssh:d2a66" && snap.Panes[i].ID == "w1:p1"
	}
	m.snapshot = snap
	m.scopeFollow = true

	if panes := m.scopePanes(); panes != nil {
		t.Fatalf("scope = %v; want no limit rather than a remote pane", panes)
	}
}

// A machine whose read has not answered yet is neither failed nor usable: the row
// says 读取中 so a host that is merely slow is not reported as a broken one, and it
// stays unselectable because there is no verified pane behind it.
func TestPendingMachineReadsAsReading(t *testing.T) {
	m, _, _ := newTestModel(t, 120, 40)
	snap := remoteSnapshot(t)
	for i, s := range snap.Sessions {
		if s.Remote() {
			snap.Sessions[i].Err = "远程机器仍在读取中"
			snap.Sessions[i].Pending = true
		}
	}
	m.snapshot = snap
	m.scopeFollow = false
	m.openWorkspaceFilter()

	var row *treeItem
	for i := range m.picker.treeItems {
		if m.picker.treeItems[i].depth == 0 && m.picker.treeItems[i].session == "ssh:d2a66" {
			row = &m.picker.treeItems[i]
		}
	}
	if row == nil {
		t.Fatal("machine row missing")
	}
	if row.hint != "读取中…" {
		t.Fatalf("hint = %q; want the reading state, not 读取失败", row.hint)
	}
	if !row.unusable {
		t.Fatal("a machine with no verified pane is selectable")
	}
	// A host that refused outright still says 读取失败: Pending is what tells the
	// two apart, and both must keep their own wording.
	snap.Sessions[1].Pending = false
	m.rebuildTreeItems()
	for i := range m.picker.treeItems {
		if m.picker.treeItems[i].depth == 0 && m.picker.treeItems[i].session == "ssh:d2a66" {
			if got := m.picker.treeItems[i].hint; got != "读取失败" {
				t.Fatalf("failed-machine hint = %q; want 读取失败", got)
			}
			return
		}
	}
	t.Fatal("machine row vanished")
}
