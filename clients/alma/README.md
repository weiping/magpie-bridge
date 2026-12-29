# Alma × mbridge（钩子预选档）

Alma 的插件钩子改不了模型（`chat.params.transform` 只放行 temperature、topP、topK、maxTokens），所以这个插件不走改写：发送前先问 mbridge 要这一轮的档位，mbridge 的代理在请求到达时套用。Alma 照常发它的 `group/mbridge` 请求，档位由 mbridge 换。

## 前提

- magpie 在 `127.0.0.1:3425`，mbridge serve 在 `127.0.0.1:3426`（`mbridge router init` 已跑过）。
- Alma ≥ 0.4。装过 [billion-context](https://github.com/ranxianglei/billion-context) 时插件自动沿用它的 `http://127.0.0.1:8787/bili/` 通道，上下文压缩不丢。

## 安装

```sh
# 1. Alma 里加一个指向 mbridge 的 provider（原来的 magpie provider 不动）
curl -s -X POST http://localhost:23001/api/providers -H 'content-type: application/json' -d '{
  "id": "mbridge", "name": "Magpie Bridge", "type": "custom", "apiFormat": "openai-chat",
  "icon": "magpie", "apiKey": "magpie-alma",
  "baseURL": "http://127.0.0.1:8787/bili/http://127.0.0.1:3426/v1",
  "enabled": true, "models": ["group/mbridge"]}'
# 没装 billion-context 时 baseURL 用 http://127.0.0.1:3426/v1

# 2. 装插件
mkdir -p ~/.config/alma/plugins/mbridge
cp clients/alma/manifest.json clients/alma/main.ts ~/.config/alma/plugins/mbridge/
curl -fsS -X POST http://localhost:23001/api/plugins/refresh | head -c 200

# 3. 把会话（或默认模型）切到 mbridge
alma model set mbridge:group/mbridge
```

Settings → Plugins 里给 mbridge 插件允许 `chat:read` 和 `network:localhost`。

## 它做了什么

- **`chat.message.willSend`**：这轮的模型是 `group/mbridge` 时，带上上一轮的回答和工具统计调 `POST /v1/bridge/turn`（`store_hint: true`），把档位和难度留在 mbridge；请求随后到达代理，代理按 hint 改写到 `group/mb-<档>`（配了难度组时是 `…-difficulty-<难度>` 包装组）。mbridge 没答上（超时、停了）就静默：代理自己分类，请求照常。
- **`chat.message.didReceive`**：记下回答，轮末发给 `POST /v1/bridge/review`（复核关闭时 mbridge 直接丢掉，零成本）。
- **`tool.didExecute` / `tool.onError`**：数工具调用和失败，喂 R3 的工具升档规则；子代理（`sessionId` 是 `subagent:`）不数。
- **状态栏**：显示当前线程的档位（配了难度组时连难度一起），悬停看包装组和判档原因。
- 会话换出 `group/mbridge` 时给 mbridge 报 `manual_model_switch`，之后不再管这个线程。

## mbridge 侧配合（v0.5.7 起）

- harness 名 `alma`。Alma 在线上不发轮次 id，而且把用户的原话包在 `[Context: …]` 和 `[Message sent-at: …]` 里，所以 `alma` 的 hint 按会话取（每线程一条，新的换旧的），不按提示词哈希。
- 发送前的自动压缩和这个会话共用线程 id：Alma 的两条压缩提示词（`Here is the full conversation to compact.`、`Merge the previous summary…`）不消耗 hint，并计入 R9 压缩档。
- `wire.StripInjected` 顺带剥掉 Alma 的 `[Message sent-at: …]` 前缀行，分类器看到的是用户的原话。

## 已知限制

- Alma 的子代理（`thread:subagent:uuid`）走的是网关路径，由代理自己判档，不带插件 hint。
- `reasoning_effort` 沿请求原样转发；`group/mbridge` 在 magpie 只报 `low/persistent`，想用高档推理就别选这个模型。
- 首轮（插件刚装、Alma 没重启过）没有上一轮回答可带，`previous_answer` 从线程历史取一次。
