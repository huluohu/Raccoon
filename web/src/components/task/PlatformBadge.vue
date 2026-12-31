<script setup lang="ts">
// PlatformBadge：平台品牌色小图标 + 文字（禁 emoji 冒充，docs/07 §4）。
import { computed } from 'vue'
import { platformText, platformTone, platformToneFg } from '@/utils/format'

const props = withDefaults(
  defineProps<{
    platform?: string | null
    compact?: boolean
    /** 任务 kind：kind="webpage" 时在平台徽章旁补一枚「网页」，说明这条是存网页不是下媒体。 */
    kind?: string | null
  }>(),
  { platform: undefined, compact: false, kind: undefined },
)

/** 是否存网页任务：kind 或 platform 任一为 webpage 即是（后端自动分类时可能只标 platform）。 */
const isWebpage = computed(() => props.kind === 'webpage' || props.platform === 'webpage')
/**
 * 「网页」小徽章是否单独渲染：platform 本身就是 webpage/web 时，
 * 平台徽章文案已经是「网页/通用网页」，再补一枚是重复；平台是具体站点
 * （如强制存某站文章页）时才需要它把「存的是网页」说清。
 */
const showWebpagePill = computed(
  () => isWebpage.value && props.platform !== 'webpage' && props.platform !== 'web',
)

const tone = computed(() => platformTone(props.platform))
/** 色块上的文字色：与品牌色逐个配对，保证浅品牌（天蓝/青灰）压深墨字也够对比度。 */
const toneFg = computed(() => platformToneFg(props.platform))
const text = computed(() => platformText(props.platform))
/** 平台首字（图标位）。 */
const mark = computed(() => {
  const t = text.value
  return t ? t.slice(0, 1) : '?'
})
</script>

<template>
  <span class="pbadge" :title="text">
    <span
      class="pbadge-mark"
      :style="{ background: tone, color: toneFg }"
      aria-hidden="true"
      >{{ mark }}</span
    >
    <span v-if="!compact" class="pbadge-text">{{ text }}</span>
    <span v-if="showWebpagePill" class="pbadge-webpage">网页</span>
  </span>
</template>

<style scoped>
.pbadge {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: var(--font-caption);
  color: var(--text-2);
  white-space: nowrap;
}
.pbadge-mark {
  width: 16px;
  height: 16px;
  border-radius: 4px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  font-size: var(--font-caption);
  font-weight: var(--weight-strong);
}
.pbadge-text { max-width: 120px; overflow: hidden; text-overflow: ellipsis; }
/* 存网页标记：中性小胶囊，与任务卡里「合集」同级，不抢平台徽章的戏。 */
.pbadge-webpage {
  padding: 1px 8px; border-radius: var(--radius-pill);
  background: var(--surface-2); color: var(--text-3); font-size: var(--font-caption);
}
</style>
