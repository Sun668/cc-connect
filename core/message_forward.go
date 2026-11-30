package core

import (
	"fmt"
	"log/slog"
	"strings"
	"sync"
)

// MessageForwardRule describes one deterministic inbound-to-outbound route.
// Platform names are configuration values; the forwarding implementation
// relies only on the target platform capabilities used by
// SendToSessionWithAttachments.
type MessageForwardRule struct {
	FromProject  string
	FromPlatform string
	FromSession  string
	ToProject    string
	ToSession    string
}

// MessageForwardManager routes complete inbound messages between project
// engines. It deliberately does not create a second inbound Message, so a
// forwarded payload cannot recursively trigger another forwarding rule.
type MessageForwardManager struct {
	mu      sync.RWMutex
	rules   []MessageForwardRule
	engines map[string]*Engine
}

// MessageForwardDecision describes how a configured forwarding route handled
// an inbound message. ChatRequested is the explicit escape hatch:
// "/chat <message>" stays on the source engine and ChatContent is sent to its
// agent without the command prefix.
type MessageForwardDecision struct {
	Consumed      bool
	ChatRequested bool
	ChatContent   string
}

func NewMessageForwardManager(rules []MessageForwardRule) *MessageForwardManager {
	return &MessageForwardManager{
		rules:   append([]MessageForwardRule(nil), rules...),
		engines: make(map[string]*Engine),
	}
}

func (m *MessageForwardManager) RegisterEngine(name string, engine *Engine) {
	if m == nil || engine == nil {
		return
	}
	m.mu.Lock()
	m.engines[name] = engine
	m.mu.Unlock()
}

// Forward copies msg to every matching target.
// It is retained as the simple error-only entry point for external callers.
func (m *MessageForwardManager) Forward(sourceProject, sourcePlatform string, msg *Message) error {
	_, err := m.RouteMessage(sourceProject, sourcePlatform, msg)
	return err
}

// ForwardMessage copies msg to every matching target and reports whether the
// message was consumed by a route. Each route is attempted even if another
// route fails, and consumed remains true on delivery failure so routed content
// is never unexpectedly exposed to an agent.
func (m *MessageForwardManager) ForwardMessage(sourceProject, sourcePlatform string, msg *Message) (consumed bool, err error) {
	decision, err := m.RouteMessage(sourceProject, sourcePlatform, msg)
	return decision.Consumed, err
}

// RouteMessage copies the complete message payload to matching targets. A
// matching route reserves "/chat <message>" as an explicit request to bypass
// forwarding and enter the source agent flow.
func (m *MessageForwardManager) RouteMessage(sourceProject, sourcePlatform string, msg *Message) (decision MessageForwardDecision, err error) {
	if m == nil || msg == nil {
		return decision, nil
	}

	m.mu.RLock()
	rules := append([]MessageForwardRule(nil), m.rules...)
	engines := make(map[string]*Engine, len(m.engines))
	for name, engine := range m.engines {
		engines[name] = engine
	}
	m.mu.RUnlock()

	if chatContent, isChatCommand := parseForwardChatCommand(msg.Content); isChatCommand {
		for _, rule := range rules {
			if messageForwardRuleMatches(rule, sourceProject, sourcePlatform, msg.SessionKey) {
				decision.ChatRequested = true
				decision.ChatContent = chatContent
				return decision, nil
			}
		}
	}

	var errs []error
	for _, rule := range rules {
		if !messageForwardRuleMatches(rule, sourceProject, sourcePlatform, msg.SessionKey) {
			continue
		}

		text := msg.Content
		images := msg.Images
		files := msg.Files
		if strings.TrimSpace(text) == "" && len(images) == 0 && len(files) == 0 {
			continue
		}
		decision.Consumed = true

		target := engines[rule.ToProject]
		if target == nil {
			err := fmt.Errorf("message forward: target project %q is not running", rule.ToProject)
			errs = append(errs, err)
			slog.Error("message forward failed",
				"from_project", sourceProject,
				"from_platform", sourcePlatform,
				"to_project", rule.ToProject,
				"to_session", rule.ToSession,
				"error", err,
			)
			continue
		}

		if err := target.SendToSessionWithAttachments(rule.ToSession, text, images, files, nil, false); err != nil {
			wrapped := fmt.Errorf("message forward to project %q session %q: %w", rule.ToProject, rule.ToSession, err)
			errs = append(errs, wrapped)
			slog.Error("message forward failed",
				"from_project", sourceProject,
				"from_platform", sourcePlatform,
				"to_project", rule.ToProject,
				"to_session", rule.ToSession,
				"message_id", msg.MessageID,
				"error", err,
			)
			continue
		}

		slog.Info("message forwarded",
			"from_project", sourceProject,
			"from_platform", sourcePlatform,
			"to_project", rule.ToProject,
			"to_session", rule.ToSession,
			"message_id", msg.MessageID,
			"has_text", strings.TrimSpace(text) != "",
			"images", len(images),
			"files", len(files),
		)
	}
	return decision, joinMessageForwardErrors(errs)
}

func messageForwardRuleMatches(rule MessageForwardRule, sourceProject, sourcePlatform, sourceSession string) bool {
	if rule.FromProject != sourceProject || !strings.EqualFold(rule.FromPlatform, sourcePlatform) {
		return false
	}
	return rule.FromSession == "" || rule.FromSession == sourceSession
}

func parseForwardChatCommand(content string) (string, bool) {
	trimmed := strings.TrimSpace(content)
	if len(trimmed) < len("/chat") || !strings.EqualFold(trimmed[:len("/chat")], "/chat") {
		return "", false
	}
	if len(trimmed) == len("/chat") {
		return "", true
	}
	if !strings.ContainsRune(" \t\r\n", rune(trimmed[len("/chat")])) {
		return "", false
	}
	return strings.TrimSpace(trimmed[len("/chat"):]), true
}

func joinMessageForwardErrors(errs []error) error {
	switch len(errs) {
	case 0:
		return nil
	case 1:
		return errs[0]
	default:
		var parts []string
		for _, err := range errs {
			parts = append(parts, err.Error())
		}
		return fmt.Errorf("multiple message forwarding failures: %s", strings.Join(parts, "; "))
	}
}
