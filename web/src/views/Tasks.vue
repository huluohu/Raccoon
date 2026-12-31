<script setup lang="ts">
// 下载主战场（docs/07 §3）：提交 → 解析预览 → 实时任务列表 → 详情抽屉。
// 状态与进度一律来自服务端（store 内 SSE 打补丁 + 全量对账），本页不推算业务状态。
//
// 父子任务（docs/05 §5）：父任务不显示自己的进度条（其进度是子项聚合值），
// 父卡只显示「已完成 X/Y」；展开后逐条列出子任务（状态点 + 进度条 + 标题）。
// 「重试失败项」一次调用 POST /tasks/batch（action=retry），只传失败的子任务 ID。
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { api } from '@/api/client'
import { useShortcuts } from '@/composables/useShortcuts'
import { useTaskTree, type FilterKey } from '@/composables/useTaskTree'
import { useTasksStore } from '@/stores/tasks'
import { useToastStore } from '@/stores/toast'
import type { ParsePreview, Task, TaskEvent, TaskFile, TaskStatus } from '@/api/types'
import { ApiError } from '@/api/types'
import { errorText, formatBytes, formatDuration } from '@/utils/format'
import RButton from '@/components/base/RButton.vue'
import PageHeader from '@/components/base/PageHeader.vue'
import RDialog from '@/components/base/RDialog.vue'
import DetailDrawer from '@/components/base/DetailDrawer.vue'
import QuickSubmit from '@/components/shell/QuickSubmit.vue'
import PlatformBadge from '@/components/task/PlatformBadge.vue'
import TaskList from '@/components/task/TaskList.vue'
import TaskDetail from '@/components/task/TaskDetail.vue'
import DeleteFileDialog from '@/components/media/DeleteFileDialog.vue'

const router = useRouter()
const tasks = useTasksStore()
const toast = useToastStore()

// ---- 单条提交 ----
const url = ref('')
const submitting = ref(false)
const parseErr = ref('')
const preview = ref<ParsePreview | null>(null)

/** 预览里各清晰度的媒体直链域名（去重）。 */
const mediaHostPreview = computed(() => {
  const hosts = (preview.value?.formats ?? [])
    .map((f) => f.host)
    .filter((h): h is string => !!h)
  return [...new Set(hosts)].join('、')
})
const chosenQuality = ref('')
/** 产物格式：''=源格式（默认）/ mp4 / mp3；post 阶段由 ffmpeg remux 或转码。 */
const chosenFormat = ref('')

/**
 * 提交模式：media=下载媒体（默认，解析预览选清晰度）/ webpage=存网页。
 *
 * 存网页没有清晰度可挑，解析预览对它没有意义——该模式下主按钮直接入队
 * （kind="webpage" 强制后端走网页存档引擎），批量导入同理免解析直接提交。
 * 普通网页链接在 media 模式下仍由后端自动分类，这里只是显式强制入口。
 */
const submitMode = ref<'media' | 'webpage'>('media')
const isWebpageMode = computed(() => submitMode.value === 'webpage')
/** 存网页开关：整页截图（默认关，初值跟设置 download.webpage_screenshot）/ 强制渲染。 */
const webpageScreenshot = ref(false)
const webpageForceRender = ref(false)
/** 提交时透传的任务 options（只带显式勾选，截图关也显式传 false 覆盖设置项）。 */
const webpageOptions = computed<Record<string, boolean>>(() => ({
  webpage_screenshot: webpageScreenshot.value,
  ...(webpageForceRender.value ? { webpage_force_render: true } : {}),
}))

function setSubmitMode(mode: 'media' | 'webpage') {
  if (submitMode.value === mode) return
  submitMode.value = mode
  // 预览卡是 media 模式的产物（选了清晰度才加入下载），切模式后留着会
  // 让人以为它也能按新模式提交——直接收起，错误提示一并清掉。
  preview.value = null
  parseErr.value = ''
  batchErr.value = ''
}

/** 是否磁力链接（只有磁力才能交给 qB / 115 通道）。 */
function isMagnet(u: string): boolean {
  return /^magnet:\?/i.test((u || '').trim())
}
/** 下载通道：''=自动（按存储策略）/ qb / n115。只对磁力链接有意义。 */
const chosenKind = ref('')
/** 批量面板的下载通道选择（整批生效）。 */
/** 下载范围（合集/频道取前几条；0 = 全部）。 */
const chosenPlaylistItems = ref(0)
/** 详情抽屉的加载错误（区分「加载失败」与「本来就没有」）。 */
const detailErr = ref('')
const batchKind = ref('')
/** 批量面板的产物格式选择（整批生效）。 */
const batchFormat = ref('')

/**
 * 「跳过预览」配置（download.skip_preview）。
 *
 * 2026-10-30 修死开关：这项配置此前**只有注册表定义，没有任何代码读它**——
 * 设置页摆着一个开关，拨了不起任何作用（用户以为坏了）。
 * 现在真正生效：开启后提交链接直接入队，不弹解析预览卡。
 */
const skipPreview = ref(false)

/** 读取与本视图相关的配置项（失败不阻断——拿不到就用默认值）。 */
async function loadViewConfig(): Promise<void> {
  try {
    const res = await api.getConfig()
    const items = res.items ?? []
    const v = items.find((it: { key: string; value?: unknown }) => it.key === 'download.skip_preview')?.value
    skipPreview.value = v === true || v === 'true'
    const shot = items.find(
      (it: { key: string; value?: unknown }) => it.key === 'download.webpage_screenshot',
    )?.value
    webpageScreenshot.value = shot === true || shot === 'true'
  } catch {
    /* 配置读不到不影响主流程 */
  }
}

onMounted(() => {
  void loadViewConfig()
})

async function onPreview(target?: string) {
  // 用 QuickSubmit 抛上来的链接（它已做过格式校验 + 分享文案提取），
  // 不要重新读 url.value —— 那是原始输入，可能还带着一整段分享文案。
  const link = (target ?? url.value).trim()
  if (!link || submitting.value) return
  submitting.value = true
  parseErr.value = ''
  preview.value = null
  // 存网页模式：没有清晰度可挑，不走解析预览，直接带 kind 入队。
  if (isWebpageMode.value) {
    if (!/^https?:\/\//i.test(link)) {
      parseErr.value = '存网页只支持 http(s) 链接，磁力 / ed2k 请切回「下载媒体」'
      submitting.value = false
      return
    }
    try {
      await tasks.submit(link, undefined, undefined, 'webpage', undefined, webpageOptions.value)
      url.value = ''
      toast.success('已加入存网页队列')
    } catch (e) {
      parseErr.value = errorText(e, '加入存网页失败')
    } finally {
      submitting.value = false
    }
    return
  }
  // ed2k 链接没有「解析预览」（下载由 aMule 完成），直接入队。
  if (/^ed2k:\/\//i.test(link)) {
    try {
      await tasks.submit(link)
      url.value = ''
      toast.success('ed2k 任务已加入队列（aMule 通道）')
    } catch (e) {
      parseErr.value = errorText(e, '加入下载失败')
    } finally {
      submitting.value = false
    }
    return
  }
  // 跳过预览：直接入队（用默认画质），不弹预览卡。
  if (skipPreview.value) {
    try {
      await tasks.submit(link)
      url.value = ''
      toast.success('已加入下载队列')
    } catch (e) {
      parseErr.value = errorText(e, '加入下载失败')
    } finally {
      submitting.value = false
    }
    return
  }
  try {
    const res = await tasks.preview(link)
    preview.value = res.data
    // 默认选中最高档（后端 formats 已按分辨率降序，末位可能是 audio）。
    const videoFormats = res.data.formats.filter((f) => f.quality !== 'audio')
    chosenQuality.value = videoFormats[0]?.quality ?? 'best'
  } catch (e) {
    parseErr.value = errorText(e, '解析失败')
  } finally {
    submitting.value = false
  }
}

