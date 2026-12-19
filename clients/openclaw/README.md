# OpenClaw × mbridge（方案 A）

OpenClaw 插件：每轮用户话之前调用 `POST /v1/bridge/turn`，把模型改到 `group/mb-fast` / `group/mb-balanced` / `group/mb-perf` 之一。与 Claude Code / Pi 插件共用同一套 mbridge 规则与 `/status` 大盘（harness 记为 **`openclaw`**）。

## 前提

- 官方 [magpie](https://github.com/yetone/magpie) 在 `127.0.0.1:3425`
- `mbridge serve` 在 `127.0.0.1:3426`
- OpenClaw 里已配置 `models.providers.magpie`，且模型列表含三档组

## 启用选档（SP13）

把 **主模型** 设成路由组（不是 `mb-native`）：

```json
{
  "agents": {
    "defaults": {
      "model": {
        "primary": "magpie/group/mbridge"
      }
    }
  }
}
```

插件只在 primary 为 `group/mbridge`（可带 `[1m]` 后缀）时介入；失败时 **不改 model**（与 Pi 插件一致）。

## 安装

```bash
cd clients/openclaw
openclaw plugins install --link . --force
openclaw plugins enable mbridge-openclaw
```

在 `openclaw.json` 里允许会话 hook：

```json
{
  "plugins": {
    "entries": {
      "mbridge-openclaw": {
        "enabled": true,
        "hooks": { "allowConversationAccess": true },
        "config": {
          "mbridgeUrl": "http://127.0.0.1:3426",
          "providerId": "magpie",
          "routingModelId": "group/mbridge"
        }
      }
    }
  }
}
```

重启 Gateway 后发一条消息，在 `http://127.0.0.1:3426/status` 的「最近判档」里应出现 `openclaw · main`。

## 配置

| 字段 | 默认 | 说明 |
|------|------|------|
| `mbridgeUrl` | `http://127.0.0.1:3426` | 也可用 `MBRIDGE_URL` |
| `providerId` | `magpie` | OpenClaw provider id |
| `routingModelId` | `group/mbridge` | 仅当 session 用这个 routing 模型时才自动选档 |

## 行为细节

- 每个 `/turn` 都带 OpenClaw 的 `runId` 作为 `turn_id`（没有就现生成一个），mbridge 日志里一轮只对应一个 id。
- `after_tool_call` 统计本轮工具调用数与失败数（事件带 `error` 即算失败），随下一次 `/turn` 上报，供 mbridge 的 R3 工具规则升档。
- 会话状态只在内存里，最多保留最近 200 个 session（cron 的 isolated 会话每次都是新的）。
- 失败原因写进 gateway 日志：`the classifier did not answer in time` / `mbridge is not reachable` / `mbridge answered with an error`。

## 开发

```sh
bun test      # index.test.ts：假网关下的选档、工具失败上报、非路由模型静默
```

## 后续（未做）

- `POST /v1/bridge/review` 轮末复核（`review.mode` 仍为 off）
- `manual_model_switch` feedback
