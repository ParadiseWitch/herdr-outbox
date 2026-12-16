package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CLI talks to the running herdr server through the `herdr` socket CLI.
// Every command returns JSON, so no terminal scraping is involved.
type CLI struct {
	Bin string
	// Session is the local herdr session this CLI talks to; "" uses whatever
	// socket the caller inherited.
	Session string
	// Machine is a saved herdr machine's profile id. Set makes this CLI talk to an
	// SSH remote through `herdr --machine`, which herdr pairs with exactly one
	// launch option: --session must stay empty and the caller's pane identity must
	// not leak into the child env.
	Machine     string
	ReadTimeout time.Duration
	SendTimeout time.Duration
	// CacheTTL bounds how long a remote read stays valid. A remote topology read is
	// an SSH round trip, so the 1s tick must not open one per machine per tick;
	// 0 means read every time, which is right for a local socket.
	CacheTTL time.Duration

	mu       sync.Mutex
	cached   *Snapshot
	cachedAt time.Time
	// failUntil suppresses retries after a read failed, so an unreachable host is
	// not re-probed — and not re-prompted for — every tick.
	failUntil time.Time
	// lastErr is why the most recent read failed; it is what the next tick reports
	// while the failure is still cooling down.
	lastErr error
	// reading marks a read in flight. A merge that stopped waiting for a slow host
	// must not start a second SSH read on the next tick, or a 4s host would spawn
	// four of them.
	reading bool
	// inflight closes when the read in flight finishes, so a second caller can wait
	// for the read already running instead of starting another.
	inflight chan struct{}
	// read performs the topology read. Tests replace it to control latency and to
	// count how many reads a sequence of merges actually starts.
	read func(ctx context.Context) (*Snapshot, error)
}

// DefaultBin resolves the herdr executable, honouring HERDR_BIN.
func DefaultBin() (string, error) {
	if custom := strings.TrimSpace(os.Getenv("HERDR_BIN")); custom != "" {
		return custom, nil
	}
	path, err := exec.LookPath("herdr")
	if err != nil {
		return "", fmt.Errorf("%w: herdr not found in PATH (set HERDR_BIN)", ErrUnavailable)
	}
	return path, nil
}

func NewCLI() (*CLI, error) {
	bin, err := DefaultBin()
	if err != nil {
		return nil, err
	}
	return &CLI{Bin: bin, ReadTimeout: 15 * time.Second, SendTimeout: 60 * time.Second}, nil
}

// NewMachineCLI returns the CLI for one saved machine. Reads of a remote are
// cached for machineCacheTTL; sends always go through.
func NewMachineCLI(bin, machine string) *CLI {
	return &CLI{
		Bin:         bin,
		Machine:     machine,
		ReadTimeout: 10 * time.Second,
		SendTimeout: 90 * time.Second,
		CacheTTL:    machineCacheTTL,
	}
}

// machineCacheTTL is how long a remote topology read is reused, and
// machineRetryWait is how long a failed remote is left alone. Both are far longer
// than the local tick: a remote row that refreshes twice a second would spend its
// life in SSH, and a host behind an auth prompt would be asked again every tick.
const (
	machineCacheTTL  = 15 * time.Second
	machineRetryWait = 60 * time.Second
)

func (c *CLI) Name() string {
	if c.Machine != "" {
		return "herdr-machine"
	}
	return "herdr-cli"
}

func (c *CLI) baseArgs() []string {
	if m := strings.TrimSpace(c.Machine); m != "" {
		return []string{"--machine", m}
	}
	if strings.TrimSpace(c.Session) == "" {
		return nil
	}
	return []string{"--session", c.Session}
}

