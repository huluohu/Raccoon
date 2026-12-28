import { describe, expect, it, vi, beforeEach, afterEach } from 'vitest'
import { flushPromises } from '@vue/test-utils'

import WeChatQrLogin from '@/components/conn/WeChatQrLogin.vue'
import { api } from '@/api/client'
import { RButtonStub } from '@/test/stubs'
import { mountView } from '@/test/mount'

/**
 * WeChatQrLogin 用例：与 B 站同构的状态机，但协议两处不同——
 * 码图是后端 dataURL（不经过 qrcode 库）、poll 是长轮询（应答后立即续轮询）。
 * API 全 mock：组件测试的是状态机与长轮询纪律，不是微信可达性。
 */
vi.mock('@/api/client', () => ({
  api: {
    wechatQrStart: vi.fn(),
    wechatQrPoll: vi.fn(),
  },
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
  vi.mocked(api.wechatQrStart).mockResolvedValue({
    data: { uuid: 'u1', image: 'data:image/jpeg;base64,fake', expires_in: 300 },
  })
})

afterEach(() => {
  vi.useRealTimers()
  vi.restoreAllMocks()
})

async function openDialog() {
  const w = mountView(WeChatQrLogin, [], { global: { stubs } } as never)
  await w.findAll('button')[0].trigger('click')
  await flushPromises()
  return w
}

describe('WeChatQrLogin 组件', () => {
  it('点按钮取码：渲染后端 dataURL 码图，进入等待扫码态并开始长轮询', async () => {
    vi.mocked(api.wechatQrPoll).mockImplementation(
      () => new Promise(() => {}), // 长轮询持连不返回：验证首枪已发出即可
    )
    await openDialog()
    expect(q('.qr-img')?.getAttribute('src')).toBe('data:image/jpeg;base64,fake')
    expect(qText('.qr-status')).toContain('扫一扫')
    expect(api.wechatQrPoll).toHaveBeenCalledWith('u1')
  })

  it('已扫码 → 提示确认；确认成功 → 落凭据并抛 done', async () => {
    // 长轮询纪律：第二枪持连，手动放行才能精确断言「已扫码」相位。
    let confirmPoll!: (v: Awaited<ReturnType<typeof api.wechatQrPoll>>) => void
    vi.mocked(api.wechatQrPoll)
      .mockResolvedValueOnce({ data: { status: 'scanned', message: '' } })
      .mockImplementationOnce(() => new Promise((res) => (confirmPoll = res)))
    const w = await openDialog()
    await flushPromises()
    expect(qText('.qr-status')).toContain('确认登录')
    expect(q('.qr-badge--scanned')).not.toBeNull()
    confirmPoll({ data: { status: 'success', message: '' } })
    await flushPromises()
    expect(q('.qr-badge--success')).not.toBeNull()
    expect(qText('.qr-status')).toContain('登录成功')
    expect(w.emitted('done')).toBeTruthy()
  })

  it('过期 → 展示过期徽标与重取按钮，不再续轮询', async () => {
    vi.mocked(api.wechatQrPoll).mockResolvedValue({ data: { status: 'expired', message: '' } })
    await openDialog()
    await flushPromises()
    expect(q('.qr-badge--expired')).not.toBeNull()
    const polls = vi.mocked(api.wechatQrPoll).mock.calls.length
    await flushPromises()
    expect(vi.mocked(api.wechatQrPoll).mock.calls.length).toBe(polls) // 终态不续轮询
    expect(allButtons().some((b) => b.textContent?.includes('重新取码'))).toBe(true)
  })

  it('轮询网络抖动不判死：退避后续轮询', async () => {
    vi.useFakeTimers()
    vi.mocked(api.wechatQrPoll)
      .mockRejectedValueOnce(new Error('网络抖动'))
      .mockImplementation(() => new Promise(() => {})) // 退避后的下一枪持连，防止无界循环
    await openDialog()
    await flushPromises()
    expect(vi.mocked(api.wechatQrPoll).mock.calls.length).toBe(1)
    await vi.advanceTimersByTimeAsync(2000) // 错误退避 2s
    await flushPromises()
    expect(vi.mocked(api.wechatQrPoll).mock.calls.length).toBe(2)
    expect(q('.qr-badge--expired')).toBeNull()
  })
})
