<script setup lang="ts">
// ClawBotPanel：微信机器人（ClawBot，iLink 协议直连）集成面板。
//
// 浣熊自己就是 Bot 本体：扫码授权后服务端长轮询收微信消息，文字里的链接
// 自动入队下载，没有链接静默忽略（不回消息不打扰聊天）。
import RButton from '@/components/base/RButton.vue'

defineProps<{
  /** 是否已完成扫码授权。 */
  authorized?: boolean
  /** 收消息轮询是否在运行。 */
  running?: boolean
  /** 凭据被微信服务端判失效（需重新扫码）。 */
  stale?: boolean
  /** 发送者白名单人数（0 = 不限制）。 */
  allowlist?: number
  /** 正在刷新。 */
  loading?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  params: []
  login: []
  logout: []
}>()
</script>

<template>
  <li
    class="int-card"
    :data-state="authorized && running && !stale ? 'ok' : 'unconfigured'"
  >
    <header class="int-card-head">
      <span class="int-name">
        <span class="int-mark int-mark--claw" aria-hidden="true">C</span>
        ClawBot 微信机器人
      </span>
      <span class="int-state-badge">
        <span class="int-glyph" aria-hidden="true">{{ authorized && running && !stale ? '✓' : '–' }}</span>
        {{ authorized ? (stale ? '凭据失效' : running ? '运行中' : '授权中') : '未授权' }}
      </span>
    </header>
    <p class="int-desc">微信扫码授权后直接给机器人发消息：文字里的链接自动入队下载，纯聊天自动忽略</p>
    <p class="int-detail-hint">
      {{
        authorized
          ? stale
            ? '凭据已被微信服务端判失效，请重新扫码授权'
            : running
              ? `收消息中 · ${(allowlist ?? 0) > 0 ? `白名单 ${allowlist} 人` : '未限制发送者'}`
              : '已授权，正在启动收消息…'
          : '点「扫码授权」用手机微信完成授权即可启用'
      }}
    </p>
    <footer class="int-foot">
      <RButton size="sm" :disabled="loading" @click="emit('refresh')">
        {{ loading ? '刷新中…' : '刷新状态' }}
      </RButton>
      <RButton v-if="!authorized" size="sm" variant="ghost" @click="emit('login')">扫码授权</RButton>
      <RButton v-else size="sm" variant="ghost" @click="emit('login')">重新扫码</RButton>
      <RButton v-if="authorized" size="sm" variant="ghost" @click="emit('logout')">解除授权</RButton>
      <RButton size="sm" variant="ghost" @click="emit('params')">填写参数</RButton>
    </footer>
  </li>
</template>

<style scoped>
.int-card {
  background: var(--surface);
  border: 1px solid var(--border);
  border-radius: var(--radius-card);
  padding: 16px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.int-card[data-state='ok'] {
  border-color: color-mix(in srgb, var(--success) 35%, var(--border));
}
.int-card-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
}
.int-name {
  font-size: var(--font-body);
  font-weight: var(--weight-semibold);
  color: var(--text-1);
  display: flex;
  align-items: center;
  gap: 8px;
}
.int-mark {
  width: 20px;
  height: 20px;
  border-radius: var(--radius-sm);
  background: var(--surface-2);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: var(--font-caption);
  font-weight: var(--weight-bold);
  color: var(--text-2);
}
.int-mark--claw {
  background: color-mix(in srgb, var(--accent) 20%, transparent);
  color: var(--accent);
}
.int-state-badge {
  font-size: var(--font-caption);
  color: var(--text-3);
  display: inline-flex;
  align-items: center;
  gap: 4px;
}
.int-card[data-state='ok'] .int-state-badge {
  color: var(--success);
}
.int-desc {
  font-size: var(--font-aux);
  color: var(--text-2);
  margin: 0;
  line-height: 1.5;
}
.int-detail-hint {
  font-size: var(--font-caption);
  color: var(--text-3);
  margin: 0;
  word-break: break-all;
}
.int-foot {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: auto;
  padding-top: 8px;
}
</style>
