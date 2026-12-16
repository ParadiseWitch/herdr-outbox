// Package scheduler arms and fires outbox messages against herdr state.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
	"herdr-outbox/internal/store"
)

type EventKind string

const (
	EventSent      EventKind = "sent"
	EventFailed    EventKind = "failed"
	EventDeferred  EventKind = "deferred"
	EventSkipped   EventKind = "skipped"
	EventRecovered EventKind = "recovered"
	EventArmed     EventKind = "armed"
	EventMissed    EventKind = "missed"
)

// Event is a user visible outcome of one scheduler action.
type Event struct {
	Kind      EventKind
	MessageID string
	Title     string
	Pane      string
	Detail    string
	At        time.Time
}

func (e Event) String() string {
	if e.Detail == "" {
		return fmt.Sprintf("%s %s", e.Kind, e.Title)
	}
	return fmt.Sprintf("%s %s (%s)", e.Kind, e.Title, e.Detail)
}

type Engine struct {
	Store   *store.Store
	Backend herdr.Backend
	Ledger  *Ledger
	Now     func() time.Time
	// SnapshotMaxAge bounds how stale a cached herdr read may be when the UI asks.
	SnapshotMaxAge time.Duration

	mu       sync.Mutex
	snapshot *herdr.Snapshot
	probeErr error
}

func NewEngine(st *store.Store, backend herdr.Backend, ledger *Ledger) *Engine {
	return &Engine{Store: st, Backend: backend, Ledger: ledger, Now: model.Now, SnapshotMaxAge: 2 * time.Second}
}

func (e *Engine) clock() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return model.Now()
}

// Snapshot returns a fresh herdr read, reusing a still-valid cache.
func (e *Engine) Snapshot(ctx context.Context) (*herdr.Snapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.snapshotLocked(ctx, e.SnapshotMaxAge)
}

func (e *Engine) snapshotLocked(ctx context.Context, maxAge time.Duration) (*herdr.Snapshot, error) {
	if e.snapshot != nil {
		age := e.clock().Sub(e.snapshot.FetchedAt)
		if maxAge > 0 && age >= 0 && age < maxAge {
			return e.snapshot, nil
		}
	}
	snap, err := e.Backend.Snapshot(ctx)
	if err != nil {
		e.probeErr = err
		return nil, err
	}
	// Freshness is judged against the engine clock, which tests control.
	snap.FetchedAt = e.clock()
	e.snapshot = snap
	e.probeErr = nil
	return snap, nil
}

// CachedSnapshot returns the most recent successful read without contacting herdr.
func (e *Engine) CachedSnapshot() (*herdr.Snapshot, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.snapshot == nil {
		return nil, e.probeErr
	}
	return e.snapshot, nil
}

func (e *Engine) BackendName() string { return e.Backend.Name() }

// Reconcile resolves work left half-done by a previous process. A message parked in
// `sending` is never resent automatically: the ledger decides whether it went out or
// whether the outcome is simply unknown.
func (e *Engine) Reconcile(ctx context.Context) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	msgs, err := e.Store.List()
	if err != nil {
		return []Event{{Kind: EventFailed, Title: "outbox", Detail: err.Error(), At: e.clock()}}
	}
	var events []Event
	for _, m := range msgs {
		if m.Status != model.StatusSending {
			continue
		}
		if rec, ok := e.Ledger.Acked(m.ID, m.Version()); ok {
			m.Status = model.StatusSent
			at := rec.TS
			m.SentAt = &at
			m.SentVia = rec.Surface
			m.LastError = ""
			events = append(events, Event{Kind: EventRecovered, MessageID: m.ID, Title: m.Summary(),
				Pane: m.Target.Display(), Detail: "已确认发送", At: at})
		} else {
			m.Status = model.StatusFailed
			m.LastError = "发送在确认前中断；请检查面板，然后按 s 重试"
			events = append(events, Event{Kind: EventRecovered, MessageID: m.ID, Title: m.Summary(),
				Pane: m.Target.Display(), Detail: "结果未知；已标记为失败", At: e.clock()})
		}
		if err := e.saveState(m); err != nil {
			events = append(events, Event{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(), Detail: err.Error(), At: e.clock()})
		}
	}
	return events
}

