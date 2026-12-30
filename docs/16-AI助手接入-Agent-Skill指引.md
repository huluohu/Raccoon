# 16 · AI 助手接入（Agent Skill 指引）

> 把浣熊交给 AI 助手（Claude / 其他 Agent）代管：提交下载、盯进度、取回文件。
> 全部能力经 `rc` CLI（HTTP API 薄壳）完成——单一任务系统在 Agent 入口同样成立，
> Bot 不需要知道浣熊内部长什么样。

## 前置

1. 服务已运行（默认 `http://127.0.0.1:8530`）；
2. 在「设置 → API 令牌」签发一枚 scope=3（读写）令牌；
3. 一次性登录：

```bash
rc login --server http://127.0.0.1:8530 --token <令牌>
```

## 核心命令（Agent 最常用的五条）

```bash
# 提交（支持批量：多个链接一次入队；--no-preview 跳过预览直接下）
rc add "https://www.bilibili.com/video/BV..." --quality 1080p --no-preview

# 盯进度（--jsonl 每行一个 JSON，适合逐行解析）
rc list --jsonl
rc status <task-id>          # 单任务详情（含速度/剩余时间/错误与建议）

# 取回产物到本机目录
rc files <task-id> --save ./downloads

# 出错处理：先看错误与建议，再决定重试或换通道
rc status <task-id>          # error_code / fix_hint 字段给出下一步
# 换 115 离线通道重试（媒体流直连不通时的出路）
curl -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"kind":"n115"}' http://127.0.0.1:8530/api/v1/tasks/<id>/retry
```

## Agent 行为约定（建议写进 Skill 的规则）

- **提交前不猜测可下性**：把链接原样交给 `rc add`，失败原因由错误码翻译
  （`NET_TIMEOUT`=网络类可重试、`AUTH_REQUIRED`=缺凭据、`FORMAT_UNAVAILABLE`=换清晰度）。
- **轮询节奏**：`rc list --jsonl` 每 30s 一次足够；`--follow` 只用于用户明确「盯着看」。
- **重试纪律**：`NET_TIMEOUT` 类失败等自动重试耗尽（默认 3 次、退避 30s/2m/10m）再介入；
  介入优先级：立即重试 → 配代理 → 换 115 通道。
- **诚实报告**：`success_rate=null` 显示「—」，不要替用户编 0% 或 100%。

## JSON 契约速查

| 命令 | 字段要点 |
| --- | --- |
| `rc list --jsonl` | 每行一个任务对象：`id/status/progress/speed_bps/title` |
| `rc status <id> --json` | 含 `error_code/error_message/fix_hint/route_path/attempt/max_attempts` |
| `rc files <id> --json` | 产物数组：`id/path/size/kind`（`--save` 前先看尺寸） |

## 安全边界

- 令牌 scope 最小化（只读场景用 scope=1）；
- Agent 不应触碰 `config set`（服务行为变更留给人工）；
- webhook（`notify.webhook_url`）可以把任务终态推给 Agent 的接收端，替代轮询。

## MCP 接入（rc mcp）

> MCP（Model Context Protocol）是 Claude Desktop 等 MCP 客户端的标准接入协议。
> `rc mcp` 把上面这套 CLI 能力包装成 MCP 服务器：stdio 传输、JSON-RPC 2.0，
> 工具面与 HTTP API 同源（单一任务系统不变，docs/01 §5.1）。

### Claude Desktop 配置（`claude_desktop_config.json`）

```json
{
  "mcpServers": {
    "raccoon": {
      "command": "/path/to/rc",
      "args": ["mcp"],
      "env": {}
    }
  }
}
```

连接信息复用 `rc login` 的落盘配置（`~/.config/raccoon/credentials.json`）；
也可在 args 里显式指定：`rc mcp --server http://192.168.1.20:8530 --token rc_xxx`。

### 工具面（6 个）

| 工具 | 参数 | 说明 |
| --- | --- | --- |
| `raccoon_add` | `url`（必填）、`quality?`、`convert_to?`（mp4/mp3） | 提交下载任务 |
| `raccoon_list` | `status?`、`limit?`（默认 20） | 最近任务列表 |
| `raccoon_status` | `task_id` | 单任务详情（含错误与修复建议） |
| `raccoon_files` | `task_id` | 产物文件列表 |
| `raccoon_retry` | `task_id`、`kind?`（qb / n115 / download，换通道重试） | 重试失败 / 取消的任务 |
| `raccoon_cancel` | `task_id` | 取消进行中的任务（异步生效：等待中的任务稍后转 cancelled） |

行为约定与上面的 Agent 纪律一致：不猜测可下性、轮询 ≥30s、重试先看错误码。

## 远程 MCP（Streamable HTTP）与 Muse 接入

> `rc mcp` 是 stdio 传输，只适用于**与浣熊同一台机器**的 MCP 客户端。Muse（Meta 的 AI
> 助手）一类产品的智能体跑在厂商云端，只能用 Streamable HTTP 回调**公网 HTTPS** 地址
> （内网、本机地址连不上），用不了 stdio。浣熊因此在服务端直接提供远程 MCP 端点，
> 协议核心与工具面和 `rc mcp` 共用一份（`internal/mcpserver`）。

