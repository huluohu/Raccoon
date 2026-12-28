<script setup lang="ts">
// WeChatQrLogin：微信视频号扫码登录（OAuth 扫码协议，免手动 Cookie 的凭据获取通道）。
//
// 与 BiliQrLogin 同构（状态机：取码 → 等扫 → 等确认 → 成功/过期），
// 两处协议差异：
//   - 码图由后端拉好直出 dataURL（open.weixin.qq.com 的码图直链有 Referer
//     校验，前端不能直连，也不需要 qrcode 库离线渲染）；
//   - poll 是长轮询（服务端持连约 25s 才应答），所以应答后立即续轮询，
//     不做固定间隔。
import { onBeforeUnmount, ref } from 'vue'
import { api } from '@/api/client'
import { useToastStore } from '@/stores/toast'
import RButton from '@/components/base/RButton.vue'

const toast = useToastStore()

const emit = defineEmits<{ (e: 'done'): void }>()

const open = ref(false)
const starting = ref(false)
/** 二维码图片（后端拉好的 dataURL，纸白底已由微信码图自带）。 */
const qrDataUrl = ref('')
/** 轮询状态机：idle → waiting_scan → scanned → success | expired。 */
const phase = ref<'idle' | 'waiting_scan' | 'scanned' | 'success' | 'expired'>('idle')
const message = ref('')
let uuid = ''
let pollGeneration = 0
let errorBackoff: ReturnType<typeof setTimeout> | null = null

function stopPolling() {
  // 长轮询没有固定间隔可清：代数失效（迟到响应被丢弃）+ 清错误退避定时器。
  pollGeneration++
  if (errorBackoff !== null) {
    clearTimeout(errorBackoff)
    errorBackoff = null
  }
}

onBeforeUnmount(stopPolling)

async function start() {
  open.value = true
  await refreshQR()
}

/** 取新二维码并开始长轮询（首次进入与过期重取共用）。 */
async function refreshQR() {
  starting.value = true
  phase.value = 'idle'
  message.value = ''
  qrDataUrl.value = ''
  stopPolling()
  const gen = pollGeneration
  try {
    const res = await api.wechatQrStart()
    uuid = res.data.uuid
    qrDataUrl.value = res.data.image
    phase.value = 'waiting_scan'
    void pollOnce(gen)
  } catch (e) {
    message.value = e instanceof Error ? e.message : '二维码获取失败'
  } finally {
    starting.value = false
  }
}

/** 长轮询循环：每轮应答后立即续下一轮，直到终态或代数失效。 */
async function pollOnce(gen: number) {
  if (gen !== pollGeneration) return
  try {
    const res = await api.wechatQrPoll(uuid)
    if (gen !== pollGeneration) return
    const st = res.data.status
    if (st === 'success') {
      phase.value = 'success'
      message.value = '登录成功，凭据已加密保存'
      toast.success('视频号登录态已入凭据中心')
      emit('done')
      return
    }
    if (st === 'expired') {
      phase.value = 'expired'
      message.value = '二维码已过期'
      return
    }
    if (st === 'scanned') phase.value = 'scanned'
    else phase.value = 'waiting_scan'
    void pollOnce(gen)
  } catch (e) {
    if (gen !== pollGeneration) return
    // 单次网络抖动不判死：退避 2s 续轮询（长轮询本身持连，正常态无间隔），
    // 连续失败由用户关闭弹窗终结。
    message.value = e instanceof Error ? e.message : ''
    errorBackoff = setTimeout(() => {
      errorBackoff = null
      if (gen === pollGeneration) void pollOnce(gen)
    }, 2000)
  }
}

function close() {
  stopPolling()
  open.value = false
}

const phaseText: Record<typeof phase.value, string> = {
  idle: '正在获取二维码…',
  waiting_scan: '打开微信扫一扫，扫描二维码',
  scanned: '已扫码，请在微信上点「确认登录」',
  success: '登录成功',
  expired: '二维码已过期',
}
</script>

<template>
  <RButton variant="ghost" :disabled="starting" @click="start">
    {{ starting ? '取码中…' : '视频号扫码登录' }}
  </RButton>

  <teleport to="body">
    <div v-if="open" class="qr-mask" @click.self="close">
      <div class="qr-card" role="dialog" aria-label="视频号扫码登录">
        <header class="qr-head">
          <h3 class="qr-title">视频号扫码登录</h3>
          <button class="qr-close" type="button" aria-label="关闭" @click="close">×</button>
        </header>
        <p class="qr-sub">
          用微信扫码并在手机上确认后，视频号助手登录态直接加密进凭据中心——
          不用再去浏览器里抄 Cookie。分享链接解析会自动携带该登录态。
        </p>
        <div class="qr-stage">
          <img v-if="qrDataUrl" class="qr-img" :src="qrDataUrl" alt="视频号登录二维码" />
          <div v-else class="qr-placeholder">生成中…</div>
          <div v-if="phase === 'scanned'" class="qr-badge qr-badge--scanned">已扫码</div>
          <div v-else-if="phase === 'success'" class="qr-badge qr-badge--success">✓ 已登录</div>
          <div v-else-if="phase === 'expired'" class="qr-badge qr-badge--expired">已过期</div>
        </div>
        <p class="qr-status" :class="{ 'qr-status--success': phase === 'success' }">
          {{ message || phaseText[phase] }}
        </p>
        <div class="qr-actions">
          <RButton v-if="phase === 'expired'" variant="accent" @click="refreshQR">重新取码</RButton>
          <RButton v-if="phase === 'success'" variant="accent" @click="close">完成</RButton>
        </div>
      </div>
    </div>
  </teleport>
</template>

<style scoped>
/* 与 BiliQrLogin 同一套视觉节奏（scoped 复制，组件自治）。 */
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
/* 码图自带纸白底；stage 仍垫白底防透明边（与 B 站同理由）。 */
.qr-stage { position: relative; display: flex; justify-content: center; padding: 12px; background: var(--qr-paper); border-radius: 10px; }
.qr-img { display: block; width: 264px; height: 264px; border-radius: 4px; }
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
.qr-actions { display: flex; justify-content: center; margin-top: 8px; }
</style>