// Step advances every armed message by one tick.
func (e *Engine) Step(ctx context.Context) ([]Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	msgs, err := e.Store.List()
	if err != nil {
		return nil, err
	}
	if !needsHerdr(msgs) {
		return nil, nil
	}
	snap, err := e.snapshotLocked(ctx, e.SnapshotMaxAge)
	if err != nil {
		return nil, err
	}
	now := e.clock()
	q := computeQueue(msgs)

	var events []Event
	for _, m := range msgs {
		evs, err := e.advance(ctx, m, snap, now, q)
		events = append(events, evs...)
		if err != nil {
			events = append(events, Event{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(), Detail: err.Error(), At: now})
		}
	}
	return events, nil
}

// How a message's target session can be unavailable this round.
const (
	// holdUnreadable is transient: herdr did not answer. Nothing is written and
	// nothing is failed, because a read failure is not a delivery failure.
	holdUnreadable = "unreadable"
	// holdStopped is durable: the session exists in the roster but is not running,
	// so its panes cannot receive anything until the user starts it again.
	holdStopped = "stopped"
)

// targetSession names the session a message aims at and reports why it cannot be
// acted on now. An empty target session is the primary session, which is what
// every message written before multi-session support meant.
func (e *Engine) targetSession(t model.Target, snap *herdr.Snapshot) (string, string) {
	if snap == nil {
		return "", ""
	}
	session, _ := herdr.SplitQualified(t.Pane)
	if t.Session != "" {
		session = t.Session
	}
	if session == "" {
		session = snap.Primary
	}
	// A target may name a remote by its machine label; routing needs the roster
	// name the pane rows carry.
	session = snap.ResolveSessionName(session)
	if session == "" {
		return "", ""
	}
	for _, s := range snap.Sessions {
		if s.Name != session {
			continue
		}
		if s.Err != "" {
			return session, holdUnreadable
		}
		if !s.Running {
			return session, holdStopped
		}
		return session, ""
	}
	return session, ""
}

// sessionHold reports whether a message must not be acted on this round, plus the
// event saying so. An unreadable session holds silently: a read failure is
// transient, and parking or failing would turn "herdr did not answer" into a
// delivery verdict. A stopped session is reported, because nothing can be
// delivered there until the user starts it again.
func (e *Engine) sessionHold(m *model.Message, snap *herdr.Snapshot, now time.Time) ([]Event, bool) {
	session, hold := e.targetSession(m.Target, snap)
	switch hold {
	case holdUnreadable:
		return nil, true
	case holdStopped:
		// park records the reason once and stays quiet, so a stopped session does
		// not emit one event per tick.
		evs, err := e.park(m, snap, now,
			"herdr 会话 "+snap.SessionLabel(session)+" 未运行；启动该会话后才能发送", EventDeferred)
		return evs, err == nil
	default:
		return nil, false
	}
}

func needsHerdr(msgs []*model.Message) bool {
	for _, m := range msgs {
		switch m.Status {
		case model.StatusWaiting, model.StatusScheduled:
			return true
		}
	}
	return false
}

// advance evaluates one message. It takes the engine lock already held by Step.
func (e *Engine) advance(ctx context.Context, m *model.Message, snap *herdr.Snapshot, now time.Time, q queueState) ([]Event, error) {
	switch m.Status {
	case model.StatusScheduled:
		if m.Trigger.SendAt == nil {
			m.Rebind(now)
			return []Event{{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(), Detail: "定时触发缺少 send_at；已重置", At: now}}, e.saveEdit(m)
		}
		if now.Before(*m.Trigger.SendAt) {
			return nil, nil
		}
		if evs, held := e.sessionHold(m, snap, now); held {
			return evs, nil
		}
		ev, err := e.dispatchLocked(ctx, m, snap, "scheduled", false)
		return ev, err
	case model.StatusWaiting:
		return e.advanceCompletion(ctx, m, snap, now, q)
	default:
		return nil, nil
	}
}

