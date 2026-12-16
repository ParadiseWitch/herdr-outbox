// Package rex adapts the public Rex CLI and terminal API to the outbox backend.
package rex

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"herdr-outbox/internal/herdr"
)

const (
	Name       = "rex"
	terminal   = "com.superlogical.terminal"
	cliTimeout = 5 * time.Second
)

type Backend struct {
	bin, server, session string
	run                  func(context.Context, string, []string, []byte) ([]byte, error)
}

func New(bin, server, session string) (*Backend, error) {
	if bin == "" {
		bin = strings.TrimSpace(os.Getenv("REX_BIN"))
	}
	if bin == "" {
		bin = Name
	}
	resolved, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("%w: 找不到 Rex CLI %q: %v", herdr.ErrUnavailable, bin, err)
	}
	return &Backend{bin: resolved, server: server, session: session, run: runCLI}, nil
}

func (*Backend) Name() string { return Name }

func (b *Backend) ServerSelector() string {
	if b.server != "" {
		return b.server
	}
	return strings.TrimSpace(os.Getenv("REX_SERVER"))
}

func runCLI(ctx context.Context, bin string, args []string, input []byte) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	setExecProcAttr(cmd)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil && stderr.Len() != 0 {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, err
}

func (b *Backend) call(ctx context.Context, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, cliTimeout)
	defer cancel()
	flags := []string{"--autostart=false", "--color=never", "--timeout=4s"}
	if b.server != "" {
		flags = append(flags, "-S", b.server)
	}
	out, err := b.run(ctx, b.bin, append(flags, args...), input)
	if err != nil {
		return nil, fmt.Errorf("rex %s: %w", args[0], err)
	}
	return out, nil
}

func (b *Backend) query(ctx context.Context, result any, args ...string) error {
	return b.queryJSON(ctx, result, nil, args...)
}

