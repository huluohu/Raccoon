import { describe, expect, it } from 'vitest'

import PlatformBadge from '@/components/task/PlatformBadge.vue'
import { mount } from '@/test/mount'

/**
 * PlatformBadge 用例：平台徽章 + 存网页标记。
 * kind=webpage（强制存网页）或 platform=webpage（后端自动分类）都要能看出是网页。
 */
describe('PlatformBadge', () => {
  it('普通媒体任务只显示平台，不带「网页」标记', () => {
    const w = mount(PlatformBadge, { props: { platform: 'bilibili', kind: 'download' } })
    expect(w.text()).toContain('哔哩哔哩')
    expect(w.find('.pbadge-webpage').exists()).toBe(false)
  })

  it('kind=webpage 且平台是具体站点：平台旁补「网页」标记', () => {
    const w = mount(PlatformBadge, { props: { platform: 'bilibili', kind: 'webpage' } })
    expect(w.text()).toContain('哔哩哔哩')
    expect(w.find('.pbadge-webpage').text()).toBe('网页')
  })

  it('platform=webpage：徽章文案就是「网页」，不重复标记', () => {
    const w = mount(PlatformBadge, { props: { platform: 'webpage', kind: 'webpage' } })
    expect(w.find('.pbadge-text').text()).toBe('网页')
    expect(w.find('.pbadge-webpage').exists()).toBe(false)
  })
})