// queueState is this tick's per-pane after_completion ordering. head maps a pane
// to the id of the message that may fire (lowest QueuePos); frozen marks panes
// whose chain is halted because a message is Failed.
type queueState struct {
	head   map[string]string
	frozen map[string]bool
}

// queueKey is the pane a message is queued on: its qualified id so two sessions
// that both own `w1:p1` never share a queue.
func queueKey(m *model.Message) string {
	return herdr.Qualify(m.Target.Session, m.Target.Pane)
}

// queueKeyOfTarget is the pane key a target points at, for comparing a message's
// current pane against a proposed one before the target is overwritten.
func queueKeyOfTarget(t model.Target) string { return herdr.Qualify(t.Session, t.Pane) }

// nextQueuePos is one past the highest slot currently in use on a pane, among
// messages still waiting or failed. Reads the live store so concurrent arms in
// one tick each get a distinct slot.
func (e *Engine) nextQueuePos(key string) int {
	msgs, err := e.Store.List()
	if err != nil {
		return 1
	}
	max := 0
	for _, m := range msgs {
		if queued(m) && queueKey(m) == key && m.QueuePos > max {
			max = m.QueuePos
		}
	}
	return max + 1
}

// queued reports whether this message participates in a completion queue.
func queued(m *model.Message) bool {
	return m.Trigger.Kind == model.TriggerAfterCompletion &&
		(m.Status == model.StatusWaiting || m.Status == model.StatusFailed)
}

func computeQueue(msgs []*model.Message) queueState {
	q := queueState{head: map[string]string{}, frozen: map[string]bool{}}
	for _, m := range msgs {
		if !queued(m) {
			continue
		}
		key := queueKey(m)
		if m.Status == model.StatusFailed {
			q.frozen[key] = true
			continue
		}
		// Waiting: lowest QueuePos wins; tie-break on CreatedAt then ID so the
		// choice is stable and matches the store's sort.
		if cur, ok := q.head[key]; ok {
			if betterQueuePos(m, msgsByID(msgs)[cur]) {
				q.head[key] = m.ID
			}
			continue
		}
		q.head[key] = m.ID
	}
	// A frozen pane has no head.
	for k := range q.frozen {
		delete(q.head, k)
	}
	return q
}

// betterQueuePos reports whether a should fire before b in the same pane.
func betterQueuePos(a, b *model.Message) bool {
	switch {
	case a.QueuePos != b.QueuePos:
		return a.QueuePos < b.QueuePos
	case !a.CreatedAt.Equal(b.CreatedAt):
		return a.CreatedAt.Before(b.CreatedAt)
	default:
		return a.ID < b.ID
	}
}

func msgsByID(msgs []*model.Message) map[string]*model.Message {
	m := make(map[string]*model.Message, len(msgs))
	for _, x := range msgs {
		m[x.ID] = x
	}
	return m
}

