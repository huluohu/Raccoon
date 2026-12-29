# 04 · HTTP API 详细设计

> 契约即文件：本文档与 `internal/server/routes.go` 的路由表、handler 的入参出参同源维护。
> 基础路径 `/api/v1`；前后端分离开发期前端走 Vite 代理 `/api` → `127.0.0.1:8530`。

---

## 1. 通用规范

### 1.1 认证双通道

| 通道 | 机制 | 用途 |
| --- | --- | --- |
| Web 会话 | 登录后种 `raccoon_session` HttpOnly Cookie（SameSite=Lax）+ SQLite 持久化会话表（auth_sessions，重启不掉登录态） | Web GUI |
| API Token | `Authorization: Bearer <token>`（api_tokens 表，scope 位掩码） | HTTP API / CLI / 扩展 / 快捷指令 |

- 会话认证的状态变更请求（POST/PUT/DELETE）需 `X-CSRF-Token` 头（登录时下发，存内存）。
- 会话有效期（滑动续期）：登录页勾选「30 天内免登录」（`remember:true`）→ 30 天 + 持久化 Cookie；未勾选 → 24h + 浏览器会话 Cookie（关浏览器即登出）。会话落 `auth_sessions` 表，应用重启不清登录态。
- Token 通道豁免 CSRF（无 Cookie 上下文）。

### 1.2 统一响应

成功：HTTP 200/201，body 为资源 JSON 或 `{"data": ...}`；列表统一：

```json
{ "items": [ ... ], "next_cursor": "1730000000000:task_ab12", "total": 128 }
```

失败（唯一错误格式）：

```json
{ "error": { "code": "TASK_NOT_FOUND", "message": "任务不存在或已删除", "request_id": "req_01H..." } }
```

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | VALIDATION | 参数校验失败（details 逐字段） |
| 401 | UNAUTHORIZED | 未登录 / Token 无效 |
| 403 | FORBIDDEN | Token scope 不足 |
| 404 | NOT_FOUND | 资源不存在 |
| 409 | CONFLICT | 状态冲突（如重复提交、并发修改） |
| 428 | SETUP_REQUIRED | 未初始化管理账号（管理 API 全部拦此） |
| 429 | RATE_LIMITED | 超频（Retry-After 头） |
| 500 | INTERNAL | 未预期错误（message 不泄露内部细节） |
| 503 | ENGINE_UNAVAILABLE | 引擎二进制缺失 / 外部服务未配置 |

### 1.3 分页与过滤

- 游标分页：`?limit=50&cursor=<next_cursor>`，limit 上限 100，默认 50。
- 过滤按资源定义（如 tasks：`status=waiting,downloading` 逗号分隔多选；`q=` 标题搜索；`platform=`）。
- 排序固定 `created_at DESC, id DESC`（任务/通知），时间正序用于事件流。

---

## 2. 路由总表（约 60 端点）

### 2.1 认证与初始化 `auth`

| 方法 | 路径 | 说明 | 认证 |
| --- | --- | --- | --- |
| POST | /auth/status | `{setup_required: bool}` 决定前端进 /setup 还是 /login | 无 |
| POST | /auth/setup | 创建管理员（仅 users 空时可用）：username/password → 种会话 | 无 |
| POST | /auth/login | username/password → 会话 Cookie + csrf_token | 无 |
| POST | /auth/logout | 销毁会话 | 会话 |
| GET | /auth/me | 当前用户信息 | 任一 |
| PUT | /auth/password | 修改密码（旧密码 + 新密码） | 会话 |
| PUT | /auth/username | 修改用户名（新用户名 + 当前口令） | 会话 |

