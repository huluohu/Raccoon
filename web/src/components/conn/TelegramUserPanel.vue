<script setup lang="ts">
// TelegramUserPanel：Telegram 账号扫码登录卡片（连接页，紧跟 Telegram 通道卡之后）。
//
// 与上方 TelegramPanel 的分工：那张卡是 Bot 通道（bot token 收任务），
// 这张卡是「用自己的 Telegram 账号登录」——公开页面下不了的频道帖子
// （受限 / 私有频道等）靠登录态下载。纯展示 props/emits，状态与扫码弹窗
// 由连接页持有（与 ClawBotPanel 同款分工）。
import { computed } from 'vue'
import RButton from '@/components/base/RButton.vue'
import type { TelegramUserStatus } from '@/api/types'

const props = defineProps<{
  /** GET /integrations/telegram/user/status 的结果（null = 还没取到 / 取失败）。 */
  status?: TelegramUserStatus | null
  /** 正在刷新。 */
  loading?: boolean
}>()

const emit = defineEmits<{
  /** 刷新状态。 */
  refresh: []
  /** 打开扫码登录弹窗（父级 ref 调 TelegramQrLogin.start()）。 */
  login: []
  /** 退出登录（清掉服务端登录态）。 */
  logout: []
  /** 切换「使用代理」开关（走全局 net.proxy / 直连），立即生效。 */
  toggleProxy: [useProxy: boolean]
}>()

const loggedIn = computed(() => props.status?.logged_in ?? false)
const isError = computed(() => !loggedIn.value && props.status?.state === 'error')
const isWaiting = computed(() => !loggedIn.value && props.status?.state === 'waiting')
const isConfirming = computed(() => !loggedIn.value && props.status?.state === 'confirming')

/** 卡片四态与其它通道卡一致：ok / bad / unconfigured（等待扫码仍算未登录）。 */
const cardState = computed(() => (loggedIn.value ? 'ok' : isError.value ? 'bad' : 'unconfigured'))
const glyph = computed(() => (loggedIn.value ? '✓' : isError.value ? '!' : '–'))
const stateText = computed(() =>
  loggedIn.value ? '已登录' : isError.value ? '登录失败' : isConfirming.value ? '确认登录中' : isWaiting.value ? '等待扫码' : '未登录',
)

/** 已登录账号展示：昵称 + @用户名（用户名可为空，只显示昵称）。 */
const accountText = computed(() => {
  const u = props.status?.user
  if (!u) return '已登录'
  return u.username ? `${u.name}（@${u.username}）` : u.name
})

/** 「使用代理」开关：开 = 走全局 net.proxy（地址在设置里填），关 = 直连。 */
const useProxy = computed(() => props.status?.use_proxy ?? true)
const proxyText = computed(() => {
  if (!useProxy.value) return '当前直连 Telegram'
  return props.status?.proxy
    ? `经全局代理连接：${props.status.proxy}`
    : '全局代理未配置，去设置填「网络代理」'
})

const detail = computed(() => {
  if (loggedIn.value) return `当前账号：${accountText.value}`
  if (isError.value) return props.status?.error || '登录失败，请重新扫码'
  if (isConfirming.value) return '已扫码，正在确认登录…'
  if (isWaiting.value) return '正在等待扫码确认，点「扫码登录」可重新打开二维码'
  return '点「扫码登录」用手机 Telegram 扫码即可启用'
})
</script>

<template>
  <li class="int-card" :data-state="cardState">
    <header class="int-card-head">
      <span class="int-name">
        <span class="int-mark" aria-hidden="true">TG</span>
        Telegram 账号登录
      </span>
      <span class="int-state">
        <span class="int-glyph" aria-hidden="true">{{ glyph }}</span>
        {{ stateText }}
      </span>
    </header>
    <p class="int-desc">扫码登录自己的 Telegram 账号：公开页面下不了的频道帖子，用登录态也能下</p>
    <p class="int-detail">{{ detail }}</p>
    <p class="int-detail proxy-line">
      <button
        type="button"
        class="proxy-switch"
        role="switch"
        :aria-checked="useProxy"
        @click="emit('toggleProxy', !useProxy)"
      >
        <span class="proxy-track" :class="{ 'proxy-track--on': useProxy }"><span class="proxy-thumb" /></span>
        使用代理
      </button>
      <span>{{ proxyText }}</span>
    </p>
    <footer class="int-foot">
      <RButton size="sm" :disabled="loading" @click="emit('refresh')">
        {{ loading ? '刷新中…' : '刷新状态' }}
      </RButton>
      <RButton v-if="!loggedIn" size="sm" variant="ghost" @click="emit('login')">
        {{ isError ? '重新扫码' : '扫码登录' }}
      </RButton>
      <RButton v-else size="sm" variant="ghost" @click="emit('logout')">退出登录</RButton>
    </footer>
  </li>
</template>

<style scoped>
/* 与 TelegramPanel 同一套卡片样式（并排时对齐），多一态 bad（登录失败）。 */
.int-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-card);
  padding: var(--pad-panel);
  display: flex;
  flex-direction: column;
  gap: 10px;
  box-shadow: var(--shadow-1);
  min-width: 0;
}
.int-card[data-state='ok'] { border-color: color-mix(in srgb, var(--success) 40%, var(--border)); }
.int-card[data-state='bad'] { border-color: color-mix(in srgb, var(--danger) 40%, var(--border)); }
.int-card-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 10px; }
.int-name { font-size: var(--font-title-3); font-weight: var(--weight-medium); display: inline-flex; align-items: center; gap: 9px; min-width: 0; line-height: 1.45; }
.int-mark {
  width: 24px;
  height: 24px;
  border-radius: 7px;
  background: var(--accent);
  color: var(--on-accent);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: var(--font-caption);
  font-weight: var(--weight-strong);
  flex-shrink: 0;
}
.int-state {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: var(--font-aux);
  font-weight: var(--weight-semibold);
  color: var(--text-2);
  flex-shrink: 0;
}
.int-glyph {
  width: 18px;
  height: 18px;
  border-radius: 50%;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: var(--font-caption);
  font-weight: var(--weight-strong);
  color: var(--on-neutral);
  background: var(--neutral);
}
.int-card[data-state='ok'] .int-state { color: var(--success); }
.int-card[data-state='ok'] .int-glyph { background: var(--success); }
.int-card[data-state='bad'] .int-state { color: var(--danger); }
.int-card[data-state='bad'] .int-glyph { background: var(--danger); }
.int-desc { margin: 0; font-size: var(--font-body); color: var(--text-2); line-height: 1.7; }
.int-detail { margin: 0; font-size: var(--font-aux); color: var(--text-3); word-break: break-word; }
.int-foot {
  display: flex;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  margin-top: auto;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}
</style>

<style scoped>
.proxy-line { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.proxy-switch {
  display: inline-flex; align-items: center; gap: 7px;
  background: none; border: none; padding: 2px 0; cursor: pointer;
  font: inherit; color: var(--text-2);
}
.proxy-track {
  width: 34px; height: 19px; border-radius: 999px; flex-shrink: 0;
  background: var(--neutral); position: relative; transition: background 0.15s;
}
.proxy-track--on { background: var(--accent); }
.proxy-thumb {
  position: absolute; top: 2px; left: 2px; width: 15px; height: 15px;
  border-radius: 50%; background: var(--surface); transition: left 0.15s;
}
.proxy-track--on .proxy-thumb { left: 17px; }
</style>