async function onAddToDownload() {
  if (!preview.value) return
  submitting.value = true
  parseErr.value = ''
  try {
    await tasks.submit(
      preview.value.url,
      chosenQuality.value,
      chosenFormat.value,
      chosenKind.value,
      chosenPlaylistItems.value,
    )
    preview.value = null
    url.value = ''
    toast.success('已加入下载队列')
  } catch (e) {
    parseErr.value = errorText(e, '加入下载失败')
  } finally {
    submitting.value = false
  }
}


// ---- 批量导入（多行链接 → 拆行去重 → 逐条解析预览 → 普通入队 / 建父子任务）----

const batchOpen = ref(false)
const batchText = ref('')
const batchParsing = ref(false)
const batchSubmitting = ref(false)
const batchErr = ref('')

interface BatchItem {
  url: string
  preview: ParsePreview | null
  error: string
  quality: string
}

/** 批量条目（与 batchText 同步，保留已解析结果）。 */
const batchItems = ref<BatchItem[]>([])

/** 拆行 + 去重（保持出现顺序）。URL 内不含空白，按空白切分可兼容多行与空格混排。 */
function splitUrls(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const raw of text.split(/\s+/)) {
    const u = raw.trim()
    if (!u || seen.has(u)) continue
    seen.add(u)
    out.push(u)
  }
  return out
}

function syncBatchItems() {
  const urls = splitUrls(batchText.value)
  const prev = new Map(batchItems.value.map((i) => [i.url, i]))
  batchItems.value = urls.map((u) => prev.get(u) ?? { url: u, preview: null, error: '', quality: '' })
}

/** 已解析成功的条目（提交只用这些；解析失败的不静默丢弃，而是明确提示）。 */
const parsedItems = computed(() => batchItems.value.filter((i) => i.preview !== null))

/** 批量可提交条数：存网页免解析，粘了几条就能交几条；下载媒体只算解析成功的。 */
const batchReadyCount = computed(() =>
  isWebpageMode.value ? batchItems.value.length : parsedItems.value.length,
)

/**
 * 批量解析的节流参数。
 *
 * 解析接口限流 **20 次/分钟/IP**（后端 server.go 的 parseLimiter）。批量导入
 * 50 条时，前 20 条秒过、后面 30 条全被 429，用户看到的是「30 个链接解析失败」
 * ——既不知道为什么失败，也没法重试。2026-10-30 起：
 *   - 主动按 3.2s/条 的节奏发（低于 20 次/分钟的限额），从源头避开限流；
 *   - 万一还是撞上限流，等一个窗口再重试，不直接判失败。
 */
const PARSE_PACE_MS = 3200
const RATE_LIMIT_RETRIES = 3
const RATE_LIMIT_BACKOFF_MS = 15000

function sleep(ms: number): Promise<void> {
  return new Promise((r) => window.setTimeout(r, ms))
}

async function onBatchParse() {
  if (batchParsing.value) return
  batchParsing.value = true
  batchErr.value = ''
  let paced = false
  for (const item of batchItems.value) {
    if (item.preview || item.error) continue
    // 节流：除第一条外，每条之间至少隔 PARSE_PACE_MS。
    if (paced) await sleep(PARSE_PACE_MS)
    paced = true
    let tries = 0
    for (;;) {
      try {
        const res = await tasks.preview(item.url)
        item.preview = res.data
        const videoFormats = res.data.formats.filter((f) => f.quality !== 'audio')
        item.quality = videoFormats[0]?.quality ?? 'best'
        break
      } catch (e) {
        // 限流：等一个窗口重试，而不是直接判这条失败。
        if (e instanceof ApiError && e.code === 'RATE_LIMITED' && tries < RATE_LIMIT_RETRIES) {
          tries += 1
          batchErr.value = `解析接口限流（20 次/分钟），正在等待后重试…（已重试 ${tries} 次）`
          await sleep(RATE_LIMIT_BACKOFF_MS)
          continue
        }
        item.error = errorText(e, '解析失败')
        break
      }
    }
  }
  batchItems.value = [...batchItems.value]
  batchParsing.value = false
  const failed = batchItems.value.filter((i) => i.error).length
  if (failed) batchErr.value = `${failed} 个链接解析失败，未纳入本次提交`
}

async function onBatchSubmit(mode: 'normal' | 'parent') {
  if (batchSubmitting.value) return
  // 存网页整批免解析：粘贴的链接直接带 kind 提交（与单条同一口径）。
  const webpage = isWebpageMode.value
  const items = webpage ? batchItems.value : parsedItems.value
  if (!items.length) {
    batchErr.value = webpage ? '还没有链接，先粘贴要存的网页链接' : '没有已解析成功的链接，请先解析预览'
    return
  }
  // 服务端上限：POST /tasks 最多 50 条，POST /tasks/parent 最多 200 条（backend task_handler.go）。
  const limit = mode === 'parent' ? 200 : 50
  if (items.length > limit) {
    batchErr.value = `本次有 ${items.length} 个链接，超过单次上限 ${limit} 条，请分批提交`
    return
  }
  batchSubmitting.value = true
  batchErr.value = ''
  // 通道与产物格式对整批生效（批量面板上的单选）。
  //
  // 2026-10-30 修：批量此前**只带 quality**，convert_to 与 kind 全丢——
  // 于是批量提交的任务永远拿不到 mp4/mp3（单条预览有这两项，批量没有），
  // 用户在批量面板里根本选不到产物格式。
  // 存网页不带 quality / convert_to / 通道：那些是媒体下载的概念，
  // kind="webpage" 一项就把整批强制到网页存档引擎。
  const payload: {
    url: string
    quality?: string
    kind?: string
    convert_to?: string
    options?: Record<string, boolean>
  }[] = webpage
    ? items.map((i) => ({ url: i.url, kind: 'webpage', options: webpageOptions.value }))
    : items.map((i) => ({
        url: i.url,
        quality: i.quality || 'best',
        ...(batchKind.value ? { kind: batchKind.value } : {}),
        ...(batchFormat.value ? { convert_to: batchFormat.value } : {}),
      }))
  try {
    if (mode === 'parent') {
      // 父任务创建走 POST /tasks/parent（docs/05 §5）：父卡聚合子进度。
      const res = await tasks.submitParent(payload, webpage ? undefined : payload[0].quality)
      toast.success(`已创建批量任务，共 ${res.child_total} 个子项`)
    } else {
      // 普通任务走 POST /tasks。
      const res = await tasks.submitBatch(payload)
      const conflicts = res.conflicts?.length ?? 0
      if (conflicts) toast.warning(`已加入 ${res.data.length} 个，${conflicts} 个链接已在队列中`)
      else toast.success(webpage ? `已加入 ${res.data.length} 个存网页任务` : `已加入 ${res.data.length} 个下载任务`)
    }
    batchText.value = ''
    batchItems.value = []
  } catch (e) {
    batchErr.value = errorText(e, '批量提交失败')
  } finally {
    batchSubmitting.value = false
  }
}