// advanceCompletion implements the after_completion trigger.
//
// Sending requires a real state transition after arming, proven by herdr's
// state_change_seq moving past the baseline recorded at arm time. That survives a
// missed poll, ignores a pane that was already idle, and cannot re-fire because the
// sequence does not move again until the agent does new work.
func (e *Engine) advanceCompletion(ctx context.Context, m *model.Message, snap *herdr.Snapshot, now time.Time, q queueState) ([]Event, error) {
	// A session that could not be read this round is not a disappeared pane and a
	// stopped one is not a dead target: the message holds or is parked with the
	// session reason instead.
	if evs, held := e.sessionHold(m, snap, now); held {
		return evs, nil
	}
	pane, ok := snap.Resolve(m.Target)
	if !ok {
		return e.park(m, snap, now, "目标面板已消失；按 p 重新选择", EventDeferred)
	}
	if m.ReplyTo != "" && m.ReplyTo != pane.AgentIdentity() {
		return e.park(m, snap, now, replyConversationChanged, EventDeferred)
	}
	e.bindTarget(m, pane)

	// Only the pane's head may fire. A frozen pane (a Failed after_completion on
	// it) halts the whole chain until the user retries or removes the failure.
	key := queueKey(m)
	if q.frozen[key] {
		return nil, nil
	}
	if pane.CompletionStatusError != "" {
		return e.park(m, snap, now, "目标程序状态暂时读不到；消息保持等待", EventDeferred)
	}
	if q.head[key] != m.ID {
		// Frozen successor: keep its baseline pinned to the current seq so that
		// when it becomes head it waits for the NEXT completion edge rather than
		// reusing the one that fired its predecessor.
		if m.BaselineSeq != pane.StateChangeSeq || !m.BaselineSet || m.ObservedWorking || m.SettleSince != nil {
			m.BaselineSeq = pane.StateChangeSeq
			m.BaselineSet = true
			m.ObservedWorking = false
			m.SettleSince = nil
			return nil, e.saveState(m)
		}
		return nil, nil
	}

	if seq := snap.SeqError(pane.Session); seq != "" {
		return e.park(m, snap, now, "herdr 未返回代理状态序号，无法判断是否完成；消息保持等待", EventDeferred)
	}

	switch pane.AgentStatus {
	case herdr.StatusWorking:
		var events []Event
		changed := false
		if !m.BaselineSet || (pane.CompletionRequiresWorking && m.BaselineSeq != pane.StateChangeSeq) {
			// Armed while herdr was unreachable: bind now so the task in flight
			// counts as the completion to wait for.
			m.BaselineSeq = pane.StateChangeSeq
			m.BaselineSet = true
			changed = true
		}
		if !m.ObservedWorking {
			m.ObservedWorking = true
			changed = true
			events = append(events, Event{Kind: EventArmed, MessageID: m.ID, Title: m.Summary(),
				Pane: snap.PanePath(m.Target, true), Detail: "代理工作中；完成后将发送", At: now})
		}
		if m.SettleSince != nil {
			m.SettleSince = nil
			changed = true
		}
		if m.LastError != "" {
			m.LastError = ""
			changed = true
		}
		if changed {
			return events, e.saveState(m)
		}
		return events, nil

	case herdr.StatusBlocked:
		if m.SettleSince != nil {
			m.SettleSince = nil
			return []Event{{Kind: EventDeferred, MessageID: m.ID, Title: m.Summary(),
				Pane: snap.PanePath(m.Target, true), Detail: "代理等待审批中；消息暂存", At: now}}, e.saveState(m)
		}
		return nil, nil

	case herdr.StatusIdle, herdr.StatusDone:
		if !m.BaselineSet {
			m.BaselineSeq = pane.StateChangeSeq
			m.BaselineSet = true
			if m.LastError != "" {
				m.LastError = ""
				return []Event{{Kind: EventArmed, MessageID: m.ID, Title: m.Summary(),
					Pane: snap.PanePath(m.Target, true), Detail: "已记录基线，等待下一次完成", At: now}}, e.saveState(m)
			}
			return nil, e.saveState(m)
		}
		if pane.CompletionRequiresWorking && (!m.ObservedWorking || pane.StateChangeSeq <= m.BaselineSeq) {
			return nil, nil
		}
		if pane.StateChangeSeq == m.BaselineSeq {
			return nil, nil
		}
		if !m.ObservedWorking && pane.StateChangeSeq <= m.BaselineSeq {
			return nil, nil
		}
		window := m.SettleWindow()
		if m.SettleSince == nil {
			stamp := now
			m.SettleSince = &stamp
			return nil, e.saveState(m)
		}
		if now.Sub(*m.SettleSince) < window {
			return nil, nil
		}
		ev, err := e.dispatchLocked(ctx, m, snap, "after_completion", false)
		return ev, err

	default:
		if pane.CompletionRequiresWorking && m.ObservedWorking {
			m.ObservedWorking = false
			m.BaselineSet = false
			m.LastError = ""
		}
		// herdr cannot classify this pane: a plain shell, or an agent that has since
		// exited. No state transition will ever be reported for it, so waiting is
		// not a delay but a dead end. Say so instead of holding the message quietly.
		return e.park(m, snap, now,
			fmt.Sprintf("该面板没有可等待的代理（状态 %s）；请按 p 换面板，或用 s 立即发送", orNone(pane.AgentStatus)),
			EventMissed)
	}
}

