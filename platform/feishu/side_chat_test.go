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

func TestParseSideChatCommandRequiresContent(t *testing.T) {
	for _, tc := range []struct {
		input, prompt string
		matched       bool
	}{
		{"/side-chat", "", true},
		{" /SIDE-CHAT  ", "", true},
		{"/side-chat investigate the failure", "investigate the failure", true},
		{"/side-chat\nmultiline task", "multiline task", true},
		{"/side-chatter no", "", false},
		{"hello", "", false},
	} {
		prompt, matched := parseSideChatCommand(tc.input)
		if prompt != tc.prompt || matched != tc.matched {
			t.Fatalf("parseSideChatCommand(%q) = %q, %v; want %q, %v", tc.input, prompt, matched, tc.prompt, tc.matched)
		}
	}
}

func TestSideChatStorePersistsOnlyRegisteredThreads(t *testing.T) {
	path := filepath.Join(t.TempDir(), "side-chats.json")
	store, err := newSideChatStore(path)
	if err != nil {
		t.Fatal(err)
	}
	key := "feishu:oc_group:root:om_side"
	if err := store.Register(key); err != nil {
		t.Fatal(err)
	}
	reloaded, err := newSideChatStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Contains(key) {
		t.Fatalf("persisted side-chat %q was not restored", key)
	}
	if reloaded.Contains("feishu:oc_group:root:om_other") {
		t.Fatal("an ordinary Feishu topic must not become a side chat")
	}
}

func TestSideChatSessionKeyLeavesMainConversationUnchanged(t *testing.T) {
	p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{"thread_isolation": false}, nil)
	main := p.makeSessionKey(&larkim.EventMessage{
		ChatType: stringPtr("group"), MessageId: stringPtr("main"),
	}, "oc_group", "ou_alice")
	if main != "feishu:oc_group:ou_alice" {
		t.Fatalf("main session = %q", main)
	}
	side, err := p.registerSideChat("oc_group", "side-root")
	if err != nil {
		t.Fatal(err)
	}
	continued := p.makeSessionKey(&larkim.EventMessage{
		ChatType: stringPtr("group"), MessageId: stringPtr("follow-up"),
		RootId: stringPtr("side-root"), ThreadId: stringPtr("omt_side"),
	}, "oc_group", "ou_alice")
	if continued != side {
		t.Fatalf("side-chat continuation = %q, want %q", continued, side)
	}
	ordinaryTopic := p.makeSessionKey(&larkim.EventMessage{
		ChatType: stringPtr("group"), MessageId: stringPtr("ordinary-reply"),
		RootId: stringPtr("ordinary-root"), ThreadId: stringPtr("omt_ordinary"),
	}, "oc_group", "ou_alice")
	if ordinaryTopic != main {
		t.Fatalf("ordinary topic changed the non-threaded session: %q", ordinaryTopic)
	}
}

type sideChatReply struct {
	content    string
	sessionKey string
	threaded   bool
}

type sideChatCUJSender struct {
	base    *Platform
	replies chan sideChatReply
}