/** 把单条预览（多半是合集）送进批量面板。 */
function pushPreviewToBatch() {
  if (!preview.value) return
  batchOpen.value = true
  batchText.value = batchText.value ? `${batchText.value}\n${preview.value.url}` : preview.value.url
  syncBatchItems()
  preview.value = null
  url.value = ''
}

watch(batchText, syncBatchItems)

// ---- 筛选 ----
const filter = ref<FilterKey>('all')

const FILTERS: { key: FilterKey; label: string }[] = [
  { key: 'all', label: '全部' },
  { key: 'active', label: '进行中' },
  { key: 'done', label: '已完成' },
  { key: 'failed', label: '失败' },
  { key: 'cancelled', label: '已取消' },
]

// ---- 任务树（父 → 子）----
// 树与筛选逻辑放在 composable 里：列表组件和键盘导航必须看同一份「可见行」，
// 两边各算一份会漂移（筛选变了、键盘光标还停在看不见的行上）。
const { visibleRoots, childrenOf, shownChildren, isParent, statOf } = useTaskTree({
  allTasks: computed<Task[]>(() => tasks.items ?? []),
  filter,
  childStats: computed(() => tasks.childStats),
})

/** 展开状态（父任务 ID 集合）。 */
const expanded = ref<Set<string>>(new Set())

function toggleExpand(id: string) {
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}

function countOf(key: FilterKey): number {
  const c = tasks.counts
  if (!c) return 0
  switch (key) {
    case 'all':
      return tasks.items?.length ?? 0
    case 'active':
      return (c.waiting ?? 0) + (c.parsing ?? 0) + (c.downloading ?? 0) + (c.post ?? 0)
    default:
      return c[key as TaskStatus] ?? 0
  }
}

// ---- 详情抽屉 ----
const detail = ref<Task | null>(null)
const detailEvents = ref<TaskEvent[]>([])
const detailFiles = ref<TaskFile[]>([])

async function openDetail(t: Task) {
  detail.value = t
  detailEvents.value = []
  detailFiles.value = []
  detailErr.value = ''
  try {
    const ev = await tasks.events(t.id)
    const files = await fetchDetail(t.id)
    // 期间可能已切换到别的任务，丢弃过期响应。
    if (detail.value?.id !== t.id) return
    detailEvents.value = ev
    detailFiles.value = files
  } catch (e) {
    // 2026-10-30 修（静默失败）：原先 catch 是空的——详情加载失败时，
    // 抽屉里显示的是「还没有日志记录」与空产物列表，**与「真的没有日志/产物」
    // 长得一模一样**，用户无法分辨是加载失败还是真的没数据。
    // 现在如实报错，并允许重试。
    if (detail.value?.id !== t.id) return
    detailErr.value = errorText(e, '详情加载失败')
  }
}

/** 拉详情并同步最新任务体：列表行是快照，error/scheduled_at 等字段可能在打开期间已变
 *  （如重试等待期的 auto_retry 错误），详情区必须以 GET /tasks/{id} 的最新值为准。
 *  用 Object.assign 合并而非整体替换：detail 与列表行是同一对象，SSE patch 才能继续生效。 */
async function fetchDetail(id: string): Promise<TaskFile[]> {
  const { api } = await import('@/api/client')
  const res = await api.taskDetail(id)
  if (res.data && detail.value?.id === res.data.id) Object.assign(detail.value, res.data)
  return res.files ?? []
}

function closeDetail() {
  detail.value = null
}

// ---- 行操作 ----
const busyId = ref('')
async function runAction(id: string, fn: (taskId: string) => Promise<void>) {
  busyId.value = id
  try {
    await fn(id)
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '操作失败')
  } finally {
    busyId.value = ''
  }
}

/** 父卡「重试失败项」：一次 batch 调用，只传失败的子任务 ID（docs/05 §5）。 */
/** 置顶/取消置顶（仅 waiting）。 */
async function pinTask(t: Task) {
  try {
    await tasks.setPriority(t.id, (t.priority ?? 0) > 0 ? 0 : 1)
    toast.success((t.priority ?? 0) > 0 ? '已取消置顶' : '已置顶：下一个空位优先领取')
  } catch (e) {
    toast.error(e instanceof Error ? e.message : '置顶失败')
  }
}

async function retryFailedChildren(parent: Task) {
  const failedChildren = childrenOf(parent.id).filter((c) => c.status === 'failed')
  if (!failedChildren.length) {
    toast.warning('没有可重试的失败子项')
    return
  }
  busyId.value = parent.id
  try {
    const res = await tasks.batch('retry', failedChildren.map((c) => c.id))
    if (res.failed.length) {
      toast.warning(`已重试 ${res.succeeded.length} 项，${res.failed.length} 项失败：${res.failed[0].reason}`)
    } else {
      toast.success(`已重试 ${res.succeeded.length} 个失败子项`)
    }
    // 服务端上报的失败数大于已加载的失败子项数时，如实说明只重试了能看到的那些。
    const stat = statOf(parent.id)
    if (stat.failed > stat.loadedFailed) {
      toast.info(`服务端共 ${stat.failed} 项失败，当前列表只加载到 ${stat.loadedFailed} 项，已重试的部分如上`)
    }
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '重试失败项失败')
  } finally {
    busyId.value = ''
  }
}

// ---- 新任务插入高亮（docs/07 §6 列表变更 180ms）----
/** 本轮新出现的任务 ID：SSE 推送 / 提交成功后列表里多出来的那几条。
 *  长列表里「刚进来的在哪」是最常遇到的眼力问题，用金色软底扫一遍指一下位置，
 *  600ms 后自动撤（.row-flash 由 styles/motion.css 提供，不在组件里另写时长）。 */