// call runs herdr and decodes the success envelope into out. out may be nil.
// Herdr reports server errors as JSON on stderr with a non-zero exit status.
func (c *CLI) call(ctx context.Context, timeout time.Duration, args ...string) (json.RawMessage, error) {
	if timeout <= 0 {
		timeout = c.ReadTimeout
	}
	if c.Bin == "" {
		return nil, fmt.Errorf("%w: no herdr binary configured", ErrUnavailable)
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmdArgs := append(c.baseArgs(), args...)
	cmd := exec.CommandContext(runCtx, c.Bin, cmdArgs...)
	cmd.Env = c.herdrChildEnv()
	setExecProcAttr(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return nil, fmt.Errorf("herdr %s timed out after %s", strings.Join(args, " "), timeout)
	}
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		// The process never started, so herdr was never asked: it is missing or not
		// executable. Callers treat that as "no state available right now" rather
		// than as a failed request, so it has to carry the sentinel.
		return nil, fmt.Errorf("%w: %s: %v", ErrUnavailable, c.Bin, err)
	}
	if err != nil {
		code, msg := parseCLIError(stderr.Bytes(), stdout.Bytes())
		if code == "" && msg == "" {
			msg = strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
		}
		if exitErr.ExitCode() == 2 {
			return nil, &CLIError{Code: "cli_usage", Message: msg}
		}
		if code == "" && msg == "" {
			msg = err.Error()
		}
		return nil, &CLIError{Code: code, Message: msg}
	}
	return unwrapResponse(bytes.TrimSpace(stdout.Bytes()), args)
}

// unwrapResponse strips the `{"id":…,"result":…}` envelope herdr prints. Most
// commands use it; `session list --json` answers a bare object and
// `machine list --json` a bare array, so the envelope is detected by shape rather
// than assumed. Reading the roster as an envelope is what made every session
// collapse into one: the unwrap failed, the caller fell back to the ambient
// session, and nothing said so.
//
// The shape is probed by decoding only the two keys that make an envelope an
// envelope. Decoding the whole payload into a map to look for them would copy
// every field of a multi-kilobyte snapshot once before the caller copies it again
// into its own struct.
func unwrapResponse(body []byte, args []string) (json.RawMessage, error) {
	if len(body) == 0 {
		// `pane run` confirms with its exit status alone and prints no envelope.
		return nil, nil
	}
	var envelope struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		// A bare array is a payload of its own, not a malformed envelope: a
		// roster-shaped list has no object to look inside.
		if trimmed := bytes.TrimSpace(body); len(trimmed) > 0 && trimmed[0] == '[' {
			return body, nil
		}
		return nil, fmt.Errorf("herdr %s: unparseable response: %w", strings.Join(args, " "), err)
	}
	if len(envelope.Result) > 0 {
		return envelope.Result, nil
	}
	if len(envelope.ID) > 0 {
		// An envelope with no result: herdr answered, but there was nothing in it.
		return nil, &CLIError{Code: "empty_result", Message: "herdr returned no result"}
	}
	return body, nil
}

func parseCLIError(blobs ...[]byte) (string, string) {
	for _, b := range blobs {
		b = bytes.TrimSpace(b)
		if len(b) == 0 {
			continue
		}
		var payload struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(b, &payload); err == nil && (payload.Error.Code != "" || payload.Error.Message != "") {
			return payload.Error.Code, payload.Error.Message
		}
	}
	return "", ""
}

// herdrChildEnv drops the inherited pane identity when an explicit session or a
// machine is configured, so `--session` wins over the caller context of whatever
// pane launched the outbox — and a remote never reads the local pane's ids as its
// own, which herdr refuses outright (`--machine` takes no other launch option).
func (c *CLI) herdrChildEnv() []string {
	if strings.TrimSpace(c.Session) == "" && strings.TrimSpace(c.Machine) == "" {
		return os.Environ()
	}
	out := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		switch {
		case strings.HasPrefix(kv, "HERDR_ENV="),
			strings.HasPrefix(kv, "HERDR_PANE_ID="),
			strings.HasPrefix(kv, "HERDR_WORKSPACE_ID="),
			strings.HasPrefix(kv, "HERDR_TAB_ID="):
			continue
		}
		out = append(out, kv)
	}
	return out
}