### 2.2 任务 `tasks`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /tasks | 列表：status/platform/source/q/kind 过滤，游标分页；附 `counts` 各状态计数（总览页用） |
| POST | /tasks | 创建：`{items:[{url,quality?,save_path?,convert_to?,kind?,options?}], preview:false, parent_id?}`；`preview:true` 不落库只返回解析结果。重复提交 409 + `existing_task_id`。`convert_to`：产物目标格式，缺省=源格式，可选 `mp4`（post 阶段优先无损 remux，编解码不兼容才 H.264 转码）/ `mp3`（提取音轨）；转换失败保留源格式并记 warn 事件，不推翻下载成功。`kind`：**逐任务的下载通道**，缺省=自动（磁力按 `storage.strategy` 路由，其余本地下载），可显式指定 `download`（本地）/ `qb`（qBittorrent）/ `n115`（115 网盘离线）；非法值 400。**URL 支持 magnet 磁力链接**（info_hash 须合法；服务端不抓它，真正去拉种子的是 qB/115） |
| GET | /tasks/{id} | 详情（含子任务计数、当前配置版本、尝试次数、失败修复提示、`exit_used` 本轮实际使用的出口）。另含 `media_url`/`media_host`：解析阶段拿到的**真实媒体直链**与它的主机名（如 googlevideo.com）——解析打的是站点 API、下载打的是媒体 CDN，两者常不是同一个域名，「解析成功却下载失败」十有八九出在后者上；直链带签名有时效，**仅用于排查与展示**，不做断点续传复用 |
| GET | /tasks/{id}/events | 事件流（结构化 + 引擎日志 warn/error），游标分页 |
| GET | /tasks/{id}/thumbnail | 缩略图代理：服务端下载平台封面 → 去黑边 → 缩放到 640 宽 → 缓存返回（`Cache-Control: public, max-age=86400`）。不直连平台 CDN 的原因：平台封面常把 2.35:1 画面垫在 16:9 画布里（黑边裁不掉）、部分平台防盗链/签名过期、每个客户端都要重复回源。服务端拉不到时 **302 回原始直链**（客户端可能有别的出口）。无缩略图 → 404 |
| POST | /tasks/{id}/cancel | 取消（幂等：终态任务返回当前状态 200） |
| POST | /tasks/{id}/priority | 置顶/取消置顶（仅 waiting；`{"priority":0|1..100}`，调度按 priority DESC + created_at 领取） |
| POST | /tasks/{id}/summary | 一键调用 AI 服务生成已完成任务的结构化总结 |
| POST | /tasks/{id}/retry | 重试。body 可选：缺省 = 普通重试（failed/cancelled；waiting+auto_retry 为立即重试，跳过剩余退避）；`{"kind":"n115"}` = 手动换通道重试（本地下载失败转 115 离线，failed/auto_retry 可用；115 未配置 409 如实拒绝）；`{"proxy":"..."}` 或 `{"use_proxy":true}` = 手工切换代理重试。保留原配置版本；failed 起步 attempt+1 |
| DELETE | /tasks/{id} | 删除任务记录（不删文件；二次确认在前端；`?delete_files=1` 走文件删除端点） |
| POST | /tasks/batch | 批量：`{action: cancel/retry/delete, ids: []}` → `{succeeded:[], failed:[{id,reason}]}` |
| GET | /tasks/{id}/files | 产物列表 |
| DELETE | /tasks/{id}/files/{fileId} | 删除实际文件 + 索引（独立危险操作，服务端二次校验路径在 data 根内） |

### 2.3 解析预览 `parse`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | /parse | `{url, proxy?}` → 预览卡数据：title/thumbnail/uploader/duration/formats[{quality,size|null,host?}]/kind/is_playlist/proxy_used/route_note/entries(preview)。**播放列表类链接**（bad.news 这类「页面里嵌了一个视频」）的真实格式与标题在 `entries[0]` 里，顶层为空——已用条目兜底，否则这类链接预览没有清晰度可选、媒体域名也记不上。出口口径与任务执行**完全一致**（显式 proxy > 全局 net.proxy > 直连）；主出口遇网络异常自动换备用出口重试（每次尝试独立 ctx，不会被前一次的超时拖死）。不落库、不入队 |

### 2.4 配置中心 `config`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /config | 全量设置注册表（每项含五要素 + 当前值 + 是否 env 锁定），敏感值打码 |
| PUT | /config | 批量保存：`{settings:{key:value,...}}` → 逐项校验结果；含 `effective` 汇总（哪些即时/下个任务/需重启） |
| PUT | /config/{key} | 单项保存 |
| POST | /config/test-connection | `{target: qbittorrent/n115/telegram/proxy, ...params}` → `{ok, message, latency_ms}` |
| GET | /config/export | 导出配置 JSON（敏感项不含明文，单独勾选才含且预览明示） |
| POST | /config/import | 导入（先校验，冲突项列出 diff 待确认） |
| GET | /config/history | 配置历史（key/version/时间/操作人） |
| POST | /config/rollback | 回滚到指定版本（凭据变更不回滚普通配置） |