const flashIds = ref<Set<string>>(new Set())
let flashTimers: number[] = []
/** 首屏对账不算「新插入」：用户第一次打开页面时，整个列表都是「刚看到」而不是「刚到来」，
 *  全部打高亮等于没有高亮。第一次变化只用来播种，之后多出来的才算新任务。 */
let flashSeeded = false

watch(
  () => (tasks.items ?? []).map((t) => t.id).join(','),
  (cur, prev) => {
    const prevIds = new Set((prev ?? '').split(',').filter(Boolean))
    const added = cur.split(',').filter((id) => id && !prevIds.has(id))
    if (!flashSeeded) {
      flashSeeded = true
      return
    }
    if (!added.length) return
    const next = new Set(flashIds.value)
    added.forEach((id) => next.add(id))
    flashIds.value = next
    added.forEach((id) => {
      flashTimers.push(
        window.setTimeout(() => {
          const clean = new Set(flashIds.value)
          clean.delete(id)
          flashIds.value = clean
        }, 600),
      )
    })
  },
)

// ---- 多选（docs/07 §7：Shift+Space 多选、↑↓ 移动，供批量重试/取消使用）----
const selectedIds = ref<Set<string>>(new Set())
/** 当前可聚焦的行索引（↑↓ 移动用）。 */
const cursorIndex = ref(0)

// ---- 删除确认（docs/07 §4：破坏性决策走 RDialog，默认焦点「取消」）----
/** 待删除的任务；null = 对话框关闭。 */
const pendingDelete = ref<Task | null>(null)

/** 行点击选中：Shift 表示追加多选，普通点击切换单选。 */
function onSelect(t: Task, ev?: MouseEvent) {
  const next = new Set(selectedIds.value)
  if (ev?.shiftKey) next.add(t.id)
  else if (next.has(t.id)) next.delete(t.id)
  else next.add(t.id)
  selectedIds.value = next
}

function toggleSelect(id: string) {
  const next = new Set(selectedIds.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selectedIds.value = next
}

/**
 * 批量操作（方案 §3「筛选/批量工具条」的另一半）。
 *
 * 批量删除是破坏性决策 → 走 RDialog 二次确认（§4「仅破坏性决策」）；
 * 批量重试/取消直接执行，逐条报告结果（后端 batch 接口语义）。
 * 操作完成后清空选择——留着旧选择会让用户误以为还能再操作一次已处理的行。
 */
async function onBatch(action: 'cancel' | 'retry' | 'delete', ids: string[]) {
  if (!ids.length) return
  if (action === 'delete') {
    pendingBatchDelete.value = ids
    return
  }
  busyId.value = 'batch'
  try {
    const res = await tasks.batch(action, ids)
    if (res.failed?.length) {
      toast.warning(`已处理 ${res.succeeded?.length ?? 0} 项，${res.failed.length} 项失败：${res.failed[0].reason}`)
    } else {
      toast.success(`已处理 ${res.succeeded?.length ?? ids.length} 项`)
    }
    selectedIds.value = new Set()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '批量操作失败')
  } finally {
    busyId.value = ''
  }
}

/** 批量删除的待确认任务 ID（null = 不弹确认框）。 */
const pendingBatchDelete = ref<string[] | null>(null)

async function confirmBatchDelete() {
  const ids = pendingBatchDelete.value
  pendingBatchDelete.value = null
  if (!ids?.length) return
  busyId.value = 'batch'
  try {
    const res = await tasks.batch('delete', ids)
    if (res.failed?.length) {
      toast.warning(`已删除 ${res.succeeded?.length ?? 0} 项，${res.failed.length} 项失败：${res.failed[0].reason}`)
    } else {
      toast.success(`已删除 ${res.succeeded?.length ?? ids.length} 项`)
    }
    selectedIds.value = new Set()
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '批量删除失败')
  } finally {
    busyId.value = ''
  }
}

function gotoConnections() {
  detail.value = null
  router.push('/connections')
}

// ---- 快捷键（docs/07 §7）----
// `/` 聚焦本页提交框（下载主战场就在这）。
useShortcuts({
  focusSubmit: () => {
    document.getElementById('task-url-input')?.focus()
  },
  rows: () => visibleRoots.value.map((t) => ({ id: t.id, status: t.status })),
  cursorIndex,
  openRow: (id) => {
    const t = visibleRoots.value.find((r) => r.id === id)
    if (t) void openDetail(t)
  },
  toggleSelect,
  // Esc：先关详情；详情已关时清空多选。返回 false 表示还有下一层要处理。
  onEsc: () => {
    if (detail.value) {
      detail.value = null
      return false
    }
    if (selectedIds.value.size) {
      selectedIds.value = new Set()
      return false
    }
    return false
  },
  retryRow: (id) => void runAction(id, tasks.retry),
})

/** 确认删除：仅在用户于 RDialog 中明确确认后才真正删除。 */
async function confirmDelete() {
  const t = pendingDelete.value
  pendingDelete.value = null
  if (!t) return
  await runAction(t.id, tasks.remove)
}

/**
 * 删单个产物文件（详情抽屉里点「删除」触发）。
 *
 * 分两步：先只记下待删文件并弹共用确认框（DeleteFileDialog），确认后才真发请求。
 * 详情组件只发事件、不弹窗，破坏性决策的实现只此一处。
 *
 * 与「删任务记录」彻底分离：任务记录走 DELETE /tasks/{id}（软删，文件留在磁盘），
 * 这里走 DELETE /tasks/{id}/files/{fileId}（真删磁盘 + 索引）。
 * 成功后重拉产物列表——不能本地数组过滤，否则与服务端出现第二份真相。
 */
const pendingDetailFile = ref<TaskFile | null>(null)

async function confirmDeleteDetailFile() {
  const file = pendingDetailFile.value
  const t = detail.value
  pendingDetailFile.value = null
  if (!file || !t) return
  busyId.value = t.id
  try {
    const { api } = await import('@/api/client')
    await api.deleteTaskFile(t.id, file.id)
    detailFiles.value = await fetchDetail(t.id)
    toast.success('文件已删除')
  } catch (e) {
    toast.error(e instanceof ApiError ? e.message : '文件删除失败')
  } finally {
    busyId.value = ''
  }
}

/** 产物文件名（取路径末段，确认框里展示给人看）。 */
function baseName(path: string): string {
  const parts = path.split('/')
  return parts[parts.length - 1] || path
}

onMounted(async () => {
  await tasks.refresh()
})

onBeforeUnmount(() => {
  flashTimers.forEach((t) => window.clearTimeout(t))
  flashTimers = []
  // 注意：这里**不能**调 tasks.disconnect()。
  // SSE 是全局单连接，生命周期归 App.vue 管（会话就绪时建、会话失效时断）。
  // 页面级视图擅自断开，离开本页后就没有任何人重连——
  // 侧栏的连接徽章会永远停在「重连中」，而服务端那条连接其实早断了。
})
</script>