// park records a standing explanation once and then stays quiet, so a condition
// that outlasts many ticks does not emit an event or a disk write per tick.
func (e *Engine) park(m *model.Message, snap *herdr.Snapshot, now time.Time, detail string, kind EventKind) ([]Event, error) {
	if m.LastError == detail {
		return nil, nil
	}
	m.LastError = detail
	m.SettleSince = nil
	return []Event{{Kind: kind, MessageID: m.ID, Title: m.Summary(),
		Pane: snap.PanePath(m.Target, true), Detail: detail, At: now}}, e.saveState(m)
}

func orNone(s string) string {
	if s == "" {
		return "无"
	}
	return s
}

// bindTarget caches what the resolved pane looks like so the list can show a live
// name instead of a bare pane id.
func (e *Engine) bindTarget(m *model.Message, pane herdr.Pane) {
	// The session is part of the address: two sessions can both own `w1:p1`, so a
	// target that never names one would resolve into whichever session happens to
	// be primary. Writing it back is how old single-session records converge.
	m.Target.Session = pane.Session
	// A remote's session name is a profile id; the label is what a listing can show
	// once herdr is offline, so both are cached.
	m.Target.SessionLabel = pane.SessionLabel
	m.Target.Pane = pane.ID
	if pane.WsLabel != "" {
		m.Target.WorkspaceLabel = pane.WsLabel
	}
	if pane.WorkspaceID != "" {
		m.Target.Workspace = pane.WorkspaceID
	}
	if name := pane.Name(); name != "" {
		m.Target.PaneLabel = name
	}
	if pane.Agent != "" {
		m.Target.Agent = pane.Agent
	}
}

// Arm prepares a message for its trigger and returns it. For after_completion this
// records the baseline sequence from the current herdr state, and refuses a target
// that has no completion to wait for rather than parking it silently.
func (e *Engine) Arm(ctx context.Context, m *model.Message) (*herdr.Pane, error) {
	snap, err := e.Snapshot(ctx)
	if err != nil {
		if m.Trigger.Kind == model.TriggerAfterCompletion {
			m.Rebind(e.clock())
		}
		return nil, err
	}
	return e.armFrom(m, snap)
}