### 2.5 凭据中心 `credentials`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /credentials | 列表（不含密文，含健康状态） |
| POST | /credentials | 新建（cookie 文件内容/账号/token），加密存储 |
| GET | /credentials/{id} | 元信息 |
| PUT | /credentials/{id} | 更新内容或标签 |
| DELETE | /credentials/{id} | 删除 |
| POST | /credentials/{id}/check | 健康检查（能连通平台接口则 active→expiring/expired） |
| POST | /credentials/bilibili/qrcode/start | B 站扫码登录：申请二维码 → `{url, qrcode_key, expires_in}`（前端离线渲染二维码，约 3 分钟有效） |
| POST | /credentials/bilibili/qrcode/poll | 轮询扫码：`{qrcode_key}` → `{status: waiting_scan/scanned/success/expired}`；success 时登录 Cookie 已加密入凭据中心（响应只回凭据元信息，永不回明文） |

### 2.6 订阅 `subscriptions`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /subscriptions | 列表（含 next_check_at、最后检查结果） |
| POST | /subscriptions | 创建：source_url → 先预览（preview 字段） |
| GET | /subscriptions/{id} | 详情 + 统计（已下载/跳过/失败） |
| PUT | /subscriptions/{id} | 修改规则/间隔/质量/启用 |
| DELETE | /subscriptions/{id} | 删除（不删已下载文件） |
| POST | /subscriptions/{id}/check-now | 立即检查一次（同步返回本次发现数，任务异步入队） |
| GET | /subscriptions/{id}/items | 已发现内容列表（item_id/title/status/task_id） |

### 2.7 直播 `live-sources`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /live-sources | 列表（含当前状态 offline/live/recording） |
| POST | /live-sources | 新增（platform 必须在实测清单内，否则 422 + 说明） |
| PUT | /live-sources/{id} | 修改计划/质量/启用 |
| DELETE | /live-sources/{id} | 删除 |
| GET | /live-sources/{id}/recordings | 录制历史 |
| POST | /live-sources/{id}/record | 手动开始录制（创建 record 任务） |

### 2.8 媒体库 `files`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /files | 文件视角列表：platform/uploader/kind/q 过滤；`previewable` 标记；含 `cover_path`/`title`/`description`/`tags` |
| GET | /files/{id}/download | 直链下载（Content-Disposition；路径必须在 data 根内） |
| GET | /files/{id}/preview | 浏览器可播编码返回 Range 播放，否则 415 + 提示 |
| POST | /files/{id}/convert | **二次格式转换 / 音频提取**：`{target: "mp3"|"mp4"}`，按需提取 MP3 或转码 MP4 并入库 |
| GET | /files/{id}/summary | 读取已缓存的 AI 结构化总结 |
| POST | /files/{id}/summary | 调用 AI 服务生成媒体文件结构化总结并持久化 |
| GET | /files/{id}/cover | 送封面图（无封面 404；前端回退类型占位） |
| POST | /files/{id}/cover/candidates | **抽帧封面候选**：ffmpeg 按时长抽 N 帧 → `{items:[{id,url,at_sec,label}]}` |
| GET | /files/{id}/cover-candidate | 送候选帧图片（`?file=` 只能是服务端生成的文件名） |
| POST | /files/{id}/cover | **设为正式封面**：`{file}`（候选文件名）；封面落到媒体同目录 `.cover.jpg` |
| PATCH | /files/{id} | **编辑元数据**：`{title?,uploader?,description?,tags?,duration?}`，只更新传入字段（传空串=清空） |
| POST | /files/{id}/scrape | **AI 刮削元数据**：从字幕/简介提取 `{title,uploader,description,tags[],summary}` |
| DELETE | /files/{id} | **删文件**（磁盘 + 索引；路径从 DB 取并二次校验在 data 根内）。与「删任务记录」是两个动作 |

### 2.9 通知 `notifications` ｜ 事件流 `events` ｜ 系统 `system`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /notifications | 列表（未读徽章计数） |
| POST | /notifications/read | `{ids:[]}` 或 `{all:true}` |
| GET | /events | **SSE**：`text/event-stream`，事件类型见 §3；断线 3s 重连（Last-Event-ID 补发） |
| GET | /system/health | 健康检查（进程/DB 可写/磁盘余量/引擎自检）；根路径 `/healthz` 为其别名，供容器 HEALTHCHECK |
| GET | /system/info | 版本、运行时长、引擎版本、架构 |
| POST | /system/restart | 优雅重启应用服务（非宿主容器）：停收新任务 → 当前任务让出 → 恢复队列 |
| GET | /system/diag/export | 诊断包（脱敏日志+配置快照+任务统计；导出前预览接口同路径带 `?preview=1`） |
| GET | /system/queue | 队列快照：各状态计数 + 运行中任务（总览页用） |

