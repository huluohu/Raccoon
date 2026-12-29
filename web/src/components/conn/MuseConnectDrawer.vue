<script setup lang="ts">
// MuseConnectDrawer：「连接 Muse」的三步接入信息 + 连通性自检。
//
// Muse（Meta 的 AI 助手）通过「自定义连接器 = 远程 MCP 服务器」接入：它的智能体在
// Meta 云端运行，用 Streamable HTTP 回调 {公网地址}/mcp，凭据用 API Key。用户要做
// 的只有三件事——拿到接入地址、把一句话丢给 Muse、在 Muse 弹出 API Key 框时粘贴
// 令牌（明文只此一次）。自检从浣熊服务器自己走公网地址把端点打一遍，替用户先
// 排掉反代 / 证书 / 鉴权头被剥掉的坑。
import { ref } from 'vue'
import DetailDrawer from '@/components/base/DetailDrawer.vue'
import RButton from '@/components/base/RButton.vue'
import { api } from '@/api/client'
import type { MuseConnectResult, MuseTestResult } from '@/api/types'

const props = defineProps<{
  open: boolean
  /** 「连接」接口的返回：令牌明文只此一次，关掉抽屉就不再有。 */
  result: MuseConnectResult | null
  /** 免登录模式开启：公网端点对所有人开放，要明示。 */
  authDisabled?: boolean
}>()

const emit = defineEmits<{ close: [] }>()

/** 刚复制过的字段 key（按钮短暂显示「已复制」）。 */
const copiedKey = ref('')
let copiedTimer: ReturnType<typeof setTimeout> | undefined

async function copy(key: 'mcp_url' | 'instruction' | 'token') {
  const text = props.result?.[key]
  if (!text) return
  try {
    await navigator.clipboard.writeText(text)
    copiedKey.value = key
    if (copiedTimer) clearTimeout(copiedTimer)
    copiedTimer = setTimeout(() => (copiedKey.value = ''), 1500)
  } catch {
    copiedKey.value = ''
  }
}

const testing = ref(false)
const testResult = ref<MuseTestResult | null>(null)
const testErr = ref('')

async function runTest() {
  if (testing.value) return
  testing.value = true
  testErr.value = ''
  try {
    const res = await api.museTest()
    testResult.value = res.data
  } catch (e) {
    testErr.value = e instanceof Error ? e.message : '测试连接失败'
  } finally {
    testing.value = false
  }
}

function close() {
  if (copiedTimer) clearTimeout(copiedTimer)
  copiedKey.value = ''
  emit('close')
}
</script>

