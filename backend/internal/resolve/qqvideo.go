package resolve

// qqvideo.go：腾讯视频解析器——getvinfo + 自造 ckey（性质同芒果 tk2：算法与
// 密钥是腾讯客户端的公开逻辑，无登录、无设备指纹服务，2026-12-23 线上实测
// code=0.0 拿到真实标题/时长/免费档 m3u8）。 yt-dlp 的 VQQ extractor 同样能下，
// 但标题永远是脏的 "vqq-video video #<vid>"（它只认 og:title / pinia，而 v.qq.com
// 页面对匿名请求两者都不给）——本解析器直接取 API 里的 ti 字段，干净命名落盘。
//
// 边界（诚实）：免费档（fl.fi[].drm==0）可解析可下载；带 drm 的档位直接从
// 档位列表剔除，不谎报可下；系列页（/x/cover/<cid>.html 无单集）不劫持，
// 回退 yt-dlp；VIP 专享内容在档位层自然缺失，不冒充能下。

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// qqAPIBase 可注入的 API 基址（测试用替身站覆盖）。
var qqAPIBase = "https://h5vv6.video.qq.com/getvinfo"

// QQVideoReferer 腾讯媒体 CDN 的站内 Referer（下载请求携带，同芒果口径）。
const QQVideoReferer = "https://v.qq.com/"

// qqUA 请求与 ckey payload 必须使用同一个 UA（服务端会核对一致性）。
const qqUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120 Safari/537.36"

// qqAESKey / qqAESIV ckey 的公开密钥与 IV（腾讯客户端逻辑，yt-dlp 社区长期使用）。
var qqAESKey = []byte{0x4f, 0x6b, 0xda, 0xa3, 0x9e, 0x2f, 0x8c, 0xb0, 0x7f, 0x5e, 0x72, 0x2d, 0x9e, 0xde, 0xf3, 0x14}
var qqAESIV = []byte{0x01, 0x50, 0x4a, 0xf3, 0x56, 0xe6, 0x19, 0xcf, 0x2e, 0x42, 0xbb, 0xa6, 0x8c, 0x3f, 0x70, 0xf9}

// ErrNotQQVideo 非腾讯视频链接（防误路由）。
var ErrNotQQVideo = fmt.Errorf("非腾讯视频链接")

// IsQQVideoURL 是否腾讯视频单集页（/x/cover/<cid>/<vid>.html 或 /x/page/<vid>.html）。
// 系列页（cover 无单集段）与腾讯新闻等一律 false，回退 yt-dlp。
func IsQQVideoURL(rawURL string) bool {
	host := hostOfURL(rawURL)
	if host != "v.qq.com" {
		return false
	}
	_, _, ok := parseQQVideoURL(rawURL)
	return ok
}

// parseQQVideoURL 从单集页提取 (vid, cid)。cid 为空表示独立视频页。
func parseQQVideoURL(rawURL string) (vid, cid string, ok bool) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", "", false
	}
	if hostOfURL(rawURL) != "v.qq.com" {
		return "", "", false
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	// /x/cover/<cid>/<vid>.html  → segs=[x cover <cid> <vid>.html]
	// /x/page/<vid>.html         → segs=[x page <vid>.html]
	if len(segs) == 4 && segs[0] == "x" && segs[1] == "cover" {
		v := strings.TrimSuffix(segs[3], ".html")
		if v == "" || strings.TrimSuffix(segs[2], ".html") == "" {
			return "", "", false
		}
		return v, segs[2], true
	}
	if len(segs) == 3 && segs[0] == "x" && segs[1] == "page" {
		v := strings.TrimSuffix(segs[2], ".html")
		if v == "" {
			return "", "", false
		}
		return v, "", true
	}
	return "", "", false
}

// qqPayload 构造 ckey 明文：ordinal 前缀 + 固定字段序 + 空格补齐到 16 字节块。
func qqPayload(vid, pageURL, guid string, unixSec int64) string {
	inner := fmt.Sprintf("%s|%d|%s|%s|%s|%s|%s|%s||Mozilla|Netscape|Windows x86_64|00|",
		vid, unixSec, "mg3c3b04ba", "3.5.57", guid, "10901",
		truncateBytes(pageURL, 48), truncateBytes(strings.ToLower(qqUA), 48))
	ord := 0
	for _, r := range inner {
		ord += int(r)
	}
	p := fmt.Sprintf("|%d|%s", ord, inner)
	return p + strings.Repeat(" ", (16-len(p)%16)%16)
}

// qqCkey 计算 ckey：AES-128-CBC 加密 payload，输出大写 hex。
func qqCkey(vid, pageURL, guid string, unixSec int64) string {
	block, err := aes.NewCipher(qqAESKey)
	if err != nil {
		return ""
	}
	plain := []byte(qqPayload(vid, pageURL, guid, unixSec))
	enc := cipher.NewCBCEncrypter(block, qqAESIV)
	out := make([]byte, len(plain))
	enc.CryptBlocks(out, plain)
	return strings.ToUpper(hex.EncodeToString(out))
}