func (e *Engine) armFrom(m *model.Message, snap *herdr.Snapshot) (*herdr.Pane, error) {
	now := e.clock()
	m.Rebind(now)
	pane, ok := snap.Resolve(m.Target)
	if !ok {
		return nil, nil
	}
	if m.ReplyTo != "" && m.ReplyTo != pane.AgentIdentity() {
		return nil, errors.New(replyConversationChanged)
	}
	e.bindTarget(m, pane)
	if m.Trigger.Kind == model.TriggerAfterCompletion {
		if pane.CompletionStatusError != "" {
			return &pane, fmt.Errorf("无法读取 %s 的程序状态: %s", snap.PanePath(m.Target, true), pane.CompletionStatusError)
		}
		// Keyed by the pane's own session: a session whose seq read failed, or one
		// that simply hosts no agents, is not a whole-herdr outage.
		if seq := snap.SeqError(pane.Session); seq != "" {
			return &pane, fmt.Errorf("%s 所属会话无法给出代理状态序号（%s），无法判断完成；请先用 s 发送",
				snap.PanePath(m.Target, true), seq)
		}
		if !pane.Trackable() {
			return &pane, fmt.Errorf("%s 上没有可识别的代理（状态 %s），没有\"完成\"可等待；请用 s 立即发送", snap.PanePath(m.Target, true), orNone(pane.AgentStatus))
		}
	}
	// Manage queue membership. Only after_completion messages hold a slot; a
	// message that changes trigger kind drops its slot, and a re-arm of the same
	// queued message keeps its original slot (QueuePos != 0 is left untouched).
	if m.Trigger.Kind != model.TriggerAfterCompletion {
		m.QueuePos = 0
	} else if m.QueuePos == 0 {
		m.QueuePos = e.nextQueuePos(queueKey(m))
	}
	m.BaselineSeq = pane.StateChangeSeq
	m.BaselineSet = true
	m.ObservedWorking = pane.AgentStatus == herdr.StatusWorking
	return &pane, nil
}

// SetTrigger re-arms a message with a new trigger.
func (e *Engine) SetTrigger(ctx context.Context, id string, kind model.TriggerKind, sendAt *time.Time) (*model.Message, error) {
	m, err := e.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if !kind.Valid() {
		return nil, fmt.Errorf("unknown trigger %q", kind)
	}
	if m.Status == model.StatusSending {
		return nil, errors.New("send in progress")
	}
	m.Trigger.Kind = kind
	m.Trigger.SendAt = sendAt
	if kind == model.TriggerScheduled && sendAt == nil {
		m.Status = model.StatusDraft
		m.UpdatedAt = e.clock()
		return m, e.saveEdit(m)
	}
	if _, err := e.Arm(ctx, m); err != nil && !herdr.IsUnavailable(err) {
		return m, err
	}
	// An unreachable herdr is not a reason to throw the change away: the message
	// keeps the trigger the user picked, and the next tick records the baseline once
	// the backend answers again.
	return m, e.saveEdit(m)
}

// SetTarget points a message at a pane and re-arms it.
func (e *Engine) SetTarget(ctx context.Context, id string, t model.Target) (*model.Message, error) {
	m, err := e.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if m.Status == model.StatusSending {
		return nil, errors.New("send in progress")
	}
	if m.ReplyTo != "" {
		return nil, errors.New("回复绑定原会话，可用 y 克隆为普通消息后修改目标")
	}
	// The queue position and delivery error both belong to the previous target.
	if queueKey(m) != queueKeyOfTarget(t) {
		m.QueuePos = 0
		m.LastError = ""
	}
	m.Target = t
	if _, err := e.Arm(ctx, m); err != nil && !herdr.IsUnavailable(err) {
		return m, err
	}
	return m, e.saveEdit(m)
}

// SetQueuePos moves a message one slot up (delta -1) or down (delta +1) within
// its pane's completion queue by exchanging slots with the neighbouring message.
// Out of range, or a message that is not queued, is a no-op. Only the two
// swapped messages are written, so a queue with gaps reorders without ever
// renumbering (and colliding) a third message.
func (e *Engine) SetQueuePos(ctx context.Context, id string, delta int) (*model.Message, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, err := e.Store.Get(id)
	if err != nil {
		return nil, err
	}
	if !queued(m) {
		return m, nil
	}
	peers, err := e.queuedPeers(queueKey(m))
	if err != nil {
		return nil, err
	}
	sort.SliceStable(peers, func(i, j int) bool { return betterQueuePos(peers[i], peers[j]) })
	i := indexOfID(peers, id)
	j := i + delta
	if i < 0 || j < 0 || j >= len(peers) {
		return m, nil // at an end, or not found: nothing to swap with
	}
	peers[i].QueuePos, peers[j].QueuePos = peers[j].QueuePos, peers[i].QueuePos
	if err := e.Store.Save(peers[i]); err != nil {
		return nil, err
	}
	if err := e.Store.Save(peers[j]); err != nil {
		return nil, err
	}
	return e.Store.Get(id)
}