<template>
  <section class="page">
    <PageHeader eyebrow="TASKS" title="下载" sub="粘贴链接 → 解析预览 → 加入队列，进度实时推送">
      <template #actions>
        <div class="conn" :class="tasks.connected ? 'ok' : 'off'">
          <span class="dot" aria-hidden="true" />
          {{ tasks.connected ? '实时已连接' : '实时未连接' }}
        </div>
      </template>
    </PageHeader>

    <!-- 系统告警条：可手动关闭。此前 warning 只有 setter 没有清除入口，
         磁盘低水位这类告警会永久挂在页面上（即使条件早已恢复）。 -->
    <p v-if="tasks.warning" class="alert">
      <span class="alert-text">{{ tasks.warning }}</span>
      <button type="button" class="alert-close" aria-label="关闭告警" @click="tasks.dismissWarning()">知道了</button>
    </p>

    <!-- 解析预览区：贴链接先解析看看清晰度，选好再加入队列；
         多条链接走「批量导入」。
         错误分两类：解析/列表这类页面级错误走下方 .err 段落（带重试上下文），
         提交框自身的校验错误交给 QuickSubmit 内联。 -->
    <div class="submit">
      <!-- 模式切换与说明同行、靠右收着：默认仍是下载媒体，存网页是显式入口，
           不抢输入框那一行的位置（解析预览/批量导入与输入框同行的布局不变）。 -->
      <div class="submit-head">
        <p class="submit-label">
          {{ isWebpageMode ? '把整个网页存下来，单 HTML 与 Markdown 正文一并保存' : '先解析看看清晰度，选好再加入队列' }}
        </p>
        <div class="mode-switch" role="radiogroup" aria-label="提交模式">
          <button
            v-for="opt in [
              { v: 'media' as const, label: '下载媒体' },
              { v: 'webpage' as const, label: '存网页' },
            ]"
            :key="opt.v"
            type="button"
            role="radio"
            class="mode-btn"
            :class="{ on: submitMode === opt.v }"
            :aria-checked="submitMode === opt.v"
            @click="setSubmitMode(opt.v)"
          >
            {{ opt.label }}
          </button>
        </div>
      </div>
      <div v-if="isWebpageMode" class="webpage-opts">
        <label class="webpage-opt">
          <input v-model="webpageScreenshot" type="checkbox" />
          整页截图
        </label>
        <label class="webpage-opt">
          <input v-model="webpageForceRender" type="checkbox" />
          强制渲染
        </label>
        <span class="webpage-opt-hint">默认静态抓取，页面不完整时自动升级浏览器渲染；开截图或强制渲染会直接用浏览器，明显变慢</span>
      </div>
      <QuickSubmit
        v-model="url"
        input-id="task-url-input"
        :max-width="1440"
        :placeholder="isWebpageMode ? '粘贴要保存的网页链接，提交后直接入队' : '粘贴视频 / 音频 / 合集链接，支持 B 站、YouTube 等 yt-dlp 可解析站点'"
        :submitting="submitting"
        @submit="onPreview"
      >
        <template #actions="{ submit, disabled }">
          <RButton variant="accent" :disabled="disabled" @click="submit">
            {{ isWebpageMode ? '存网页' : '解析预览' }}
          </RButton>
          <RButton variant="ghost" @click="batchOpen = !batchOpen">
            {{ batchOpen ? '收起批量导入' : '批量导入' }}
          </RButton>
        </template>
      </QuickSubmit>
    </div>
    <p v-if="parseErr" class="err">{{ parseErr }}</p>
    <p v-else-if="tasks.error" class="err">{{ tasks.error }}</p>

    <!-- 解析预览卡（单条） -->
    <article v-if="preview" class="card preview">
      <img
        v-if="preview.thumbnail"
        :src="preview.thumbnail"
        :alt="preview.title"
        class="thumb"
        referrerpolicy="no-referrer"
      />
      <div v-else class="thumb ph" aria-hidden="true" />
      <div class="pv-body">
        <p class="pv-title">{{ preview.title || preview.url }}</p>
        <p class="pv-meta">
          <PlatformBadge :platform="preview.platform" />
          <span v-if="preview.uploader">{{ preview.uploader }}</span>
          <span class="tnum">时长 {{ formatDuration(preview.duration) }}</span>
          <span v-if="preview.is_playlist" class="pill pill--warn">合集</span>
          <!-- 列表条目数：预览只解析第一条，下载阶段默认会拉整个列表——
               如实告知，并让用户能限定范围（别下完 25 个才发现）。 -->
          <span v-if="preview.playlist_count && preview.playlist_count > 1" class="pill pill--muted">
            共 {{ preview.playlist_count }} 项
          </span>
        </p>
        <!-- 出口说明：解析实际走了哪条路（代理/直连）、中途是否切换过——
             界面如实告知，用户才知道「为什么这次能下、下次会不会又超时」。 -->
        <p v-if="preview.route_note || preview.proxy_used" class="pv-route-hint">
          <span v-if="preview.proxy_used" class="pill pill--muted">走代理</span>
          <span v-else class="pill pill--muted">直连</span>
          <span v-if="preview.route_note">{{ preview.route_note }}</span>
        </p>
        <!-- 清晰度选择：radiogroup 模式（docs/07 §4 组件验收点）。
             子按钮必须有 role="radio" + aria-checked，否则读屏只会念出一排无名按钮。 -->
        <div class="qualities" role="radiogroup" aria-label="清晰度">
          <button
            v-for="f in preview.formats"
            :key="f.quality"
            type="button"
            class="q"
            role="radio"
            :class="{ on: chosenQuality === f.quality }"
            :aria-checked="chosenQuality === f.quality"
            :title="f.host ? `媒体直链域名：${f.host}` : ''"
            @click="chosenQuality = f.quality"
          >
            {{ f.quality }}<em v-if="f.size">{{ formatBytes(f.size) }}</em>
            <!-- format_note：帧率/编码等补充信息（如「1080p60」）。
                 后端一直在给，前端此前从不渲染 —— 用户因此看不到同分辨率下的
                 帧率差异，选不了 60fps。 -->
            <em v-if="f.note && f.note !== f.quality" class="q-note">{{ f.note }}</em>
          </button>
        </div>
        <!-- 媒体域名预告：解析打的是站点 API，下载打的是媒体 CDN（两者常不是同一个域名）。
             在下载之前就告诉用户「这条要走哪个 CDN」，别等超时了才猜。 -->
        <p v-if="mediaHostPreview" class="pv-host-hint">
          媒体直链域名：<span class="pv-host-name">{{ mediaHostPreview }}</span>
        </p>
        <!-- 下载通道：磁力/种子可以交给 qBittorrent 或 115 网盘离线下载，
             不用本机跑下载。留空=自动（按「存储策略」设置走）。
             只有磁力链接才有意义，普通直链走本地下载。 -->
        <div v-if="isMagnet(preview.url)" class="fmt-row" role="radiogroup" aria-label="下载通道">
          <span class="fmt-label">通道</span>
          <button
            v-for="opt in [
              { v: '', label: '自动' },
              { v: 'qb', label: 'qBittorrent' },
              { v: 'n115', label: '115 网盘' },
            ]"
            :key="opt.v"
            type="button"
            role="radio"
            class="q fmt"
            :class="{ on: chosenKind === opt.v }"
            :aria-checked="chosenKind === opt.v"
            :title="opt.v === 'qb' ? '交给 qBittorrent 下载（需在「连接」页配置 qB）' : opt.v === 'n115' ? '交给 115 网盘离线下载（需配置 115 凭据）' : '按「存储策略」设置自动选择'"
            @click="chosenKind = opt.v"
          >
            {{ opt.label }}
          </button>
        </div>
        <!-- 下载范围：合集/频道默认全部下载（与预览一致），也可只取前若干条。
             预览只解析第一条，不给这个选择用户会以为只下一个。 -->
        <div v-if="preview.playlist_count && preview.playlist_count > 1" class="fmt-row" role="radiogroup" aria-label="下载范围">
          <span class="fmt-label">范围</span>
          <button
            v-for="opt in [
              { v: 0, label: `全部 ${preview.playlist_count} 项` },
              { v: 1, label: '仅第 1 项' },
              { v: 3, label: '前 3 项' },
            ]"
            :key="opt.v"
            type="button"
            class="q fmt"
            role="radio"
            :aria-checked="chosenPlaylistItems === opt.v"
            :class="{ on: chosenPlaylistItems === opt.v }"
            @click="chosenPlaylistItems = opt.v"
          >
            {{ opt.label }}
          </button>
        </div>

        <!-- 产物格式：默认源格式零开销；MP4 优先无损 remux（不兼容才转码）、MP3 提取音轨。 -->
        <div class="fmt-row" role="radiogroup" aria-label="产物格式">
          <span class="fmt-label">格式</span>
          <button
            v-for="opt in [
              { v: '', label: '源格式' },
              { v: 'mp4', label: 'MP4' },
              { v: 'mp3', label: 'MP3' },
            ]"
            :key="opt.v"
            type="button"
            role="radio"
            class="q fmt"
            :class="{ on: chosenFormat === opt.v }"
            :aria-checked="chosenFormat === opt.v"
            @click="chosenFormat = opt.v"
          >
            {{ opt.label }}
          </button>
        </div>
      </div>
      <div class="pv-actions">
        <RButton variant="accent" :disabled="submitting" @click="onAddToDownload">加入下载</RButton>
        <RButton variant="ghost" @click="pushPreviewToBatch">加入批量</RButton>
        <RButton variant="ghost" @click="preview = null">取消</RButton>
      </div>
    </article>

    <!-- 批量导入面板 -->
    <section v-if="batchOpen" class="card batch">
      <header class="batch-head">
        <h2 class="card-title">批量导入</h2>
        <span class="muted">
          {{
            isWebpageMode
              ? `一行一个网页链接，自动拆行去重 · 共 ${batchItems.length} 个，提交后直接入队`
              : `一行一个链接，自动拆行去重 · 共 ${batchItems.length} 个`
          }}
        </span>
      </header>
      <textarea
        v-model="batchText"
        class="textarea"
        rows="4"
        spellcheck="false"
        :placeholder="isWebpageMode ? 'https://example.com/article-1\nhttps://example.com/article-2' : 'https://www.youtube.com/watch?v=...\nhttps://www.bilibili.com/video/BV...'"
        aria-label="批量链接"
      />
      <div class="batch-ops">
        <!-- 存网页没有清晰度可挑，解析预览整步省掉，粘完直接入队。 -->
        <RButton v-if="!isWebpageMode" size="sm" :disabled="!batchItems.length || batchParsing" @click="onBatchParse">
          {{ batchParsing ? '解析中…' : '解析预览' }}
        </RButton>
        <RButton
          size="sm"
          variant="accent"
          :disabled="!batchReadyCount || batchSubmitting"
          @click="onBatchSubmit('normal')"
        >
          普通入队
        </RButton>
        <RButton
          size="sm"
          variant="accent"
          :disabled="!batchReadyCount || batchSubmitting"
          @click="onBatchSubmit('parent')"
        >
          建批量任务（父子）
        </RButton>
      </div>
      <p v-if="batchErr" class="err">{{ batchErr }}</p>

      <!-- 下载通道：整批生效。留空=自动（按「存储策略」设置走）。存网页不走通道，整行隐去。 -->
      <div v-if="!isWebpageMode" class="fmt-row" role="radiogroup" aria-label="下载通道">
        <span class="fmt-label">通道</span>
        <button
          v-for="opt in [
            { v: '', label: '自动' },
            { v: 'qb', label: 'qBittorrent' },
            { v: 'n115', label: '115 网盘' },
          ]"
          :key="opt.v"
          type="button"
          role="radio"
          class="q fmt"
          :class="{ on: batchKind === opt.v }"
            :aria-checked="batchKind === opt.v"
          @click="batchKind = opt.v"
        >
          {{ opt.label }}
        </button>
      </div>

      <!-- 产物格式：整批生效。缺省=源格式零开销；MP4 优先无损 remux、
           MP3 提取音轨。此前批量面板没有这个控件，批量任务也永远拿不到 mp4/mp3。 -->
      <div v-if="!isWebpageMode" class="fmt-row" role="radiogroup" aria-label="产物格式">
        <span class="fmt-label">格式</span>
        <button
          v-for="opt in [
            { v: '', label: '源格式' },
            { v: 'mp4', label: 'MP4' },
            { v: 'mp3', label: 'MP3' },
          ]"
          :key="opt.v"
          type="button"
          role="radio"
          class="q fmt"
          :class="{ on: batchFormat === opt.v }"
            :aria-checked="batchFormat === opt.v"
          @click="batchFormat = opt.v"
        >
          {{ opt.label }}
        </button>
      </div>

      <ul v-if="batchItems.length" class="batch-list">
        <li v-for="item in batchItems" :key="item.url" class="batch-item">
          <img
            v-if="item.preview?.thumbnail"
            :src="item.preview.thumbnail"
            :alt="item.preview.title"
            class="thumb sm"
            referrerpolicy="no-referrer"
            loading="lazy"
          />
          <div v-else class="thumb sm ph" aria-hidden="true" />
          <div class="bi-body">
            <p class="bi-title" :title="item.preview?.title || item.url">
              {{ item.preview?.title || item.url }}
            </p>
            <p class="bi-meta">
              <template v-if="isWebpageMode">
                <span class="pill pill--muted">网页</span>
                <span class="muted">待提交</span>
              </template>
              <template v-else>
                <PlatformBadge v-if="item.preview" :platform="item.preview.platform" />
                <span v-if="item.preview" class="tnum">时长 {{ formatDuration(item.preview.duration) }}</span>
                <span v-if="item.preview?.is_playlist" class="pill pill--warn">合集</span>
                <span v-if="item.error" class="bi-err">{{ item.error }}</span>
                <span v-else-if="!item.preview" class="muted">待解析</span>
              </template>
            </p>
            <div v-if="item.preview && !isWebpageMode" class="qualities" role="radiogroup" aria-label="清晰度">
              <button
                v-for="f in item.preview.formats"
                :key="f.quality"
                type="button"
                class="q"
                role="radio"
                :class="{ on: item.quality === f.quality }"
            :aria-checked="item.quality === f.quality"
                :click="item.quality = f.quality"
                @click="item.quality = f.quality"
              >
                {{ f.quality }}<em v-if="f.size">{{ formatBytes(f.size) }}</em>
                <em v-if="f.note && f.note !== f.quality" class="q-note">{{ f.note }}</em>
              </button>
            </div>
          </div>
        </li>
      </ul>
      <p v-else class="muted">
        {{ isWebpageMode ? '还没有链接。粘贴多行网页链接后，点「普通入队」整批保存。' : '还没有链接。粘贴多行链接后会在这里逐条展示解析预览。' }}
      </p>
    </section>

    <!-- 任务列表（方案 §3 视图级组件 TaskList：筛选 + 批量工具条） -->
    <TaskList
      v-model:filter="filter"
      :roots="visibleRoots"
      :filters="FILTERS"
      :count-of="countOf"
      :loading="tasks.loading"
      :truncated="tasks.listTruncated"
      :selected-ids="selectedIds"
      :expanded-ids="expanded"
      :flash-ids="flashIds"
      :busy-id="busyId"
      :stat-of="statOf"
      :children-of="childrenOf"
      :shown-children="shownChildren"
      :is-parent="isParent"
      @open="openDetail"
      @select="onSelect"
      @toggle-expand="toggleExpand"
      @retry="(id) => runAction(id, tasks.retry)"
      @cancel="(id) => runAction(id, tasks.cancel)"
      @remove="(t) => (pendingDelete = t)"
      @retry-failed-children="retryFailedChildren"
      @pin="pinTask"
      @batch="onBatch"
    />

    <!-- 批量删除确认框（破坏性决策，§4：默认焦点在「取消」） -->
    <RDialog
      :open="pendingBatchDelete !== null"
      title="批量删除任务？"
      danger
      confirm-text="删除"
      :description="pendingBatchDelete ? `将删除选中的 ${pendingBatchDelete.length} 个任务记录，磁盘上的文件会保留。此操作不可撤销。` : ''"
      @update:open="(v) => !v && (pendingBatchDelete = null)"
      @confirm="confirmBatchDelete"
      @cancel="pendingBatchDelete = null"
    />

    <!-- 删除确认框（docs/07 §4：破坏性决策走 RDialog；默认焦点在「取消」） -->
    <RDialog
      :open="pendingDelete !== null"
      title="删除任务？"
      danger
      confirm-text="删除"
      :description="pendingDelete ? `将删除「${pendingDelete.title || pendingDelete.url}」的任务记录，磁盘上的文件会保留。要连文件一起删，请在详情里逐个删除。此操作不可撤销。` : ''"
      @update:open="(v) => !v && (pendingDelete = null)"
      @confirm="confirmDelete"
      @cancel="pendingDelete = null"
    />

    <!-- 详情抽屉：五区（概览 / 进度 / 日志 / 错误与建议 / 操作），Cookie 过期一键跳 connections -->
    <DetailDrawer :open="detail !== null" title="任务详情" @close="closeDetail">
      <!-- 详情加载失败：如实告知并可重试。否则抽屉里显示的「还没有日志记录」
           与「真的没有日志」长得一样，用户无从分辨。 -->
      <p v-if="detailErr" class="err">
        {{ detailErr }}
        <RButton size="sm" variant="ghost" @click="detail && openDetail(detail)">重试</RButton>
      </p>
      <TaskDetail
        v-else-if="detail"
        :task="detail"
        :events="detailEvents"
        :files="detailFiles"
        :busy="busyId === detail.id"
        @goto-connections="gotoConnections"
        @goto-settings="router.push('/settings')"
        @retry="(t) => runAction(t.id, tasks.retry)"
        @retry-via="(t, kind) => runAction(t.id, (id) => tasks.retry(id, kind))"
        @retry-proxy="(t) => runAction(t.id, (id) => tasks.retry(id, undefined, { use_proxy: true }))"
        @cancel="(t) => runAction(t.id, tasks.cancel)"
        @remove="(t) => runAction(t.id, tasks.remove)"
        @delete-file="(f) => (pendingDetailFile = f)"
      />
    </DetailDrawer>

    <!-- 删产物确认框：与媒体库共用同一份文案（删哪个文件 / 多大 / 任务记录保留） -->
    <DeleteFileDialog
      :open="pendingDetailFile !== null"
      :file-name="pendingDetailFile ? baseName(pendingDetailFile.path) : ''"
      :size="pendingDetailFile?.size ?? 0"
      :path="pendingDetailFile?.path ?? ''"
      @update:open="(v: boolean) => !v && (pendingDetailFile = null)"
      @confirm="confirmDeleteDetailFile"
    />
  </section>