func (c *CLI) Probe(ctx context.Context) error {
	_, err := c.call(ctx, c.ReadTimeout, "workspace", "list")
	if err != nil && !IsUnavailable(err) {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return err
}

// RosterName is the session name this CLI's entities belong to. A remote is
// namespaced by its machine id, never by its label: `--machine` accepts either,
// but a stored target has to survive a rename without re-aiming at whichever host
// picks the old label up.
func (c *CLI) RosterName() string {
	if m := strings.TrimSpace(c.Machine); m != "" {
		return MachineSessionName(m)
	}
	return c.Session
}

// Snapshot reads this CLI's session, reusing a recent remote read and waiting for
// a fresh one to finish. A one-shot command (`panes`, `doctor`) wants that: its
// whole output is this one read.
func (c *CLI) Snapshot(ctx context.Context) (*Snapshot, error) {
	return c.snapshot(ctx, c.readBudget())
}

// SnapshotSoon reads this CLI's session but stops waiting for a remote read after
// wait, reporting it as unreadable instead. wait == 0 never waits: a host that
// takes seconds to answer then costs the merged snapshot nothing, which is what
// keeps the first paint of the tree — and the scope that follows the focused pane —
// off the critical path of the slowest machine.
//
// A read started here runs on to completion after the caller gives up on it, under
// its own deadline rather than the caller's. That is deliberate: abandoning it
// would make the next tick open a second SSH session to the same host, and four
// ticks would open four.
func (c *CLI) SnapshotSoon(ctx context.Context, wait time.Duration) (*Snapshot, error) {
	return c.snapshot(ctx, wait)
}

func (c *CLI) snapshot(ctx context.Context, wait time.Duration) (*Snapshot, error) {
	if c.CacheTTL <= 0 {
		return c.readSnapshot(ctx)
	}
	done, snap, serve, suppress := c.beginRead()
	if serve {
		return snap, nil
	}
	if suppress {
		return nil, c.cooldownError()
	}
	if wait <= 0 {
		return nil, c.readingError()
	}
	select {
	case <-done:
		return c.settled()
	case <-time.After(wait):
		return nil, c.readingError()
	}
}

// beginRead takes the cache decision and starts a read if one is warranted. It
// reports the channel that closes when the read in flight finishes — whether this
// caller started it or a previous tick did — so only one read is ever running for
// a host.
//
// A cache past half its TTL is still served, but a fresh read is started under
// it. Without that head room the topology would lapse every TTL: the machine's
// panes would blink out of the tree, and messages aimed there would hold for as
// long as the next SSH read takes, on a host that has been answering all along.
// Serving only what is inside the TTL keeps the stated freshness bound exactly as
// it was; the refresh just arrives before the bound runs out.
func (c *CLI) beginRead() (done chan struct{}, snap *Snapshot, serve, suppress bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached != nil {
		age := now.Sub(c.cachedAt)
		if age >= 0 && age < c.CacheTTL {
			if age*2 >= c.CacheTTL {
				c.startReadLocked(now)
			}
			return nil, c.cached, true, false
		}
	}
	if c.reading {
		return c.inflight, nil, false, false
	}
	if !c.failUntil.IsZero() && now.Before(c.failUntil) {
		return nil, nil, false, true
	}
	c.startReadLocked(now)
	return c.inflight, nil, false, false
}

// startReadLocked launches a read unless one is already running or a failure is
// still cooling down. Refresh-ahead calls it while the current answer is still
// good, so a cooldown must not turn a served cache into a failed round.
//
// Callers must hold c.mu.
func (c *CLI) startReadLocked(now time.Time) {
	if c.reading || (!c.failUntil.IsZero() && now.Before(c.failUntil)) {
		return
	}
	c.reading = true
	c.inflight = make(chan struct{})
	go c.fillRead(c.inflight)
}

// fillRead performs the abandoned-able read and records its outcome. It keeps its
// own deadline so a caller timing out cannot cancel the read that the next tick
// will want the result of.
func (c *CLI) fillRead(done chan struct{}) {
	defer close(done)
	ctx, cancel := context.WithTimeout(context.Background(), c.readBudget())
	defer cancel()
	snap, err := c.readSnapshot(ctx)
	c.mu.Lock()
	c.reading = false
	if err != nil {
		// A failed remote is left alone for a while: re-opening an SSH connection
		// every tick would hang the merge on a host that is not answering, and
		// could re-prompt for a passphrase.
		c.lastErr = err
		c.failUntil = time.Now().Add(machineRetryWait)
	} else {
		c.cached = snap
		c.cachedAt = time.Now()
		c.lastErr = nil
		c.failUntil = time.Time{}
	}
	c.mu.Unlock()
}

// settled reports the result of a read that finished: the cached topology if it
// answered, the failure if it did not. A stale cache is not served here — a host
// that just failed to answer has not been verified, and writing into a pane on
// the strength of an older read is the mistake this whole path exists to avoid.
func (c *CLI) settled() (*Snapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastErr != nil {
		return nil, c.lastErr
	}
	if c.cached != nil {
		return c.cached, nil
	}
	return nil, c.readingError()
}

// readSnapshot reads the topology. `api snapshot` answers the whole thing —
// workspaces, tabs, panes, agents and the session's focused pane — in one call,
// replacing four subprocess round-trips. Older herdr builds without it fall back
// to the individual lists.
func (c *CLI) readSnapshot(ctx context.Context) (*Snapshot, error) {
	if c.read != nil {
		return c.read(ctx)
	}
	return c.snapshotSession(ctx, c.RosterName())
}

// readBudget is how long one topology read may take. A remote read pays SSH, so it
// gets its own field rather than sharing the local socket's assumption.
func (c *CLI) readBudget() time.Duration {
	if c.ReadTimeout > 0 {
		return c.ReadTimeout
	}
	return 15 * time.Second
}

// readingError reports a remote read the caller stopped waiting for. It wraps both
// sentinels: callers that only ask "is herdr reachable" keep working, while the
// tree can tell a host still being read from one that refused to answer.
func (c *CLI) readingError() error {
	return fmt.Errorf("%w: %w", ErrUnavailable, ErrReading)
}

func (c *CLI) cooldownError() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastErr != nil {
		return fmt.Errorf("%w: 远程机器仍在重试等待中（上次失败：%v）", ErrUnavailable, c.lastErr)
	}
	return fmt.Errorf("%w: 远程机器仍在重试等待中", ErrUnavailable)
}