func (b *Backend) queryJSON(ctx context.Context, result any, input []byte, args ...string) error {
	out, err := b.call(ctx, input, args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, result); err != nil {
		return fmt.Errorf("解析 Rex %s 响应: %w", strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return nil
}

type location struct {
	HostID    string `json:"host_id"`
	Endpoint  string `json:"endpoint"`
	SessionID string `json:"session_id"`
	BlockID   string `json:"block_id"`
	Principal struct {
		Transport string `json:"transport"`
	} `json:"principal"`
}

func (b *Backend) identify(ctx context.Context) (location, error) {
	var loc location
	if err := b.query(ctx, &loc, "whoami", "--json"); err != nil {
		return loc, fmt.Errorf("%w: %v", herdr.ErrUnavailable, err)
	}
	if loc.HostID == "" || strings.Contains(loc.HostID, "/") {
		return loc, fmt.Errorf("%w: Rex 缺少可用的 host_id", herdr.ErrUnavailable)
	}
	return loc, nil
}

func hostKey(hostID string) string { return "rex:" + hostID }

type PaneContext struct {
	Current  string
	Origin   string
	Floating bool
}

// LaunchPane runs in the TUI's launch context, which may differ from the daemon's.
func (b *Backend) LaunchPane(ctx context.Context, origin string) (PaneContext, error) {
	var pane PaneContext
	loc, err := b.identify(ctx)
	if err != nil {
		return pane, err
	}
	if loc.BlockID == "" || loc.SessionID == "" {
		if origin != "" {
			return pane, fmt.Errorf("--origin-pane 需要从 Rex 终端启动")
		}
		return pane, nil
	}
	host := hostKey(loc.HostID)
	pane.Current = herdr.Qualify(host, loc.BlockID)
	view, err := b.view(ctx, loc.SessionID)
	if err != nil {
		return pane, err
	}
	for _, window := range view.Windows {
		for _, layer := range window.Layers {
			for _, item := range layer.Blocks {
				if item.ID != loc.BlockID {
					continue
				}
				pane.Floating = layer.Kind != "tiled"
				if pane.Floating {
					if source := window.popupOrigin(loc, origin); source != "" {
						pane.Origin = herdr.Qualify(host, source)
					}
				}
				if origin != "" && pane.Origin == "" {
					return pane, fmt.Errorf("来源 pane %q 必须是浮窗所在窗口中的另一个同主机终端", origin)
				}
				return pane, nil
			}
		}
	}
	return pane, fmt.Errorf("找不到当前 Rex block 所属的布局")
}

func (b *Backend) Probe(ctx context.Context) error {
	_, err := b.identify(ctx)
	return err
}

type sessionInfo struct {
	ID    string `json:"session_id"`
	Label string `json:"label"`
}

type sessionView struct {
	SessionID    string       `json:"session_id"`
	ActiveWindow string       `json:"active_window_id"`
	Windows      []windowView `json:"windows"`
}

type windowView struct {
	ID           string `json:"window_id"`
	Label        string `json:"label"`
	FocusedBlock string `json:"focused_block_id"`
	Layers       []struct {
		Kind   string  `json:"kind"`
		Blocks []block `json:"blocks"`
	} `json:"layers"`
}

func (w windowView) popupOrigin(loc location, origin string) string {
	var candidate block
	for _, layer := range w.Layers {
		for _, item := range layer.Blocks {
			if item.ID == "" || item.ID == loc.BlockID {
				continue
			}
			if origin != "" {
				if item.ID == origin && item.Creator == terminal && item.HostID == loc.HostID {
					return item.ID
				}
				continue
			}
			if candidate.ID != "" {
				return ""
			}
			candidate = item
		}
	}
	if w.FocusedBlock == loc.BlockID && candidate.Creator == terminal && candidate.HostID == loc.HostID {
		return candidate.ID
	}
	return ""
}

type block struct {
	ID      string `json:"block_id"`
	Label   string `json:"label"`
	Creator string `json:"creator_name"`
	HostID  string `json:"host_id"`
}

func (b *Backend) view(ctx context.Context, session string) (sessionView, error) {
	var view sessionView
	if err := b.api(ctx, &view, "session.view", map[string]string{"session_id": session}); err != nil {
		return view, err
	}
	if view.SessionID != session {
		return view, fmt.Errorf("Rex 会话响应与请求不一致")
	}
	return view, nil
}

func (b *Backend) Snapshot(ctx context.Context) (*herdr.Snapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	loc, err := b.identify(ctx)
	if err != nil {
		return nil, err
	}
	var roster struct {
		Sessions []sessionInfo `json:"sessions"`
	}
	if err := b.query(ctx, &roster, "ls", "--json"); err != nil {
		return nil, fmt.Errorf("%w: %v", herdr.ErrUnavailable, err)
	}
	views := make([]sessionView, len(roster.Sessions))
	for i, session := range roster.Sessions {
		view, err := b.view(ctx, session.ID)
		if err != nil {
			// An incomplete topology would make the scheduler treat missing blocks as closed.
			return nil, fmt.Errorf("%w: 无法读取 Rex 会话 %s: %v", herdr.ErrUnavailable, session.ID, err)
		}
		views[i] = view
	}
	focusedSession, err := b.focusedSession(roster.Sessions, loc.SessionID)
	if err != nil {
		return nil, err
	}
	host := b.sessionRow(loc)
	var workspaces []herdr.Workspace
	var tabs []herdr.Tab
	var panes []herdr.Pane
	for i, session := range roster.Sessions {
		view := views[i]
		workspace := herdr.Workspace{ID: session.ID, Label: session.Label, Number: i + 1,
			Focused: session.ID == focusedSession, ActiveTab: view.ActiveWindow, TabCount: len(view.Windows)}
		for j, window := range view.Windows {
			tab := herdr.Tab{ID: window.ID, WorkspaceID: session.ID, Label: window.Label, Number: j + 1,
				Focused: window.ID == view.ActiveWindow}
			for _, layer := range window.Layers {
				for _, item := range layer.Blocks {
					if item.ID == "" || item.Creator != terminal || item.HostID != loc.HostID {
						continue
					}
					focused := workspace.Focused && tab.Focused && item.ID == window.FocusedBlock
					if focused {
						host.FocusedPane = item.ID
					}
					panes = append(panes, herdr.Pane{ID: item.ID, Label: item.Label, WorkspaceID: session.ID,
						TabID: window.ID, Focused: focused, TerminalID: item.ID, SessionLabel: host.Label,
						CompletionRequiresWorking: true})
					tab.PaneCount++
					workspace.PaneCount++
				}
			}
			tabs = append(tabs, tab)
		}
		workspaces = append(workspaces, workspace)
	}
	b.readStatuses(ctx, panes)
	snap := herdr.BuildSession(host.Name, workspaces, tabs, panes, nil)
	snap.Sessions = []herdr.Session{host}
	snap.Primary = host.Name
	snap.Source = b.bin
	return snap, nil
}

func (b *Backend) focusedSession(sessions []sessionInfo, current string) (string, error) {
	if b.session != "" {
		for _, s := range sessions {
			if s.ID == b.session {
				return s.ID, nil
			}
		}
		var matches []string
		for _, s := range sessions {
			if strings.EqualFold(s.Label, b.session) {
				matches = append(matches, s.ID)
			}
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		return "", fmt.Errorf("Rex 会话 %q 不存在或名称不唯一", b.session)
	}
	if current != "" {
		return current, nil
	}
	if len(sessions) == 1 {
		return sessions[0].ID, nil
	}
	return "", nil
}

func (b *Backend) sessionRow(loc location) herdr.Session {
	s := herdr.Session{Name: hostKey(loc.HostID), Running: true, Default: true}
	endpoint, _ := url.Parse(loc.Endpoint)
	local := loc.Principal.Transport == "unix" || loc.Principal.Transport == "named_pipe"
	if endpoint != nil {
		host := endpoint.Hostname()
		local = local || host == "localhost" || net.ParseIP(host).IsLoopback()
	}
	if local {
		s.Label = "Rex 本机"
	} else {
		s.Machine = loc.HostID
		s.Label = b.ServerSelector()
		if s.Label == "" {
			s.Label = loc.Endpoint
		}
	}
	return s
}

type programStatus struct {
	Records []struct {
		ID        string    `json:"id"`
		App       string    `json:"effective_app"`
		State     string    `json:"state"`
		UpdatedAt time.Time `json:"updated_at"`
		Owner     *struct {
			PID  int    `json:"pid"`
			Name string `json:"name"`
		} `json:"owner"`
	} `json:"records"`
}

func (b *Backend) readStatuses(ctx context.Context, panes []herdr.Pane) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range panes {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Go(func() {
			defer func() { <-slots }()
			p := &panes[i]
			var status programStatus
			if err := b.blockAPI(ctx, &status, p.WorkspaceID, p.ID, "program_status", nil); err != nil {
				p.CompletionStatusError = err.Error()
				return
			}
			status.apply(p)
		})
	}
	wg.Wait()
}

func (s programStatus) apply(p *herdr.Pane) {
	for _, r := range s.Records {
		// Child records describe individual tasks. The root describes the program
		// receiving input and is the only record that can advance its queue.
		if r.ID != "" || r.UpdatedAt.IsZero() {
			continue
		}
		p.Agent = r.App
		if r.Owner != nil {
			p.AgentSession = &herdr.AgentSession{Agent: r.App, Kind: "process", Source: Name,
				Value: fmt.Sprintf("%s:%d", r.Owner.Name, r.Owner.PID)}
		}
		p.StateChangeSeq = r.UpdatedAt.UnixNano()
		switch r.State {
		case herdr.StatusIdle, herdr.StatusWorking, herdr.StatusBlocked, herdr.StatusDone:
			p.AgentStatus = r.State
		default:
			p.AgentStatus = herdr.StatusUnknown
		}
		return
	}
}

func (b *Backend) api(ctx context.Context, result any, method string, args any) error {
	input, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return b.queryJSON(ctx, result, input, "api", "call", method, "-")
}

func (b *Backend) blockAPI(ctx context.Context, result any, session, id, method string, args map[string]string) error {
	if args == nil {
		args = map[string]string{}
	}
	return b.api(ctx, result, terminal+"."+method, map[string]any{"session_id": session, "block_id": id, "args": args})
}

func (b *Backend) route(ctx context.Context, pane string) (session, id string, err error) {
	host, id := herdr.SplitQualified(pane)
	if !strings.HasPrefix(id, "block:") || strings.Contains(id, "/") {
		return "", "", fmt.Errorf("需要完整的 Rex block ID，收到 %q", pane)
	}
	loc, err := b.identify(ctx)
	if err != nil {
		return "", "", err
	}
	if host != "" && host != hostKey(loc.HostID) {
		return "", "", fmt.Errorf("Rex 目标主机与当前连接不一致")
	}
	var found struct {
		SessionID string `json:"session_id"`
		Block     block  `json:"block"`
	}
	if err := b.query(ctx, &found, "block", "inspect", "-s", id, id, "--json"); err != nil {
		return "", "", err
	}
	if found.SessionID == "" || found.Block.ID != id || found.Block.Creator != terminal || found.Block.HostID != loc.HostID {
		return "", "", fmt.Errorf("找不到与地址匹配的 Rex 终端 %q", pane)
	}
	return found.SessionID, id, nil
}

func (b *Backend) Send(ctx context.Context, pane, text string) (herdr.SendResult, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.TrimSpace(text) == "" {
		return herdr.SendResult{}, fmt.Errorf("Rex 消息正文为空")
	}
	// Markdown storage ends single-line messages with a newline. The terminal
	// Enter below serves as that line ending even when the shell has no paste mode.
	if line := strings.TrimSuffix(text, "\n"); !strings.ContainsAny(line, "\n\t") {
		text = line
	}
	if strings.ContainsFunc(text, func(r rune) bool { return unicode.IsControl(r) && r != '\n' && r != '\t' }) {
		return herdr.SendResult{}, fmt.Errorf("Rex 消息包含终端控制字符")
	}
	session, id, err := b.route(ctx, pane)
	if err != nil {
		return herdr.SendResult{}, err
	}
	var status programStatus
	if err := b.blockAPI(ctx, &status, session, id, "program_status", nil); err != nil {
		return herdr.SendResult{}, fmt.Errorf("发送前读取 Rex 目标状态: %w", err)
	}
	for _, record := range status.Records {
		if record.ID == "" && record.State == herdr.StatusBlocked {
			return herdr.SendResult{}, &herdr.CLIError{Code: "agent_blocked", Message: "目标程序正在等待人工操作"}
		}
	}
	if strings.ContainsAny(text, "\n\t") {
		var modes struct {
			Modes []struct {
				Name string `json:"name"`
				Set  bool   `json:"set"`
			} `json:"modes"`
		}
		if err := b.blockAPI(ctx, &modes, session, id, "modes", nil); err != nil {
			return herdr.SendResult{}, err
		}
		paste := false
		for _, mode := range modes.Modes {
			paste = paste || (mode.Name == "bracketed_paste" && mode.Set)
		}
		if !paste {
			return herdr.SendResult{}, fmt.Errorf("Rex 目标未开启括号粘贴，无法一次提交含换行或制表符的消息")
		}
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	// Queue the full input and its Enter in one call so a failed second command
	// cannot leave a pasted message waiting to be submitted by a later send.
	data := text + "\r"
	var result struct {
		Bytes int `json:"bytes_written"`
	}
	if err := b.blockAPI(ctx, &result, session, id, "write", map[string]string{"data": data}); err != nil {
		return herdr.SendResult{}, fmt.Errorf("Rex 投递未获确认，请检查目标终端后再重试: %w", err)
	}
	if result.Bytes != len(data) {
		return herdr.SendResult{}, fmt.Errorf("Rex 仅确认接收了 %d/%d 字节，请检查目标终端后再重试", result.Bytes, len(data))
	}
	return herdr.SendResult{Surface: "pane"}, nil
}

func (b *Backend) Focus(ctx context.Context, pane string) error {
	session, id, err := b.route(ctx, pane)
	if err != nil {
		return err
	}
	var result struct{}
	return b.api(ctx, &result, "session.focus_block", map[string]string{"session_id": session, "block_id": id})
}

func (b *Backend) ReadPane(ctx context.Context, pane string, lines int) (string, error) {
	session, id, err := b.route(ctx, pane)
	if err != nil {
		return "", err
	}
	out, err := b.call(ctx, nil, "capture", "-s", session, "-b", id, "--trim", "--unwrap")
	if err != nil {
		return "", err
	}
	value := strings.TrimRight(string(out), "\r\n")
	if lines > 0 {
		for pos, count := len(value), 0; pos > 0; {
			pos = strings.LastIndexByte(value[:pos], '\n')
			count++
			if count == lines {
				return value[pos+1:], nil
			}
		}
	}
	return value, nil
}

var _ herdr.Backend = (*Backend)(nil)
