import { describe, expect, it } from 'vitest'

import MusePanel from '@/components/conn/MusePanel.vue'
import type { MuseStatus } from '@/api/types'
import { RButtonStub } from '@/test/stubs'
import { mount } from '@/test/mount'

/**
 * MusePanel 用例（连接页「Muse」卡片）。
 *
 * 关键验收点：
 * 1) 「已连接」= 专用令牌有效 **且** 公网地址可用——Muse 的智能体在 Meta 云端运行，
 *    内网 / 非 HTTPS 地址签了令牌也接不上，不能只看令牌就说可用。
 * 2) 令牌被撤销 / 过期要说「令牌已失效」，不是回到「未连接」（那是两种不同的下一步）。
 * 3) 状态是符号 + 文字双重编码。
 */
const stubs = { RButton: RButtonStub }

function makeStatus(over: Partial<MuseStatus> = {}): MuseStatus {
  return {
    connected: false,
    token_state: 'none',
    token: null,
    public_url: '',
    mcp_url: '',
    public_url_state: 'unset',
    public_url_detail: '未填写公网地址',
    tasks_submitted: 0,
    last_submitted_at: 0,
    auth_disabled: false,
    ...over,
  }
}

describe('MusePanel 组件', () => {
  it('未连接且未填公网地址：未配置态，指引先填地址', () => {
    const w = mount(MusePanel, { props: { status: makeStatus() }, global: { stubs } })
    const card = w.find('.int-card')
    expect(card.attributes('data-state')).toBe('unconfigured')
    expect(w.find('.int-state-badge').text()).toContain('未连接')
    expect(w.find('.int-glyph').text()).toBe('–')
    expect(w.find('.int-detail-hint').text()).toContain('先点「填写参数」填浣熊的公网地址')
    const labels = w.findAll('button').map((b) => b.text())
    expect(labels.some((l) => l.includes('连接 Muse'))).toBe(true)
    expect(labels.some((l) => l.includes('断开连接'))).toBe(false)
  })

  it('状态未加载（null）：按未连接显示，不假装可用', () => {
    const w = mount(MusePanel, { global: { stubs } })
    expect(w.find('.int-card').attributes('data-state')).toBe('unconfigured')
    expect(w.find('.int-state-badge').text()).toContain('未连接')
  })

  it('已连接且公网地址可用：可用态，显示地址与活动', () => {
    const w = mount(MusePanel, {
      props: {
        status: makeStatus({
          connected: true,
          token_state: 'active',
          token: { id: 'tok_1', name: 'Muse', scope: 3, created_at: 1, last_used_at: Date.now() - 3_600_000 },
          public_url: 'https://raccoon.example.com:98',
          mcp_url: 'https://raccoon.example.com:98/mcp',
          public_url_state: 'ok',
          public_url_detail: '',
          tasks_submitted: 5,
        }),
      },
      global: { stubs },
    })
    expect(w.find('.int-card').attributes('data-state')).toBe('ok')
    expect(w.find('.int-state-badge').text()).toContain('已连接')
    expect(w.find('.int-glyph').text()).toBe('✓')
    const hint = w.find('.int-detail-hint').text()
    expect(hint).toContain('https://raccoon.example.com:98')
    expect(hint).toContain('1 小时前')
    expect(hint).toContain('已提交 5 个任务')
    const labels = w.findAll('button').map((b) => b.text())
    expect(labels.some((l) => l.includes('重新连接'))).toBe(true)
    expect(labels.some((l) => l.includes('断开连接'))).toBe(true)
  })

  it('已连接但 Muse 还没调用过：如实说「还没调用过」', () => {
    const w = mount(MusePanel, {
      props: {
        status: makeStatus({
          connected: true,
          token_state: 'active',
          token: { id: 'tok_1', name: 'Muse', scope: 3, created_at: 1 },
          public_url: 'https://raccoon.example.com:98',
          mcp_url: 'https://raccoon.example.com:98/mcp',
          public_url_state: 'ok',
          public_url_detail: '',
        }),
      },
      global: { stubs },
    })
    expect(w.find('.int-detail-hint').text()).toContain('Muse 还没调用过')
  })

  it('已连接但公网地址不可用（内网 / 非 HTTPS / 未填）：不可用态并说明原因', () => {
    for (const urlState of ['private', 'not_https', 'unset'] as const) {
      const w = mount(MusePanel, {
        props: {
          status: makeStatus({
            connected: true,
            token_state: 'active',
            token: { id: 'tok_1', name: 'Muse', scope: 3, created_at: 1 },
            public_url_state: urlState,
            public_url_detail: 'Muse 只连 HTTPS 地址',
          }),
        },
        global: { stubs },
      })
      expect(w.find('.int-card').attributes('data-state')).toBe('bad')
      expect(w.find('.int-state-badge').text()).toContain('地址不可用')
      expect(w.find('.int-glyph').text()).toBe('–')
      expect(w.find('.int-detail-hint').text()).toContain('Muse 只连 HTTPS 地址')
      expect(w.find('.int-detail-hint').text()).toContain('填写参数')
    }
  })

  it('令牌被撤销 / 过期：不可用态，提示重新连接', () => {
    for (const tokenState of ['revoked', 'expired'] as const) {
      const w = mount(MusePanel, {
        props: {
          status: makeStatus({ token_state: tokenState, token: { id: 'tok_1', name: 'Muse', scope: 3, created_at: 1 } }),
        },
        global: { stubs },
      })
      expect(w.find('.int-card').attributes('data-state')).toBe('bad')
      expect(w.find('.int-state-badge').text()).toContain('令牌已失效')
      expect(w.find('.int-detail-hint').text()).toContain('重新连接')
    }
  })

  it('按钮事件：refresh / connect / disconnect / params', async () => {
    const w = mount(MusePanel, {
      props: {
        status: makeStatus({
          connected: true,
          token_state: 'active',
          token: { id: 'tok_1', name: 'Muse', scope: 3, created_at: 1 },
          public_url: 'https://raccoon.example.com:98',
          mcp_url: 'https://raccoon.example.com:98/mcp',
          public_url_state: 'ok',
          public_url_detail: '',
        }),
      },
      global: { stubs },
    })
    const click = async (text: string) => {
      await w.findAll('button').find((b) => b.text().includes(text))!.trigger('click')
    }
    await click('刷新状态')
    await click('重新连接')
    await click('断开连接')
    await click('填写参数')
    expect(w.emitted('refresh')).toBeTruthy()
    expect(w.emitted('connect')).toBeTruthy()
    expect(w.emitted('disconnect')).toBeTruthy()
    expect(w.emitted('params')).toBeTruthy()
  })

  it('刷新中：按钮置灰并改文案', () => {
    const w = mount(MusePanel, { props: { status: makeStatus(), loading: true }, global: { stubs } })
    const btn = w.findAll('button').find((b) => b.text().includes('刷新中'))!
    expect(btn.exists()).toBe(true)
    expect(btn.attributes('disabled')).toBeDefined()
  })
})
