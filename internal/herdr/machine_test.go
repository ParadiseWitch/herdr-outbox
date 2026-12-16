package herdr

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"herdr-outbox/internal/model"
)

// Captured from `herdr machine list --json` on a host with one saved machine. The
// payload is a bare array: reading it as an envelope is what would make every
// remote machine vanish from the tree without an error.
const machineListJSON = `[
	{"id":"d2a6662985004eb698fb88aa7490eeba","label":"192.168.6.153","target":"192.168.6.153","session":"default","enabled":true,"selected":false},
	{"id":"aaaa1111bbbb2222cccc3333dddd4444","label":"build-box","target":"build@10.0.0.9","session":"default","enabled":false,"selected":false},
	{"id":"","label":"broken","target":"x","session":"default","enabled":true,"selected":false}
]`

func TestMachineListSurvivesUnwrap(t *testing.T) {
	raw, err := unwrapResponse([]byte(machineListJSON), []string{"machine", "list"})
	if err != nil {
		t.Fatalf("bare array rejected: %v", err)
	}
	sessions := parseMachines(raw)
	if len(sessions) != 1 {
		t.Fatalf("roster = %+v; want the one enabled machine", sessions)
	}
	s := sessions[0]
	if s.Name != MachineSessionName("d2a6662985004eb698fb88aa7490eeba") {
		t.Fatalf("name = %q; want it keyed by profile id", s.Name)
	}
	if s.Label != "192.168.6.153" || s.Display() != "192.168.6.153" {
		t.Fatalf("label = %q display = %q", s.Label, s.Display())
	}
	if !s.Remote() || !s.Running {
		t.Fatalf("machine row = %+v; want remote and running", s)
	}
}

func TestParseMachinesFallsBackToTarget(t *testing.T) {
	sessions := parseMachines([]byte(`[{"id":"m1","label":"","target":"user@host","enabled":true}]`))
	if len(sessions) != 1 || sessions[0].Display() != "user@host" {
		t.Fatalf("unlabelled machine = %+v; want the ssh target as its display", sessions)
	}
	unnamed := parseMachines([]byte(`[{"id":"m1","label":"","target":"","enabled":true}]`))
	if len(unnamed) != 1 || unnamed[0].Display() != MachineSessionName("m1") {
		t.Fatalf("unnamed machine = %+v; want the roster name to stay readable", unnamed)
	}
	// A machine store this build cannot read is "no remotes", never a failed roster:
	// local sessions must still show.
	if got := parseMachines([]byte(`not json`)); got != nil {
		t.Fatalf("unparseable machine list = %+v; want none", got)
	}
}

// herdr caps how many machines one snapshot will read, so an unusual number of
// saved hosts cannot turn a tick into a process storm.
func TestParseMachinesCapsTheRoster(t *testing.T) {
	var rows []string
	for i := range machineListLimit + 3 {
		rows = append(rows, `{"id":"m`+strconv.Itoa(i)+`","label":"host`+strconv.Itoa(i)+`","enabled":true}`)
	}
	sessions := parseMachines([]byte("[" + strings.Join(rows, ",") + "]"))
	if len(sessions) != machineListLimit {
		t.Fatalf("machines = %d; want the %d cap", len(sessions), machineListLimit)
	}
}

// A machine's CLI must carry --machine and nothing else: herdr refuses --machine
// combined with --session, and an inherited pane id would be read as the caller's
// own terminal.
func TestMachineCLIRoutesWithMachineFlag(t *testing.T) {
	c := NewMachineCLI("herdr", "d2a66")
	if got := strings.Join(c.baseArgs(), " "); got != "--machine d2a66" {
		t.Fatalf("baseArgs = %q", got)
	}
	if c.RosterName() != MachineSessionName("d2a66") {
		t.Fatalf("roster name = %q", c.RosterName())
	}
	if c.Name() != "herdr-machine" {
		t.Fatalf("name = %q", c.Name())
	}
	// A CLI built for a local session still passes --session only.
	local := &CLI{Bin: "herdr", Session: "app"}
	if got := strings.Join(local.baseArgs(), " "); got != "--session app" {
		t.Fatalf("local baseArgs = %q", got)
	}
	// Ambient (no session, no machine) passes nothing, so herdr uses the socket the
	// caller inherited.
	if got := (&CLI{Bin: "herdr"}).baseArgs(); got != nil {
		t.Fatalf("ambient baseArgs = %v; want none", got)
	}
}

// slowRead is a topology read that takes a measurable time and counts how many
// times it was started. started closes when the read begins and done when it
// finishes — success or failure — so a test waits on the goroutine instead of
// sleeping and guessing at its progress.
type slowRead struct {
	delay   time.Duration
	n       atomic.Int32
	started chan struct{}
	done    chan struct{}
	err     error
}

