// API 类型：与后端 JSON 字段同源（docs/04）。禁止在此发明后端没有的字段。

export interface SystemInfo {
  version: string
  go: string
  arch: string
  uptime: number
  data_dir?: string // 历史字段：服务端已不再返回（服务器路径不对未鉴权面暴露）
}

export interface HealthCheck {
  status: boolean
  checks: {
    db: string
    disk_used_pct?: number
  }
}

// ---- 认证（docs/04 §2.1） ----

export interface AuthStatus {
  setup_required: boolean
}

export interface AuthUser {
  id: string
  username: string
  created_at: number
  last_login_at?: number
}

export interface AuthResult {
  csrf_token: string
  user: AuthUser
}

// ---- 任务域（docs/04 §2.2/§2.3） ----

/** 七态之一（docs/05 §2）：waiting/parsing/downloading/post/done/failed/cancelled。 */
export type TaskStatus =
  | 'waiting'
  | 'parsing'
  | 'downloading'
  | 'post'
  | 'done'
  | 'failed'
  | 'cancelled'

export interface Task {
  id: string
  kind: string
  source: string
  source_ref?: string
  parent_id?: string
  platform: string
  url: string
  title?: string
  thumbnail?: string
  /** 真实媒体直链与域名（排查用；直链带签名有时效，不做续传复用）。 */
  media_url?: string
  media_host?: string
  status: TaskStatus
  wait_reason?: string
  quality: string
  save_path?: string
  /** 产物目标格式：缺省=源格式 / mp4 / mp3（post 阶段 ffmpeg 处理）。 */
  convert_to?: string
  expected_size?: number | null
  downloaded_size: number
  speed_bps: number
  progress: number
  resume_supported: boolean
  engine?: string
  engine_version?: string
  config_version: number
  attempt: number
  max_attempts: number
  cancel_requested: boolean
  /** 父任务子项总数（后端 store.Task，omitempty；仅父任务有）。 */
  child_total?: number
  /** 父任务失败子项数（后端 store.Task，omitempty；仅父任务有）。 */
  child_failed?: number
  error_code?: string
  error_message?: string
  fix_hint?: string
  /**
   * 到期时间（毫秒）：waiting 且 wait_reason='auto_retry' 时是退避结束点，
   * 前端据此显示「Ns 后自动重试」倒计时；其余等待态为空。
   */
  scheduled_at?: number | null
  /**
   * 「走了哪条路」的人类可读链路（docs/15 §3.7）。
   * 由后端在创建时写入初始值、运行期追补转移（如「115 优先 → 115 提交中 → 115 确定失败 → 转 qB」）。
   * 老数据 / 非磁力任务可能为空串——界面按「—」显示，不猜。
   */
  route_path?: string
  /** 任务**配置**的代理（空=跟随系统策略/直连，有值=独立指定代理）。 */
  proxy?: string
  /**
   * 本轮**实际使用**的出口（空=直连，有值=代理地址）。
   *
   * 与 proxy 分开：proxy 是「用户配了什么」，exit_used 是「这一轮事实上走了哪条」。
   * 任务没配 proxy 时全局 net.proxy 照样在用，两者不是一回事——排障要看得见实况。
   */
  exit_used?: string
  /** 领取顺序权重：0=普通（默认），>0=置顶插队（waiting 队列 priority DESC, created_at ASC）。 */
  priority?: number
  created_at: number
  updated_at: number
  started_at?: number | null
  finished_at?: number | null
  /** AI 结构化总结（OpenAI / DeepSeek / 本地模型生成）。 */
  summary?: string
}

export interface TaskFile {
  id: string
  task_id: string
  path: string
  size: number
  mime?: string
  kind: string
  created_at: number
}

export interface TaskEvent {
  id: number
  task_id: string
  ts: number
  level: string
  event: string
  message: string
  fields?: string
}

export interface TaskListResult {
  items: Task[] | null
  next_cursor?: string
  total: number
  counts: Record<TaskStatus, number>
}

export interface TaskDetailResult {
  data: Task
  files: TaskFile[] | null
}

/** 解析预览（docs/04 §2.6）。 */
export interface FormatOption {
  quality: string
  size?: number | null
  note?: string
  /** 该档媒体直链的主机名（如 googlevideo.com）——解析域名 ≠ 媒体域名。 */
  host?: string
}

export interface ParsePreview {
  url: string
  platform: string
  title: string
  thumbnail?: string
  uploader?: string
  duration?: number | null
  is_playlist: boolean
  kind: string
  formats: FormatOption[]
  proxy_used?: string
  route_note?: string
  /**
   * 播放列表/合集的总条目数（0 = 单个视频或未知）。
   *
   * 预览只解析第一条（快），但下载阶段会拉**整个列表**——这个数字让界面
   * 能如实告知「共 N 项，将全部下载」，而不是让用户以为只下一个。
   */
  playlist_count?: number
}

