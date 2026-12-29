<script setup lang="ts">
// ClawBotQrLogin：微信 ClawBot 扫码授权弹窗。
//
// 与 BiliQrLogin 同款生命周期（取码 → 等扫码 → 等确认 → 成功/过期），
// 多一步微信特有的数字验证码（need_verifycode：手机微信上会显示几位数字，
// 用户在这里输入完成配对）。35s 的微信长轮询挂在服务端，这里只 2s 轻轮询
// 缓存状态；二维码过期由服务端自动重取（≤3 次），前端展示最新 qr_content。
import { onBeforeUnmount, ref } from 'vue'
import QRCode from 'qrcode'
import { api } from '@/api/client'
import { useToastStore } from '@/stores/toast'
import RButton from '@/components/base/RButton.vue'

const toast = useToastStore()

const emit = defineEmits<{ (e: 'done'): void }>()

const open = ref(false)
const starting = ref(false)
const qrDataUrl = ref('')
const phase = ref<'idle' | 'wait' | 'scaned' | 'need_verifycode' | 'connected' | 'failed'>('idle')
const message = ref('')
/** need_verifycode 时用户输入的数字。 */
const verifyCode = ref('')
const verifying = ref(false)
let sessionId = ''
let pollTimer: ReturnType<typeof setTimeout> | null = null
/** 轮询代数：重新发起授权后旧轮询不得再写状态。 */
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

onBeforeUnmount(stopPolling)

async function start() {
  open.value = true
  await refreshQR()
}

async function refreshQR() {
  starting.value = true
  phase.value = 'idle'
  message.value = ''
  verifyCode.value = ''
  qrDataUrl.value = ''
  stopPolling()
  pollGeneration++
  const gen = pollGeneration
  try {
    const res = await api.clawbotLoginStart()
    sessionId = res.session_id
    const ink = cssVar('--qr-ink')
    const paper = cssVar('--qr-paper')
    qrDataUrl.value = await QRCode.toDataURL(res.qr_content, {
      width: 264,
      margin: 1,
      ...(ink && paper ? { color: { dark: ink, light: paper } } : {}),
    })
    phase.value = 'wait'
    schedulePoll(gen)
  } catch (e) {
    message.value = e instanceof Error ? e.message : '二维码获取失败'
  } finally {
    starting.value = false
  }
}

function schedulePoll(gen: number) {
  pollTimer = setTimeout(async () => {
    if (gen !== pollGeneration) return
    try {
      const res = await api.clawbotLoginPoll(sessionId)
      if (gen !== pollGeneration) return
      applyState(res.state, gen)
    } catch (e) {
      if (gen !== pollGeneration) return
      // 单次网络抖动不判死：继续按节奏轮询，连续失败由用户关闭弹窗终结。
      message.value = e instanceof Error ? e.message : ''
      schedulePoll(gen)
    }
  }, 2000)
}

/** 应用服务端会话状态；connected 即收口（凭据已在服务端落库并拉起监控）。 */
function applyState(st: { status: string; qr_content?: string; message?: string; connected?: boolean }, gen: number) {
  if (st.connected || st.status === 'connected') {
    phase.value = 'connected'
    message.value = st.message || '已连接微信 ClawBot'
    toast.success('微信 ClawBot 授权成功')
    emit('done')
    return
  }
  if (st.qr_content && st.qr_content !== qrDataUrl.value && phase.value !== 'need_verifycode') {
    // 服务端过期重取了二维码，更新展示。
    void (async () => {
      const ink = cssVar('--qr-ink')
      const paper = cssVar('--qr-paper')
      qrDataUrl.value = await QRCode.toDataURL(st.qr_content!, {
        width: 264,
        margin: 1,
        ...(ink && paper ? { color: { dark: ink, light: paper } } : {}),
      })
    })()
  }
  if (st.status === 'need_verifycode') {
    phase.value = 'need_verifycode'
    message.value = st.message || '请输入手机微信上显示的数字'
  } else if (st.status === 'scaned') {
    phase.value = 'scaned'
    message.value = st.message || '已扫码，请在手机上确认'
  } else if (st.status === 'failed' || st.status === 'timeout' || st.status === 'verify_code_blocked' || st.status === 'binded_redirect') {
    phase.value = 'failed'
    message.value = st.message || '授权未完成，请重试'
    return
  } else {
    phase.value = 'wait'
    if (message.value === '') message.value = '用手机微信扫码，按提示完成授权'
  }
  schedulePoll(gen)
}

