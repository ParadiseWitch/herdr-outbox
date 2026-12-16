package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// MultiBackend reads every running herdr session and routes a send to the session
// that owns the pane. It satisfies Backend, so the scheduler, the store and the
// HTTP layer keep their single-snapshot shape: one Snapshot carries the merged
// topology of all sessions, and every id inside it is stamped with its session
// because a workspace id like `w1` is a per-session counter that two sessions can
// hand out independently.
type MultiBackend struct {
	Bin         string
	ReadTimeout time.Duration
	SendTimeout time.Duration
	// Primary is the session unqualified ids belong to. Filled in on the first
	// snapshot when left empty, from the ambient socket or the default session.
	Primary string
	// MachineWait is how long a merge waits for a machine whose read it started.
	// Zero — the server's setting — means a host that takes seconds to answer is
	// simply not in this round: the local sessions, and the scope that follows the
	// focused pane, must not wait on an SSH round trip.
	MachineWait time.Duration

	mu      sync.Mutex
	cli     map[string]*CLI
	rosterT time.Time
	roster  []Session
}

// MachineWaiter lets a one-shot command ask for the blocking behaviour the server
// cannot afford: `panes` and `doctor` print one snapshot and exit, so for them a
// machine that answers in four seconds is worth four seconds of waiting, while
// machines nobody reads would be a hole in the output.
type MachineWaiter interface {
	WaitForMachines(d time.Duration)
}

var _ MachineWaiter = (*MultiBackend)(nil)

func (m *MultiBackend) WaitForMachines(d time.Duration) {
	m.mu.Lock()
	m.MachineWait = d
	m.mu.Unlock()
}

// sessionListLimit bounds how many running sessions one snapshot reads, so an
// unusual number of them cannot turn a tick into a process storm.
const sessionListLimit = 16

// machineListLimit bounds how many saved SSH machines one snapshot reads. Each is
// at least one SSH round trip on first sight, so this is deliberately smaller than
// the local limit.
const machineListLimit = 8

// snapshotConcurrency caps simultaneous subprocesses per snapshot. It is sized to
// the number of endpoints a normal merge actually reads (a handful of local
// sessions plus the saved machines), because the wave width decides whether a
// second-long SSH read overlaps the local reads or queues behind them. The roster
// caps (sessionListLimit, machineListLimit) bound the process storm this guards.
const snapshotConcurrency = 8

func NewMultiBackend(bin, primary string) *MultiBackend {
	return &MultiBackend{
		Bin:         bin,
		ReadTimeout: 15 * time.Second,
		SendTimeout: 60 * time.Second,
		Primary:     strings.TrimSpace(primary),
		cli:         map[string]*CLI{},
	}
}

func (m *MultiBackend) Name() string { return "herdr-multi" }

// forSession returns the CLI answering one roster name, creating it on demand. A
// local session's CLI passes --session explicitly, which herdr ranks above an
// inherited HERDR_SOCKET_PATH, so the socket of the popup that launched the outbox
// cannot hijack routing. An `ssh:` name routes to a machine CLI instead, which
// passes --machine and never --session: herdr refuses the two together.
func (m *MultiBackend) forSession(session string) *CLI {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.cli[session]; ok {
		return c
	}
	var c *CLI
	if machine, ok := MachineFromSessionName(session); ok {
		c = NewMachineCLI(m.Bin, machine)
	} else {
		c = &CLI{Bin: m.Bin, Session: session, ReadTimeout: m.ReadTimeout, SendTimeout: m.SendTimeout}
	}
	m.cli[session] = c
	return c
}

// Probe reports whether at least one session answers.
func (m *MultiBackend) Probe(ctx context.Context) error {
	_, err := m.Snapshot(ctx)
	return err
}

