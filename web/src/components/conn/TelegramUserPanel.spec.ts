import { describe, expect, it } from 'vitest'

import TelegramUserPanel from '@/components/conn/TelegramUserPanel.vue'
import { RButtonStub } from '@/test/stubs'
import { mount } from '@/test/mount'

/**
 * TelegramUserPanel 用例：纯展示卡片，四态如实区分——
 * 未登录给说明 +「扫码登录」；已登录显示昵称/@用户名 +「退出登录」；
 * 登录失败显示后端文案并可重新扫码。状态符号 + 文字双重编码。
 */
const stubs = { RButton: RButtonStub }

describe('TelegramUserPanel 组件', () => {
  it('未登录：说明用途 + 扫码登录按钮，点按钮抛 login', async () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'idle' } },
      global: { stubs },
    })
    expect(w.find('.int-card').attributes('data-state')).toBe('unconfigured')
    expect(w.find('.int-state').text()).toContain('未登录')
    expect(w.text()).toContain('公开页面下不了的频道帖子')
    const btn = w.findAll('button').find((b) => b.text().includes('扫码登录'))!
    await btn.trigger('click')
    expect(w.emitted('login')).toBeTruthy()
    expect(w.findAll('button').some((b) => b.text().includes('退出登录'))).toBe(false)
  })

  it('已登录：显示昵称与 @用户名，可退出登录', async () => {
    const w = mount(TelegramUserPanel, {
      props: {
        status: {
          logged_in: true,
          state: 'authorized',
          user: { id: 42, name: '小浣熊', username: 'raccoon' },
        },
      },
      global: { stubs },
    })
    expect(w.find('.int-card').attributes('data-state')).toBe('ok')
    expect(w.find('.int-state').text()).toContain('已登录')
    expect(w.find('.int-glyph').text()).toBe('✓')
    expect(w.find('.int-detail').text()).toContain('小浣熊')
    expect(w.find('.int-detail').text()).toContain('@raccoon')
    const btn = w.findAll('button').find((b) => b.text().includes('退出登录'))!
    await btn.trigger('click')
    expect(w.emitted('logout')).toBeTruthy()
    expect(w.findAll('button').some((b) => b.text().includes('扫码登录'))).toBe(false)
  })

  it('已登录但无用户名：只显示昵称，不拼空 @', () => {
    const w = mount(TelegramUserPanel, {
      props: {
        status: { logged_in: true, state: 'authorized', user: { id: 42, name: '小浣熊', username: '' } },
      },
      global: { stubs },
    })
    expect(w.find('.int-detail').text()).toContain('小浣熊')
    expect(w.find('.int-detail').text()).not.toContain('@')
  })

  it('登录失败：bad 态 + 后端文案 + 重新扫码', async () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'error', error: '登录会话已失效' } },
      global: { stubs },
    })
    expect(w.find('.int-card').attributes('data-state')).toBe('bad')
    expect(w.find('.int-state').text()).toContain('登录失败')
    expect(w.find('.int-detail').text()).toContain('登录会话已失效')
    const btn = w.findAll('button').find((b) => b.text().includes('重新扫码'))!
    await btn.trigger('click')
    expect(w.emitted('login')).toBeTruthy()
  })

  it('等待扫码：如实显示等待态，仍可打开二维码', () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'waiting' } },
      global: { stubs },
    })
    expect(w.find('.int-card').attributes('data-state')).toBe('unconfigured')
    expect(w.find('.int-state').text()).toContain('等待扫码')
    expect(w.findAll('button').some((b) => b.text().includes('扫码登录'))).toBe(true)
  })

  it('状态还没取到（status=null）：按未登录展示，不假装已登录', () => {
    const w = mount(TelegramUserPanel, { props: { status: null }, global: { stubs } })
    expect(w.find('.int-state').text()).toContain('未登录')
  })

  it('刷新中：按钮置灰并改文案，点刷新抛 refresh', async () => {
    const w = mount(TelegramUserPanel, { props: { loading: true }, global: { stubs } })
    const btn = w.findAll('button').find((b) => b.text().includes('刷新中'))!
    expect(btn.attributes('disabled')).toBeDefined()

    const w2 = mount(TelegramUserPanel, { global: { stubs } })
    await w2.findAll('button').find((b) => b.text().includes('刷新状态'))!.trigger('click')
    expect(w2.emitted('refresh')).toBeTruthy()
  })
})

describe('TelegramUserPanel 代理展示', () => {
  it('经代理：明示脱敏代理地址，拨开关抛 toggleProxy', async () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'idle', proxy: 'socks5://127.0.0.1:7890', use_proxy: true } },
      global: { stubs },
    })
    expect(w.text()).toContain('Telegram 账号扫码登录 · 下载频道帖子')
    expect(w.text()).toContain('经全局代理连接：socks5://127.0.0.1:7890')
    const btn = w.findAll('button').find((b) => b.text().includes('使用代理'))!
    await btn.trigger('click')
    expect(w.emitted('toggleProxy')).toEqual([[false]])
  })

  it('开关关：明示直连', () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'idle', proxy: 'socks5://127.0.0.1:7890', use_proxy: false } },
      global: { stubs },
    })
    expect(w.text()).toContain('当前直连 Telegram')
  })

  it('开关开但全局代理未配置：明示去设置填', () => {
    const w = mount(TelegramUserPanel, {
      props: { status: { logged_in: false, state: 'idle', use_proxy: true } },
      global: { stubs },
    })
    expect(w.text()).toContain('全局代理未配置，去设置填「网络代理」')
  })
})