### 2.10 统计 / 监控 / 日志（仪表盘数据源，docs/14 §2、docs/15 §3.1）

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /system/stats/summary | 主页指标一次聚合：`{uptime_sec,total_downloads,today_downloads,week_downloads,success_rate,media_bytes,media_by_kind,sub_downloads,favorite_downloads,live_recording}` |
| GET | /system/stats/trend?days=7\|30 | 按日趋势 + 失败拆分：`{days,points:[{date,count,bytes}],failures:{by_platform,by_reason}}`；`points` 长度恒等于 days，末元素为本地今日；其它 days 值 400 |
| GET | /system/monitor | 实时资源：`{ok,sampled_at,cpu,memory,disk,net,series}`（2s×60 点；`null` = 该时刻采集失败，前端断线不插值）；非 Linux 返回 `{ok:false,message}` |
| GET | /system/monitor/history?range=1h\|24h | 历史聚合：`{range,granularity_sec,points:[{ts,cpu,memory,disk,net_rx,net_tx}]}`；1h=60s 粒度、24h=1440s 均值；空窗返回 `[]` |
| GET | /logs | 运行日志：`level`（逗号多选）/`module`/`q`（≤256 截断）/`from`/`to`/`limit`（≤500）/`cursor`（倒扫游标：已消费的末尾行数）→ `{items:[{ts,level,module,msg}],next_cursor}`；**按时间倒序返回**（最新在前，文件行序乱时按 ts 排）；`msg` 出口统一脱敏（cookie/token/password → `***`） |

口径（与实现同源）：

- `today/week` = `status='done'` 且 `finished_at` 落在**服务端本地时区**自然日/自然周（周一为首日）；
- `success_rate` = done/(done+failed)，**分母 0 时返回 `null`**（前端显示「—」，不造 0%/100%）；
- `favorite_downloads` 为**快照口径**：订阅删除后历史任务仍计入（`tasks.sub_favorite` 标记）。

### 2.11 API Token `tokens`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /tokens | 列表（不含明文，只有前缀） |
| POST | /tokens | 创建：`{name,scope,expires_in_hours}` → 明文只在此次响应出现一次 |
| DELETE | /tokens/{id} | 撤销（幂等） |

### 2.12 外部集成 `integrations`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /integrations/status | qB / 115 / aMule / Telegram / WeChat / ClawBot / Muse 配置态与连通性汇总 |
| POST | /integrations/qb/test | qB 连通性测试 |
| POST | /integrations/amule/test | aMule EC 连通性测试 |
| POST | /integrations/n115/test | 115 连通性测试 |
| GET | /integrations/telegram/status | Telegram bot 状态 |
| GET | /integrations/wechat/webhook | 微信公众号接入签名校验（返回 echostr） |
| POST | /integrations/wechat/webhook | 微信公众号消息接收（XML），自动提取视频链接创建任务并被动回复 |
| GET | /integrations/wechat/status | 微信公众号接入状态与 Webhook 接收地址 |
| GET | /integrations/clawbot/status | ClawBot 微信机器人（iLink 扫码授权）状态 |
| POST | /integrations/clawbot/login/start · /login/poll · /login/verify · /logout | ClawBot 扫码授权会话（服务端持有微信 35s 长轮询，前端 2s 轻轮询） |
| GET | /integrations/muse/status | Muse 连接状态：专用令牌状态、公网地址评估、经 Muse 提交的任务统计 |
| POST | /integrations/muse/connect | 签发 Muse 专用令牌（读写、永不过期；明文仅此一次）+ 接入地址 + 给 Muse 的一句话；公网地址不可用时 400 |
| POST | /integrations/muse/disconnect | 撤销专用令牌并清空记录 |
| POST | /integrations/muse/test | 从服务器自己走公网地址把 `/mcp` 打一遍：地址评估 → 不带令牌 initialize 应 401 → 带临时令牌 initialize 200 → tools/list 计数 |