// listSessions reads the roster: every local session herdr names, plus every
// enabled SSH machine. Machines are appended because `session list` cannot report
// them — it refuses `--machine` outright — so the local roster alone would leave a
// remote host with no row in the tree, no routing, and no way to be aimed at.
// The whole roster is cached because the topology is re-read every tick while
// sessions and machines change far less often.
//
// The two lists are separate herdr processes and neither knows about the other, so
// they are read concurrently: one roster refresh then costs the slower of the two
// instead of their sum. This is the cold path for routing as well, so the saving
// lands on the first pane preview after a start, not only on the 30s refresh.
func (m *MultiBackend) listSessions(ctx context.Context) ([]Session, error) {
	m.mu.Lock()
	if m.roster != nil && time.Since(m.rosterT) < 30*time.Second {
		out := m.roster
		m.mu.Unlock()
		return out, nil
	}
	m.mu.Unlock()

	type localRead struct {
		sessions []Session
		err      error
	}
	var (
		wg       sync.WaitGroup
		local    localRead
		machines []Session
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		local.sessions, local.err = m.fetchLocalSessions(ctx)
	}()
	go func() {
		defer wg.Done()
		machines = m.fetchMachines(ctx)
	}()
	wg.Wait()
	if local.err != nil {
		return nil, local.err
	}

	out := append(local.sessions, machines...)
	m.mu.Lock()
	m.roster = out
	m.rosterT = time.Now()
	m.mu.Unlock()
	return out, nil
}

