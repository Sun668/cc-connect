package feishu

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chenhg5/cc-connect/core"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

type bindingScopeCUJSender struct{ *groupReplyAllCUJSender }

func (p *bindingScopeCUJSender) ChannelKeyFromSessionKey(key string) (string, bool) {
	return p.base.ChannelKeyFromSessionKey(key)
}

type bindingScopeCUJProbe struct {
	started chan string
	release chan struct{}
	nextID  atomic.Uint64
}

type bindingScopeCUJAgent struct{ probe *bindingScopeCUJProbe }

func (a *bindingScopeCUJAgent) Name() string { return "binding-scope-cuj" }
func (a *bindingScopeCUJAgent) StartSession(ctx context.Context, _ string) (core.AgentSession, error) {
	return &bindingScopeCUJSession{
		groupReplyAllCUJSession: &groupReplyAllCUJSession{
			id: fmt.Sprintf("binding-cuj-%d", a.probe.nextID.Add(1)), events: make(chan core.Event, 16),
		}, probe: a.probe, ctx: ctx,
	}, nil
}
func (a *bindingScopeCUJAgent) ListSessions(context.Context) ([]core.AgentSessionInfo, error) {
	return nil, nil
}
func (a *bindingScopeCUJAgent) Stop() error { return nil }

type bindingScopeCUJSession struct {
	*groupReplyAllCUJSession
	probe *bindingScopeCUJProbe
	ctx   context.Context
}

