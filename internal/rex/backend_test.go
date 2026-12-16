package rex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"herdr-outbox/internal/herdr"
	"herdr-outbox/internal/model"
)

const identityResponse = `{"host_id":"host-a","endpoint":"https://remote.example","session_id":"session:a","block_id":"block:a"}`
const inspectionResponse = `{"session_id":"session:b","block":{"block_id":"block:b","creator_name":"com.superlogical.terminal","host_id":"host-a"}}`

func TestSnapshotAndCurrentPaneKeepHostSessionAndBlockDistinct(t *testing.T) {
	ctx := context.Background()
	b := &Backend{server: "remote", run: func(_ context.Context, _ string, args []string, input []byte) ([]byte, error) {
		if strings.Join(args[3:5], " ") != "-S remote" {
			return nil, fmt.Errorf("remote host argument missing from %v", args)
		}
		switch args[5] {
		case "whoami":
			return []byte(identityResponse), nil
		case "ls":
			return []byte(`{"sessions":[{"session_id":"session:a","label":"same"},{"session_id":"session:b","label":"same"}]}`), nil
		case "api":
			var req map[string]json.RawMessage
			if err := json.Unmarshal(input, &req); err != nil {
				return nil, err
			}
			if args[7] == terminal+".program_status" {
				return []byte(`{"records":[{"state":"working","effective_app":"agent","updated_at":"2026-12-16T01:00:00Z"},{"id":"child","state":"idle","updated_at":"2026-12-16T02:00:00Z"}]}`), nil
			}
			var session string
			_ = json.Unmarshal(req["session_id"], &session)
			suffix := strings.TrimPrefix(session, "session:")
			return fmt.Appendf(nil, `{"session_id":%q,"active_window_id":"window:%s","windows":[{"window_id":"window:%s","label":"Inbox","focused_block_id":"block:%s","layers":[{"kind":"floating","blocks":[{"block_id":"block:%s","creator_name":"com.superlogical.terminal","host_id":"host-a"},{"block_id":"block:foreign","creator_name":"com.superlogical.terminal","host_id":"host-b"},{"block_id":"block:fs","creator_name":"com.superlogical.fs","host_id":"host-a"}]}]}]}`, session, suffix, suffix, suffix, suffix), nil
		}
		return nil, fmt.Errorf("unexpected Rex arguments %v", args)
	}}
	launch, err := b.LaunchPane(ctx, "")
	paneID := launch.Current
	if err != nil || paneID != "rex:host-a/block:a" || !launch.Floating {
		t.Fatalf("launch pane = %+v, error = %v", launch, err)
	}
	snap, err := b.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Sessions) != 1 || !snap.Sessions[0].Remote() || snap.Sessions[0].Display() != "remote" || len(snap.Workspaces) != 2 || len(snap.Panes) != 2 {
		t.Fatalf("unexpected topology: %+v", snap)
	}
	if p, ok := snap.Focused(); !ok || p.QualifiedID() != paneID {
		t.Fatalf("focused = %+v, %v", p, ok)
	}
	p, ok := snap.Resolve(model.Target{Pane: "remote/block:b"})
	if !ok || p.WorkspaceID != "session:b" || p.TabID != "window:b" || p.AgentStatus != herdr.StatusWorking || !p.CompletionRequiresWorking || p.StateChangeSeq != time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC).UnixNano() {
		t.Fatalf("second session pane = %+v, %v", p, ok)
	}
	if _, ok := snap.Resolve(model.Target{Session: "rex:host-b", Pane: p.ID}); ok {
		t.Fatal("foreign host resolved to a local block")
	}
}