</template>

<style scoped>
.page { display: flex; flex-direction: column; gap: 18px; }
.conn {
  display: flex; align-items: center; gap: 6px; font-size: var(--font-caption); color: var(--text-2);
  padding: 4px 10px; border: 1px solid var(--border); border-radius: var(--radius-pill); background: var(--surface);
}
.conn .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--neutral); }
.conn.ok .dot { background: var(--success); }
.conn.off .dot { background: var(--danger); }
.alert {
  margin: 0; padding: 10px 14px; border-radius: var(--radius-ctrl);
  background: color-mix(in srgb, var(--warning) 12%, transparent);
  color: var(--warning); font-size: var(--font-body);
  display: flex; align-items: center; gap: 10px; justify-content: space-between;
}
.err { margin: 0; color: var(--danger); font-size: var(--font-body); }
.muted { color: var(--text-3); font-size: var(--font-aux); }
.tnum { font-variant-numeric: tabular-nums; }

/* 卡片通用 */
.card {
  background: var(--surface); border: 1px solid var(--border); border-radius: var(--radius-card);
  box-shadow: var(--shadow-1); padding: 16px 20px;
}
/* 卡片标题 18px（--font-title-3）。原来 13.5px 和正文同级，标题没有层级。 */
.card-title { margin: 0; font-size: var(--font-title-2); font-weight: var(--weight-strong); color: var(--text-1); }