func (s *bindingScopeCUJSession) Send(prompt, session string, images []core.ImageAttachment, files []core.FileAttachment) error {
	select {
	case s.probe.started <- prompt:
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
	select {
	case <-s.probe.release:
		return s.groupReplyAllCUJSession.Send(prompt, session, images, files)
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// A real Feishu receive path and Engine prove that one group binding is enough
// for two overlapping tasks from one user, and survives an engine restart.
// Only the outbound sender and agent process are simulated; no live contacts.
func TestCUJ_GroupBindingOnceSameUserParallelTasksAndRestart(t *testing.T) {
	baseDir := t.TempDir()
	workspace, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	probe := &bindingScopeCUJProbe{started: make(chan string, 8), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(probe.release) }) }
	p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{
		"group_reply_all": true, "thread_isolation": true, "workspace_binding_scope": "chat",
	}, nil)
	sender := &bindingScopeCUJSender{&groupReplyAllCUJSender{base: p, replies: make(chan string, 32)}}
	p.self = sender
	core.RegisterAgent("binding-scope-cuj", func(map[string]any) (core.Agent, error) {
		return &bindingScopeCUJAgent{probe: probe}, nil
	})
	newEngine := func() *core.Engine {
		e := core.NewEngine("binding-cuj", &bindingScopeCUJAgent{probe: probe}, []core.Platform{sender}, filepath.Join(stateDir, "sessions.json"), core.LangEnglish)
		e.SetMultiWorkspace(baseDir, filepath.Join(stateDir, "bindings.json"))
		e.SetWorkspaceInitAllowLocalPaths(true)
		e.SetDisplayConfig(core.DisplayCfg{Mode: "quiet"})
		e.SetReplyFooterEnabled(false)
		if err := sender.Start(e.ReceiveMessage); err != nil {
			t.Fatal(err)
		}
		return e
	}
	engine := newEngine()
	t.Cleanup(func() { unblock(); _ = engine.Stop() })
	awaitReply := func(want string) {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case reply := <-sender.replies:
				if strings.Contains(reply, want) {
					return
				}
			case <-timer.C:
				t.Fatalf("no visible reply containing %q", want)
			}
		}
	}
	awaitStart := func(want string) {
		t.Helper()
		select {
		case prompt := <-probe.started:
			if !strings.Contains(prompt, want) {
				t.Fatalf("started %q, want %q", prompt, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("task %q did not start before the previous task was released", want)
		}
	}
	sendGroupHistoryText(t, p, "bind", "ou_alice", "/workspace init "+workspace, "oc_allowed", "", false)
	awaitReply(workspace)
	sendGroupHistoryText(t, p, "task_a", "ou_alice", "parallel task alpha", "oc_allowed", "", false)
	awaitStart("parallel task alpha")
	sendGroupHistoryText(t, p, "task_b", "ou_alice", "parallel task beta", "oc_allowed", "", false)
	awaitStart("parallel task beta") // Must start while alpha is still blocked.
	unblock()
	seen := map[string]bool{}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for len(seen) < 2 {
		select {
		case reply := <-sender.replies:
			for _, task := range []string{"parallel task alpha", "parallel task beta"} {
				if strings.Contains(reply, task) {
					seen[task] = true
				}
			}
		case <-timer.C:
			t.Fatal("parallel tasks did not both produce visible answers")
		}
	}
	if err := engine.Stop(); err != nil {
		t.Fatal(err)
	}
	engine = newEngine()
	sendGroupHistoryText(t, p, "after_restart_query", "ou_alice", "/workspace", "oc_allowed", "", false)
	awaitReply(workspace)
	sendGroupHistoryText(t, p, "after_restart_task", "ou_alice", "task after restart", "oc_allowed", "", false)
	awaitStart("task after restart")
	awaitReply("task after restart")
	bindings := core.NewWorkspaceBindingManager(filepath.Join(stateDir, "bindings.json"))
	got := bindings.ListByProject("project:binding-cuj")
	if len(got) != 1 || got["feishu:oc_allowed"] == nil || got["feishu:oc_allowed"].Workspace != workspace {
		t.Fatalf("expected one persistent group binding shared by every task, got %#v", got)
	}
	// A different group must not inherit this group's default.
	sendGroupHistoryText(t, p, "other_group", "ou_alice", "question in another group", "oc_main", "", false)
	select {
	case prompt := <-probe.started:
		t.Fatalf("unbound group unexpectedly ran an agent task: %q", prompt)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestWorkspaceBindingScope_ChatSharesDirectoryNotTaskSession(t *testing.T) {
	p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{
		"thread_isolation": true, "workspace_binding_scope": "chat",
	}, nil)
	var sessions []string
	for _, id := range []string{"task_a", "task_b"} {
		key := p.makeSessionKey(&larkim.EventMessage{ChatType: strPtr("group"), MessageId: strPtr(id)}, "oc_group", "ou_alice")
		sessions = append(sessions, key)
		msg := &core.Message{ReplyCtx: replyContext{chatID: "oc_group", sessionKey: key}}
		p.populateWorkspaceChannelKeys(msg)
		if msg.ChannelKey != "oc_group" || msg.LegacyChannelKey != "" {
			t.Fatalf("task %s must use the group binding: channel=%q legacy=%q", id, msg.ChannelKey, msg.LegacyChannelKey)
		}
		if channel, ok := p.ChannelKeyFromSessionKey(key); !ok || channel != "oc_group" {
			t.Fatalf("saved session must resolve the same group binding: %q %v", channel, ok)
		}
	}
	if sessions[0] == sessions[1] {
		t.Fatal("independent tasks from the same user must retain different execution sessions")
	}
}

func TestWorkspaceBindingScope_PrivateAndDefaultUnchanged(t *testing.T) {
	for _, scope := range []string{"", "thread", "chat"} {
		t.Run(scope, func(t *testing.T) {
			p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{
				"thread_isolation": true, "workspace_binding_scope": scope,
			}, nil)
			key := p.makeSessionKey(&larkim.EventMessage{ChatType: strPtr("p2p"), MessageId: strPtr("private_msg")}, "oc_private", "ou_alice")
			if key != "feishu:oc_private:ou_alice" {
				t.Fatalf("private conversation changed: %q", key)
			}
			msg := &core.Message{ReplyCtx: replyContext{chatID: "oc_private", sessionKey: key}}
			p.populateWorkspaceChannelKeys(msg)
			if msg.ChannelKey != "oc_private" || msg.LegacyChannelKey != "" {
				t.Fatalf("private binding changed: channel=%q legacy=%q", msg.ChannelKey, msg.LegacyChannelKey)
			}
			if scope != "chat" {
				key = "feishu:oc_group:root:root_a"
				msg = &core.Message{ReplyCtx: replyContext{chatID: "oc_group", sessionKey: key}}
				p.populateWorkspaceChannelKeys(msg)
				if msg.ChannelKey != "oc_group:topic:root_a" {
					t.Fatalf("default thread binding changed: %q", msg.ChannelKey)
				}
				if channel, ok := p.ChannelKeyFromSessionKey(key); !ok || channel != "oc_group:topic:root_a" {
					t.Fatalf("default saved-session binding changed: %q %v", channel, ok)
				}
			}
		})
	}
}

func TestWorkspaceBindingScope_RejectsInvalidConfig(t *testing.T) {
	for _, value := range []any{"unknown", true, 123} {
		_, err := newPlatform("feishu", "", map[string]any{
			"app_id": "test", "app_secret": "test", "workspace_binding_scope": value,
		})
		if err == nil || !strings.Contains(err.Error(), "workspace_binding_scope") {
			t.Fatalf("invalid scope %v was not rejected: %v", value, err)
		}
	}
}

func TestWorkspaceBindingScope_NoThreadIsolationKeepsUserSessions(t *testing.T) {
	p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{
		"thread_isolation": false, "workspace_binding_scope": "chat",
	}, nil)
	key := p.makeSessionKey(&larkim.EventMessage{ChatType: strPtr("group"), MessageId: strPtr("message")}, "oc_group", "ou_alice")
	if key != "feishu:oc_group:ou_alice" {
		t.Fatalf("session behavior without thread isolation changed: %q", key)
	}
	msg := &core.Message{ReplyCtx: replyContext{chatID: "oc_group", sessionKey: key}}
	p.populateWorkspaceChannelKeys(msg)
	if msg.ChannelKey != "oc_group" {
		t.Fatalf("group scope changed: %q", msg.ChannelKey)
	}
}