### 2.12.1 远程 MCP 端点 `mcp`（AI 助手接入，docs/16）

Muse 一类 AI 助手的智能体在厂商云端运行，只能用 Streamable HTTP 回调**公网 HTTPS** 地址，
用不了本机 stdio（`rc mcp`）。浣熊把同一套工具面（`raccoon_add/list/status/files/retry/cancel`）
以远程形态提供；协议核心与工具面在 `internal/mcpserver`，与 `rc mcp` 共用一份。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | /mcp（别名 /api/v1/mcp） | JSON-RPC 2.0；单条消息或数组批量；全是 notification 时 202 无应答体 |
| GET | /mcp | 405（不提供服务器推流，工具都是即时返回） |
| DELETE | /mcp | 200 `{}`（无状态，会话终止是空操作） |

- **鉴权 = API Token**（连接页「连接 Muse」签发的专用令牌）。认 `Authorization: Bearer <t>` /
  `Authorization: <t>` / `X-API-Key` / `Api-Key`，以及任一值为合法令牌形态的请求头——
  Muse 注入 API Key 的请求头名没有公开文档，宽容只在「从哪个头取值」，值仍要哈希命中。
  缺失/无效 401；日志只记请求头形态，不记值。
- **权限按工具粒度判**：写工具（add / retry / cancel）需 `write`，读工具需 `read`；`tools/list`
  只列有权限的工具。不按 HTTP 方法判（MCP 的调用都是 POST）。
- **与 REST 同一道闸门**：`raccoon_add` 走 `validateSubmitItems`（两层 SSRF）+ `prepareSubmit`
  （引擎自检 / 通道与转码白名单），进程内直达 `Manager.Submit`，不绕 HTTP。
- **任务归因**：api 来源 + `source_ref` 前缀 `muse:<令牌ID>`；不判重（用户在对话里亲手下的指令，
  同 Web 手动提交口径）。不给 `tasks.source` 加新值——改 CHECK 要重建表，而重建里的
  `DROP TABLE tasks` 在外键开启时会级联清空子表（0018/0020 的既有缺陷，`store.Migrate` 已改为
  迁移期间关闭外键）。

### 2.13 用户偏好 `user/preferences`

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| GET | /user/preferences | `{"data":{"layout":"{\"hidden\":[],\"order\":[]}"}}`——`layout` 是 JSON **字符串**；无记录时为空串（前端回落默认布局） |
| PUT | /user/preferences | body `{"layout":"..."}`；校验合法 JSON + ≤64KB，非法 400；走 CSRF |

---

## 3. SSE 事件契约（进度即真相）

```
event: task.status    data: {"task_id":"...","status":"downloading","wait_reason":null,"ts":...}
event: task.progress  data: {"task_id":"...","progress":43.2,"speed_bps":12400000,"eta_sec":82,"downloaded_size":...}
event: task.done      data: {"task_id":"...","status":"done","files":[{"path":"...","size":...}]}
event: task.failed    data: {"task_id":"...","status":"failed","error_code":"COOKIE_EXPIRED","fix_hint":{"action":"goto_credentials","label":"去连接页更新"}}
event: notif.new      data: {"id":"...","kind":"task_done","severity":"success","title":"...","body":"..."}
event: system.warn    data: {"code":"DISK_LOW","message":"剩余 8%，将暂停新下载","free_bytes":...}
event: config.changed data: {"keys":["download.quality"],"effective":"next_task"}
```

规范：

- 所有状态以事件为准，前端不本地推算；断连期间用 `GET /tasks` 全量对账。
- 事件即任务事件的广播投影（同一数据源，无第二状态）。
- 心跳 25s 一条注释帧，防中间层断链。

## 4. 幂等与防重

| 操作 | 幂等键 | 行为 |
| --- | --- | --- |
| POST /tasks | dedupe_key（DB 唯一部分索引兜底） | 已存在活跃同 key → 409 + existing_task_id |
| POST /tasks/batch | 逐个执行报告 | 单条失败不影响其余 |
| POST /subscriptions/{id}/check-now | 运行中检查锁（单订阅单飞） | 已在检查 → 200 返回「检查进行中」 |
| 取消/重试 | 终态检查 | 重复请求返回当前态 200 |
| n115 提交 | info_hash | 提交-查询闭环，避免两边重复下载 |

## 5. 安全实现要点（对齐方案 §11 与 docs/02 §5）