func (s *slowRead) fn(ctx context.Context) (*Snapshot, error) {
	s.n.Add(1)
	if s.started != nil {
		close(s.started)
	}
	if s.delay > 0 {
		select {
		case <-time.After(s.delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.done != nil {
		defer close(s.done)
	}
	if s.err != nil {
		return nil, s.err
	}
	return &Snapshot{Source: "slow"}, nil
}

// A merge must not wait for a machine that takes seconds: the tree and the
// current-pane scope are painted from the local sessions, and a slow host may
// only ever cost its own row. And while its read is in flight, no tick may start
// a second one — four ticks would otherwise open four SSH sessions to one host.
func TestSlowMachineDoesNotGateMerge(t *testing.T) {
	read := &slowRead{
		delay:   200 * time.Millisecond,
		started: make(chan struct{}),
		done:    make(chan struct{}),
	}
	c := NewMachineCLI("herdr", "d2a66")
	c.read = read.fn

	start := time.Now()
	if _, err := c.SnapshotSoon(context.Background(), 0); !IsUnavailable(err) {
		t.Fatalf("cold non-blocking read = %v; want unavailable", err)
	}
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("cold non-blocking read waited %v; want it to return at once", elapsed)
	}
	<-read.started
	// Three more ticks while the first read is still running: still one read.
	for range 3 {
		if _, err := c.SnapshotSoon(context.Background(), 0); !IsUnavailable(err) {
			t.Fatalf("in-flight read = %v; want still-unavailable", err)
		}
	}
	if got := read.n.Load(); got != 1 {
		t.Fatalf("reads started = %d; want the one already in flight", got)
	}
	<-read.done
	// The abandoned read filled the cache, so the next tick has the topology.
	snap, err := c.SnapshotSoon(context.Background(), 0)
	if err != nil || snap == nil || snap.Source != "slow" {
		t.Fatalf("after the read landed: %+v, %v", snap, err)
	}
	if got := read.n.Load(); got != 1 {
		t.Fatalf("reads started after landing = %d; want still one", got)
	}
}

// A one-shot command waits for the host instead, so its output has no hole.
func TestBlockingReadWaitsForMachine(t *testing.T) {
	read := &slowRead{delay: 60 * time.Millisecond}
	c := NewMachineCLI("herdr", "d2a66")
	c.read = read.fn
	snap, err := c.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("blocking read: %v", err)
	}
	if snap.Source != "slow" || read.n.Load() != 1 {
		t.Fatalf("blocking read = %q after %d reads", snap.Source, read.n.Load())
	}
}

// Refresh-ahead: a cache still inside its TTL is served while a newer read starts
// underneath it. Without that, the topology would lapse every TTL and the
// machine's panes would blink out of the tree for as long as a read takes.
func TestCacheRefreshesBeforeItExpires(t *testing.T) {
	// The refresh read is slow on purpose: had it finished first, its own result
	// would be what the assertions below see instead of the served cache.
	read := &slowRead{delay: 200 * time.Millisecond, started: make(chan struct{})}
	c := NewMachineCLI("herdr", "d2a66")
	c.CacheTTL = time.Hour
	c.read = read.fn
	c.cached = &Snapshot{Source: "old"}
	c.cachedAt = time.Now().Add(-40 * time.Minute) // past half of the TTL

	snap, err := c.SnapshotSoon(context.Background(), 0)
	if err != nil || snap.Source != "old" {
		t.Fatalf("stale-but-inside-TTL cache = %+v, %v; want it served", snap, err)
	}
	<-read.started
	if read.n.Load() != 1 {
		t.Fatalf("refresh reads started = %d; want one", read.n.Load())
	}
	// Well inside the TTL: served, and no point re-reading yet.
	idle := &slowRead{}
	c2 := NewMachineCLI("herdr", "d2a66")
	c2.CacheTTL = time.Hour
	c2.read = idle.fn
	c2.cached = &Snapshot{Source: "fresh"}
	c2.cachedAt = time.Now()
	if _, err := c2.SnapshotSoon(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if idle.n.Load() != 0 {
		t.Fatalf("fresh cache started %d reads; want none", idle.n.Load())
	}
}

// A machine that failed to answer is left alone for a while rather than probed —
// and possibly re-prompted for a passphrase — on every tick, and the reason it
// failed is what the next round reports.
func TestFailedMachineCoolsDown(t *testing.T) {
	read := &slowRead{err: errors.New("ssh: connect timeout"), done: make(chan struct{})}
	c := NewMachineCLI("herdr", "d2a66")
	c.read = read.fn
	if _, err := c.SnapshotSoon(context.Background(), 0); !IsUnavailable(err) {
		t.Fatalf("first read = %v; want unavailable", err)
	}
	<-read.done // the failed read has now recorded its cooldown

	_, err := c.SnapshotSoon(context.Background(), 0)
	if !IsUnavailable(err) {
		t.Fatalf("cooled-down read = %v; want unavailable", err)
	}
	// The reason is the host's failure, not the cache machinery: this string is
	// what the tree row and `doctor` show for a machine that is not answering.
	if !strings.Contains(err.Error(), "connect timeout") {
		t.Fatalf("cooldown error = %v; want it to carry the last failure", err)
	}
	if got := read.n.Load(); got != 1 {
		t.Fatalf("reads started = %d; want the one that failed", got)
	}
}

// A local socket has no cache and no backoff: it is read every time, blocking, so
// a slow machine can never be the reason a local session looks stale.
func TestLocalSessionReadsEveryTime(t *testing.T) {
	read := &slowRead{}
	c := &CLI{Bin: "herdr", Session: "app", read: read.fn}
	if _, err := c.SnapshotSoon(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SnapshotSoon(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if read.n.Load() != 2 {
		t.Fatalf("local reads = %d; want one per call", read.n.Load())
	}
}

// The machine roster is merged into the session list under `ssh:` names, so a
// remote host is one namespace among many rather than a special case. A remote
// pane can be addressed by its machine label, which has to canonicalise to the
// same roster name the tree keys on — otherwise a filter would hide the message.
func TestResolveSessionNameAcceptsMachineLabel(t *testing.T) {
	snap := &Snapshot{
		Primary: "default",
		Sessions: []Session{
			{Name: "default", Running: true},
			{Name: MachineSessionName("d2a66"), Label: "192.168.6.153", Machine: "d2a66", Running: true},
		},
	}
	if got := snap.ResolveSessionName("192.168.6.153"); got != MachineSessionName("d2a66") {
		t.Fatalf("label resolved to %q", got)
	}
	if got := snap.ResolveSessionName("default"); got != "default" {
		t.Fatalf("local name rewritten: %q", got)
	}
	// An unknown string must not resolve into some other server's namespace.
	if got := snap.ResolveSessionName("nope"); got != "nope" {
		t.Fatalf("unknown name rewritten: %q", got)
	}
	if got := snap.SessionLabel("default"); got != "default" {
		t.Fatalf("local display = %q", got)
	}
	if got := snap.SessionLabel(MachineSessionName("d2a66")); got != "192.168.6.153" {
		t.Fatalf("machine display = %q; want the label, not the id", got)
	}
}

// The scope filter keys messages by qualified pane. A target aimed at a remote by
// label must produce the same key the tree builds from its panes, or the picked
// filter would show nothing.
func TestQualifiedPaneOfRemoteTargets(t *testing.T) {
	snap := &Snapshot{
		Primary: "default",
		Sessions: []Session{
			{Name: "default", Running: true},
			{Name: MachineSessionName("d2a66"), Label: "192.168.6.153", Machine: "d2a66", Running: true},
		},
	}
	want := MachineSessionName("d2a66") + "/w1:p3"
	byField := snap.QualifiedPane(model.Target{Session: "192.168.6.153", Pane: "w1:p3"})
	byInline := snap.QualifiedPane(model.Target{Pane: "192.168.6.153/w1:p3"})
	if byField != want {
		t.Fatalf("label-qualified key = %q; want %q", byField, want)
	}
	if byInline != want {
		t.Fatalf("inline-qualified key = %q; want %q — a session must not be prefixed twice", byInline, want)
	}
}

// A machine is never the primary session: a bare `w1:p1` in a stored target came
// from this host, and sending it over SSH would put it in a terminal nobody named.
func TestMachinesNeverBecomePrimary(t *testing.T) {
	sessions := []Session{
		{Name: MachineSessionName("d2a66"), Label: "192.168.6.153", Machine: "d2a66", Running: true},
		{Name: "default", Running: true, Default: true},
	}
	if got := resolvePrimary("", sessions); got != "default" {
		t.Fatalf("primary = %q; want the local default session", got)
	}
	// Only machines: nothing local, so no unqualified id has a home.
	onlyRemote := []Session{{Name: MachineSessionName("m"), Label: "h", Machine: "m", Running: true}}
	if got := resolvePrimary("", onlyRemote); got != "" {
		t.Fatalf("primary = %q; want none without a local session", got)
	}
}
