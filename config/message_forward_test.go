package config

import (
	"strings"
	"testing"
)

const messageForwardProjectsFixture = `
[[projects]]
name = "source"
[projects.agent]
type = "codex"
[[projects.platforms]]
type = "feishu"

[[projects]]
name = "target"
[projects.agent]
type = "codex"
[[projects.platforms]]
type = "weixin"
`

func TestLoadMessageForwardConfig(t *testing.T) {
	path := writeConfigFixture(t, `
[message_forward]
enabled = true

[[message_forward.rules]]
from_project = "source"
from_platform = "feishu"
from_session = "feishu:chat:user"
to_project = "target"
to_session = "weixin:dm:user@im.wechat"
text = false
images = true
files = true
forward_only = true
`+messageForwardProjectsFixture)

	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.MessageForward.Enabled || len(cfg.MessageForward.Rules) != 1 {
		t.Fatalf("MessageForward = %#v", cfg.MessageForward)
	}
	rule := cfg.MessageForward.Rules[0]
	if rule.FromProject != "source" || rule.FromPlatform != "feishu" || rule.FromSession != "feishu:chat:user" || rule.ToProject != "target" || rule.ToSession != "weixin:dm:user@im.wechat" {
		t.Fatalf("rule = %#v", rule)
	}
	if rule.Text || !rule.Images || !rule.Files || !rule.ForwardOnly {
		t.Fatalf("payload switches = text:%t images:%t files:%t forward_only:%t", rule.Text, rule.Images, rule.Files, rule.ForwardOnly)
	}
}

func TestLoadRejectsInvalidEnabledMessageForwardConfig(t *testing.T) {
	tests := []struct {
		name    string
		forward string
		want    string
	}{
		{
			name:    "no rules",
			forward: "[message_forward]\nenabled = true\n",
			want:    "requires at least one",
		},
		{
			name: "no payload types",
			forward: `[message_forward]
enabled = true
[[message_forward.rules]]
from_project = "source"
from_platform = "feishu"
to_project = "target"
to_session = "weixin:dm:user@im.wechat"
`,
			want: "must enable at least one",
		},
		{
			name: "unknown source platform",
			forward: `[message_forward]
enabled = true
[[message_forward.rules]]
from_project = "source"
from_platform = "telegram"
to_project = "target"
to_session = "weixin:dm:user@im.wechat"
files = true
`,
			want: "is not configured in project",
		},
		{
			name: "target session platform mismatch",
			forward: `[message_forward]
enabled = true
[[message_forward.rules]]
from_project = "source"
from_platform = "feishu"
to_project = "target"
to_session = "telegram:chat"
files = true
`,
			want: "to_session targets platform",
		},
		{
			name: "source session platform mismatch",
			forward: `[message_forward]
enabled = true
[[message_forward.rules]]
from_project = "source"
from_platform = "feishu"
from_session = "weixin:dm:user@im.wechat"
to_project = "target"
to_session = "weixin:dm:user@im.wechat"
files = true
`,
			want: "from_session targets platform",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfigFixture(t, tt.forward+messageForwardProjectsFixture)
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Load() error = %v, want contains %q", err, tt.want)
			}
		})
	}
}

func TestDisabledMessageForwardConfigDoesNotActivateOrRequireRules(t *testing.T) {
	path := writeConfigFixture(t, "[message_forward]\nenabled = false\n"+messageForwardProjectsFixture)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.MessageForward.Enabled {
		t.Fatal("MessageForward.Enabled = true, want false")
	}
}
