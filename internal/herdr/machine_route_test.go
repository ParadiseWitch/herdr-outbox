package herdr

import (
	"context"
	"strings"
	"testing"
	"time"

	"herdr-outbox/internal/model"
)

// forSession must hand a machine's roster name a CLI carrying --machine, not one
// passing `--session ssh:<id>`: herdr refuses that combination outright, so the
// wrong CLI would make every remote read and send fail.
func TestForSessionRoutesMachineNames(t *testing.T) {
	m := NewMultiBackend("herdr", "default")
	c := m.forSession(MachineSessionName("d2a66"))
	if c.Machine != "d2a66" {
		t.Fatalf("machine = %q; want d2a66", c.Machine)
	}
	if c.Session != "" {
		t.Fatalf("session = %q; a machine CLI must not pass --session", c.Session)
	}
	if c.CacheTTL <= 0 {
		t.Fatal("a machine CLI must cache its reads")
	}
	// The same name returns the same CLI, so its cache survives across ticks.
	if m.forSession(MachineSessionName("d2a66")) != c {
		t.Fatal("a machine got a new CLI, losing its cache every call")
	}
	// A local session still gets --session only.
	local := m.forSession("app")
	if local.Machine != "" || local.Session != "app" || local.CacheTTL != 0 {
		t.Fatalf("local CLI = %+v", local)
	}
}

// route must send a remote pane's Send/Focus/ReadPane to that machine's CLI.
func TestRouteSplitsRemotePane(t *testing.T) {
	ctx := context.Background()
	m := NewMultiBackend("no-such-herdr-binary-for-test", "default")
	c, bare := m.route(ctx, MachineSessionName("d2a66")+"/w1:p3")
	if c.Machine != "d2a66" || bare != "w1:p3" {
		t.Fatalf("route = (%q, %q); want the machine CLI and the bare pane", c.Machine, bare)
	}
	// An unqualified id still belongs to the primary session, never a machine: the
	// roster name is the only spelling that routes remotely.
	c, bare = m.route(ctx, "w1:p3")
	if c.Machine != "" || c.Session != "default" || bare != "w1:p3" {
		t.Fatalf("unqualified route = %+v %q; want the primary session", c, bare)
	}
}

// A pane addressed by the machine's *label* must reach that machine too, not be
// passed to herdr as `--session 192.168.6.153`: that asks for a local session which
// does not exist, and the read fails with a message about a socket path. The label
// is the form the tree copies out, so it is the form a user pastes back.
func TestRouteResolvesMachineLabel(t *testing.T) {
	ctx := context.Background()
	m := NewMultiBackend("no-such-herdr-binary-for-test", "default")
	// A backend that has taken a snapshot has a roster cache; routing reads it
	// rather than spawning a herdr per keystroke.
	m.roster = []Session{
		{Name: "default", Running: true, Default: true},
		{Name: MachineSessionName("d2a66"), Label: "192.168.6.153", Machine: "d2a66", Running: true},
	}
	c, bare := m.route(ctx, "192.168.6.153/w1:p3")
	if c.Machine != "d2a66" || bare != "w1:p3" {
		t.Fatalf("label route = (machine %q, pane %q); want the machine CLI and bare id", c.Machine, bare)
	}
	// An unknown host names nothing: it must not be guessed into some machine's
	// CLI, which would send into a terminal nobody addressed.
	unknown, _ := m.route(ctx, "10.0.0.9/w1:p3")
	if unknown.Machine != "" {
		t.Fatalf("unknown host routed to machine %q", unknown.Machine)
	}
	// The roster name routes without consulting the cache at all.
	m2 := NewMultiBackend("no-such-herdr-binary-for-test", "default")
	direct, _ := m2.route(ctx, MachineSessionName("d2a66")+"/w1:p3")
	if direct.Machine != "d2a66" {
		t.Fatal("the roster name stopped routing to its machine")
	}
}