<template>
  <DetailDrawer :open="open" title="连接 Muse" :width="480" @close="close">
    <div v-if="result" class="muse">
      <p class="muse-lead">
        在 Muse 里说一句话让它创建连接器，等它要 API Key 时粘贴令牌。三样东西都给你备好了。
      </p>

      <section class="muse-step">
        <h4 class="muse-step-title"><span class="muse-step-badge">1</span>接入地址</h4>
        <div class="muse-copy">
          <code>{{ result.mcp_url }}</code>
          <RButton size="sm" variant="ghost" @click="copy('mcp_url')">{{ copiedKey === 'mcp_url' ? '已复制' : '复制' }}</RButton>
        </div>
      </section>

      <section class="muse-step">
        <h4 class="muse-step-title"><span class="muse-step-badge">2</span>对 Muse 说这句话</h4>
        <div class="muse-copy muse-copy--multi">
          <pre>{{ result.instruction }}</pre>
          <RButton size="sm" variant="ghost" @click="copy('instruction')">{{ copiedKey === 'instruction' ? '已复制' : '复制' }}</RButton>
        </div>
        <p class="muse-hint">Muse 会据此创建自定义连接器，并引导你完成授权。</p>
      </section>

      <section class="muse-step">
        <h4 class="muse-step-title"><span class="muse-step-badge">3</span>访问令牌</h4>
        <div class="muse-copy">
          <code>{{ result.token }}</code>
          <RButton size="sm" variant="ghost" @click="copy('token')">{{ copiedKey === 'token' ? '已复制' : '复制' }}</RButton>
        </div>
        <p class="muse-hint muse-hint--warn">只显示这一次：Muse 弹出 API Key 输入框时粘贴它；关掉后需要重新连接才能再拿一枚。</p>
      </section>

      <section class="muse-step">
        <h4 class="muse-step-title">测试连接</h4>
        <p class="muse-hint">从浣熊服务器自己走公网地址打一遍端点，确认 Muse 要走的链路是通的。</p>
        <ul v-if="testResult" class="muse-checks" :data-ok="testResult.ok">
          <li v-for="c in testResult.checks" :key="c.key" class="muse-check" :data-ok="c.ok">
            <span class="muse-check-mark" aria-hidden="true">{{ c.ok ? '✓' : '✗' }}</span>
            <span class="muse-check-body">
              <span class="muse-check-label">{{ c.label }}</span>
              <span class="muse-check-detail">{{ c.detail }}</span>
            </span>
          </li>
        </ul>
        <p v-else-if="testErr" class="muse-hint muse-hint--warn">{{ testErr }}</p>
        <RButton size="sm" :disabled="testing" @click="runTest">{{ testing ? '测试中…' : '测试连接' }}</RButton>
      </section>

      <p class="muse-foot">
        Muse 的智能体在 Meta 云端运行，只能访问公网 HTTPS 地址；内网或本机地址连不上。
        <span v-if="authDisabled">当前是免登录模式：任何知道地址的人都能提交任务，只应在隔离网络这样做。</span>
        也可以把仓库自带的 Muse 技能装给它（skills/muse-raccoon），装好一次长期生效。
      </p>
    </div>
  </DetailDrawer>
</template>

<style scoped>
.muse { display: flex; flex-direction: column; gap: 18px; }
.muse-lead { margin: 0; font-size: var(--font-aux); color: var(--text-2); line-height: 1.7; }
.muse-step { display: flex; flex-direction: column; gap: 8px; }
.muse-step-title {
  margin: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: var(--font-body);
  font-weight: var(--weight-semibold);
  color: var(--text-1);
}
.muse-step-badge {
  width: 20px;
  height: 20px;
  border-radius: var(--radius-sm);
  background: color-mix(in srgb, var(--accent) 20%, transparent);
  color: var(--accent);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: var(--font-caption);
  font-weight: var(--weight-bold);
  flex-shrink: 0;
}
.muse-copy {
  display: flex;
  align-items: center;
  gap: 8px;
  background: var(--gold-soft);
  padding: 8px 10px;
  border-radius: var(--radius-ctrl);
}
.muse-copy code {
  flex: 1;
  min-width: 0;
  font-family: var(--font-mono);
  font-size: var(--font-aux);
  word-break: break-all;
  color: var(--text-1);
}
.muse-copy--multi { align-items: flex-start; }
.muse-copy--multi pre {
  flex: 1;
  min-width: 0;
  margin: 0;
  white-space: pre-wrap;
  word-break: break-word;
  font-family: var(--font-mono);
  font-size: var(--font-aux);
  line-height: 1.6;
  color: var(--text-1);
}
.muse-hint { margin: 0; font-size: var(--font-caption); color: var(--text-3); line-height: 1.6; }
.muse-hint--warn { color: var(--warning); }
.muse-checks { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.muse-check { display: flex; gap: 10px; align-items: flex-start; }
.muse-check-mark { font-size: var(--font-body); font-weight: var(--weight-bold); color: var(--text-3); }
.muse-check[data-ok='true'] .muse-check-mark { color: var(--success); }
.muse-check[data-ok='false'] .muse-check-mark { color: var(--danger); }
.muse-check-body { display: flex; flex-direction: column; gap: 2px; min-width: 0; }
.muse-check-label { font-size: var(--font-aux); color: var(--text-1); }
.muse-check-detail { font-size: var(--font-aux); color: var(--text-2); word-break: break-all; line-height: 1.5; }
.muse-foot { margin: 4px 0 0; font-size: var(--font-aux); color: var(--text-2); line-height: 1.7; }
</style>