func TestPopupOriginUsesTheGivenBlockOrTheOnlyPossibleBlock(t *testing.T) {
	const popup = "block:popup"
	const first = `{"block_id":"block:first","creator_name":"com.superlogical.terminal","host_id":"host-a"}`
	const second = `{"block_id":"block:second","creator_name":"com.superlogical.terminal","host_id":"host-a"}`
	const foreign = `{"block_id":"block:remote","creator_name":"com.superlogical.terminal","host_id":"host-b"}`
	loc := location{HostID: "host-a", BlockID: popup}
	for _, tt := range []struct {
		name, blocks, focused, requested, want string
	}{
		{name: "one other terminal", blocks: first, focused: popup, want: "block:first"},
		{name: "two terminals", blocks: first + "," + second, focused: popup},
		{name: "explicit second terminal", blocks: first + "," + second, focused: popup, requested: "block:second", want: "block:second"},
		{name: "closed explicit pane", blocks: first, focused: popup, requested: "block:gone"},
		{name: "current popup", blocks: first, focused: popup, requested: popup},
		{name: "different host", blocks: foreign, focused: popup, requested: "block:remote"},
		{name: "focus moved", blocks: first, focused: "block:first"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var w windowView
			raw := fmt.Appendf(nil, `{"focused_block_id":%q,"layers":[{"kind":"tiled","blocks":[%s]},{"kind":"floating","blocks":[{"block_id":%q,"creator_name":"com.superlogical.terminal","host_id":"host-a"}]}]}`, tt.focused, tt.blocks, popup)
			if err := json.Unmarshal(raw, &w); err != nil {
				t.Fatal(err)
			}
			if got := w.popupOrigin(loc, tt.requested); got != tt.want {
				t.Fatalf("origin = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSendUsesOneScopedWriteAndRequiresBracketedPaste(t *testing.T) {
	for _, tt := range []struct {
		name, target, text, write string
		paste                     bool
		blocked                   bool
		err                       string
	}{
		{name: "single line from Markdown", target: "rex:host-a/block:b", text: "--flag 中文\n", write: "--flag 中文\r"},
		{name: "multiline", target: "rex:host-a/block:b", text: "第一行\r\nline\t2", paste: true, write: "\x1b[200~第一行\nline\t2\x1b[201~\r"},
		{name: "plain input", target: "rex:host-a/block:b", text: "one\ntwo", err: "括号粘贴"},
		{name: "approval pending", target: "rex:host-a/block:b", text: "one", blocked: true, err: "等待人工操作"},
		{name: "other host", target: "rex:host-b/block:b", text: "one", err: "目标主机"},
		{name: "control bytes", target: "rex:host-a/block:b", text: "\x1b[201~", err: "控制字符"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			writes := 0
			b := &Backend{run: func(_ context.Context, _ string, args []string, input []byte) ([]byte, error) {
				switch args[3] {
				case "whoami":
					return []byte(identityResponse), nil
				case "block":
					if strings.Join(args[4:], " ") != "inspect -s block:b block:b --json" {
						t.Fatalf("inspect not scoped to block:b: %v", args)
					}
					return []byte(inspectionResponse), nil
				case "api":
					var req struct {
						Session string            `json:"session_id"`
						Block   string            `json:"block_id"`
						Args    map[string]string `json:"args"`
					}
					if err := json.Unmarshal(input, &req); err != nil || req.Session != "session:b" || req.Block != "block:b" {
						t.Fatalf("unscoped request %s: %v", input, err)
					}
					if args[5] == terminal+".program_status" {
						if tt.blocked {
							return []byte(`{"records":[{"state":"blocked","updated_at":"2026-12-16T01:00:00Z"}]}`), nil
						}
						return []byte(`{"records":[]}`), nil
					}
					if args[5] == terminal+".modes" {
						return fmt.Appendf(nil, `{"modes":[{"name":"bracketed_paste","set":%t}]}`, tt.paste), nil
					}
					if args[5] == terminal+".write" {
						writes++
						if got := req.Args["data"]; got != tt.write {
							t.Fatalf("terminal input = %q, want %q", got, tt.write)
						}
						return fmt.Appendf(nil, `{"bytes_written":%d}`, len(tt.write)), nil
					}
				}
				return nil, fmt.Errorf("unexpected Rex arguments %v", args)
			}}
			res, err := b.Send(context.Background(), tt.target, tt.text)
			if tt.err == "" {
				if err != nil || writes != 1 || res.Surface != "pane" {
					t.Fatalf("Send = %+v, %v, %d writes", res, err, writes)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.err) || writes != 0 {
				t.Fatalf("Send = %+v, %v, %d writes; want %s", res, err, writes, tt.err)
			}
		})
	}
}