export interface CreateTasksResponse {
  data: Task[]
  conflicts: { url: string; existing_task_id: string }[]
}

// ---- 父子任务（docs/05 §5 / docs/04 §2.2）----

/** POST /tasks/parent 响应：父任务 + 已建子任务树。 */
export interface CreateParentTasksResponse {
  data: Task
  children: Task[] | null
  child_total: number
  child_failed: number
}

/** POST /tasks/batch 响应：逐个执行报告（单条失败不影响其余）。 */
export interface TaskBatchResult {
  succeeded: string[]
  failed: { id: string; reason: string }[]
}

// ---- 配置中心（docs/04 §2.4） ----

/** 生效时机（docs/06 §2）。 */
export type Effective = 'immediate' | 'next_task' | 'restart'

export interface ConfigItem {
  key: string
  /** 中文显示名（设置页主标题）。 */
  label?: string
  desc: string
  default: unknown
  value: unknown
  type: 'int' | 'bool' | 'string'
  effective: Effective
  sensitive: boolean
  locked: boolean
  env_var?: string
  version: number
  /** 枚举项的合法取值（后端下发，前端渲染成下拉；缺省表示自由文本）。 */
  choices?: string[]
}

export interface ConfigResponse {
  items: ConfigItem[]
  version: number
}

export interface ConfigSaveResponse {
  saved: string[]
  effective_summary: Record<Effective, string[]>
  version: number
}

export interface ConfigHistoryEntry {
  id: number
  key: string
  value_json: string
  version: number
  changed_at: number
  changed_by?: string
  note?: string
}

export interface ConnTestResult {
  ok: boolean
  target: string
  message: string
  latency_ms: number
}

// ---- 外部集成通道（docs/04 §2.10 / docs/08 W4.6–W4.8）----

/** 单通道状态（GET /integrations/status）。未探测时 ok/message 缺省（=状态不明）。 */
export interface IntegrationChannelStatus {
  /** 是否已配置（服务端读到配置项）。 */
  configured: boolean
  /** 实探结果：仅在服务端构造出客户端时下发；缺省=状态不明。 */
  ok?: boolean
  /** 实探失败原因。 */
  message?: string
}

export interface IntegrationStatus {
  qb: IntegrationChannelStatus
  n115: IntegrationChannelStatus
  telegram: IntegrationChannelStatus
  wechat?: IntegrationChannelStatus
  clawbot?: IntegrationChannelStatus
  muse?: IntegrationChannelStatus
}

/** Muse 连接状态（GET /integrations/muse/status）。 */
export interface MuseStatus {
  /** 专用令牌当前有效。 */
  connected: boolean
  /** none = 从未连接；active = 可用；revoked / expired = 已失效（需重新连接）。 */
  token_state: 'none' | 'active' | 'revoked' | 'expired'
  token: { id: string; name: string; scope: number; created_at: number; last_used_at?: number } | null
  /** 浣熊公网地址（全局配置 server.public_url，已去尾斜杠）。 */
  public_url: string
  /** 接入地址 = public_url + /mcp；未配置公网地址时为空。 */
  mcp_url: string
  /**
   * 公网地址评估：unset = 未填；invalid = 不是合法地址；not_https = Muse 只连 HTTPS；
   * private = 内网/环回（Muse 云端访问不到）；ok。
   */
  public_url_state: 'unset' | 'invalid' | 'not_https' | 'private' | 'ok'
  public_url_detail: string
  /** 经 Muse 提交的任务数与最近一次提交（毫秒，0 = 从未）。 */
  tasks_submitted: number
  last_submitted_at: number
  /** 免登录模式开启：公网 MCP 端点对所有人开放。 */
  auth_disabled: boolean
}

/** 「连接 Muse」签发结果：令牌明文只此一次返回。 */
export interface MuseConnectResult {
  token: string
  mcp_url: string
  /** 给 Muse 的一句话（含真实接入地址；Muse 据此引导创建自定义连接器）。 */
  instruction: string
}

/** Muse 连通性自检结果（POST /integrations/muse/test）。 */
export interface MuseTestResult {
  ok: boolean
  checks: { key: string; label: string; ok: boolean; detail: string }[]
  latency_ms: number
}

/** Telegram 通道状态（GET /integrations/telegram/status）。 */
export interface TelegramStatus {
  enabled: boolean
  allowlist: number
}

/** Telegram 账号登录：已登录账号的公开信息（昵称 / 用户名）。 */
export interface TelegramUser {
  id: number
  name: string
  username: string
}