// queuedPeers returns every waiting-or-failed after_completion message on the
// same pane, including the caller.
func (e *Engine) queuedPeers(key string) ([]*model.Message, error) {
	msgs, err := e.Store.List()
	if err != nil {
		return nil, err
	}
	var out []*model.Message
	for _, m := range msgs {
		if queued(m) && queueKey(m) == key {
			out = append(out, m)
		}
	}
	return out, nil
}

func indexOfID(msgs []*model.Message, id string) int {
	for i, m := range msgs {
		if m.ID == id {
			return i
		}
	}
	return -1
}

// SendNow performs an explicit user send. It is the one path allowed to re-send an
// already delivered revision, because the user asked for it.
func (e *Engine) SendNow(ctx context.Context, id string) ([]Event, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	m, err := e.Store.Get(id)
	if err != nil {
		return nil, err
	}
	m.UpdatedAt = e.clock()
	if err := e.saveEdit(m); err != nil {
		return nil, err
	}
	snap, serr := e.snapshotLocked(ctx, 0)
	if serr != nil {
		m.Status = model.StatusFailed
		m.LastError = serr.Error()
		_ = e.saveState(m)
		return nil, serr
	}
	return e.dispatchLocked(ctx, m, snap, "manual", true)
}

// dispatchLocked writes the message to its target exactly once per revision.
func (e *Engine) dispatchLocked(ctx context.Context, m *model.Message, snap *herdr.Snapshot, reason string, force bool) ([]Event, error) {
	now := e.clock()
	if m.Status == model.StatusSent && !force {
		return []Event{{Kind: EventSkipped, MessageID: m.ID, Title: m.Summary(), Detail: "已发送过", At: now}}, nil
	}
	if err := m.Validate(); err != nil {
		m.Status = model.StatusFailed
		m.LastError = err.Error()
		return []Event{{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(), Detail: err.Error(), At: now}}, e.saveState(m)
	}
	version := m.Version()
	if !force {
		if rec, ok := e.Ledger.Acked(m.ID, version); ok {
			m.Status = model.StatusSent
			m.SentAt = &rec.TS
			m.SentVia = rec.Surface
			m.QueuePos = 0 // already delivered: leave the queue too
			return []Event{{Kind: EventSkipped, MessageID: m.ID, Title: m.Summary(),
				Detail: "此版本已于 " + rec.TS.Format("15:04:05") + " 送达", At: now}}, e.saveState(m)
		}
	}
	// Before resolving the pane: a session that is stopped or unreadable has no
	// pane in the snapshot, so skipping this check would report "target not found"
	// and fail a message whose only problem is that herdr is not answering. The
	// tick paths hold above; this is the gate every send shares.
	if session, hold := e.targetSession(m.Target, snap); hold != "" {
		if hold == holdStopped {
			return e.park(m, snap, now,
				"herdr 会话 "+snap.SessionLabel(session)+" 未运行；启动该会话后才能发送", EventDeferred)
		}
		return []Event{{Kind: EventDeferred, MessageID: m.ID, Title: m.Summary(),
			Detail: "herdr 会话 " + snap.SessionLabel(session) + " 暂时读不到；恢复后再按 s 发送", At: now}}, nil
	}
	pane, ok := snap.Resolve(m.Target)
	if !ok {
		if m.ReplyTo != "" {
			return e.park(m, snap, now, replyConversationChanged, EventDeferred)
		}
		m.Status = model.StatusFailed
		m.LastError = "在当前后端未找到目标面板；按 p 选择一个活跃面板"
		return []Event{{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(), Detail: m.LastError, At: now}}, e.saveState(m)
	}
	if m.ReplyTo != "" && m.ReplyTo != pane.AgentIdentity() {
		return e.park(m, snap, now, replyConversationChanged, EventDeferred)
	}
	e.bindTarget(m, pane)

	m.Status = model.StatusSending
	m.Attempts++
	m.LastError = ""
	if err := e.saveState(m); err != nil {
		return nil, err
	}
	if err := e.Ledger.Append(Record{TS: now, ID: m.ID, Version: version, Phase: PhaseAttempted,
		Pane: pane.ID, Reason: reason}); err != nil {
		return nil, err
	}

	// Qualified, not pane.ID: two sessions can both own `w1:p1`, and a backend
	// serving several would otherwise write into the primary session's terminal.
	result, sendErr := e.Backend.Send(ctx, pane.QualifiedID(), m.Content)
	if sendErr != nil {
		return e.finishFailed(m, version, snap, pane, reason, sendErr, now)
	}
	rec := Record{TS: e.clock(), ID: m.ID, Version: version, Phase: PhaseAcked, Pane: pane.ID,
		Surface: result.Surface, Reason: reason}
	if err := e.Ledger.Append(rec); err != nil {
		return []Event{{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(),
			Detail: "已送达但日志写入失败: " + err.Error(), At: rec.TS}}, nil
	}
	sent := rec.TS
	m.Status = model.StatusSent
	m.SentAt = &sent
	m.SentVia = result.Surface
	m.LastError = ""
	m.SettleSince = nil
	m.QueuePos = 0 // delivered: leave the queue so the pane compacts
	detail := "通过 " + result.Surface
	if result.Warning != "" {
		detail += "; " + result.Warning
	}
	return []Event{{Kind: EventSent, MessageID: m.ID, Title: m.Summary(), Pane: snap.PanePath(m.Target, true), Detail: detail, At: sent}}, e.saveState(m)
}