- SSRF 防护在 `POST /parse` 与任务创建入口双重生效，校验本体在 `internal/netguard`（叶子包，server 与 task 共用，避免两处口径漂移）：
  - **协议白名单**：只允许 http/https；
  - **地址判定**：回环、链路本地（含云元数据 `169.254.169.254`）、未指定、组播、私网、CGNAT、IPv6 ULA、IPv4-mapped IPv6 与保留段一律拒；
  - **域名解析后复核**：域名会被解析，逐条 A/AAAA 记录都要通过判定——只看字面量 IP 的校验对「域名指向内网」形同虚设；
  - **重定向逐跳复查 ≤5 跳**：自己走一遍重定向链（不自动跟随），每一跳都按出站标准校验，命中内网即拒绝。
  - 用户配置的 HTTP 代理地址单独白名单（私网代理是正当用法，只禁链路本地）。
- **引擎返回的媒体直链同样受校验**（2026-10-30 加固）：远端站点给出的 m3u8/mpd 地址**完全由远端控制**，从未经过入口校验；媒体直取旁路（`task/worker.go` `fetchMediaDirect`）把它们交给 ffmpeg 抓取，若不校验就等于让站点指挥服务端去读它想读的内网地址，且读到的内容会落盘并进媒体库。现按「内容类出站」的严格标准复核后才放行。
- **下载体积上限**（`download.max_filesize_mb`，默认 0=不限）：此前无任何体积上限，一个指向超大文件的 URL 能把磁盘写满（连带写坏数据库与凭据）。超限时引擎直接失败，不静默写满盘。
- `DELETE /tasks/{id}/files/{fileId}`：服务端重新解析文件真实路径并校验 `storage.SafeJoin` 前缀，不信前端传路径。
- 导出/诊断包：脱敏器强制扫描（cookie/token/password/key 字段名 → `***`），预览接口先行。
- 限流：登录 5 次/分钟/IP；API Token 120 次/分钟；解析端点 20 次/分钟（引擎子进程昂贵）。
- **「配置的代理」与「本轮实际用的出口」分开记录**（docs/05 §7.4）：
  - `tasks.proxy` = 用户**配置**的出口（""=跟随系统 net.proxy）；
  - `tasks.exit_used` = **本轮实际使用**的出口（""=直连）。
  - 两者必须分开：出口决策是「显式 > 任务级 > 全局 net.proxy > 直连」，任务没配 proxy 时**全局代理本来就在用**。此前重试分支只看 `tasks.proxy` 有没有值就断言「已自动切换代理」，于是把 proxy 回填成同一个全局代理（出口根本没变）却打印「已自动切换代理」——**误导排障**。现按 `exit_used`（事实）判定：本轮走直连且有全局代理才算真切换；本轮已走代理则如实说明「无其它代理可切换」，不动用户钉死的 proxy。
- 全部外部输入走结构体校验（`encoding/json` + 手写 validate），错误信息定位到字段。

### 5.1 已知残留限制（显式声明，不隐瞒）

| 限制 | 说明 | 缓解 |
| --- | --- | --- |
| DNS rebinding | 解析结果可能在真正发请求时被换掉（校验时公网、请求时回环） | 纵深防御；彻底解决需接管引擎的 HTTP 传输层 |
| 重定向 TOCTOU | 逐跳复查与真正请求之间存在时间差，攻击者可在其间更换跳转目标 | 纵深防御；同 DNS rebinding |
| 代理用户的 DNS | 走代理时域名只在代理侧解析，本机解析失败 | 解析失败**不拦截**（否则误伤代理用户）；能解析出来且落在内网的一律拦 |
| 引擎内部请求 | yt-dlp 子进程自己发起的请求（分片、鉴权）不经上述校验 | 引擎只访问站点给出的媒体域；直取旁路已单独校验 |

## 6. CLI 映射（rc）

```
rc login --server http://127.0.0.1:8530 --token <t>
rc add <url> [--quality 1080p] [--kind qb|n115|download] [--path /media/xx] [--no-preview]
rc list [--status downloading] [--json]
rc status <task-id> [--follow]          # --follow 走 SSE
rc cancel <task-id> | rc retry <task-id>
rc config get <key> | rc config set <key> <value>
rc diag export -o out.zip
```

CLI 是 HTTP API 的薄壳（同契约同错误码），不单独实现业务逻辑——保证「单一任务系统」在入口层也不破。