func (c *CLI) snapshotSession(ctx context.Context, session string) (*Snapshot, error) {
	// A pointer distinguishes "this herdr answers api snapshot with the shape we
	// expect" from "it answered something else", so a legitimately empty session
	// (all workspaces closed) is not mistaken for an unsupported command.
	if raw, err := c.call(ctx, c.ReadTimeout, "api", "snapshot"); err == nil {
		var env struct {
			Snapshot *struct {
				Workspaces    []Workspace `json:"workspaces"`
				Tabs          []Tab       `json:"tabs"`
				Panes         []Pane      `json:"panes"`
				Agents        []Pane      `json:"agents"`
				FocusedPaneID string      `json:"focused_pane_id"`
			} `json:"snapshot"`
		}
		if uerr := json.Unmarshal(raw, &env); uerr == nil && env.Snapshot != nil {
			s := env.Snapshot
			snap := BuildSession(session, s.Workspaces, s.Tabs, s.Panes, s.Agents)
			// Primary is set before stampSeq, which keys its note by session.
			snap.Primary = session
			c.stampSeq(snap, s.Agents, s.Panes)
			entry := Session{Name: session, Running: true, FocusedPane: s.FocusedPaneID}
			snap.Sessions = []Session{entry}
			snap.Source = c.Bin
			return snap, nil
		}
	}
	return c.snapshotLists(ctx, session)
}

// stampSeq records why a session cannot supply state_change_seq. agents is the
// only read that carries it, and an empty agents list simply means the session
// hosts no agents — not a failure: the per-pane check already tells the user a
// pane has nothing to wait on.
func (c *CLI) stampSeq(snap *Snapshot, agents, panes []Pane) {
	seq := func(ps []Pane) bool {
		for _, p := range ps {
			if p.StateChangeSeq != 0 {
				return true
			}
		}
		return false
	}
	if len(agents) == 0 || seq(agents) || seq(panes) {
		return
	}
	if snap.SeqUnavailable == nil {
		snap.SeqUnavailable = map[string]string{}
	}
	snap.SeqUnavailable[snap.Primary] = "herdr 未返回代理状态序号"
}