/** Telegram 账号扫码登录会话状态（idle 未开始 / waiting 等扫码 / authorized 已登录 / error 失败）。 */
export type TelegramUserState = 'idle' | 'waiting' | 'confirming' | 'authorized' | 'error'

/** Telegram 账号登录状态（GET /integrations/telegram/user/status）。 */
export interface TelegramUserStatus {
  logged_in: boolean
  state: TelegramUserState
  user?: TelegramUser
  error?: string
  /** 全局代理脱敏展示（scheme://host:port）；空/缺失 = 全局代理未配置。 */
  proxy?: string
  /** 「使用代理」开关：开 = 走全局 net.proxy，关 = 直连。 */
  use_proxy?: boolean
}

/**
 * 扫码登录取码结果（POST /integrations/telegram/user/qrcode/start）。
 * url 是 tg://login?token=…，token 即登录凭据——只喂给二维码渲染，
 * 绝不进 console / 日志 / 任何持久化存储。
 */
export interface TelegramUserQrStart {
  url: string
  expires_in: number
}

/**
 * 扫码登录轮询状态（GET /integrations/telegram/user/qrcode/status）。
 * token 过期后端自动刷新：url 变了前端重渲染二维码（同样不落日志）。
 */
export interface TelegramUserQrStatus {
  state: TelegramUserState
  url?: string
  expires_in?: number
  user?: TelegramUser
  error?: string
}

/** ClawBot（微信机器人）通道状态（GET /integrations/clawbot/status）。 */
export interface ClawBotStatus {
  /** 是否已完成扫码授权（bot_token 在服务端）。 */
  authorized: boolean
  /** 收消息轮询是否在运行。 */
  running: boolean
  /** 凭据被微信服务端判失效（需重新扫码授权）。 */
  stale: boolean
  /** 发送者白名单人数（0 = 不限制）。 */
  allowlist: number
  restricted?: boolean
  /** 最近一次收到消息的 UNIX 秒（0 = 从未收到）。 */
  last_inbound?: number
}

/** 扫码授权会话状态（POST /integrations/clawbot/login/poll）。 */
export interface ClawBotLoginState {
  status: 'starting' | 'wait' | 'scaned' | 'need_verifycode' | 'expired' | 'verify_code_blocked' | 'binded_redirect' | 'connected' | 'failed' | 'timeout'
  /** 当前有效的二维码内容（前端编码成二维码图）。 */
  qr_content?: string
  message?: string
  connected?: boolean
  bot_id?: string
  user_id?: string
}

/** 通道测试结果（POST /integrations/{qb,n115}/test）。 */
export interface IntegrationTestResult {
  ok: boolean
  version?: string
}

// ---- 凭据中心（docs/04 §2.5） ----

export interface Credential {
  id: string
  platform: string
  kind: 'cookie_file' | 'account' | 'token' | 'session'
  label: string
  status: 'active' | 'expiring' | 'expired' | 'disabled'
  note?: string
  expires_at?: number
  last_check_at?: number
  created_at: number
  updated_at: number
  has_value: boolean
  preview?: string
}

// ---- 媒体库（docs/04 §2.8） ----

export interface MediaFile {
  id: string
  task_id?: string
  subscription_id?: string
  path: string
  name: string
  size: number
  mime?: string
  duration?: number
  platform?: string
  uploader?: string
  kind: string
  previewable: boolean
  /** AI 结构化总结文本。 */
  summary?: string
  /** 封面图路径（空=无封面，前端回退类型占位）。 */
  cover_path?: string
  /** 展示标题（空=回退到 name）。 */
  title?: string
  /** 简介 / 描述。 */
  description?: string
  /** 标签，逗号分隔。 */
  tags?: string
  created_at: number
}

export interface MediaListResponse {
  items: MediaFile[]
  total: number
  platforms: string[]
}

// ---- 订阅（docs/04 §2.6） ----

export interface SubCounts {
  total: number
  downloaded: number
  queued: number
  skipped: number
  failed: number
}

export interface Subscription {
  id: string
  platform: string
  source_type: 'favorite' | 'uploader' | 'list'
  source_id: string
  source_url: string
  title?: string
  mode: 'new_only' | 'backfill' | 'range'
  range_from?: number
  range_to?: number
  quality?: string
  save_rule?: string
  interval_min: number
  enabled: boolean
  credential_id?: string
  last_checked_at?: number
  last_item_id?: string
  next_check_at: number
  error_note?: string
  fail_count?: number
  created_at: number
  updated_at: number
  item_counts: SubCounts
}

export interface SubscriptionItem {
  id: number
  subscription_id: string
  item_id: string
  title?: string
  task_id?: string
  status: 'pending' | 'queued' | 'downloaded' | 'skipped' | 'failed'
  discovered_at: number
}

