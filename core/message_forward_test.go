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

func TestMessageForwardManager_ForwardsSelectedPayloadAcrossProjects(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		ToProject:    "target",
		ToSession:    "weixin:dm:user@im.wechat",
		Text:         true,
		Images:       true,
		Files:        true,
	}})
	manager.RegisterEngine("target", targetEngine)

	msg := &Message{
		MessageID: "m1",
		Content:   "forward this",
		Images:    []ImageAttachment{{FileName: "shot.png", MimeType: "image/png", Data: []byte("image")}},
		Files:     []FileAttachment{{FileName: "report.pdf", MimeType: "application/pdf", Data: []byte("file")}},
	}
	if err := manager.Forward("source", "FEISHU", msg); err != nil {
		t.Fatalf("Forward() error = %v", err)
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

func TestMessageForwardManager_RespectsPayloadAndSourceFilters(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		ToProject:    "target",
		ToSession:    "weixin:dm:user@im.wechat",
		Files:        true,
	}})
	manager.RegisterEngine("target", targetEngine)

	msg := &Message{
		Content: "must not be copied",
		Images:  []ImageAttachment{{FileName: "must-not-copy.png", Data: []byte("image")}},
		Files:   []FileAttachment{{FileName: "copy.txt", Data: []byte("file")}},
	}
	if err := manager.Forward("other-source", "feishu", msg); err != nil {
		t.Fatalf("mismatched source Forward() error = %v", err)
	}
	if err := manager.Forward("source", "telegram", msg); err != nil {
		t.Fatalf("mismatched platform Forward() error = %v", err)
	}
	if len(targetPlatform.files) != 0 {
		t.Fatalf("mismatched routes forwarded files: %#v", targetPlatform.files)
	}

	if err := manager.Forward("source", "feishu", msg); err != nil {
		t.Fatalf("matching Forward() error = %v", err)
	}
	if got := targetPlatform.getSent(); len(got) != 0 {
		t.Fatalf("text unexpectedly forwarded: %#v", got)
	}
	if len(targetPlatform.images) != 0 {
		t.Fatalf("images unexpectedly forwarded: %#v", targetPlatform.images)
	}
	if len(targetPlatform.files) != 1 || targetPlatform.files[0].FileName != "copy.txt" {
		t.Fatalf("target files = %#v", targetPlatform.files)
	}
}

func TestMessageForwardManager_MissingTargetReturnsError(t *testing.T) {
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		ToProject:    "missing",
		ToSession:    "weixin:dm:user@im.wechat",
		Files:        true,
	}})
	err := manager.Forward("source", "feishu", &Message{Files: []FileAttachment{{FileName: "x.txt", Data: []byte("x")}}})
	if err == nil {
		t.Fatal("Forward() error = nil, want missing target error")
	}
}

func TestMessageForwardManager_FromSessionAndForwardOnly(t *testing.T) {
	targetPlatform := newMessageForwardTargetPlatform("weixin")
	targetEngine := NewEngine("target", &stubAgent{}, []Platform{targetPlatform}, "", LangEnglish)
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		FromSession:  "feishu:bridge:user",
		ToProject:    "target",
		ToSession:    "weixin:dm:user@im.wechat",
		Files:        true,
		ForwardOnly:  true,
	}})
	manager.RegisterEngine("target", targetEngine)

	forwardOnly, err := manager.ForwardMessage("source", "feishu", &Message{
		SessionKey: "feishu:other:user",
		Files:      []FileAttachment{{FileName: "other.txt", Data: []byte("other")}},
	})
	if err != nil || forwardOnly {
		t.Fatalf("other session ForwardMessage() = (%t, %v), want (false, nil)", forwardOnly, err)
	}
	if len(targetPlatform.files) != 0 {
		t.Fatalf("other session forwarded files: %#v", targetPlatform.files)
	}

	forwardOnly, err = manager.ForwardMessage("source", "feishu", &Message{
		SessionKey: "feishu:bridge:user",
		Content:    "ordinary text",
	})
	if err != nil || forwardOnly {
		t.Fatalf("text-only ForwardMessage() = (%t, %v), want (false, nil)", forwardOnly, err)
	}

	forwardOnly, err = manager.ForwardMessage("source", "feishu", &Message{
		SessionKey: "feishu:bridge:user",
		Files:      []FileAttachment{{FileName: "bridge.txt", Data: []byte("bridge")}},
	})
	if err != nil || !forwardOnly {
		t.Fatalf("matching file ForwardMessage() = (%t, %v), want (true, nil)", forwardOnly, err)
	}
	if len(targetPlatform.files) != 1 || targetPlatform.files[0].FileName != "bridge.txt" {
		t.Fatalf("matching session files = %#v", targetPlatform.files)
	}
}

func TestMessageForwardManager_ForwardOnlySurvivesDeliveryFailure(t *testing.T) {
	manager := NewMessageForwardManager([]MessageForwardRule{{
		FromProject:  "source",
		FromPlatform: "feishu",
		FromSession:  "feishu:bridge:user",
		ToProject:    "missing",
		ToSession:    "weixin:dm:user@im.wechat",
		Files:        true,
		ForwardOnly:  true,
	}})
	forwardOnly, err := manager.ForwardMessage("source", "feishu", &Message{
		SessionKey: "feishu:bridge:user",
		Files:      []FileAttachment{{FileName: "private.txt", Data: []byte("private")}},
	})
	if err == nil || !forwardOnly {
		t.Fatalf("ForwardMessage() = (%t, %v), want (true, error)", forwardOnly, err)
	}
}