// snapshotLists is the pre-`api snapshot` path: four reads, no focus field.
func (c *CLI) snapshotLists(ctx context.Context, session string) (*Snapshot, error) {
	wsRaw, err := c.call(ctx, c.ReadTimeout, "workspace", "list")
	if err != nil {
		return nil, err
	}
	var ws struct {
		Workspaces []Workspace `json:"workspaces"`
	}
	if err := json.Unmarshal(wsRaw, &ws); err != nil {
		return nil, err
	}

	// `tab list` only feeds the tab level of the tree; Build derives tabs from
	// the panes when it is missing, so a failure here is not worth surfacing.
	var tabs []Tab
	if tabRaw, terr := c.call(ctx, c.ReadTimeout, "tab", "list"); terr == nil {
		var ts struct {
			Tabs []Tab `json:"tabs"`
		}
		if uerr := json.Unmarshal(tabRaw, &ts); uerr == nil {
			tabs = ts.Tabs
		}
	}
	paneRaw, err := c.call(ctx, c.ReadTimeout, "pane", "list")
	if err != nil {
		return nil, err
	}
	var ps struct {
		Panes []Pane `json:"panes"`
	}
	if err := json.Unmarshal(paneRaw, &ps); err != nil {
		return nil, err
	}

	// agent list is the only read carrying state_change_seq, which is what proves
	// a completion actually happened. Older herdr versions may not expose it, so a
	// failure here is not fatal — but it has to be visible, or every armed message
	// silently waits for an edge that can never arrive.
	var agents []Pane
	agentRaw, aerr := c.call(ctx, c.ReadTimeout, "agent", "list")
	if aerr != nil {
		aerr = fmt.Errorf("agent list: %w", aerr)
	}
	if aerr == nil {
		var as struct {
			Agents []Pane `json:"agents"`
		}
		if uerr := json.Unmarshal(agentRaw, &as); uerr == nil {
			agents = as.Agents
		} else {
			aerr = fmt.Errorf("agent list: %w", uerr)
		}
	}

	snap := BuildSession(session, ws.Workspaces, tabs, ps.Panes, agents)
	snap.Primary = session
	snap.Sessions = []Session{{Name: session, Running: true}}
	if aerr != nil {
		snap.SeqUnavailable = map[string]string{session: aerr.Error()}
	} else {
		c.stampSeq(snap, agents, ps.Panes)
	}
	snap.Source = c.Bin
	return snap, nil
}

func (c *CLI) Send(ctx context.Context, paneID, text string) (SendResult, error) {
	if strings.TrimSpace(paneID) == "" {
		return SendResult{}, errors.New("no pane to send to")
	}
	if strings.TrimSpace(text) == "" {
		return SendResult{}, errors.New("message body is empty")
	}
	timeout := c.SendTimeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	_, err := c.call(ctx, timeout, "agent", "prompt", paneID, text)
	switch {
	case err == nil:
		return SendResult{Surface: "agent"}, nil
	case Blocked(err):
		return SendResult{}, fmt.Errorf("agent is waiting for approval in %s: answer it first", paneID)
	case Stalled(err):
		return SendResult{Surface: "agent", Warning: "herdr reported the agent did not start within its observation window"}, nil
	case NoAgent(err):
		// No agent in this pane: type into the terminal instead. herdr reports the
		// same agent_not_found for a closed pane, so let `pane run` tell them apart.
		if _, perr := c.call(ctx, timeout, "pane", "run", paneID, text); perr != nil {
			if PaneMissing(perr) {
				return SendResult{}, fmt.Errorf("pane %s was closed", paneID)
			}
			return SendResult{}, fmt.Errorf("pane run on %s failed: %w", paneID, perr)
		}
		return SendResult{Surface: "pane"}, nil
	default:
		return SendResult{}, err
	}
}

// Focus raises the tab owning the pane, which is how herdr marks unseen
// background work as seen. Only agent panes are addressable by id.
func (c *CLI) Focus(ctx context.Context, paneID string) error {
	if strings.TrimSpace(paneID) == "" {
		return errors.New("no pane to focus")
	}
	_, err := c.call(ctx, c.ReadTimeout, "agent", "focus", paneID)
	if err != nil && NoAgent(err) {
		return fmt.Errorf("pane %s has no agent to focus", paneID)
	}
	return err
}

// ReadPane reads recent terminal output from a pane.
func (c *CLI) ReadPane(ctx context.Context, paneID string, lines int) (string, error) {
	if strings.TrimSpace(paneID) == "" {
		return "", errors.New("no pane to read")
	}
	if lines <= 0 {
		lines = 30
	}
	if c.Bin == "" {
		return "", fmt.Errorf("%w: no herdr binary configured", ErrUnavailable)
	}
	runCtx, cancel := context.WithTimeout(ctx, c.ReadTimeout)
	defer cancel()

	cmdArgs := append(c.baseArgs(), "pane", "read", paneID, "--lines", strconv.Itoa(lines), "--format", "text")
	cmd := exec.CommandContext(runCtx, c.Bin, cmdArgs...)
	cmd.Env = c.herdrChildEnv()
	setExecProcAttr(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if runCtx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("herdr pane read timed out after %s", c.ReadTimeout)
	}
	if err != nil {
		code, msg := parseCLIError(stderr.Bytes(), stdout.Bytes())
		if code == "" && msg == "" {
			msg = strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
		}
		return "", &CLIError{Code: code, Message: msg}
	}
	return stdout.String(), nil
}