// fetchLocalSessions reads `session list --json`. It is global: no --session, so
// herdr uses the ambient socket to find the sessions directory.
func (m *MultiBackend) fetchLocalSessions(ctx context.Context) ([]Session, error) {
	raw, err := m.forSession("").call(ctx, m.ReadTimeout, "session", "list", "--json")
	if err != nil {
		return nil, err
	}
	var payload struct {
		Sessions []Session `json:"sessions"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, err
	}
	return payload.Sessions, nil
}

// fetchMachines reads the saved SSH machines as roster rows. A failure here is not
// a roster failure: a herdr without `machine list`, or one whose machine store is
// unreadable, must still show every local session.
//
// A machine is listed as running and left to its own read to prove it. Marking it
// stopped instead would hold every message aimed there with "start the session",
// which is the wrong instruction for a host that is simply asleep.
func (m *MultiBackend) fetchMachines(ctx context.Context) []Session {
	raw, err := m.forSession("").call(ctx, m.ReadTimeout, "machine", "list", "--json")
	if err != nil {
		return nil
	}
	return parseMachines(raw)
}

// parseMachines turns `machine list --json` into roster rows. The answer is a bare
// array, not an envelope: unwrapResponse already passes a non-envelope body
// through untouched, which is what makes both this and `session list` readable.
// A row is keyed by the stable profile id and shown by the label; a disabled
// machine is left out entirely, since `--machine` refuses it.
func parseMachines(raw []byte) []Session {
	var machines []struct {
		ID      string `json:"id"`
		Label   string `json:"label"`
		Target  string `json:"target"`
		Enabled bool   `json:"enabled"`
	}
	if err := json.Unmarshal(raw, &machines); err != nil {
		return nil
	}
	out := make([]Session, 0, machineListLimit)
	for _, machine := range machines {
		if !machine.Enabled || machine.ID == "" {
			continue
		}
		if len(out) >= machineListLimit {
			break
		}
		label := strings.TrimSpace(machine.Label)
		if label == "" {
			label = strings.TrimSpace(machine.Target)
		}
		out = append(out, Session{
			Name:    MachineSessionName(machine.ID),
			Label:   label,
			Machine: machine.ID,
			Running: true,
		})
	}
	return out
}

// InvalidateRoster forgets the cached roster and the CLIs built from it, so a
// removed or renamed machine cannot keep answering through the CLI cached under
// its old name.
func (m *MultiBackend) InvalidateRoster() {
	m.mu.Lock()
	m.roster = nil
	m.cli = map[string]*CLI{}
	m.mu.Unlock()
}

// resolvePrimary names the session that unqualified ids belong to. Panes are
// stamped with it, so it has to be a real name: Target.Session is empty for every
// message written before multi-session support, and the resolver maps that empty
// value onto Primary. An empty Primary would match nothing.
//
// Without --session, herdr answers the ambient socket, so the session whose
// socket_path equals $HERDR_SOCKET_PATH is the primary; failing that, the session
// herdr marks default. A saved machine never qualifies: an unqualified id comes
// from this host's own history or CLI, and a remote host that happens to count out
// the same `w1:p1` must not receive it over SSH.
func resolvePrimary(explicit string, sessions []Session) string {
	if explicit != "" {
		return explicit
	}
	var local []Session
	for _, s := range sessions {
		if !s.Remote() {
			local = append(local, s)
		}
	}
	ambient := strings.TrimSpace(os.Getenv("HERDR_SOCKET_PATH"))
	if ambient != "" {
		want := filepath.Clean(ambient)
		for _, s := range local {
			if s.Socket != "" && filepath.Clean(s.Socket) == want {
				return s.Name
			}
		}
	}
	for _, s := range local {
		if s.Default {
			return s.Name
		}
	}
	if len(local) > 0 {
		return local[0].Name
	}
	return ""
}

// Snapshot merges every running session into one view. A session that cannot be
// read is reported in its Session.Err while the rest still answer: one dead
// session must not blind the whole outbox, and must not make an armed message
// aimed at it look failed. If nothing answers at all, herdr is unreachable.
func (m *MultiBackend) Snapshot(ctx context.Context) (*Snapshot, error) {
	sessions, err := m.listSessions(ctx)
	if err != nil {
		// No roster: fall back to the ambient session alone, so a herdr without
		// `session list --json` behaves exactly as it does today.
		return m.forSession(m.Primary).Snapshot(ctx)
	}

	primary := resolvePrimary(m.Primary, sessions)
	m.mu.Lock()
	m.Primary = primary
	m.mu.Unlock()

	// The local cap counts local sessions only: parseMachines already caps the
	// roster's machine rows, so a machine can never be pushed out of the tree by a
	// crowd of local sessions, and one snapshot never starts more than
	// machineListLimit SSH reads.
	targets := make([]Session, 0, len(sessions))
	sidebar := make([]Session, 0, len(sessions))
	var locals int
	for _, s := range sessions {
		switch {
		case !s.Running:
			sidebar = append(sidebar, s)
		case !s.Remote() && locals >= sessionListLimit:
			s.Err = fmt.Sprintf("未读取：running session 超过 %d 个上限", sessionListLimit)
			sidebar = append(sidebar, s)
		default:
			if !s.Remote() {
				locals++
			}
			targets = append(targets, s)
		}
	}

	type result struct {
		snap *Snapshot
		err  error
	}
	results := make([]result, len(targets))
	sem := make(chan struct{}, snapshotConcurrency)
	var wg sync.WaitGroup
	// One wait budget for the whole round, read once so a concurrent WaitForMachines
	// cannot make two targets of the same merge disagree. A local session's CLI has no
	// cache and ignores it: only a remote read can be this patient.
	m.mu.Lock()
	wait := m.MachineWait
	m.mu.Unlock()
	for i, s := range targets {
		wg.Add(1)
		go func(i int, name string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			snap, serr := m.forSession(name).SnapshotSoon(ctx, wait)
			if serr != nil {
				results[i] = result{err: serr}
				return
			}
			results[i] = result{snap: snap}
		}(i, s.Name)
	}
	wg.Wait()

	merged := &Snapshot{
		Primary:   primary,
		Source:    m.Bin,
		FetchedAt: time.Now(),
	}
	roster := make([]Session, 0, len(targets)+len(sidebar))
	anyOk := false
	for i, s := range targets {
		r := results[i]
		if r.err != nil {
			// Still an Err, so an armed message aimed here holds instead of being
			// judged failed, and the row stays unselectable: no read means no
			// verified pane. Pending only says which of the two it is, so the tree
			// can call a slow host 读取中 rather than 读取失败.
			s.Err = r.err.Error()
			s.Pending = StillReading(r.err)
			roster = append(roster, s)
			continue
		}
		anyOk = true
		// Focus and the seq-read failure are per session and came from the same
		// read, so they are carried over rather than recomputed across sessions.
		if len(r.snap.Sessions) == 1 {
			s.FocusedPane = r.snap.Sessions[0].FocusedPane
		}
		if e := r.snap.SeqError(s.Name); e != "" {
			if merged.SeqUnavailable == nil {
				merged.SeqUnavailable = map[string]string{}
			}
			merged.SeqUnavailable[s.Name] = e
		}
		// The pane carries its session's display name so a remote reads by host in
		// a path and in the target stored from it; a local session labels itself by
		// name, so nothing is stamped and nothing changes.
		panes := r.snap.Panes
		if s.Label != "" && s.Label != s.Name {
			panes = make([]Pane, len(r.snap.Panes))
			copy(panes, r.snap.Panes)
			for i := range panes {
				panes[i].SessionLabel = s.Label
			}
		}
		merged.Workspaces = append(merged.Workspaces, r.snap.Workspaces...)
		merged.Tabs = append(merged.Tabs, r.snap.Tabs...)
		merged.Panes = append(merged.Panes, panes...)
		roster = append(roster, s)
	}
	roster = append(roster, sidebar...)
	merged.Sessions = roster
	if !anyOk {
		return nil, fmt.Errorf("%w: 所有 running session 都读不到", ErrUnavailable)
	}
	return merged, nil
}

// route splits a possibly-qualified pane id into the CLI owning it and the bare
// id that CLI expects. An unqualified id belongs to the primary session: matching
// it against another session's identically counted pane would deliver the message
// into the wrong terminal.
//
// A session spelled as a machine's label resolves to that machine's roster name, the
// same way Snapshot.Resolve reads it. Without this, `192.168.6.153/w1:p3` would be
// passed to herdr as `--session 192.168.6.153`, asking for a local session that does
// not exist instead of reading the remote pane.
func (m *MultiBackend) route(ctx context.Context, paneID string) (*CLI, string) {
	session, bare := SplitQualified(paneID)
	if session == "" {
		m.mu.Lock()
		session = m.Primary
		m.mu.Unlock()
	}
	return m.forSession(m.resolveRosterName(ctx, session)), bare
}

// resolveRosterName is the roster's own spelling of a session name: unchanged when
// it already is one, replaced by the machine's name when it is that machine's label.
// An unknown string comes back as-is, so it still matches nothing rather than
// silently landing on some other server.
//
// The cache answers the common case. A process that has not taken a snapshot yet has
// no cache, so one roster read is allowed to resolve the name: that is the
// difference between pasting a host and having it work, and pasting a host and
// watching herdr go looking for a local session called `192.168.6.153`.
func (m *MultiBackend) resolveRosterName(ctx context.Context, session string) string {
	if session == "" || strings.HasPrefix(session, machineSessionPrefix) {
		return session
	}
	m.mu.Lock()
	roster := m.roster
	m.mu.Unlock()
	if name, ok := machineByLabel(roster, session); ok {
		return name
	}
	fresh, err := m.listSessions(ctx)
	if err != nil {
		return session
	}
	if name, ok := machineByLabel(fresh, session); ok {
		return name
	}
	return session
}

// machineByLabel finds the roster name of the machine whose *addressable* label is
// `label`. Routing and the picker's copy-out use the same rule, so an id copied from
// the tree always resolves back to the machine it came from.
func machineByLabel(roster []Session, label string) (string, bool) {
	name := ResolveRosterSession(roster, label)
	if name == label {
		return "", false
	}
	return name, true
}

func (m *MultiBackend) Send(ctx context.Context, paneID, text string) (SendResult, error) {
	cli, bare := m.route(ctx, paneID)
	return cli.Send(ctx, bare, text)
}

func (m *MultiBackend) Focus(ctx context.Context, paneID string) error {
	cli, bare := m.route(ctx, paneID)
	return cli.Focus(ctx, bare)
}

func (m *MultiBackend) ReadPane(ctx context.Context, paneID string, lines int) (string, error) {
	cli, bare := m.route(ctx, paneID)
	return cli.ReadPane(ctx, bare, lines)
}

var _ Backend = (*MultiBackend)(nil)
