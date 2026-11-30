# 跨平台消息转发安装与配置

本文说明如何安装包含 `message_forward` 功能的 cc-connect，并配置微信 clawbot 与指定飞书群聊之间的双向消息转发。

配置完成后可以实现：

- 指定飞书会话中的文本、图片和文件直接转发到指定微信会话。
- 指定微信会话中的文本、图片和文件直接转发到指定飞书会话。
- 匹配路由的消息固定直接转发，不触发源项目的 Agent，无需额外开关。
- 在匹配的会话中使用 `/chat <内容>`，可让该条消息不转发，显式进入本侧 Agent 对话。
- 未匹配 `from_session` 的其他会话仍按原流程交给 Agent。
- 转发使用主动发送，不会重新生成入站消息，因此双向规则不会形成循环。

## 1. 前置条件

- Go 1.25 或更高版本。
- 已安装并登录需要使用的 Agent，例如 Codex。
- 一个可用的飞书机器人。
- 一个已完成扫码或 Token 绑定的微信个人号 ilink 机器人。

飞书和微信平台的详细准备过程分别参见：

- [飞书接入指南](feishu.md)
- [微信个人号接入指南](weixin.md)

## 2. 从源码构建

在该功能正式发布到 npm、Homebrew 或 GitHub Releases 之前，需要从包含此功能的源码分支构建：

```bash
git clone https://github.com/chenhg5/cc-connect.git
cd cc-connect
git checkout <包含-message_forward-功能的分支或提交>

go version
make build-noweb AGENTS=codex PLATFORMS_INCLUDE=feishu,weixin
./cc-connect --version
```

如果需要 Web 管理界面，使用 `make build` 代替 `make build-noweb`。

将生成的二进制安装到 `PATH` 中。例如安装到当前用户目录：

```bash
mkdir -p "$HOME/.local/bin"
install -m 0755 ./cc-connect "$HOME/.local/bin/cc-connect"
export PATH="$HOME/.local/bin:$PATH"
```

请把上面的 `PATH` 设置加入 `~/.zshrc` 或 `~/.bashrc`。如果机器上已经安装过 cc-connect，先运行 `command -v cc-connect` 确认实际使用的二进制路径，避免启动旧版本。

## 3. 配置两个项目

cc-connect 默认读取 `~/.cc-connect/config.toml`。下面只展示与本功能相关的最小结构；平台凭证和 Agent 参数请替换为自己的值。

```toml
attachment_send = "on"

[[projects]]
name = "feishu-project"

[projects.agent]
type = "codex"

[projects.agent.options]
work_dir = "/absolute/path/to/workspace"

[[projects.platforms]]
type = "feishu"

[projects.platforms.options]
app_id = "cli_xxx"
app_secret = "xxx"

[[projects]]
name = "weixin-bridge"

[projects.agent]
type = "codex"

[projects.agent.options]
work_dir = "/absolute/path/to/workspace"

[[projects.platforms]]
type = "weixin"

[projects.platforms.options]
token = "xxx"
allow_from = "your-user-id@im.wechat"
```

也可以使用 CLI 完成平台绑定：

```bash
cc-connect feishu setup --project feishu-project
cc-connect weixin setup --project weixin-bridge
```

微信绑定完成后，应先启动 cc-connect，再从微信给机器人发送一条消息。这样 cc-connect 才能缓存主动发送文件所需的 `context_token`。

## 4. 获取 Session Key

分别在目标飞书群和微信机器人私聊中发送：

```text
/whoami
```

回复中会包含完整的 `Session Key`。直接复制完整值，不要只复制 User ID。

常见格式如下：

```text
飞书群聊：feishu:<chat_id>:<user_open_id>
微信私聊：weixin:dm:<user_id>@im.wechat
```

`from_session` 和 `to_session` 使用相同的 Session Key 规则。两者看起来不同，是因为飞书与微信的平台会话结构不同。

## 5. 配置双向消息转发