func (p *sideChatCUJSender) Name() string { return p.base.Name() }
func (p *sideChatCUJSender) Start(handler core.MessageHandler) error {
	p.base.mu.Lock()
	p.base.handler = handler
	p.base.mu.Unlock()
	return nil
}
func (p *sideChatCUJSender) Reply(ctx context.Context, replyCtx any, content string) error {
	rc, _ := replyCtx.(replyContext)
	reply := sideChatReply{content: content, sessionKey: rc.sessionKey, threaded: p.base.shouldReplyInThread(rc)}
	select {
	case p.replies <- reply:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *sideChatCUJSender) Send(ctx context.Context, replyCtx any, content string) error {
	return p.Reply(ctx, replyCtx, content)
}
func (p *sideChatCUJSender) Stop() error { return nil }
func (p *sideChatCUJSender) ChannelKeyFromSessionKey(key string) (string, bool) {
	return p.base.ChannelKeyFromSessionKey(key)
}

type sideChatTurn struct {
	sessionID string
	prompt    string
}

type sideChatCUJProbe struct {
	started chan sideChatTurn
	release chan struct{}
	nextID  atomic.Uint64
}

type sideChatCUJAgent struct{ probe *sideChatCUJProbe }

func (a *sideChatCUJAgent) Name() string { return "side-chat-cuj" }
func (a *sideChatCUJAgent) StartSession(ctx context.Context, _ string) (core.AgentSession, error) {
	return &sideChatCUJSession{
		groupReplyAllCUJSession: &groupReplyAllCUJSession{
			id: fmt.Sprintf("side-chat-cuj-%d", a.probe.nextID.Add(1)), events: make(chan core.Event, 16),
		},
		probe: a.probe,
		ctx:   ctx,
	}, nil
}
func (a *sideChatCUJAgent) ListSessions(context.Context) ([]core.AgentSessionInfo, error) {
	return nil, nil
}
func (a *sideChatCUJAgent) Stop() error { return nil }

type sideChatCUJSession struct {
	*groupReplyAllCUJSession
	probe *sideChatCUJProbe
	ctx   context.Context
}

func (s *sideChatCUJSession) Send(prompt, session string, images []core.ImageAttachment, files []core.FileAttachment) error {
	select {
	case s.probe.started <- sideChatTurn{sessionID: s.id, prompt: prompt}:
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

// A real Feishu receive path plus the real Engine/SessionManager proves that
// the main conversation and every /side-chat run concurrently, while replies
// in each created topic continue only that topic's agent session.
func TestCUJ_H6_FeishuSideChatsParallelAndIndependent(t *testing.T) {
	probe := &sideChatCUJProbe{started: make(chan sideChatTurn, 16), release: make(chan struct{})}
	var release sync.Once
	unblock := func() { release.Do(func() { close(probe.release) }) }
	p := newGroupReplyAllTestPlatform(t, "feishu", map[string]any{
		"thread_isolation": false,
		"cc_data_dir":      t.TempDir(),
		"cc_project":       "side-chat-cuj",
	}, nil)
	sender := &sideChatCUJSender{base: p, replies: make(chan sideChatReply, 32)}
	p.self = sender
	engine := core.NewEngine("side-chat-cuj", &sideChatCUJAgent{probe: probe}, []core.Platform{sender}, filepath.Join(t.TempDir(), "sessions.json"), core.LangEnglish)
	engine.SetSkipGit(true)
	engine.SetDisplayConfig(core.DisplayCfg{Mode: "quiet"})
	engine.SetReplyFooterEnabled(false)
	if err := sender.Start(engine.ReceiveMessage); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		unblock()
		if err := engine.Stop(); err != nil {
			t.Errorf("engine.Stop: %v", err)
		}
	})

	awaitStart := func(want string) sideChatTurn {
		t.Helper()
		select {
		case turn := <-probe.started:
			if !strings.Contains(turn.prompt, want) {
				t.Fatalf("started prompt %q, want %q", turn.prompt, want)
			}
			return turn
		case <-time.After(5 * time.Second):
			t.Fatalf("task %q did not start", want)
			return sideChatTurn{}
		}
	}
	awaitReply := func(want string) sideChatReply {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case reply := <-sender.replies:
				if strings.Contains(reply.content, want) {
					return reply
				}
			case <-timer.C:
				t.Fatalf("no visible reply containing %q", want)
				return sideChatReply{}
			}
		}
	}

	// Action 1: the ordinary main-chat task starts and remains blocked.
	sendGroupHistoryText(t, p, "main-1", "ou_alice", "main task", "oc_allowed", "", true)
	main := awaitStart("main task")
	// Actions 2-3: two /side-chat tasks both start before the main task is
	// released, proving all three session locks are independent.
	sendGroupHistoryText(t, p, "side-a", "ou_alice", "/side-chat alpha task", "oc_allowed", "", true)
	alpha := awaitStart("alpha task")
	sendGroupHistoryText(t, p, "side-b", "ou_alice", "/side-chat beta task", "oc_allowed", "", true)
	beta := awaitStart("beta task")
	if main.sessionID == alpha.sessionID || main.sessionID == beta.sessionID || alpha.sessionID == beta.sessionID {
		t.Fatalf("main and side chats must have distinct agent sessions: %#v %#v %#v", main, alpha, beta)
	}

	unblock()
	initialReplies := make(map[string]sideChatReply)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for len(initialReplies) < 3 {
		select {
		case reply := <-sender.replies:
			for _, task := range []string{"alpha task", "beta task", "main task"} {
				if strings.Contains(reply.content, task) {
					initialReplies[task] = reply
				}
			}
		case <-timer.C:
			t.Fatalf("initial tasks did not all reply: %#v", initialReplies)
		}
	}
	if reply := initialReplies["alpha task"]; !reply.threaded || reply.sessionKey != "feishu:oc_allowed:root:side-a" {
		t.Fatalf("alpha reply did not create its own topic: %#v", reply)
	}
	if reply := initialReplies["beta task"]; !reply.threaded || reply.sessionKey != "feishu:oc_allowed:root:side-b" {
		t.Fatalf("beta reply did not create its own topic: %#v", reply)
	}
	if reply := initialReplies["main task"]; reply.threaded {
		t.Fatalf("main reply unexpectedly moved into a topic: %#v", reply)
	}

	// Actions 4-6: each topic and the main chat continue their own live agent
	// session, and side-chat text no longer needs another @mention.
	sendGroupHistoryText(t, p, "side-a-2", "ou_alice", "alpha follow-up", "oc_allowed", "side-a", false)
	if turn := awaitStart("alpha follow-up"); turn.sessionID != alpha.sessionID {
		t.Fatalf("alpha continuation changed session: got %q want %q", turn.sessionID, alpha.sessionID)
	}
	awaitReply("alpha follow-up")
	sendGroupHistoryText(t, p, "side-b-2", "ou_alice", "beta follow-up", "oc_allowed", "side-b", false)
	if turn := awaitStart("beta follow-up"); turn.sessionID != beta.sessionID {
		t.Fatalf("beta continuation changed session: got %q want %q", turn.sessionID, beta.sessionID)
	}
	awaitReply("beta follow-up")
	sendGroupHistoryText(t, p, "main-2", "ou_alice", "main follow-up", "oc_allowed", "", true)
	if turn := awaitStart("main follow-up"); turn.sessionID != main.sessionID {
		t.Fatalf("main continuation changed session: got %q want %q", turn.sessionID, main.sessionID)
	}
	awaitReply("main follow-up")

	// Action 7: missing content returns help in the main chat and starts no task.
	sendGroupHistoryText(t, p, "side-usage", "ou_alice", "/side-chat", "oc_allowed", "", true)
	if reply := awaitReply("Usage:"); reply.threaded {
		t.Fatalf("usage-only command must not create a topic: %#v", reply)
	}
	select {
	case turn := <-probe.started:
		t.Fatalf("usage-only command unexpectedly started a task: %#v", turn)
	case <-time.After(150 * time.Millisecond):
	}
}
