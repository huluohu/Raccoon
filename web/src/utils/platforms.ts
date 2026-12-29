// 平台清单：内容平台（下载源账号）与集成组件（系统连接）的归属边界。
//
// 为什么要有这份清单：凭据中心一张表存两类东西——B站/YouTube 的登录态
// （内容平台账号，按任务自动注入引擎）和 Telegram/115 的服务凭据（集成组件，
// 连的是「外部系统」不是「内容源」）。UI 上它们分属两个页面
// （「平台账号」/「连接」），判定归属需要同一份集合，前后端口径一致。

/** 内容平台：下载源的账号登录态（扫码 / 粘贴 Cookie），任务执行时注入引擎。 */
export const CONTENT_PLATFORMS = [
  'bilibili',
  'youtube',
  'douyin',
  'tiktok',
  'twitter',
  'instagram',
  'youku',
  'tencent',
  'iqiyi',
  'xigua',
  'kuaishou',
  'weibo',
  'xiaohongshu',
  'netease',
  'zhihu',
  'douyu',
  'yuanbao',
] as const

/** 集成组件：与外部系统的连接凭据（Telegram Bot、115、qBittorrent）。 */
export const INTEGRATION_PLATFORMS = ['telegram', 'n115', 'qbittorrent'] as const

export function isContentPlatform(platform: string): boolean {
  return (CONTENT_PLATFORMS as readonly string[]).includes(platform)
}

/** 内容平台的展示名（平台账号页/徽章用）。 */
export const PLATFORM_LABELS: Record<string, string> = {
  bilibili: '哔哩哔哩',
  youtube: 'YouTube',
  douyin: '抖音',
  tiktok: 'TikTok',
  twitter: 'X（Twitter）',
  instagram: 'Instagram',
  youku: '优酷',
  tencent: '腾讯视频',
  iqiyi: '爱奇艺',
  weibo: '微博',
  xiaohongshu: '小红书',
  netease: '网易云音乐',
  zhihu: '知乎',
  douyu: '斗鱼',
  wechat: '微信视频号',
  yuanbao: '腾讯元宝',
}

/** 平台凭据规格：吃什么、怎么拿、能不能扫码——写死不让用户猜（2026-12-29 用户裁决）。 */
export interface PlatformCredentialSpec {
  /** 支持的凭据类型。当前所有内置平台的凭据消费面都是 Cookie
   * （yt-dlp/gallerydl --cookies、元宝/微信桥 Cookie 头），无令牌/账密。 */
  kind: 'cookie_file'
  /** 获取指引（类型行与凭据内容占位共用；只写实测为真的话） */
  hint: string
  /** 是否支持扫码登录（与手工粘贴双通道并存） */
  scan?: boolean
}

export const PLATFORM_CREDENTIALS: Record<string, PlatformCredentialSpec> = {
  bilibili: {
    kind: 'cookie_file',
    scan: true,
    hint: '推荐用上方「哔哩哔哩扫码登录」；手工粘贴则浏览器登录后 F12 → Network → 任意请求 → 请求头 Cookie 整串（需含 SESSDATA）',
  },
  douyin: {
    kind: 'cookie_file',
    hint: '免登录即可下载无水印原画，无需配置凭据',
  },
  youtube: {
    kind: 'cookie_file',
    hint: '浏览器登录 YouTube → F12 → Network → 任意 googlevideo/youtube 请求 → 请求头 Cookie 整串（会员/年龄限制内容需要）',
  },
  tiktok: {
    kind: 'cookie_file',
    hint: '浏览器登录 TikTok → F12 → Network → 请求头 Cookie 整串（登录后可见的内容必须）',
  },
  twitter: {
    kind: 'cookie_file',
    hint: '浏览器登录 X → F12 → Network → 任意 x.com 请求 → 请求头 Cookie 整串（登录可见内容必须）',
  },
  instagram: {
    kind: 'cookie_file',
    hint: '浏览器登录 Instagram → F12 → Network → 请求头 Cookie 整串（登录态基本必须）',
  },
  youku: {
    kind: 'cookie_file',
    hint: '浏览器登录优酷 → F12 → Network → 请求头 Cookie 整串——免登录会被服务端风控整体拦截，Cookie 是唯一钥匙；VIP 剧为 DRM 加密，Cookie 也不可下载',
  },
  tencent: {
    kind: 'cookie_file',
    hint: '免费内容免登录即可下载，无需配置凭据；VIP 剧为 DRM 加密，任何凭据都解不了',
  },
  iqiyi: {
    kind: 'cookie_file',
    hint: '浏览器登录爱奇艺 → F12 → Network → 请求头 Cookie 整串（免登录只有预览片段；VIP 剧为 DRM 加密，Cookie 也不可下载）',
  },
  xigua: {
    kind: 'cookie_file',
    hint: '浏览器登录西瓜视频 → F12 → Network → 请求头 Cookie 整串（免登录会被风控拦截，Cookie 是唯一钥匙）',
  },
  kuaishou: {
    kind: 'cookie_file',
    hint: '浏览器登录快手 → F12 → Network → 请求头 Cookie 整串（登录态；当前支持度实验性）',
  },
  weibo: {
    kind: 'cookie_file',
    hint: '浏览器登录微博 → F12 → Network → 请求头 Cookie 整串（登录态）',
  },
  xiaohongshu: {
    kind: 'cookie_file',
    hint: '浏览器登录小红书 → F12 → Network → 请求头 Cookie 整串（登录态）',
  },
  netease: {
    kind: 'cookie_file',
    hint: '浏览器登录网易云音乐 → F12 → Network → 请求头 Cookie 整串（VIP 歌曲需要会员账号的登录态）',
  },
  zhihu: {
    kind: 'cookie_file',
    hint: '浏览器登录知乎 → F12 → Network → 请求头 Cookie 整串（登录态，部分内容必须）',
  },
  douyu: {
    kind: 'cookie_file',
    hint: '浏览器登录斗鱼 → F12 → Network → 请求头 Cookie 整串（登录态，部分回放/内容需要）',
  },
  yuanbao: {
    kind: 'cookie_file',
    hint: '视频号分享链接下载的钥匙：浏览器登录 yuanbao.tencent.com → F12 → Network → 任意 yuanbao 请求 → 请求头 Cookie 整串（必须含 hy_user 与 hy_token）',
  },
}