将以下内容加入 `config.toml`，并替换项目名和两个 Session Key：

```toml
# 飞书指定会话 -> 微信指定会话
[[message_forward.rules]]
from_project = "feishu-project"
from_platform = "feishu"
from_session = "feishu:<chat_id>:<user_open_id>"
to_project = "weixin-bridge"
to_session = "weixin:dm:<user_id>@im.wechat"

# 微信指定会话 -> 飞书指定会话
[[message_forward.rules]]
from_project = "weixin-bridge"
from_platform = "weixin"
from_session = "weixin:dm:<user_id>@im.wechat"
to_project = "feishu-project"
to_session = "feishu:<chat_id>:<user_open_id>"
```

字段含义：

| 字段 | 说明 |
|---|---|
| `from_project` | 接收入站消息的 cc-connect 项目 |
| `from_platform` | 来源平台类型 |
| `from_session` | 可选的精确来源会话；省略后会匹配该项目和平台的所有会话 |
| `to_project` | 执行主动发送的目标项目 |
| `to_session` | 完整的目标 Session Key，平台类型包含在该值的前缀中 |

匹配规则后，文本、图片和文件都会直接转发，不会启动 Codex，也无需其他行为开关。需要与本侧 Agent 对话时发送 `/chat <内容>`；cc-connect 会去掉 `/chat` 前缀，将剩余内容交给 Agent，并且不会把该条消息或附件转发到另一端。只发送 `/chat` 会返回用法提示。即使目标投递失败，匹配的普通消息仍会被转发流程消费，不会意外进入 Agent。

## 6. 安装并启动守护进程

首次安装：

```bash
cc-connect daemon install --config ~/.cc-connect/config.toml
```

已安装服务时，修改配置或替换二进制后重启：

```bash
cc-connect daemon restart
cc-connect daemon status
cc-connect daemon logs -n 100
```

正常启动时日志应包含类似内容：

```text
message forwarding enabled rules=2
platform ready project=feishu-project platform=feishu
platform ready project=weixin-bridge platform=weixin
```

## 7. 验证

依次执行以下测试：

1. 在配置的飞书会话发送普通文本或文件：微信应收到，飞书侧 Codex 不应处理该消息。
2. 在配置的飞书会话发送 `/chat 请总结刚才的内容`：微信不应收到该命令，飞书侧 Codex 应收到“请总结刚才的内容”。
3. 在另一个飞书会话发送消息：微信不应收到，消息应按原流程进入该会话的 Agent。
4. 在配置的微信会话发送普通文本或文件：目标飞书会话应收到，微信侧 Agent 不应处理该消息。
5. 在配置的微信会话发送 `/chat <内容>`：该条消息应只进入微信侧 Agent。
6. 确认每条消息只投递一次，没有飞书和微信之间的往返循环。

成功转发时日志会出现：

```text
message forwarded
message consumed by forwarding rule
```

## 8. 常见问题

### 微信收不到主动发送的文件

先从目标微信账号给机器人发送一条消息，确保 `context_token` 已缓存；同时检查 `allow_from`、Token 和 ilink 登录状态。

### 消息被转发后仍触发 Codex

检查入站 Session Key 是否与 `from_session` 完全一致。匹配规则的消息固定只转发，不存在额外的默认转发开关。

### 其他飞书群的消息也被转发

确认规则没有省略 `from_session`。省略该字段表示匹配同一来源项目和平台下的所有会话。

### 配置启动失败

检查以下内容：

- 至少配置一条 `[[message_forward.rules]]`；存在规则即启用转发。
- `from_project` 和 `to_project` 都已在 `[[projects]]` 中定义。
- `from_session` 的平台前缀与 `from_platform` 一致。
- `to_session` 的平台已配置在 `to_project` 中。
- 转发附件时没有设置 `attachment_send = "off"`。

可以使用以下命令持续观察日志：

```bash
cc-connect daemon logs -f
```
