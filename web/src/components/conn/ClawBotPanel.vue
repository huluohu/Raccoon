<script setup lang="ts">
// ClawBotPanel：微信机器人（ClawBot / OpenClaw 网关转发）集成面板。
//
// 与「微信远程下载」（公众号）的区别：公众号由微信服务器回调 XML；
// ClawBot 是用户自己的 OpenClaw 网关把个人号收到的消息文本 POST 过来。
// Raccoon 只负责「收文本 → 提链接 → 入队」，没有链接就静默忽略；
// 回执由网关侧转述回微信（Raccoon 无法反向推个人号）。
import RButton from '@/components/base/RButton.vue'

defineProps<{
  /** 是否已配置接收令牌。 */
  enabled?: boolean
  /** 接收端点路径。 */
  webhookUrl?: string
  /** 发送者白名单人数（0 = 不限制）。 */
  allowlist?: number
  /** 正在刷新。 */
  loading?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  params: []
}>()
</script>

<template>
  <li class="int-card" :data-state="enabled ? 'ok' : 'unconfigured'">
    <header class="int-card-head">
      <span class="int-name">
        <span class="int-mark int-mark--claw" aria-hidden="true">C</span>
        ClawBot 微信机器人
      </span>
      <span class="int-state-badge">
        <span class="int-glyph" aria-hidden="true">{{ enabled ? '✓' : '–' }}</span>
        {{ enabled ? '就绪' : '未启用' }}
      </span>
    </header>
    <p class="int-desc">微信里发给 ClawBot 的文字，其中的链接自动适配入队；没有链接自动忽略</p>
    <p class="int-detail-hint">
      {{
        enabled
          ? `接收端点 POST ${webhookUrl || '/api/v1/integrations/clawbot/webhook'} · ${
              (allowlist ?? 0) > 0 ? `白名单 ${allowlist} 人` : '未限制发送者'
            }`
          : '需配置 clawbot.token 作为接收令牌（Bearer / ?token=）'
      }}
    </p>
    <p class="int-wire-hint">
      OpenClaw 侧配置：让网关把微信消息 POST 到接收端点（JSON <code>{"text":"…","from":"…"}</code> 或纯文本均可），
      回执 JSON 里的 message 可直接转述回微信。
    </p>
    <footer class="int-foot">
      <RButton size="sm" :disabled="loading" @click="emit('refresh')">
        {{ loading ? '刷新中…' : '刷新状态' }}
      </RButton>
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
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
}
/* 对接指引：告诉用户 OpenClaw 侧怎么接线——这是本通道唯一需要使用者自己
   搭的一段（OpenClaw 不主动外推，网关 → 本端点由用户侧配置）。 */
.int-wire-hint {
  font-size: var(--font-caption);
  color: var(--text-3);
  margin: 0;
  line-height: 1.6;
}
.int-wire-hint code {
  font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  color: var(--text-2);
  background: var(--surface-2);
  border-radius: var(--radius-sm);
  padding: 1px 5px;
}
.int-foot {
  display: flex;
  gap: 8px;
  margin-top: auto;
  padding-top: 8px;
}
</style>