// A remote read that failed must be reported as suppressed rather than retried on
// the next tick: one asleep host must not spend a tick per SSH attempt, and must not
// re-prompt for a passphrase.
func TestFailedMachineReadIsSuppressedNotRetried(t *testing.T) {
	c := NewMachineCLI("no-such-herdr-binary-for-test", "d2a66")
	c.failUntil = time.Now().Add(time.Minute)

	_, err := c.Snapshot(context.Background())
	if !IsUnavailable(err) {
		t.Fatalf("suppressed machine read = %v; want the unavailable sentinel", err)
	}
	if !strings.Contains(err.Error(), "重试等待") {
		t.Fatalf("error = %q; want the backoff reason, proving no read was attempted", err)
	}
}

// A stored target that addressed a remote by label must resolve to that machine's
// pane, and never to the local session's identically counted one.
func TestResolveOfRemoteLabelAndId(t *testing.T) {
	machine := MachineSessionName("d2a66")
	snap := &Snapshot{
		Primary: "default",
		Panes: []Pane{
			{Session: "default", ID: "w1:p1", WorkspaceID: "w1"},
			{Session: machine, ID: "w1:p1", WorkspaceID: "w1"},
		},
		Sessions: []Session{
			{Name: "default", Running: true, Default: true},
			{Name: machine, Label: "192.168.6.153", Machine: "d2a66", Running: true},
		},
	}
	// Both spellings of the same host — the label a human would copy, the roster
	// name the tree keys on — must land on the same remote pane.
	for _, name := range []string{"192.168.6.153", machine} {
		pane, ok := snap.Resolve(model.Target{Session: name, Pane: "w1:p1"})
		if !ok || pane.Session != machine {
			t.Fatalf("target session %q resolved to %+v (ok=%v); want the remote pane", name, pane, ok)
		}
	}
	// The inline form works too, since that is what the tree's keys look like.
	if pane, ok := snap.Resolve(model.Target{Pane: "192.168.6.153/w1:p1"}); !ok || pane.Session != machine {
		t.Fatalf("inline label target resolved to %+v (ok=%v)", pane, ok)
	}
	// A bare id is the primary's, never the remote's.
	if pane, ok := snap.Resolve(model.Target{Pane: "w1:p1"}); !ok || pane.Session != "default" {
		t.Fatalf("bare id resolved to %+v (ok=%v); want the primary session", pane, ok)
	}
	// An unknown host names nothing.
	if _, ok := snap.Resolve(model.Target{Session: "10.0.0.9", Pane: "w1:p1"}); ok {
		t.Fatal("an unknown session resolved to a pane")
	}
}

// The path shown for a remote pane must lead with the host label, not the routing
// id: the detail panel and the tree preview are what the user checks before sending.
func TestPanePathOfRemoteUsesMachineLabel(t *testing.T) {
	machine := MachineSessionName("d2a66")
	built := BuildSession(machine,
		[]Workspace{{ID: "w1", Label: "gei-app"}},
		[]Tab{{ID: "w1:t1", WorkspaceID: "w1", Label: "打包"}},
		[]Pane{{ID: "w1:p3", WorkspaceID: "w1", TabID: "w1:t1"}},
		nil)
	snap := &Snapshot{
		Primary:    "default",
		Workspaces: built.Workspaces,
		Tabs:       built.Tabs,
		Panes:      built.Panes,
		Sessions:   []Session{{Name: machine, Label: "192.168.6.153", Machine: "d2a66", Running: true}},
	}
	if got := snap.PanePath(model.Target{Session: machine, Pane: "w1:p3"}, true); got != "192.168.6.153 / gei-app / 打包 / w1:p3" {
		t.Fatalf("path = %q", got)
	}
	// The narrow form drops the host but keeps the levels that differ per pane.
	if narrow := snap.PanePath(model.Target{Session: machine, Pane: "w1:p3"}, false); narrow != "gei-app / 打包 / w1:p3" {
		t.Fatalf("narrow path = %q", narrow)
	}
	// A target stored by label reads the same, so a message aimed at a remote shows
	// its host whether it was picked in the tree or addressed by hand.
	if byLabel := snap.PanePath(model.Target{Session: "192.168.6.153", Pane: "w1:p3"}, true); byLabel != "192.168.6.153 / gei-app / 打包 / w1:p3" {
		t.Fatalf("label path = %q", byLabel)
	}
}
