import { ApiError, type ApiErrorBody } from './types'

// 统一 fetch 封装：JSON 解析 + 错误信封转换。后续每资源一个 client（tasks.ts/config.ts/...）。
const BASE = '/api/v1'

/** CSRF token 存储键：后端只在登录/初始化响应体下发（会话 cookie 为 HttpOnly），故前端自存。 */
const CSRF_KEY = 'raccoon.csrf'

export function getCsrfToken(): string {
  try {
    return localStorage.getItem(CSRF_KEY) ?? ''
  } catch {
    return ''
  }
}

export function setCsrfToken(token: string): void {
  try {
    if (token) localStorage.setItem(CSRF_KEY, token)
    else localStorage.removeItem(CSRF_KEY)
  } catch {
    // 隐私模式下 localStorage 不可用：写操作会被后端 403，前端降级为只读。
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const method = (init?.method ?? 'GET').toUpperCase()
  const headers: Record<string, string> = { Accept: 'application/json' }
  if (init?.body) headers['Content-Type'] = 'application/json'
  // 非安全方法带 CSRF token（后端 csrfForSession 中间件校验 X-CSRF-Token）。
  if (method !== 'GET' && method !== 'HEAD') {
    const csrf = getCsrfToken()
    if (csrf) headers['X-CSRF-Token'] = csrf
  }
  const resp = await fetch(BASE + path, {
    credentials: 'same-origin',
    ...init,
    headers: { ...headers, ...(init?.headers as Record<string, string> | undefined) },
  })
  if (!resp.ok) {
    let code = 'HTTP_' + resp.status
    let message = resp.statusText
    let requestId = ''
    let detail = ''
    try {
      const body = (await resp.json()) as ApiErrorBody
      if (body?.error) {
        code = body.error.code
        message = body.error.message
        requestId = body.error.request_id
        detail = body.error.detail ?? ''
      }
    } catch {
      // 非 JSON 错误响应，保留 HTTP 级信息
    }
    throw new ApiError(code, message, requestId, detail)
  }
  if (resp.status === 204) return undefined as T
  return (await resp.json()) as T
}

/**
 * 下载二进制文件（如诊断包 zip）。
 *
 * 为什么不能复用 request()：那个函数按 JSON 解析响应体，
 * 诊断包是 zip 字节流，走 JSON.parse 会直接抛错。
 */
async function requestBlob(path: string): Promise<Blob> {
  const resp = await fetch(BASE + path, { credentials: 'same-origin' })
  if (!resp.ok) {
    let code = 'HTTP_' + resp.status
    let message = resp.statusText
    try {
      const body = (await resp.json()) as ApiErrorBody
      if (body?.error) {
        code = body.error.code
        message = body.error.message
      }
    } catch {
      // 非 JSON 错误响应，保留 HTTP 级信息
    }
    throw new ApiError(code, message, '')
  }
  return resp.blob()
}

export const api = {
  systemInfo: () => request<import('./types').SystemInfo>('/system/info'),
  health: () => request<import('./types').HealthCheck>('/system/health'),

  // ---- 认证（docs/04 §2.1）----
  authStatus: () => request<import('./types').AuthStatus>('/auth/status', { method: 'POST' }),
  authSetup: (username: string, password: string) =>
    request<import('./types').AuthResult>('/auth/setup', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  // remember：登录页「30 天内免登录」勾选（docs/04 §1.1）。
  authLogin: (username: string, password: string, remember: boolean) =>
    request<import('./types').AuthResult>('/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password, remember }),
    }),
  authLogout: () => request<{ ok: boolean }>('/auth/logout', { method: 'POST' }),
  // 后端 handleAuthMe 返回 {"user": {...}}（非 data 信封，docs/04 §2.1）。
  authMe: () => request<{ user: import('./types').AuthUser }>('/auth/me'),
  /** 改密码（docs/04 §2.1）：旧口令 + 新口令，弱口令由后端策略拦（400）。 */
  authChangePassword: (oldPassword: string, newPassword: string) =>
    request<{ ok: boolean }>('/auth/password', {
      method: 'PUT',
      body: JSON.stringify({ old_password: oldPassword, new_password: newPassword }),
    }),
  /** 改用户名（docs/04 §2.1）：必须带当前口令；撞名 409、非法用户名 400。 */
  authChangeUsername: (username: string, password: string) =>
    request<{ user: import('./types').AuthUser }>('/auth/username', {
      method: 'PUT',
      body: JSON.stringify({ username, password }),
    }),

  // ---- 任务（docs/04 §2.2/§2.3）----
  listTasks: (params: Record<string, string> = {}) => {
    const qs = new URLSearchParams(params).toString()
    return request<import('./types').TaskListResult>('/tasks' + (qs ? '?' + qs : ''))
  },
  createTasks: (
    items: {
      url: string
      quality?: string
      save_path?: string
      convert_to?: string
      proxy?: string
      kind?: string
      playlist_items?: number
      options?: Record<string, boolean>
    }[],
    preview = false,
  ) =>
    request<import('./types').CreateTasksResponse>('/tasks', {
      method: 'POST',
      body: JSON.stringify({ items, preview }),
    }),
  /** 父子批量（docs/05 §5）：父任务 + 子任务树，父卡聚合子进度。 */
  createParentTasks: (
    items: {
      url: string
      quality?: string
      save_path?: string
      convert_to?: string
      proxy?: string
      kind?: string
      playlist_items?: number
      options?: Record<string, boolean>
    }[],
    quality?: string,
  ) =>
    request<import('./types').CreateParentTasksResponse>('/tasks/parent', {
      method: 'POST',
      body: JSON.stringify({ items, quality }),
    }),
  /** 批量操作（docs/04 §2.2）：逐个执行报告，单条失败不影响其余。 */
  batchTasks: (action: 'cancel' | 'retry' | 'delete', ids: string[]) =>
    request<import('./types').TaskBatchResult>('/tasks/batch', {
      method: 'POST',
      body: JSON.stringify({ action, ids }),
    }),
  taskDetail: (id: string) => request<import('./types').TaskDetailResult>(`/tasks/${id}`),
  /** 任务产物列表（详情抽屉「文件」区）。 */
  taskFiles: (id: string) => request<{ items: import('./types').TaskFile[] }>(`/tasks/${id}/files`),
  /** 删除单个产物文件（危险操作，前端必须二次确认；与删任务记录是两件事）。 */
  deleteTaskFile: (taskId: string, fileId: string) =>
    request<{ ok: boolean }>(`/tasks/${taskId}/files/${fileId}`, { method: 'DELETE' }),
  taskEvents: (id: string, after = 0) =>
    request<{ items: import('./types').TaskEvent[] | null }>(`/tasks/${id}/events?after=${after}`),
  /**
   * 任务缩略图地址（服务端代理：下载 → 去黑边 → 缩放 → 缓存）。
   *
   * 不直连平台 CDN 的原因：平台封面常把 2.35:1 画面垫在 16:9 画布里（上下黑边，
   * CSS 裁不掉），部分平台还防盗链/签名过期。服务端拉不到时会 302 回原始直链，
   * 客户端自己能拉到就照常显示。
   */
  taskThumbnailUrl: (id: string) => `${BASE}/tasks/${id}/thumbnail`,
  cancelTask: (id: string) => request<{ ok: boolean }>(`/tasks/${id}/cancel`, { method: 'POST' }),
  /** 任务生成 AI 结构化总结（POST /tasks/:id/summary）。 */
  taskSummary: (id: string) =>
    request<{ ok: boolean; summary: string }>(`/tasks/${id}/summary`, { method: 'POST' }),
  /** 置顶/取消置顶（仅 waiting 任务；priority 0=普通 1=置顶）。 */
  setTaskPriority: (id: string, priority: number) =>
    request<{ ok: boolean; priority: number }>(`/tasks/${id}/priority`, {
      method: 'POST',
      body: JSON.stringify({ priority }),
    }),
  /** kind 缺省 = 普通重试；传 "n115" = 手动换通道重试；proxyOpts 传参支持切换代理重试。 */
  retryTask: (
    id: string,
    kind?: 'n115',
    proxyOpts?: { proxy?: string; use_proxy?: boolean },
  ) => {
    const body: Record<string, unknown> = {}
    if (kind) body.kind = kind
    if (proxyOpts?.proxy) body.proxy = proxyOpts.proxy
    if (proxyOpts?.use_proxy) body.use_proxy = true
    return request<{ ok: boolean }>(`/tasks/${id}/retry`, {
      method: 'POST',
      body: Object.keys(body).length > 0 ? JSON.stringify(body) : undefined,
    })
  },
  deleteTask: (id: string) => request<{ ok: boolean }>(`/tasks/${id}`, { method: 'DELETE' }),
  parseUrl: (url: string, proxy?: string) =>
    request<{ data: import('./types').ParsePreview }>('/parse', {
      method: 'POST',
      body: JSON.stringify({ url, proxy: proxy || undefined }),
    }),

  // ---- 配置中心（docs/04 §2.4）----
  getConfig: () => request<import('./types').ConfigResponse>('/config'),
  saveConfig: (settings: Record<string, unknown>) =>
    request<import('./types').ConfigSaveResponse>('/config', {
      method: 'PUT',
      body: JSON.stringify({ settings }),
    }),
  testConnection: (target: string, params: Record<string, unknown> = {}) =>
    request<import('./types').ConnTestResult>('/config/test-connection', {
      method: 'POST',
      body: JSON.stringify({ target, params }),
    }),
  exportConfig: () => request<Record<string, unknown>>('/config/export'),
  importConfig: (settings: Record<string, unknown>, dryRun = false) =>
    request<{ diff: { key: string; current: unknown; incoming: unknown }[]; applied: boolean }>('/config/import', {
      method: 'POST',
      body: JSON.stringify({ settings, dry_run: dryRun }),
    }),
  getConfigHistory: (key?: string) =>
    request<{ items: import('./types').ConfigHistoryEntry[] }>(
      '/config/history' + (key ? '?key=' + encodeURIComponent(key) : ''),
    ),
  rollbackConfig: (key: string, version: number) =>
    request<import('./types').ConfigSaveResponse>('/config/rollback', {
      method: 'POST',
      body: JSON.stringify({ key, version }),
    }),

  // ---- 凭据中心（docs/04 §2.5）----
  listCredentials: () => request<{ items: import('./types').Credential[] }>('/credentials'),
  createCredential: (body: {
    platform: string
    kind: string
    label: string
    note?: string
    value: string
    expires_at?: number
  }) =>
    request<{ data: import('./types').Credential }>('/credentials', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateCredential: (
    id: string,
    body: { label?: string; note?: string; value?: string },
  ) =>
    request<{ data: import('./types').Credential }>(`/credentials/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteCredential: (id: string) =>
    request<{ ok: boolean }>(`/credentials/${id}`, { method: 'DELETE' }),
  checkCredential: (id: string) =>
    request<{ ok: boolean; status: string; message: string }>(`/credentials/${id}/check`, {
      method: 'POST',
    }),

  // ---- B 站扫码登录（免手动 Cookie 的凭据获取通道）----
  biliQrStart: () =>
    request<{ data: { url: string; qrcode_key: string; expires_in: number } }>(
      '/credentials/bilibili/qrcode/start',
      { method: 'POST', body: '{}' },
    ),
  biliQrPoll: (qrcodeKey: string) =>
    request<{
      data: { status: 'waiting_scan' | 'scanned' | 'success' | 'expired' | 'unknown'; message: string }
    }>('/credentials/bilibili/qrcode/poll', {
      method: 'POST',
      body: JSON.stringify({ qrcode_key: qrcodeKey }),
    }),


  // ---- 媒体库（docs/04 §2.8）----
  listFiles: (params: Record<string, string> = {}) => {
    const qs = new URLSearchParams(params).toString()
    return request<import('./types').MediaListResponse>('/files' + (qs ? '?' + qs : ''))
  },
  fileDownloadUrl: (id: string) => `${BASE}/files/${id}/download`,
  filePreviewUrl: (id: string) => `${BASE}/files/${id}/preview`,
  /** 封面图片地址（视频/音频有封面时可用；无封面返回 404）。 */
  fileCoverUrl: (id: string) => `${BASE}/files/${id}/cover`,
  /** 抽取封面候选帧（从视频按时间点抽 N 帧）。 */
  coverCandidates: (id: string) =>
    request<{ items: { id: string; url: string; at_sec: number; label: string }[] }>(
      `/files/${id}/cover/candidates`,
      { method: 'POST' },
    ),
  /** 把选中的候选帧设为正式封面。 */
  setCover: (id: string, file: string) =>
    request<{ ok: boolean; cover_path: string }>(`/files/${id}/cover`, {
      method: 'POST',
      body: JSON.stringify({ file }),
    }),
  /** 编辑媒体元数据（只传要改的字段）。 */
  updateMediaMeta: (
    id: string,
    fields: {
      title?: string
      uploader?: string
      description?: string
      tags?: string
      duration?: number
    },
  ) =>
    request<{ ok: boolean; file: import('./types').MediaFile }>(`/files/${id}`, {
      method: 'PATCH',
      body: JSON.stringify(fields),
    }),
  /** AI 刮削元数据（从字幕/简介提取结构化信息）。 */
  scrapeMedia: (id: string) =>
    request<{
      ok: boolean
      result: {
        title: string
        uploader: string
        description: string
        tags: string[]
        summary: string
      }
    }>(`/files/${id}/scrape`, { method: 'POST' }),
  /** 媒体文件按需提取音频或转码（POST /files/:id/convert）。 */
  convertFile: (id: string, target: 'mp3' | 'mp4') =>
    request<{ ok: boolean; mode: string; file: import('./types').MediaFile }>(`/files/${id}/convert`, {
      method: 'POST',
      body: JSON.stringify({ target }),
    }),
  /** 媒体文件生成 AI 结构化总结（POST /files/:id/summary）。 */
  mediaSummary: (id: string) =>
    request<{ ok: boolean; summary: string }>(`/files/${id}/summary`, { method: 'POST' }),
  /** 媒体库删文件（删磁盘文件 + 索引；与「删任务记录」彻底分离）。 */
  deleteFile: (id: string) => request<{ ok: boolean }>(`/files/${id}`, { method: 'DELETE' }),

  // ---- 订阅（docs/04 §2.6）----
  listSubscriptions: () => request<{ items: import('./types').Subscription[] }>('/subscriptions'),
  createSubscription: (body: {
    source_url: string
    source_type?: string
    mode?: string
    quality?: string
    save_rule?: string
    interval_min?: number
    credential_id?: string
    range_from?: number
    range_to?: number
    preview?: boolean
  }) =>
    request<{ data: import('./types').Subscription | import('./types').ParsePreview; preview?: boolean }>(
      '/subscriptions',
      { method: 'POST', body: JSON.stringify(body) },
    ),
  updateSubscription: (
    id: string,
    body: {
      mode?: string
      quality?: string
      save_rule?: string
      interval_min?: number
      enabled?: boolean
      range_from?: number
      range_to?: number
    },
  ) =>
    request<{ data: import('./types').Subscription }>(`/subscriptions/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteSubscription: (id: string) =>
    request<{ ok: boolean }>(`/subscriptions/${id}`, { method: 'DELETE' }),
  checkSubscriptionNow: (id: string) =>
    request<{ ok: boolean; queued?: number; checking?: boolean; message?: string }>(
      `/subscriptions/${id}/check-now`,
      { method: 'POST' },
    ),
  listSubscriptionItems: (id: string) =>
    request<{ items: import('./types').SubscriptionItem[] }>(`/subscriptions/${id}/items`),

  // ---- 直播（docs/04 §2.7）----
  listLiveSources: () => request<import('./types').LiveListResponse>('/live-sources'),
  createLiveSource: (body: {
    platform: string
    room_url: string
    title?: string
    quality?: string
    record_plan?: string
    schedule_json?: string
    segment_min?: number
    check_interval_sec?: number
    credential_id?: string
  }) =>
    request<{ data: import('./types').LiveSource }>('/live-sources', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  updateLiveSource: (
    id: string,
    body: {
      title?: string
      quality?: string
      record_plan?: string
      schedule_json?: string
      segment_min?: number
      check_interval_sec?: number
      enabled?: boolean
      credential_id?: string
    },
  ) =>
    request<{ data: import('./types').LiveSource }>(`/live-sources/${id}`, {
      method: 'PUT',
      body: JSON.stringify(body),
    }),
  deleteLiveSource: (id: string) =>
    request<{ ok: boolean }>(`/live-sources/${id}`, { method: 'DELETE' }),
  listLiveRecordings: (id: string) =>
    request<{ items: import('./types').LiveRecording[] }>(`/live-sources/${id}/recordings`),
  recordLive: (id: string) =>
    request<{ data: import('./types').LiveRecording; task: import('./types').Task }>(
      `/live-sources/${id}/record`,
      { method: 'POST' },
    ),

  // ---- 通知（docs/04 §2.9）----
  listNotifications: (unreadOnly = false) =>
    request<{ items: import('./types').Notification[]; unread: number }>(
      '/notifications' + (unreadOnly ? '?unread=1' : ''),
    ),
  markNotificationsRead: (ids: string[] = [], all = false) =>
    request<{ updated: number; unread: number }>('/notifications/read', {
      method: 'POST',
      body: JSON.stringify({ ids, all }),
    }),

  // ---- API Token（docs/04 §1.1）----
  listTokens: () => request<{ items: import('./types').ApiToken[] }>('/tokens'),
  createToken: (name: string, scope: number, expiresInHours = 0) =>
    request<{ data: import('./types').ApiToken; token: string; notice: string }>('/tokens', {
      method: 'POST',
      body: JSON.stringify({ name, scope, expires_in_hours: expiresInHours }),
    }),
  revokeToken: (id: string) => request<{ ok: boolean }>(`/tokens/${id}`, { method: 'DELETE' }),

  // ---- 外部集成通道（docs/04 §2.10 / docs/08 W4.6–W4.8）----
  integrationStatus: () =>
    request<{ data: import('./types').IntegrationStatus }>('/integrations/status'),
  testQB: () => request<import('./types').IntegrationTestResult>('/integrations/qb/test', { method: 'POST' }),
  testN115: () => request<import('./types').IntegrationTestResult>('/integrations/n115/test', { method: 'POST' }),
  telegramStatus: () => request<{ data: import('./types').TelegramStatus }>('/integrations/telegram/status'),
  // Telegram 账号扫码登录（登录态下载公开页下不了的频道帖子）。
  // qrcode 的 url 带登录 token：只渲染二维码，不进 console / 日志。
  telegramUserStatus: () =>
    request<{ data: import('./types').TelegramUserStatus }>('/integrations/telegram/user/status'),
  telegramUserQrStart: () =>
    request<{ data: import('./types').TelegramUserQrStart }>('/integrations/telegram/user/qrcode/start', {
      method: 'POST',
    }),
  telegramUserQrStatus: () =>
    request<{ data: import('./types').TelegramUserQrStatus }>('/integrations/telegram/user/qrcode/status'),
  telegramUserLogout: () =>
    request<{ data: { logged_in: boolean } }>('/integrations/telegram/user/logout', { method: 'POST' }),
  wechatStatus: () =>
    request<{ enabled: boolean; appid?: string; webhook_url?: string }>('/integrations/wechat/status'),
  clawbotStatus: () => request<{ data: import('./types').ClawBotStatus }>('/integrations/clawbot/status'),
  clawbotLoginStart: () =>
    request<{ session_id: string; qr_content: string }>('/integrations/clawbot/login/start', { method: 'POST' }),
  clawbotLoginPoll: (sessionId: string) =>
    request<{ state: import('./types').ClawBotLoginState }>('/integrations/clawbot/login/poll', {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId }),
    }),
  clawbotLoginVerify: (sessionId: string, code: string) =>
    request<{ state: import('./types').ClawBotLoginState }>('/integrations/clawbot/login/verify', {
      method: 'POST',
      body: JSON.stringify({ session_id: sessionId, code }),
    }),
  clawbotLogout: () => request<{ ok: boolean }>('/integrations/clawbot/logout', { method: 'POST' }),

  // ---- Muse 连接（Meta AI 助手经远程 MCP 端点 /mcp 接入，docs/16「远程 MCP」）----
  museStatus: () => request<{ data: import('./types').MuseStatus }>('/integrations/muse/status'),
  museConnect: () =>
    request<{ data: import('./types').MuseConnectResult }>('/integrations/muse/connect', { method: 'POST' }),
  museDisconnect: () => request<{ ok: boolean }>('/integrations/muse/disconnect', { method: 'POST' }),
  museTest: () => request<{ data: import('./types').MuseTestResult }>('/integrations/muse/test', { method: 'POST' }),

  // ---- 系统（docs/04 §2.9）----
  queueStats: () => request<import('./types').QueueStats>('/system/queue'),
  restartService: () =>
    request<{ ok: boolean; waited_sec: number; still_running: number; message: string }>(
      '/system/restart',
      { method: 'POST' },
    ),
  diagPreview: () =>
    request<{ preview: boolean; manifest: Record<string, unknown>; log_sample: string[] }>(
      '/system/diag/export?preview=1',
    ),
  /** 下载诊断包（zip 字节流，非 JSON）。 */
  diagExport: () => requestBlob('/system/diag/export'),

  // ---- 仪表盘：统计 / 监控 / 日志 / 偏好（docs/04 §2.10、§2.13）----
  statsSummary: () => request<import('./types').SummaryStats>('/system/stats/summary'),
  statsTrend: (days: 7 | 30 = 7) =>
    request<import('./types').TrendResult>(`/system/stats/trend?days=${days}`),
  monitorSnapshot: () => request<import('./types').MonitorSnapshot>('/system/monitor'),
  monitorHistory: (range: '1h' | '24h' = '1h') =>
    request<import('./types').MonitorHistory>(`/system/monitor/history?range=${range}`),
  /** 运行日志（level 逗号多选 / module / q / from / to / limit / cursor）。 */
  logs: (params: Record<string, string> = {}) => {
    const qs = new URLSearchParams(params).toString()
    return request<import('./types').LogPage>('/logs' + (qs ? '?' + qs : ''))
  },
  /** 主页布局偏好：layout 是 JSON **字符串**（hidden/order 两个数组）。 */
  getPreferences: () =>
    request<{ data: { layout: string } }>('/user/preferences'),
  savePreferences: (layout: string) =>
    request<{ data: { layout: string } }>('/user/preferences', {
      method: 'PUT',
      body: JSON.stringify({ layout }),
    }),
}