/* 提交区：QuickSubmit 组件（标签/输入/按钮一体）。
   输入框不随内容区无限拉宽：URL 输入 640px 足够展示长链接，
   再宽只会把按钮挤到屏幕尽头、整行比例失衡。 */
.submit { display: flex; flex-direction: column; gap: 8px; }
/* 说明 + 模式切换同行：切换靠右收着，窄屏整组换行，不挤输入框那一行。 */
.submit-head { display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 8px; }
/* 区域说明：正文档 16px，一句话说清这块是干什么的。 */
.submit-label { margin: 0; font-size: var(--font-body); color: var(--text-2); }
/* 存网页开关行：截图/强制渲染两个复选 + 一句代价说明，窄屏自动换行不溢出。 */
.webpage-opts { display: flex; align-items: center; flex-wrap: wrap; gap: 6px 16px; margin: 8px 0; }
.webpage-opt { display: inline-flex; align-items: center; gap: 6px; font-size: var(--font-aux); color: var(--text-2); cursor: pointer; }
.webpage-opt input { accent-color: var(--accent); }
.webpage-opt-hint { font-size: var(--font-aux); color: var(--text-3, var(--text-2)); }
/* 模式切换：与清晰度/格式同一套选中语言（accent 边 + accent-soft 底），
   只是收成一个分段控件，克制不喧宾夺主。 */
