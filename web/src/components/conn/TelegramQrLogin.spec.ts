import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import TelegramQrLogin from '@/components/conn/TelegramQrLogin.vue'
import { api } from '@/api/client'
import QRCode from 'qrcode'
import { RButtonStub } from '@/test/stubs'
import { mountView } from '@/test/mount'

/**
 * TelegramQrLogin 用例：扫码登录状态机（取码 → 等确认 → 成功关窗 / 失败重试），
 * 与 BiliQrLogin.spec 同款打法。关键纪律：
 * 1) token 过期后端自动刷新——轮询 url 变了必须重渲染二维码；
 * 2) authorized 立即关弹窗并抛 done，让连接页刷新卡片账号；
 * 3) error 显示后端文案且可重试；关闭弹窗后轮询必须停。
 * API 与 qrcode 库全 mock——测的是状态机与轮询纪律，不是 Telegram 可达性。
 */
vi.mock('@/api/client', () => ({
  api: {
    telegramUserQrStart: vi.fn(),
    telegramUserQrStatus: vi.fn(),
  },
}))
vi.mock('qrcode', () => ({
  default: { toDataURL: vi.fn().mockResolvedValue('data:image/png;base64,fake') },
}))

const stubs = { RButton: RButtonStub }

/** 弹层 teleport 到 body：断言一律走 document。 */
function q(sel: string): HTMLElement | null {
  return document.querySelector(sel)
}
function qText(sel: string): string {
  return q(sel)?.textContent ?? ''
}
function allButtons(): HTMLElement[] {
  return Array.from(document.querySelectorAll('button'))
}

beforeEach(() => {
  document.body.innerHTML = ''
  vi.useFakeTimers()
  // afterEach 的 restoreAllMocks 会清掉工厂里的实现，每轮重设
  vi.mocked(QRCode.toDataURL).mockResolvedValue('data:image/png;base64,fake' as never)
  vi.mocked(api.telegramUserQrStart).mockResolvedValue({
    data: { url: 'tg://login?token=aaa', expires_in: 30 },
  })
  vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
    data: { state: 'waiting', url: 'tg://login?token=aaa', expires_in: 28 },
  })
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

async function openDialog() {
  const w = mountView(TelegramQrLogin, [], { global: { stubs } } as never)
  await (w.vm as unknown as { start: () => Promise<void> }).start()
  await flushPromises()
  return w
}

describe('TelegramQrLogin 组件', () => {
  it('start 取码并渲染二维码，进入等待扫码态', async () => {
    await openDialog()
    expect(api.telegramUserQrStart).toHaveBeenCalled()
    expect(QRCode.toDataURL).toHaveBeenCalledWith('tg://login?token=aaa', expect.anything())
    expect(q('.qr-img')).not.toBeNull()
    expect(qText('.qr-status')).toContain('扫描二维码')
  })

  it('后端刷新 token（url 变了）：重渲染新二维码，继续等待', async () => {
    vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
      data: { state: 'waiting', url: 'tg://login?token=bbb', expires_in: 30 },
    })
    await openDialog()
    await vi.advanceTimersByTimeAsync(2100)
    expect(QRCode.toDataURL).toHaveBeenLastCalledWith('tg://login?token=bbb', expect.anything())
    expect(q('.qr-img')).not.toBeNull()
    expect(qText('.qr-status')).toContain('扫描二维码')
  })

  it('url 没变时不重复渲染二维码', async () => {
    await openDialog()
    const renders = vi.mocked(QRCode.toDataURL).mock.calls.length
    await vi.advanceTimersByTimeAsync(2100)
    expect(vi.mocked(QRCode.toDataURL).mock.calls.length).toBe(renders)
  })

  it('authorized：关弹窗并抛 done 事件', async () => {
    vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
      data: { state: 'authorized', user: { id: 42, name: '小浣熊', username: 'raccoon' } },
    })
    const w = await openDialog()
    await vi.advanceTimersByTimeAsync(2100)
    expect(w.emitted('done')).toBeTruthy()
    // 成功态先明确展示，再自动关弹窗并通知连接页刷新卡片
    expect(qText('.qr-status')).toContain('已登录')
    await vi.advanceTimersByTimeAsync(1000)
    expect(q('.qr-card')).toBeNull()
    expect(w.emitted('closed')).toBeTruthy()
  })

  it('start 返回空 url（后端异步生成中）：不进错误态，靠轮询拿码渲染', async () => {
    vi.mocked(api.telegramUserQrStart).mockResolvedValue({
      data: { url: '', expires_in: 0 },
    } as never)
    vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
      data: { state: 'waiting', url: 'tg://login?token=late', expires_in: 30 },
    })
    await openDialog()
    expect(qText('.qr-status')).toContain('扫描二维码')
    await vi.advanceTimersByTimeAsync(2100)
    expect(QRCode.toDataURL).toHaveBeenLastCalledWith('tg://login?token=late', expect.anything())
    expect(q('.qr-img')).not.toBeNull()
  })

  it('confirming：显示已扫码确认中，继续轮询到 authorized', async () => {
    vi.mocked(api.telegramUserQrStatus)
      .mockResolvedValueOnce({ data: { state: 'confirming' } } as never)
      .mockResolvedValue({
        data: { state: 'authorized', user: { id: 42, name: '小浣熊', username: 'raccoon' } },
      })
    const w = await openDialog()
    await vi.advanceTimersByTimeAsync(2100)
    expect(qText('.qr-status')).toContain('已扫码')
    await vi.advanceTimersByTimeAsync(2100)
    expect(w.emitted('done')).toBeTruthy()
  })

  it('error：显示后端文案、停轮询，并可重新扫码', async () => {
    vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
      data: { state: 'error', error: '登录会话已失效' },
    })
    await openDialog()
    await vi.advanceTimersByTimeAsync(2100)
    expect(qText('.qr-status')).toContain('登录会话已失效')
    const retry = allButtons().find((b) => b.textContent?.includes('重新扫码'))
    expect(retry).toBeTruthy()

    const polls = vi.mocked(api.telegramUserQrStatus).mock.calls.length
    await vi.advanceTimersByTimeAsync(6000)
    expect(vi.mocked(api.telegramUserQrStatus).mock.calls.length).toBe(polls)

    // 点重试重新取码，回到等待态
    vi.mocked(api.telegramUserQrStatus).mockResolvedValue({
      data: { state: 'waiting', url: 'tg://login?token=ccc', expires_in: 30 },
    })
    retry!.click()
    await flushPromises()
    expect(api.telegramUserQrStart).toHaveBeenCalledTimes(2)
    expect(qText('.qr-status')).toContain('扫描二维码')
  })

  it('取码失败：如实显示错误，不渲染二维码，可重试', async () => {
    vi.mocked(api.telegramUserQrStart).mockRejectedValue(new Error('Telegram 服务不可达'))
    await openDialog()
    expect(q('.qr-img')).toBeNull()
    expect(qText('.qr-status')).toContain('Telegram 服务不可达')
    expect(allButtons().some((b) => b.textContent?.includes('重新扫码'))).toBe(true)
  })

  it('关闭弹窗后轮询停止（旧代数不再发请求）', async () => {
    await openDialog()
    ;(q('.qr-close') as HTMLElement).click()
    await flushPromises()
    const calls = vi.mocked(api.telegramUserQrStatus).mock.calls.length
    await vi.advanceTimersByTimeAsync(6000)
    expect(vi.mocked(api.telegramUserQrStatus).mock.calls.length).toBe(calls)
  })
})
