<script setup lang="ts">
// MusePanel：Muse（Meta 的 AI 助手）连接面板。
//
// Muse 的智能体跑在 Meta 云端，通过「自定义连接器 = 远程 MCP 服务器」回调浣熊的
// /mcp 端点：用户在对话里给 Muse 一个链接，Muse 调浣熊的工具提交下载，再把进度
// 和结果告诉用户。这张卡片管的是连接本身：有没有有效令牌、公网地址能不能被
// Muse 的云端访问到、最近有没有活动。状态如实区分，不把「签了令牌」说成「能用」。
import { computed } from 'vue'
import RButton from '@/components/base/RButton.vue'
import { formatRelative } from '@/utils/format'
import type { MuseStatus } from '@/api/types'

const props = defineProps<{
  /** GET /integrations/muse/status；null = 尚未加载（按未连接显示）。 */
  status?: MuseStatus | null
  loading?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  params: []
  connect: []
  disconnect: []
}>()

const connected = computed(() => props.status?.connected ?? false)
const tokenState = computed(() => props.status?.token_state ?? 'none')
const urlState = computed(() => props.status?.public_url_state ?? 'unset')
const stale = computed(() => tokenState.value === 'revoked' || tokenState.value === 'expired')

/**
 * 卡片状态映射：
 *   - 令牌失效（被撤销 / 过期）→ 不可用：要重新连接，不是「未连接」；
 *   - 未连接 → 未配置；
 *   - 已连接但公网地址不可用（未填 / 非 HTTPS / 内网）→ 不可用：Muse 的云端访问不到；
 *   - 已连接且地址可用 → 可用。
 */
const view = computed<{ state: 'unconfigured' | 'ok' | 'bad'; badge: string; hint: string }>(() => {
  const st = props.status
  if (stale.value) {
    return {
      state: 'bad',
      badge: '令牌已失效',
      hint: '接入令牌已被撤销或过期（可能在「设置 → API 令牌」里撤掉了），点「重新连接」换一枚',
    }
  }
  if (!connected.value) {
    if (urlState.value === 'unset') {
      return {
        state: 'unconfigured',
        badge: '未连接',
        hint: '先点「填写参数」填浣熊的公网地址，再点「连接 Muse」',
      }
    }
    return {
      state: 'unconfigured',
      badge: '未连接',
      hint: '点「连接 Muse」生成接入信息，在 Muse 对话里粘贴一句即可',
    }
  }
  if (urlState.value !== 'ok') {
    return {
      state: 'bad',
      badge: '地址不可用',
      hint: (st?.public_url_detail || '公网地址不可用') + '（点「填写参数」修改）',
    }
  }
  const lastUsed = st?.token?.last_used_at ? `上次活动 ${formatRelative(st.token.last_used_at)}` : 'Muse 还没调用过'
  const submitted = st && st.tasks_submitted > 0 ? ` · 已提交 ${st.tasks_submitted} 个任务` : ''
  return {
    state: 'ok',
    badge: '已连接',
    hint: `${st?.public_url ?? ''} · ${lastUsed}${submitted}`,
  }
})
</script>

<template>
  <li class="int-card" :data-state="view.state">
    <header class="int-card-head">
      <span class="int-name">
        <span class="int-mark int-mark--muse" aria-hidden="true">M</span>
        Muse
      </span>
      <span class="int-state-badge">
        <span class="int-glyph" aria-hidden="true">{{ view.state === 'ok' ? '✓' : '–' }}</span>
        {{ view.badge }}
      </span>
    </header>
    <p class="int-desc">在 Muse 对话里把链接交给浣熊下载，进度和结果由 Muse 代查代报</p>
    <p class="int-detail-hint">{{ view.hint }}</p>
    <footer class="int-foot">
      <RButton size="sm" :disabled="loading" @click="emit('refresh')">
        {{ loading ? '刷新中…' : '刷新状态' }}
      </RButton>
      <RButton v-if="connected" size="sm" variant="ghost" @click="emit('connect')">重新连接</RButton>
      <RButton v-else size="sm" variant="ghost" @click="emit('connect')">连接 Muse</RButton>
      <RButton v-if="connected" size="sm" variant="ghost" @click="emit('disconnect')">断开连接</RButton>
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
.int-mark--muse {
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
