<script setup lang="ts">
// TelegramQrLogin：Telegram 账号扫码登录弹窗。
//
// 与 ClawBotQrLogin 同款生命周期（取码 → 等扫码确认 → 成功关窗 / 失败重试）：
// 后端持有登录会话并在 token 过期时自动刷新，轮询回来的 url 变了就重渲染
// 二维码，用户不用手动重取。url 是 tg://login?token=…，token 即登录凭据——
// 只喂给 qrcode 库渲染，绝不进 console / 日志 / 持久化存储。
import { onBeforeUnmount, ref } from 'vue'
import QRCode from 'qrcode'
import { api } from '@/api/client'
import { useToastStore } from '@/stores/toast'
import RButton from '@/components/base/RButton.vue'

const toast = useToastStore()

const emit = defineEmits<{ (e: 'done'): void; (e: 'closed'): void }>()

const open = ref(false)
const starting = ref(false)
const qrDataUrl = ref('')
const phase = ref<'idle' | 'waiting' | 'confirming' | 'authorized' | 'error'>('idle')
const message = ref('')
/** 当前已渲染的登录 url（仅用于比对后端是否刷新了 token，不外泄）。 */
let currentUrl = ''
let pollTimer: ReturnType<typeof setTimeout> | null = null
/** 轮询代数：重新发起登录 / 关闭弹窗后旧轮询不得再写状态。 */
let pollGeneration = 0

function stopPolling() {
  if (pollTimer !== null) {
    clearTimeout(pollTimer)
    pollTimer = null
  }
}

function cssVar(name: string): string {
  return getComputedStyle(document.documentElement).getPropertyValue(name).trim()
}

/** 把登录 url 渲染成二维码图（前端离线渲染，不经任何第三方图床）。 */
async function renderQr(url: string) {
  const ink = cssVar('--qr-ink')
  const paper = cssVar('--qr-paper')
  qrDataUrl.value = await QRCode.toDataURL(url, {
    width: 264,
    margin: 1,
    ...(ink && paper ? { color: { dark: ink, light: paper } } : {}),
  })
  currentUrl = url
}

onBeforeUnmount(stopPolling)

async function start() {
  open.value = true
  await refreshQR()
}

/** 取新二维码并开始轮询（首次进入与失败重试共用）。 */
async function refreshQR() {
  starting.value = true
  phase.value = 'idle'
  message.value = ''
  qrDataUrl.value = ''
  currentUrl = ''
  stopPolling()
  pollGeneration++
  const gen = pollGeneration
  try {
    const res = await api.telegramUserQrStart()
    if (gen !== pollGeneration) return
    if ((res.data as { state?: string }).state === 'authorized') {
      await applyState({ state: 'authorized' }, gen)
      return
    }
    // 后端生成二维码是异步的：url 还没就绪时绝不能拿空值渲染（会抛错进
    // 错误态、轮询根本没启动，扫完页面毫无反应）。先进等待态靠轮询拿码。
    if (res.data.url) {
      await renderQr(res.data.url)
      if (gen !== pollGeneration) return
    }
    phase.value = 'waiting'
    schedulePoll(gen)
  } catch (e) {
    if (gen !== pollGeneration) return
    phase.value = 'error'
    message.value = e instanceof Error ? e.message : '二维码获取失败'
  } finally {
    starting.value = false
  }
}

/** 2s 轻轮询会话状态；每轮带代数校验，防旧会话迟到响应覆盖新状态。 */
function schedulePoll(gen: number) {
  pollTimer = setTimeout(async () => {
    if (gen !== pollGeneration) return
    try {
      const res = await api.telegramUserQrStatus()
      if (gen !== pollGeneration) return
      await applyState(res.data, gen)
    } catch (e) {
      if (gen !== pollGeneration) return
      // 单次网络抖动不判死：继续按节奏轮询，连续失败由用户关闭弹窗终结。
      message.value = e instanceof Error ? e.message : ''
      schedulePoll(gen)
    }
  }, 2000)
}

/** 应用后端会话状态：authorized 关弹窗抛 done；error 停轮询等重试；waiting 时 url 变了重渲染。 */
async function applyState(
  st: { state: string; url?: string; user?: { name: string; username: string }; error?: string },
  gen: number,
) {
  if (st.state === 'authorized') {
    phase.value = 'authorized'
    message.value = ''
    const who = st.user?.name ? `（${st.user.name}）` : ''
    toast.success(`Telegram 账号登录成功${who}`)
    emit('done')
    // 成功态停留片刻再自动关，让用户明确看到登录完成（此前瞬间关窗，
    // 加上卡片不刷新，看起来像什么都没发生）。
    setTimeout(() => {
      if (gen === pollGeneration) close()
    }, 900)
    return
  }
  if (st.state === 'confirming') {
    phase.value = 'confirming'
    message.value = ''
    schedulePoll(gen)
    return
  }
  if (st.state === 'error') {
    phase.value = 'error'
    message.value = st.error || '登录失败，请重新扫码'
    return
  }
  // waiting（或 idle）：后端自动刷新了 token 就换新码，旧码扫了也没用。
  if (st.url && st.url !== currentUrl) {
    await renderQr(st.url)
    if (gen !== pollGeneration) return
  }
  phase.value = 'waiting'
  if (message.value) message.value = ''
  schedulePoll(gen)
}