async function submitVerify() {
  const code = verifyCode.value.trim()
  if (!code || verifying.value) return
  verifying.value = true
  try {
    const res = await api.clawbotLoginVerify(sessionId, code)
    applyState(res.state, pollGeneration)
    verifyCode.value = ''
  } catch (e) {
    message.value = e instanceof Error ? e.message : '验证码提交失败'
  } finally {
    verifying.value = false
  }
}

function close() {
  stopPolling()
  pollGeneration++
  open.value = false
}

/** 供父组件（连接页面板按钮）触发取码开窗。 */
defineExpose({ start })

const phaseText: Record<typeof phase.value, string> = {
  idle: '正在获取二维码…',
  wait: '打开微信扫一扫，扫描二维码并确认授权',
  scaned: '已扫码，请在手机上确认',
  need_verifycode: '请输入手机微信上显示的数字，完成连接验证',
  connected: '已连接微信 ClawBot',
  failed: '授权未完成',
}
</script>

<template>
  <teleport to="body">
    <div v-if="open" class="qr-mask" @click.self="close">
      <div class="qr-card" role="dialog" aria-label="微信 ClawBot 扫码授权">
        <header class="qr-head">
          <h3 class="qr-title">微信 ClawBot 授权</h3>
          <button class="qr-close" type="button" aria-label="关闭" @click="close">×</button>
        </header>
        <p class="qr-sub">
          用手机微信扫码授权后，浣熊直接接收这台微信号的 Bot 消息：
          发来的文字里带链接就自动下载，纯聊天自动忽略。
        </p>
        <div class="qr-stage">
          <img v-if="qrDataUrl" class="qr-img" :src="qrDataUrl" alt="微信 ClawBot 授权二维码" />
          <div v-else class="qr-placeholder">生成中…</div>
          <div v-if="phase === 'scaned'" class="qr-badge qr-badge--scanned">已扫码</div>
          <div v-else-if="phase === 'connected'" class="qr-badge qr-badge--success">✓ 已连接</div>
          <div v-else-if="phase === 'failed'" class="qr-badge qr-badge--expired">未完成</div>
        </div>
        <p class="qr-status" :class="{ 'qr-status--success': phase === 'connected' }">
          {{ message || phaseText[phase] }}
        </p>
        <form v-if="phase === 'need_verifycode'" class="qr-verify" @submit.prevent="submitVerify">
          <input
            v-model="verifyCode"
            type="text"
            inputmode="numeric"
            autocomplete="one-time-code"
            placeholder="输入微信上显示的数字"
            maxlength="16"
          />
          <RButton variant="accent" type="submit" :disabled="verifying || !verifyCode.trim()">
            {{ verifying ? '验证中…' : '确认' }}
          </RButton>
        </form>
        <div class="qr-actions">
          <RButton v-if="phase === 'failed'" variant="accent" @click="refreshQR">重新扫码</RButton>
          <RButton v-if="phase === 'connected'" variant="accent" @click="close">完成</RButton>
        </div>
      </div>
    </div>
  </teleport>
</template>

<style scoped>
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
  background: var(--surface-1);
  border: 1px solid var(--border);
  border-radius: var(--radius-card, 14px);
  padding: 18px 18px 16px;
  box-shadow: var(--shadow-3);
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
.qr-img { display: block; width: 264px; height: 264px; }
.qr-placeholder { width: 264px; height: 264px; display: flex; align-items: center; justify-content: center; color: var(--text-3); font-size: var(--font-aux); }
.qr-badge {
  position: absolute; top: 10px; right: 10px;
  padding: 4px 10px; border-radius: 999px;
  font-size: var(--font-caption); font-weight: var(--weight-semibold);
}
.qr-badge--scanned { background: var(--gold-soft); color: var(--text-1); }
.qr-badge--success { background: color-mix(in srgb, var(--success) 18%, transparent); color: var(--success); }
.qr-badge--expired { background: color-mix(in srgb, var(--danger) 18%, transparent); color: var(--danger); }
.qr-status { margin: 12px 0 4px; font-size: var(--font-body); color: var(--text-2); text-align: center; }
.qr-status--success { color: var(--success); font-weight: var(--weight-semibold); }
/* 验证码输入行：need_verifycode 时出现。 */
.qr-verify { display: flex; gap: 8px; margin-top: 10px; }
.qr-verify input {
  flex: 1;
  padding: 9px 12px;
  border: 1px solid var(--border);
  border-radius: var(--radius-ctrl);
  background: var(--bg);
  color: var(--text-1);
  font-size: var(--font-body);
  font-family: inherit;
  box-sizing: border-box;
}
.qr-verify input:focus { outline: 2px solid var(--accent); outline-offset: 1px; }
.qr-actions { display: flex; justify-content: center; gap: 10px; margin-top: 8px; }
</style>