const replyConversationChanged = "原回复会话已变化或离线，草稿保留；可用 y 克隆为普通消息"

func (e *Engine) finishFailed(m *model.Message, version string, snap *herdr.Snapshot, pane herdr.Pane, reason string, sendErr error, now time.Time) ([]Event, error) {
	_ = e.Ledger.Append(Record{TS: now, ID: m.ID, Version: version, Phase: PhaseFailed,
		Pane: pane.ID, Reason: reason, Error: sendErr.Error()})
	msg := strings.TrimSpace(sendErr.Error())
	if herdr.Blocked(sendErr) && reason == "after_completion" {
		m.Status = model.StatusWaiting
		m.LastError = msg
		m.SettleSince = nil
		return []Event{{Kind: EventDeferred, MessageID: m.ID, Title: m.Summary(),
			Pane: snap.PanePath(m.Target, true), Detail: "暂存: " + msg, At: now}}, e.saveState(m)
	}
	m.Status = model.StatusFailed
	m.LastError = msg
	return []Event{{Kind: EventFailed, MessageID: m.ID, Title: m.Summary(),
		Pane: snap.PanePath(m.Target, true), Detail: msg, At: now}}, e.saveState(m)
}

// saveState persists a lifecycle change without bumping the revision, so the
// ledger guard for this revision stays valid.
func (e *Engine) saveState(m *model.Message) error {
	return e.Store.Save(m)
}

// saveEdit persists a user-visible change and re-versions the message.
func (e *Engine) saveEdit(m *model.Message) error {
	return e.Store.Touch(m, e.clock())
}

// Run is the daemon loop: reconcile once, then tick forever.
func (e *Engine) Run(ctx context.Context, interval time.Duration, emit func(Event)) error {
	if interval <= 0 {
		interval = time.Second
	}
	for _, ev := range e.Reconcile(ctx) {
		if emit != nil {
			emit(ev)
		}
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		events, err := e.Step(ctx)
		if err != nil && emit != nil {
			emit(Event{Kind: EventMissed, Title: "scheduler", Detail: err.Error(), At: e.clock()})
		}
		for _, ev := range events {
			if emit != nil {
				emit(ev)
			}
		}
	}
}
