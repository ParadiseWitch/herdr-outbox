package server

import (
	"context"
	"testing"

	"herdr-outbox/internal/client"
	"herdr-outbox/internal/herdr"
)

func TestSnapshotAgentMetadataAndFocus(t *testing.T) {
	srv, ctx, _, fake := newTestServer(t)
	seq := uint64(7)
	fake.Panes[0].Agent = "codex"
	fake.Panes[0].TerminalID = "terminal"
	fake.Panes[0].CompletionSeq = &seq
	fake.Panes[0].AgentSession = &herdr.AgentSession{Value: "resume-id"}
	fake.Panes[0].TerminalTitleClean = "实现资源导入"
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cl := client.New("http://" + srv.Addr())
	snap, err := cl.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p := snap.Panes[0]
	if p.DisplayName() != "实现资源导入" {
		t.Fatal("lost terminal task title", p.DisplayName())
	}
	if p.CompletionSeq == nil || *p.CompletionSeq != 7 || p.TerminalID != "terminal" || p.SessionID() != "resume-id" {
		t.Fatalf("lost identity or completion: %+v", p)
	}
	if err := cl.FocusPane(context.Background(), p.QualifiedID()); err != nil {
		t.Fatal(err)
	}
}
