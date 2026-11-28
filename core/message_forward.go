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
	Text         bool
	Images       bool
	Files        bool
	ForwardOnly  bool
}

// MessageForwardManager routes selected inbound payloads between project
// engines. It deliberately does not create a second inbound Message, so a
// forwarded payload cannot recursively trigger another forwarding rule.
type MessageForwardManager struct {
	mu      sync.RWMutex
	rules   []MessageForwardRule
	engines map[string]*Engine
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

// Forward copies the configured portions of msg to every matching target.
// It is retained as the simple error-only entry point for external callers.
func (m *MessageForwardManager) Forward(sourceProject, sourcePlatform string, msg *Message) error {
	_, err := m.ForwardMessage(sourceProject, sourcePlatform, msg)
	return err
}

// ForwardMessage copies the configured portions of msg to every matching
// target and reports whether a matching rule requested forward-only handling.
// ForwardOnly becomes true only when the rule selected a non-empty payload;
// plain text therefore continues to the agent under a files-only rule. Each
// rule is attempted even if another rule fails, and ForwardOnly remains true
// on delivery failure so user files are never unexpectedly exposed to an agent.
func (m *MessageForwardManager) ForwardMessage(sourceProject, sourcePlatform string, msg *Message) (forwardOnly bool, err error) {
	if m == nil || msg == nil {
		return false, nil
	}

	m.mu.RLock()
	rules := append([]MessageForwardRule(nil), m.rules...)
	engines := make(map[string]*Engine, len(m.engines))
	for name, engine := range m.engines {
		engines[name] = engine
	}
	m.mu.RUnlock()

	var errs []error
	for _, rule := range rules {
		if rule.FromProject != sourceProject || !strings.EqualFold(rule.FromPlatform, sourcePlatform) {
			continue
		}
		if rule.FromSession != "" && rule.FromSession != msg.SessionKey {
			continue
		}

		var text string
		if rule.Text {
			text = msg.Content
		}
		var images []ImageAttachment
		if rule.Images {
			images = msg.Images
		}
		var files []FileAttachment
		if rule.Files {
			files = msg.Files
		}
		if strings.TrimSpace(text) == "" && len(images) == 0 && len(files) == 0 {
			continue
		}
		if rule.ForwardOnly {
			forwardOnly = true
		}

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
			"forward_only", rule.ForwardOnly,
			"has_text", strings.TrimSpace(text) != "",
			"images", len(images),
			"files", len(files),
		)
	}
	return forwardOnly, joinMessageForwardErrors(errs)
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
