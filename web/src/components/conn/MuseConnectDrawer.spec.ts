import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import MuseConnectDrawer from '@/components/conn/MuseConnectDrawer.vue'
import { DetailDrawerStub, RButtonStub } from '@/test/stubs'
import { mount } from '@/test/mount'

/**
 * MuseConnectDrawer 用例（「连接 Muse」抽屉）。
 *
 * 关键验收点：
 * 1) 三样东西都要在：接入地址、给 Muse 的一句话（含真实地址）、一次性令牌——
 *    并各自带复制按钮；令牌明文要明示「只显示这一次」。
 * 2) 「测试连接」逐项如实展示 ✓/✗ 与原因，不把失败说成成功。
 */
const mocks = vi.hoisted(() => ({ museTest: vi.fn() }))
vi.mock('@/api/client', () => ({ api: mocks }))

const stubs = { RButton: RButtonStub, DetailDrawer: DetailDrawerStub }

const result = {
  token: 'rc_' + 'k'.repeat(43),
  mcp_url: 'https://raccoon.example.com:98/mcp',
  instruction: 'Create a Custom Connector named "Raccoon" for this remote MCP server: https://raccoon.example.com:98/mcp',
}

function writeTextMock() {
  const fn = vi.fn().mockResolvedValue(undefined)
  Object.defineProperty(navigator, 'clipboard', { value: { writeText: fn }, configurable: true })
  return fn
}

function mountDrawer(props: Record<string, unknown> = {}) {
  return mount(MuseConnectDrawer, { props: { open: true, result, ...props }, global: { stubs } })
}

beforeEach(() => {
  mocks.museTest.mockReset()
})

describe('MuseConnectDrawer 组件', () => {
  it('展示接入地址、给 Muse 的话与一次性令牌，并提示令牌只显示一次', () => {
    const w = mountDrawer()
    expect(w.find('.stub-drawer-title').text()).toBe('连接 Muse')
    const text = w.text()
    expect(text).toContain('https://raccoon.example.com:98/mcp')
    expect(text).toContain('Create a Custom Connector named "Raccoon"')
    expect(text).toContain('rc_' + 'k'.repeat(43))
    expect(text).toContain('只显示这一次')
    expect(text).toContain('Meta 云端')
    // 复制按钮三枚：地址 / 指令 / 令牌。
    expect(w.findAll('button').filter((b) => b.text() === '复制').length).toBe(3)
    // 没点测试之前不显示自检结果。
    expect(w.find('.muse-checks').exists()).toBe(false)
  })

  it('复制按钮写入剪贴板并短暂显示「已复制」', async () => {
    const writeText = writeTextMock()
    const w = mountDrawer()
    const buttons = w.findAll('button').filter((b) => b.text() === '复制')
    await buttons[2].trigger('click') // 第三枚：令牌
    await flushPromises()
    expect(writeText).toHaveBeenCalledWith('rc_' + 'k'.repeat(43))
    expect(w.findAll('button').some((b) => b.text() === '已复制')).toBe(true)

    await buttons[1].trigger('click') // 第二枚：指令
    await flushPromises()
    expect(writeText).toHaveBeenLastCalledWith(result.instruction)
  })

  it('剪贴板不可用时不崩（静默）', async () => {
    Object.defineProperty(navigator, 'clipboard', { value: undefined, configurable: true })
    const w = mountDrawer()
    await w.findAll('button').filter((b) => b.text() === '复制')[0].trigger('click')
    await flushPromises()
    expect(w.findAll('button').some((b) => b.text() === '已复制')).toBe(false)
  })

  it('测试连接：逐项展示 ✓/✗ 与原因', async () => {
    mocks.museTest.mockResolvedValue({
      data: {
        ok: false,
        latency_ms: 412,
        checks: [
          { key: 'address', label: '公网地址', ok: true, detail: 'https://raccoon.example.com:98/mcp' },
          { key: 'reachable', label: '公网可达', ok: false, detail: '未带令牌应答 401 或 200，实际 HTTP 502' },
        ],
      },
    })
    const w = mountDrawer()
    await w.findAll('button').find((b) => b.text().includes('测试连接'))!.trigger('click')
    await flushPromises()

    expect(mocks.museTest).toHaveBeenCalledTimes(1)
    const checks = w.findAll('.muse-check')
    expect(checks.length).toBe(2)
    expect(checks[0].attributes('data-ok')).toBe('true')
    expect(checks[0].text()).toContain('公网地址')
    expect(checks[0].text()).toContain('✓')
    expect(checks[1].attributes('data-ok')).toBe('false')
    expect(checks[1].text()).toContain('502')
    expect(checks[1].text()).toContain('✗')
    expect(w.find('.muse-checks').attributes('data-ok')).toBe('false')
  })

  it('测试连接接口报错：如实显示错误信息', async () => {
    mocks.museTest.mockRejectedValue(new Error('连接 Muse 失败'))
    const w = mountDrawer()
    await w.findAll('button').find((b) => b.text().includes('测试连接'))!.trigger('click')
    await flushPromises()
    expect(w.text()).toContain('连接 Muse 失败')
  })

  it('免登录模式：明示公网端点对所有人开放', () => {
    const w = mountDrawer({ authDisabled: true })
    expect(w.text()).toContain('免登录模式')
  })

  it('关闭：抽屉不渲染内容', () => {
    const w = mountDrawer({ open: false })
    expect(w.find('.stub-drawer').exists()).toBe(false)
  })
})
