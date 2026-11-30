package core

import (
	"fmt"
	"testing"
)

type messageForwardTargetPlatform struct {
	*stubMediaPlatform
	reconstructed []string
}

func newMessageForwardTargetPlatform(name string) *messageForwardTargetPlatform {
	return &messageForwardTargetPlatform{
		stubMediaPlatform: &stubMediaPlatform{stubPlatformEngine: stubPlatformEngine{n: name}},
	}
}

func (p *messageForwardTargetPlatform) ReconstructReplyCtx(sessionKey string) (any, error) {
	if sessionKey == "" {
		return nil, fmt.Errorf("empty session key")
	}
	p.reconstructed = append(p.reconstructed, sessionKey)
	return "forward:" + sessionKey, nil
}

func TestMessageForwardManager_ForwardsCompletePayloadAcrossProjects(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		ToProject:    "target",
		ToSession:    "weixin:dm:user@im.wechat",
	}})
	manager.RegisterEngine("target", targetEngine)

	msg := &Message{
		MessageID: "m1",
		Content:   "forward this",
		Images:    []ImageAttachment{{FileName: "shot.png", MimeType: "image/png", Data: []byte("image")}},
		Files:     []FileAttachment{{FileName: "report.pdf", MimeType: "application/pdf", Data: []byte("file")}},
	}
	consumed, err := manager.ForwardMessage("source", "FEISHU", msg)
	if err != nil || !consumed {
		t.Fatalf("ForwardMessage() = (%t, %v), want (true, nil)", consumed, err)
	}

	if got := targetPlatform.getSent(); len(got) != 1 || got[0] != "forward this" {
		t.Fatalf("target text = %#v, want forwarded text", got)
	}
	if len(targetPlatform.images) != 1 || targetPlatform.images[0].FileName != "shot.png" || string(targetPlatform.images[0].Data) != "image" {
		t.Fatalf("target images = %#v", targetPlatform.images)
	}
	if len(targetPlatform.files) != 1 || targetPlatform.files[0].FileName != "report.pdf" || string(targetPlatform.files[0].Data) != "file" {
		t.Fatalf("target files = %#v", targetPlatform.files)
	}
	if len(targetPlatform.reconstructed) != 1 || targetPlatform.reconstructed[0] != "weixin:dm:user@im.wechat" {
		t.Fatalf("reconstructed sessions = %#v", targetPlatform.reconstructed)
	}
}

func TestMessageForwardManager_RespectsSourceFilters(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		FromSession:  "feishu:bridge:user",
		ToProject:    "target",
		ToSession:    "weixin:dm:user@im.wechat",
	}})
	manager.RegisterEngine("target", targetEngine)

	for _, tc := range []struct {
		project, platform, session string
	}{
		{"other-source", "feishu", "feishu:bridge:user"},
		{"source", "telegram", "feishu:bridge:user"},
		{"source", "feishu", "feishu:other:user"},
	} {
		consumed, err := manager.ForwardMessage(tc.project, tc.platform, &Message{SessionKey: tc.session, Content: "must stay local"})
		if err != nil || consumed {
			t.Fatalf("ForwardMessage(%q, %q, %q) = (%t, %v), want (false, nil)", tc.project, tc.platform, tc.session, consumed, err)
		}
	}
	if got := targetPlatform.getSent(); len(got) != 0 {
		t.Fatalf("mismatched routes forwarded text: %#v", got)
	}
}

func TestMessageForwardManager_MissingTargetConsumesAndReturnsError(t *testing.T) {
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject: "source", FromPlatform: "feishu",
		ToProject: "missing", ToSession: "weixin:dm:user@im.wechat",
	}})
	consumed, err := manager.ForwardMessage("source", "feishu", &Message{Content: "private"})
	if err == nil || !consumed {
		t.Fatalf("ForwardMessage() = (%t, %v), want (true, error)", consumed, err)
	}
}

func TestMessageForwardManager_ChatCommandBypassesMatchingRoute(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject: "source", FromPlatform: "feishu", FromSession: "feishu:bridge:user",
		ToProject: "target", ToSession: "weixin:dm:user@im.wechat",
	}})
	manager.RegisterEngine("target", targetEngine)

	decision, err := manager.RouteMessage("source", "feishu", &Message{
		SessionKey: "feishu:bridge:user",
		Content:    "/CHAT   explain this file",
		Files:      []FileAttachment{{FileName: "private.txt", Data: []byte("private")}},
	})
	if err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if !decision.ChatRequested || decision.ChatContent != "explain this file" || decision.Consumed {
		t.Fatalf("decision = %#v, want chat request with stripped content", decision)
	}
	if got := targetPlatform.getSent(); len(got) != 0 {
		t.Fatalf("chat command text was forwarded: %#v", got)
	}
	if len(targetPlatform.files) != 0 {
		t.Fatalf("chat command attachment was forwarded: %#v", targetPlatform.files)
	}
}

func TestMessageForwardManager_ChatCommandRequiresMatchingRoute(t *testing.T) {
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject: "source", FromPlatform: "feishu", FromSession: "feishu:bridge:user",
		ToProject: "target", ToSession: "weixin:dm:user@im.wechat",
	}})
	decision, err := manager.RouteMessage("source", "feishu", &Message{
		SessionKey: "feishu:other:user", Content: "/chat local question",
	})
	if err != nil {
		t.Fatalf("RouteMessage() error = %v", err)
	}
	if decision.ChatRequested || decision.Consumed {
		t.Fatalf("decision = %#v, want unmatched message untouched", decision)
	}
}

func TestParseForwardChatCommandRejectsLookalikes(t *testing.T) {
	for _, content := range []string{"chat hello", "/chatty hello", "/chat-agent hello"} {
		if got, ok := parseForwardChatCommand(content); ok {
			t.Fatalf("parseForwardChatCommand(%q) = (%q, true), want no match", content, got)
		}
	}
}