function close() {
  stopPolling()
  pollGeneration++
  open.value = false
  // 无论成功还是中途关闭，都通知连接页刷新卡片状态：登录可能已在后端
  // 完成，只是弹窗关早了，卡片不能还停在「未登录」等用户手动刷新。
  emit('closed')
}

/** 供父组件（连接页卡片「扫码登录」按钮）触发取码开窗。 */
defineExpose({ start })

const phaseText: Record<typeof phase.value, string> = {
  idle: '正在获取二维码…',
  waiting: '打开 Telegram → 设置 → 设备 → 连接桌面设备，扫描二维码并确认',
  confirming: '已扫码，正在确认登录…',
  authorized: '已登录',
  error: '登录未完成',
}
</script>

<template>
  <teleport to="body">
    <div v-if="open" class="qr-mask" @click.self="close">
      <div class="qr-card" role="dialog" aria-label="Telegram 账号登录">
        <header class="qr-head">
          <h3 class="qr-title">Telegram 账号登录</h3>
          <button class="qr-close" type="button" aria-label="关闭" @click="close">×</button>
        </header>
        <p class="qr-sub">
          用手机 Telegram 扫码登录后，公开页面下不了的频道帖子也能用登录态下载。
          二维码过期会自动刷新，不用手动重取。
        </p>
        <div class="qr-stage">
          <img v-if="qrDataUrl" class="qr-img" :src="qrDataUrl" alt="Telegram 登录二维码" />
          <div v-else class="qr-placeholder">生成中…</div>
          <div v-if="phase === 'authorized'" class="qr-badge qr-badge--success">✓ 已登录</div>
          <div v-else-if="phase === 'error'" class="qr-badge qr-badge--expired">未完成</div>
        </div>
        <p
          class="qr-status"
          :class="{ 'qr-status--success': phase === 'authorized', 'qr-status--error': phase === 'error' }"
        >
          {{ message || phaseText[phase] }}
        </p>
        <div class="qr-actions">
          <RButton v-if="phase === 'error'" variant="accent" :disabled="starting" @click="refreshQR">
            重新扫码
          </RButton>
        </div>
      </div>
    </div>
  </teleport>
</template>

<style scoped>
/* 与 ClawBotQrLogin 同一套扫码弹窗样式。 */
.qr-mask {
  position: fixed;
  inset: 0;
  z-index: 90;
  display: flex;
  align-items: center;
  justify-content: center;
  background: color-mix(in srgb, var(--bg) 72%, transparent);
  padding: 16px;
}
.qr-card {
  width: min(360px, 100%);
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-card, 14px);
  padding: 18px 18px 16px;
  box-shadow: var(--shadow-3);
  box-sizing: border-box;
}
.qr-head { display: flex; align-items: center; justify-content: space-between; }
.qr-title { margin: 0; font-size: var(--font-title-2); font-weight: var(--weight-strong); }
.qr-close {
  border: none; background: none; color: var(--text-3);
  font-size: var(--font-title-2); line-height: 1; cursor: pointer; padding: 4px 8px;
}
.qr-close:hover { color: var(--text-1); }
.qr-sub { margin: 8px 0 14px; font-size: var(--font-aux); color: var(--text-3); line-height: 1.7; }
/* 二维码必须纸白底深墨点：扫码器对深底透出的码识别率不可靠。 */
.qr-stage { position: relative; display: flex; justify-content: center; padding: 12px; background: var(--qr-paper); border-radius: 10px; }
.qr-img { display: block; width: 264px; height: 264px; max-width: 100%; }
.qr-placeholder { width: 264px; height: 264px; max-width: 100%; display: flex; align-items: center; justify-content: center; color: var(--text-3); font-size: var(--font-aux); }
.qr-badge {
  position: absolute; top: 10px; right: 10px;
  padding: 4px 10px; border-radius: 999px;
  font-size: var(--font-caption); font-weight: var(--weight-semibold);
}
.qr-badge--success { background: color-mix(in srgb, var(--success) 18%, transparent); color: var(--success); }
.qr-badge--expired { background: color-mix(in srgb, var(--danger) 18%, transparent); color: var(--danger); }
.qr-status { margin: 12px 0 4px; font-size: var(--font-body); color: var(--text-2); text-align: center; line-height: 1.6; }
.qr-status--success { color: var(--success); font-weight: var(--weight-semibold); }
.qr-status--error { color: var(--danger); }
.qr-actions { display: flex; justify-content: center; gap: 10px; margin-top: 8px; }
</style>