.mode-switch {
  display: inline-flex; flex-shrink: 0; gap: 2px; padding: 2px;
  border: 1px solid var(--border); border-radius: var(--radius-ctrl); background: var(--surface);
}
.mode-btn {
  padding: 4px 12px; border: 1px solid transparent; border-radius: var(--radius-ctrl);
  background: transparent; font-size: var(--font-aux); color: var(--text-2); cursor: pointer;
}
.mode-btn.on {
  border-color: var(--accent); background: var(--accent-soft);
  color: var(--text-1); font-weight: var(--weight-medium);
}
/* 解析预览/批量导入与输入框同行：按钮不收缩，输入框吃剩余宽度；
   窄屏收紧按钮内边距，输入框仍保留可用宽度且不横向溢出。 */
.submit :deep(.qsubmit-row > button) { flex-shrink: 0; white-space: nowrap; }
@media (max-width: 767px) {
  .submit :deep(.qsubmit-row > button) { padding-left: 10px; padding-right: 10px; }
}

/* 预览卡 */
.preview { display: flex; gap: 14px; }
/* 16:9 比例契约（全站统一：任务卡 / 任务行 / 媒体库卡片 / 封面弹窗）。 */
.thumb { width: 120px; aspect-ratio: 16 / 9; height: auto; object-fit: cover; border-radius: var(--radius-ctrl); background: var(--surface-3); flex-shrink: 0; }
.thumb.sm { width: 84px; }
/* 深色主题描边（docs/07 §2）。 */
:global([data-theme='night']) .thumb,
:global([data-theme='scarf']) .thumb,
:global([data-theme='berry']) .thumb { box-shadow: inset 0 0 0 1px var(--border); }
.thumb.ph { display: flex; align-items: center; justify-content: center; color: var(--text-3); font-size: var(--font-caption); }
.pv-body { flex: 1; min-width: 0; }
.pv-title { margin: 0 0 6px; font-weight: var(--weight-medium); font-size: var(--font-body); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.pv-meta { margin: 0 0 10px; display: flex; flex-wrap: wrap; gap: 10px; align-items: center; font-size: var(--font-aux); color: var(--text-2); }
/* 媒体直链域名预告：解析域名 ≠ 媒体域名，下载前就该让人看见。 */
.pv-host-hint {
  margin: 0 0 10px;
  font-size: var(--font-aux);
  color: var(--text-3);
}
.pv-host-name { color: var(--text-2); }
.qualities { display: flex; flex-wrap: wrap; gap: 6px; }
/* 格式选择行：与清晰度同一套按钮，前面加一个固定标签说明这排是什么。 */
.fmt-row { display: flex; align-items: center; flex-wrap: wrap; gap: 6px; margin-top: 8px; }
.fmt-label { font-size: var(--font-aux); color: var(--text-3); margin-right: 2px; }
/* 清晰度选项：可点按钮，辅助档 13.5px（12px 是给不可点的表头/徽章的）。 */
.q {
  padding: 6px 12px; border: 1px solid var(--border); border-radius: var(--radius-ctrl);
  background: var(--surface); font-size: var(--font-aux); color: var(--text-2); cursor: pointer;
}
.q em { font-style: normal; margin-left: 6px; color: var(--text-3); }
.q.on { border-color: var(--accent); background: var(--accent-soft); color: var(--text-1); font-weight: var(--weight-medium); }
.pv-actions { display: flex; flex-direction: column; gap: 8px; justify-content: center; }
.pill { padding: 1px 8px; border-radius: var(--radius-pill); font-size: var(--font-caption); }
.pill--warn { background: var(--gold-soft); color: var(--gold-strong); }
.pill--muted { background: var(--surface-2); color: var(--text-3); }
/* 出口说明行：解析实际走的链路（代理/直连 + 是否切换过）。 */
.pv-route-hint {
  margin: 0 0 10px;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
  font-size: var(--font-caption);
  color: var(--text-3);
}

/* 批量导入 */
.batch { display: flex; flex-direction: column; gap: 10px; }
.batch-head { display: flex; align-items: baseline; justify-content: space-between; gap: 10px; flex-wrap: wrap; }
.textarea {
  width: 100%; box-sizing: border-box; padding: 10px 12px; border: 1px solid var(--border);
  border-radius: var(--radius-ctrl); background: var(--surface); color: var(--text-1);
  font-size: var(--font-aux); font-family: ui-monospace, SFMono-Regular, Menlo, monospace; resize: vertical;
}
.textarea:focus { outline: 2px solid var(--accent); outline-offset: 1px; }
.batch-ops { display: flex; gap: 8px; flex-wrap: wrap; }
.batch-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.batch-item {
  display: flex; gap: 10px; padding: 8px; background: var(--surface-2);
  border-radius: var(--radius-ctrl); border: 1px solid var(--border);
}
.bi-body { flex: 1; min-width: 0; display: flex; flex-direction: column; gap: 4px; }
/* 批量导入条目的链接是用户要读的主信息，正文档 16px。 */
.bi-title { margin: 0; font-size: var(--font-body); font-weight: var(--weight-medium); color: var(--text-1); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.bi-meta { margin: 0; display: flex; flex-wrap: wrap; gap: 10px; align-items: center; font-size: var(--font-aux); color: var(--text-2); }
.bi-err { color: var(--danger); }


.alert-text {
  flex: 1 1 auto;
  min-width: 0;
}

.alert-close {
  flex: 0 0 auto;
  border: 1px solid color-mix(in srgb, var(--warning) 45%, transparent);
  background: transparent;
  color: inherit;
  border-radius: var(--radius-sm, 6px);
  padding: 2px 10px;
  font: inherit;
  font-size: var(--font-aux);
  cursor: pointer;
}

.alert-close:hover {
  background: color-mix(in srgb, var(--warning) 18%, transparent);
}

.alert-close:focus-visible {
  outline: 2px solid var(--warning);
  outline-offset: 2px;
}

.q-note {
  color: var(--text-3);
  font-size: var(--font-aux);
  font-style: normal;
}
</style>
