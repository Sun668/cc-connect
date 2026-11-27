package feishu

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/chenhg5/cc-connect/core"
)

const sideChatStateVersion = 1

type sideChatState struct {
	Version  int              `json:"version"`
	Sessions map[string]int64 `json:"sessions"`
}

// sideChatStore remembers the Feishu thread roots created by /side-chat.
// Only those roots become isolated when global thread_isolation is disabled,
// so ordinary Feishu replies keep their historical session behavior.
type sideChatStore struct {
	mu       sync.RWMutex
	path     string
	sessions map[string]int64
}

func newSideChatStore(path string) (*sideChatStore, error) {
	store := &sideChatStore{path: path, sessions: make(map[string]int64)}
	if path == "" {
		return store, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return store, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var state sideChatState
	if err := json.Unmarshal(data, &state); err != nil {
		return nil, fmt.Errorf("decode %s: %w", path, err)
	}
	if state.Version != sideChatStateVersion {
		return nil, fmt.Errorf("decode %s: unsupported side-chat state version %d", path, state.Version)
	}
	if state.Sessions != nil {
		store.sessions = state.Sessions
	}
	return store, nil
}

func sideChatStorePath(opts map[string]any, platformName, appID string) string {
	dataDir, _ := opts["cc_data_dir"].(string)
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return ""
	}
	project, _ := opts["cc_project"].(string)
	digest := sha256.Sum256([]byte(strings.TrimSpace(project) + "\x00" + platformName + "\x00" + appID))
	return filepath.Join(dataDir, "side_chats", hex.EncodeToString(digest[:12])+".json")
}

func (s *sideChatStore) Contains(sessionKey string) bool {
	if s == nil || sessionKey == "" {
		return false
	}
	s.mu.RLock()
	_, ok := s.sessions[sessionKey]
	s.mu.RUnlock()
	return ok
}

func (s *sideChatStore) Register(sessionKey string) error {
	if s == nil || sessionKey == "" {
		return fmt.Errorf("side-chat session key is empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.sessions[sessionKey]; exists {
		return nil
	}
	s.sessions[sessionKey] = time.Now().Unix()
	if s.path == "" {
		return nil
	}
	data, err := json.MarshalIndent(sideChatState{Version: sideChatStateVersion, Sessions: s.sessions}, "", "  ")
	if err != nil {
		delete(s.sessions, sessionKey)
		return fmt.Errorf("encode side-chat state: %w", err)
	}
	data = append(data, '\n')
	if err := core.AtomicWriteFile(s.path, data, 0o600); err != nil {
		delete(s.sessions, sessionKey)
		return fmt.Errorf("write side-chat state: %w", err)
	}
	return nil
}

func parseSideChatCommand(text string) (prompt string, matched bool) {
	text = strings.TrimSpace(text)
	const command = "/side-chat"
	if strings.EqualFold(text, command) {
		return "", true
	}
	if len(text) <= len(command) || !strings.EqualFold(text[:len(command)], command) {
		return "", false
	}
	if next := text[len(command)]; next != ' ' && next != '\t' && next != '\n' && next != '\r' {
		return "", false
	}
	return strings.TrimSpace(text[len(command):]), true
}

func (p *Platform) sideChatSessionKey(chatID, rootID string) string {
	if chatID == "" || rootID == "" {
		return ""
	}
	return fmt.Sprintf("%s:%s:root:%s", p.tag(), chatID, rootID)
}

func (p *Platform) isSideChatSessionKey(sessionKey string) bool {
	return p.sideChats != nil && p.sideChats.Contains(sessionKey)
}

func (p *Platform) registerSideChat(chatID, rootID string) (string, error) {
	sessionKey := p.sideChatSessionKey(chatID, rootID)
	if sessionKey == "" {
		return "", fmt.Errorf("%s: side-chat requires chat and root message IDs", p.tag())
	}
	if err := p.sideChats.Register(sessionKey); err != nil {
		return "", fmt.Errorf("%s: register side-chat: %w", p.tag(), err)
	}
	return sessionKey, nil
}

func (p *Platform) isIsolatedThreadSession(sessionKey string) bool {
	return isThreadSessionKey(sessionKey) && (p.threadIsolation || p.isSideChatSessionKey(sessionKey))
}