### 端点

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/mcp`（别名 `/api/v1/mcp`） | JSON-RPC 2.0；单条消息或数组批量；全是 notification 时 202 |
| GET | `/mcp` | 405（不提供服务器推流） |
| DELETE | `/mcp` | 200（无状态） |

- 鉴权 = API Token。认 `Authorization: Bearer <t>` / `Authorization: <t>` / `X-API-Key` /
  `Api-Key`，以及任一值为合法令牌形态的请求头（Muse 注入 API Key 的头名没有公开文档；
  宽容只在「从哪个头取值」，值仍要哈希命中）。
- 权限按工具粒度：`raccoon_add/retry/cancel` 需 write，其余需 read；`tools/list` 只列有权限的工具。
- `raccoon_add` 走与 REST 创建完全相同的闸门（两层 SSRF + 引擎自检/白名单），进程内直达
  任务系统；任务以 api 来源 + `source_ref` 前缀 `muse:<令牌ID>` 归因，不判重。

### 用户接入步骤（连接页「Muse」卡片）

0. **前置**：浣熊已部署运行（docs/17），且**公网 HTTPS 可达**（域名 + 有效证书 + 反代到浣熊
   端口；内网 / 非 HTTPS 地址 Muse 的云端连不上，服务端评估也会拒）。
1. 「设置 → 服务 → 公网地址」→ 填**浣熊公网地址**（`https://域名[:端口]`）。
2. 「连接 Muse」→ 签发专用令牌（读写、永不过期、可随时撤销；明文只此一次），抽屉里给出三样
   东西：接入地址、给 Muse 的一句话（含真实地址）、令牌。
3. 在 Muse 对话里粘贴那句话（要它为该地址创建 Custom Connector，Transport: Streamable HTTP,
   Auth: API key），Muse 弹出 API Key 输入框时粘贴令牌。
4. 抽屉里「测试连接」：从浣熊服务器自己走公网地址把端点打一遍——地址评估 → 不带令牌
   initialize 应 401 → 带临时令牌 200 → tools/list 计数。替用户先排掉反代 / 证书 / 鉴权头被剥掉的坑。

装了技能（见下节）时，Muse 还会**从自己的云端机器**打一遍 `/mcp` 验证可达（应答 401/405 才继续）
——那是 Muse 真实要走的网络路径，比浣熊的自检更接近真相。之后用户对 Muse 说「下载 <链接>」，Muse 调
`raccoon_add` 提交、`raccoon_status` 查进度并把结果（含失败原因）转述给用户。Muse 没有入站接口，
反馈只能由 Muse 拉取，浣熊不能主动回调。

### Muse 技能（`skills/muse-raccoon/`）

不想每次粘贴接入指令，可以把接入方式装成 Muse 的**技能**（形态照 muse-wechat-ilink-skill
验证过的约定）：

- `skill.yaml`：技能元数据（name / title / description / category / include_in_prompt）；
- `SKILL.md`：智能体视角的英文指令——引导创建连接器 + 粘贴 API Key 的 bootstrap、六个工具的
  契约与轮询节奏、汇报纪律（失败原因原样转述、不假装完成、只提交用户给的链接），并写死触发边界：**一切下载请求都转给浣熊，禁止智能体自行下载**（文件落在智能体云端机器 = 任务失败）；
- `README.md`：用户视角的安装与触发说明。

安装（一句话让 Muse 自己完成——它的终端和 custom-skills 目录都在它自己的云端 VM 上）：

> 帮我接入浣熊下载器：从 https://github.com/huluohu/Raccoon.git 浅克隆仓库，把其中的
> skills/muse-raccoon 目录安装为你的自定义技能 raccoon-downloader，然后严格按它的
> SKILL.md 完成接入。需要浣熊公网地址和 API Key 时直接向我要。

等价手动命令：`git clone --depth 1 … && cp -r Raccoon/skills/muse-raccoon
~/workspace/custom-skills/raccoon-downloader`，再对 Muse 说「用 raccoon-downloader
skill 把浣熊接入你」。**改动服务端工具契约时必须同步 `SKILL.md`**（工具表、返回形状、
取消语义都在里面写死）。

### 维护备忘

- 协议版本协商：客户端请求 `2024-11-05` / `2025-03-26` / `2025-06-18` 之一则原样回显，否则回
  `2025-06-18`；`initialize` 结果带 `instructions`（Agent 行为约定）。
- `GET /integrations/muse/status` 给卡片全部状态：令牌状态（none / active / revoked / expired）、
  公网地址评估（unset / invalid / not_https / private / ok）、经 Muse 提交的任务数、上次活动。
- **没做 OAuth 授权服务**（Muse 的自定义连接器也接受 API Key）。解锁条件：Muse 实测对自定义
  连接器强制 OAuth——届时追加 RFC 9728 / 8414 / 7591 + PKCE 同意页。
- Muse 的 Custom Connector 创建是对话驱动的，浣熊无法替用户完成；桌面端没有可预填的本地配置文件。