// truncateBytes 按字节截断（payload 槽位是字节语义，URL/UA 都是 ASCII）。
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// qqGetvinfo getvinfo 响应中我们关心的字段（真实响应实测：td 是字符串！）。
type qqGetvinfo struct {
	Code string `json:"code"`
	Msg  string `json:"msg"`
	VL   struct {
		VI []struct {
			TI    string    `json:"ti"`    // 真实标题
			TD    flexFloat `json:"td"`    // 时长秒（真实响应是字符串 "6771.22"）
			VW    int       `json:"vw"`    // 宽
			VH    int       `json:"vh"`    // 高
			FN    string    `json:"fn"`    // 媒体文件名（mp4 兜底拼装用）
			FVKey string    `json:"fvkey"` // mp4 兜底拼装用
			UL    struct {
				UI []struct {
					URL string `json:"url"`
					HLS struct {
						PT string `json:"pt"` // m3u8 路径后缀（拼到 url 后面）
					} `json:"hls"`
				} `json:"ui"`
			} `json:"ul"`
		} `json:"vi"`
	} `json:"vl"`
	FL struct {
		FI []struct {
			Name  string `json:"name"`  // 档位名（hd/shd）
			CName string `json:"cname"` // 显示名（"准高清;(720P)"）
			DRM   int    `json:"drm"`   // 该档是否 DRM（!=0 不列为可下）
		} `json:"fi"`
	} `json:"fl"`
}

// flexFloat JSON 数字或字符串形式的数字都收（真实响应里 td 是字符串）。
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `" `)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		*f = 0
		return nil // 宽容：字段异常不致命
	}
	*f = flexFloat(v)
	return nil
}

// ResolveQQVideo 解析腾讯视频单集：真实标题/时长/免费最高档 m3u8。
func ResolveQQVideo(ctx context.Context, rawURL string, hc *http.Client) (*Resolution, error) {
	vid, cid, ok := parseQQVideoURL(rawURL)
	if !ok {
		return nil, ErrNotQQVideo
	}
	guid := strings.ReplaceAll(uuid4(), "-", "")[:16]
	flowID := strings.ReplaceAll(uuid4(), "-", "")
	q := url.Values{}
	q.Set("vid", vid)
	if cid != "" {
		q.Set("cid", cid)
	}
	q.Set("cKey", qqCkey(vid, rawURL, guid, time.Now().Unix()))
	q.Set("encryptVer", "8.1")
	q.Set("spcaptiontype", "0")
	q.Set("sphls", "2") // HLS 形态（分片 m3u8，交 yt-dlp 下载带真实进度）
	q.Set("dtype", "3")
	q.Set("defn", "shd") // 免费最高档实测为 shd=720P；更高档位要 VIP，档位层如实缺失
	q.Set("spsrt", "2")
	q.Set("sphttps", "1")
	q.Set("otype", "json")
	q.Set("spwm", "1")
	q.Set("hevclv", "28")
	q.Set("drm", "40")
	q.Set("spvideo", "4")
	q.Set("spsfrhdr", "100")
	q.Set("host", "v.qq.com")
	q.Set("referer", "v.qq.com")
	q.Set("ehost", rawURL)
	q.Set("appVer", "3.5.57")
	q.Set("platform", "10901")
	q.Set("guid", guid)
	q.Set("flowid", flowID)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, qqAPIBase+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	req.Header.Set("User-Agent", qqUA)
	req.Header.Set("Referer", QQVideoReferer)
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUpstream, err)
	}
	payload := strings.TrimSpace(string(body))
	payload = strings.TrimPrefix(payload, "QZOutputJson=")
	payload = strings.TrimSuffix(payload, ";")
	var info qqGetvinfo
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		return nil, fmt.Errorf("%w: 响应不可解析: %v", ErrUpstream, err)
	}
	if info.Code != "0.0" {
		// 如实携带上游文案（实测形态如 "这个视频被外星人劫走，暂时看不了了~"）。
		switch {
		case strings.Contains(info.Msg, "区域") || strings.Contains(info.Msg, "copyright"):
			return nil, fmt.Errorf("%w: %s", ErrUnsupported, info.Msg)
		default:
			return nil, fmt.Errorf("%w: %s（code %s）", ErrNotFound, info.Msg, info.Code)
		}
	}
	if len(info.VL.VI) == 0 {
		return nil, fmt.Errorf("%w: 响应无视频条目", ErrUpstream)
	}
	vi := info.VL.VI[0]

	// 媒体直链：优先 HLS（ui.url + hls.pt），mp4 兜底（ui.url + fn?vkey=fvkey）。
	media := ""
	for _, ui := range vi.UL.UI {
		if ui.HLS.PT != "" && ui.URL != "" {
			media = ui.URL + ui.HLS.PT
			break
		}
	}
	if media == "" {
		for _, ui := range vi.UL.UI {
			if ui.URL != "" && vi.FN != "" && vi.FVKey != "" {
				media = ui.URL + vi.FN + "?vkey=" + vi.FVKey
				break
			}
		}
	}
	if media == "" {
		return nil, fmt.Errorf("%w: 响应无可下载流", ErrUpstream)
	}

	// 免费档位：剔除带 drm 的档（不谎报可下），显示名取 cname 里的 "xxxP"。
	var qualities []string
	for _, f := range info.FL.FI {
		if f.DRM != 0 {
			continue
		}
		qualities = append(qualities, qqQualityLabel(f.Name, f.CName))
	}

	return &Resolution{
		Platform:  "tencent",
		VideoID:   vid,
		Title:     vi.TI,
		Duration:  int64(float64(vi.TD)),
		MediaURL:  media,
		Qualities: qualities,
	}, nil
}

// qqQualityLabel 从 cname（"准高清;(720P)"）提取分辨率标签，取不到用 name。
func qqQualityLabel(name, cname string) string {
	for _, part := range strings.Split(cname, ";") {
		part = strings.TrimSpace(part)
		if strings.HasSuffix(part, "P)") && strings.Contains(part, "(") {
			return strings.Trim(part, "() ")
		}
	}
	return name
}