// ---- 直播（docs/04 §2.7） ----

export interface LiveSource {
  id: string
  platform: string
  room_id: string
  room_url: string
  title?: string
  credential_id?: string
  enabled: boolean
  quality?: string
  record_plan: 'manual' | 'always' | 'scheduled'
  schedule_json?: string
  segment_min: number
  check_interval_sec: number
  status: 'offline' | 'live' | 'recording' | 'error'
  last_checked_at?: number
  last_live_at?: number
  error_note?: string
  created_at: number
  updated_at: number
  recording_count: number
}

export interface LiveRecording {
  id: string
  source_id: string
  task_id?: string
  started_at: number
  ended_at?: number
  segments: number
  size: number
  status: 'recording' | 'completed' | 'failed'
  error_note?: string
}

export interface LiveListResponse {
  items: LiveSource[]
  supported: string[]
  supported_note: string
}

// ---- 通知（docs/04 §2.9） ----

export interface Notification {
  id: string
  kind: 'task_done' | 'task_failed' | 'sub_new' | 'live_start' | 'disk_warn' | 'system'
  severity: 'info' | 'success' | 'warning' | 'error'
  title: string
  body?: string
  task_id?: string
  read: boolean
  created_at: number
}

// ---- API Token（docs/04 §1.1） ----

export interface ApiToken {
  id: string
  user_id: string
  name: string
  scope: number
  expires_at?: number
  revoked_at?: number
  created_at: number
  last_used_at?: number
  revoked: boolean
}

// ---- 队列统计（总览页） ----

export interface QueueStats {
  counts: Record<TaskStatus, number>
  total_tasks: number
  running: number
  media_count: number
  media_bytes: number
  unread_notifs: number
}

// ---- 仪表盘：统计 / 监控 / 日志 / 偏好（docs/04 §2.10、§2.13） ----

/** 主页指标聚合（docs/15 §3.1-a）。success_rate 分母 0 时为 null，界面显示「—」。 */
export interface SummaryStats {
  uptime_sec: number
  total_downloads: number
  today_downloads: number
  week_downloads: number
  success_rate: number | null
  media_bytes: number
  media_by_kind: Record<string, number>
  sub_downloads: number
  favorite_downloads: number
  live_recording: number
}

/** 趋势单点：date = 本地时区 YYYY-MM-DD，无数据日由后端补 0。 */
export interface TrendPoint {
  date: string
  count: number
  bytes: number
}

/** 失败拆分条目（E5）。 */
export interface NamedCount {
  key: string
  count: number
}

export interface TrendResult {
  days: number
  points: TrendPoint[]
  failures: { by_platform: NamedCount[] | null; by_reason: NamedCount[] | null }
}

/** 实时监控快照（非 Linux：ok=false + message，界面显示「当前平台不支持」）。 */
export interface MonitorSnapshot {
  ok: boolean
  message?: string
  sampled_at: number
  cpu?: { used_pct: number }
  memory?: { used_pct: number; used_bytes: number; free_bytes: number; total_bytes: number }
  disk?: { used_pct: number; free_bytes: number; total_bytes: number }
  net?: { up_bps: number; down_bps: number }
  /** 60 点序列；null = 该时刻采集失败（前端断线，不插值）。 */
  series?: {
    cpu: (number | null)[]
    memory: (number | null)[]
    net_up: (number | null)[]
    net_down: (number | null)[]
  }
}

/** 监控历史点（1h = 60s 粒度，24h = 1440s 均值）。 */
export interface MonitorHistoryPoint {
  ts: number
  cpu: number
  memory: number
  disk: number
  net_rx: number
  net_tx: number
}

export interface MonitorHistory {
  range: '1h' | '24h'
  granularity_sec: number
  points: MonitorHistoryPoint[]
}

/** 运行日志条目（msg 已在服务端脱敏）。 */
export interface LogItem {
  ts: number
  level: 'debug' | 'info' | 'warn' | 'error'
  module: string
  msg: string
}

export interface LogPage {
  items: LogItem[]
  /** 下一段起始行号；无更多时等于请求的 cursor（前端据此停「加载更多」）。 */
  next_cursor: string
}

/** 统一错误信封（docs/04 §1.2） */
export interface ApiErrorBody {
  error: {
    code: string
    message: string
    request_id: string
    /** 补充说明：引擎/上游的真实原因（如 yt-dlp 的原始报错）。可选。 */
    detail?: string
  }
}

export class ApiError extends Error {
  constructor(
    readonly code: string,
    message: string,
    readonly requestId: string,
    /** 引擎/上游真实原因（可选），用于把「引擎退出码 1」还原成可判断的原因。 */
    readonly detail?: string,
  ) {
    super(message)
    this.name = 'ApiError'
  }
}
