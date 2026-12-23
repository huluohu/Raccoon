package resolve

// mgtv.go：芒果TV 解析（player/video + getSource + atcl 三步链路）。
//
// 链路（2026-12-23 线上实测，无需登录、无 DRM 的免费内容）：
//   1. 页面 mgtv.com/b/{cid}/{vid}.html（或 w.mgtv.com / /v/…/f/{vid}.html）提取 vid；
//   2. GET {api}/player/video?tk2=&video_id=&type=pch5
//      —— tk2 自造：base64url("did={uuid}|pno=1030|ver=0.3.0301|clit={ts}") 整串反转；
//      → data.info（title/desc/duration/thumb）+ data.atc.pm2；
//   3. GET {tinker}/player/getSource?…pm2… → data.stream 清晰度档
//      （免费档带 url；1080P 是 VIP 档、url 为空——不冒充能下）+ data.stream_domain；
//   4. GET {stream_domain[0]}{stream.url} → info = m3u8 直链（HLS-TS）。
//   下载必须带 Referer: https://www.mgtv.com/（引擎适配层经 yt-dlp --referer 注入）。
// 会员/DRM 内容是红线：免费档拿不到就如实报，不碰解密。

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// flexInt 宽容整数：线上接口的数字字段常以字符串形式出现（实测 duration="4026"）。
type flexInt int64

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		n = 0 // 非数字（空串/NA）按 0 处理，不炸整个解析
	}
	*f = flexInt(n)
	return nil
}

// mgtvBases 三步 API 基址（测试注入替身站）。disp 兜底值来自实测 stream_domain。
var mgtvBases = map[string]string{
	"api":    "https://pcweb.api.mgtv.com",
	"tinker": "https://tinker.glb.mgtv.com",
	"disp":   "https://disp-glb.titan.mgtv.com",
}

// MgtvReferer 芒果媒体 CDN 校验的站内 Referer（下载请求必须携带，实测缺失会被拒）。
const MgtvReferer = "https://www.mgtv.com/"

var (
	// 单集页：/b/{cid}/{vid}.html 与 /v/{…}/f/{vid}.html（yt-dlp 同款形态）。
	mgtvEpisodeRe = regexp.MustCompile(`/b/\d+/(\d+)\.html|/v/(?:\d+/)*f/(\d+)\.html`)
	// 系列页：/s/{sid}.html——无单集 vid，本层不做（回退 yt-dlp 或用户打开单集）。
	mgtvSeriesRe = regexp.MustCompile(`/s/\d+\.html`)
)

// IsMgtvURL 判断是否芒果TV 单集页。
func IsMgtvURL(rawURL string) bool {
	host := hostOfURL(rawURL)
	if host != "mgtv.com" && !strings.HasSuffix(host, ".mgtv.com") {
		return false
	}
	return mgtvEpisodeRe.MatchString(strings.ToLower(rawURL))
}

// ResolveMgtv 解析芒果TV 单集，返回 m3u8 直链与元数据。
func ResolveMgtv(ctx context.Context, rawURL string, hc *http.Client) (*Resolution, error) {
	if mgtvSeriesRe.MatchString(strings.ToLower(rawURL)) {
		return nil, fmt.Errorf("%w：芒果TV 系列页暂不支持，请打开具体单集页面提交", ErrUnsupported)
	}
	if !IsMgtvURL(rawURL) {
		return nil, fmt.Errorf("%w：该链接不是芒果TV 单集页", ErrUnsupported)
	}
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	m := mgtvEpisodeRe.FindStringSubmatch(strings.ToLower(rawURL))
	vid := m[1]
	if vid == "" {
		vid = m[2]
	}

	tk := mgtvTk2()
	infoBody, err := mgtvGet(ctx, hc, fmt.Sprintf("%s/player/video?tk2=%s&video_id=%s&type=pch5",
		mgtvBases["api"], url.QueryEscape(tk), vid))
	if err != nil {
		return nil, err
	}
	var player struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Info struct {
				Title    string  `json:"title"`
				Desc     string  `json:"desc"`
				Duration flexInt `json:"duration"` // 实测为字符串 "4026"，宽容解析
				Thumb    string  `json:"thumb"`
			} `json:"info"`
			Atc struct {
				Pm2 string `json:"pm2"`
			} `json:"atc"`
		} `json:"data"`
	}
	if err := json.Unmarshal(infoBody, &player); err != nil {
		return nil, fmt.Errorf("%w：player/video 应答不可解析 %v", ErrUpstream, err)
	}
	if player.Data.Info.Title == "" {
		return nil, fmt.Errorf("%w：芒果TV 未返回该视频的信息（vid=%s）", ErrNotFound, vid)
	}

	// getSource：拿清晰度档与 stream_domain。1080P 是 VIP 档（url 为空），跳过不冒充。
	srcBody, err := mgtvGet(ctx, hc, mgtvBases["tinker"]+"/player/getSource?"+url.Values{
		"_support": {"10000000"}, "tk2": {tk}, "pm2": {player.Data.Atc.Pm2},
		"video_id": {vid}, "type": {"pch5"}, "auth_mode": {"1"}, "cxid": {""},
		"supportMse": {"1"}, "src": {"intelmgtv"}, "abroad": {"10"}, "allowedRC": {"1"},
	}.Encode())
	if err != nil {
		return nil, err
	}
	var source struct {
		Data struct {
			StreamDomain []string     `json:"stream_domain"`
			Stream       []mgtvStream `json:"stream"`
		} `json:"data"`
	}
	if err := json.Unmarshal(srcBody, &source); err != nil {
		return nil, fmt.Errorf("%w：getSource 应答不可解析 %v", ErrUpstream, err)
	}
	var usable []mgtvStream
	for _, s := range source.Data.Stream {
		if s.URL != "" {
			usable = append(usable, s)
		}
	}
	if len(usable) == 0 || len(source.Data.StreamDomain) == 0 {
		return nil, fmt.Errorf("%w：该视频免费档位为空（可能是会员内容）", ErrUnsupported)
	}

	// 取最高免费档：按 def（清晰度级别）降序——尽力给到最好的免费画质。
	best := usable[0]
	for _, s := range usable[1:] {
		if s.Def > best.Def {
			best = s
		}
	}
	if !strings.HasPrefix(best.URL, "http") {
		best.URL = strings.TrimSuffix(source.Data.StreamDomain[0], "/") + best.URL
	}
	atclBody, err := mgtvGet(ctx, hc, best.URL)
	if err != nil {
		return nil, err
	}
	var atcl struct {
		Info string `json:"info"`
	}
	if err := json.Unmarshal(atclBody, &atcl); err != nil || atcl.Info == "" {
		return nil, fmt.Errorf("%w：直链应答不可解析", ErrUpstream)
	}

	res := &Resolution{
		Platform:    "mgtv",
		VideoID:     vid,
		Title:       strings.TrimSpace(player.Data.Info.Title),
		Description: strings.TrimSpace(player.Data.Info.Desc),
		Thumbnail:   player.Data.Info.Thumb,
		Duration:    int64(player.Data.Info.Duration),
		MediaURL:    atcl.Info,
		Qualities:   make([]string, 0, len(usable)),
	}
	for _, s := range usable {
		res.Qualities = append(res.Qualities, s.name())
	}
	return res, nil
}

type mgtvStream struct {
	StandardName string  `json:"standardName"`
	BarName      string  `json:"barName"`
	Def          flexInt `json:"def"` // 实测为字符串 "1"
	URL          string  `json:"url"`
}

func (s mgtvStream) name() string {
	if s.StandardName != "" {
		return s.StandardName
	}
	return s.BarName
}

// mgtvTk2 复刻线上 token：base64url(payload) 后整串反转（实测服务端接受）。
func mgtvTk2() string {
	payload := fmt.Sprintf("did=%s|pno=1030|ver=0.3.0301|clit=%d",
		uuid4(), time.Now().Unix())
	return reverseString(base64.URLEncoding.EncodeToString([]byte(payload)))
}

func reverseString(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

// uuid4 RFC4122 v4 随机串（tk2 的 did 段，服务端不校验真实性但要求非空）。
func uuid4() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("raccoon%012x", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10
	buf := make([]byte, 0, 36)
	const hexDigits = "0123456789abcdef"
	for i, v := range b {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			buf = append(buf, '-')
		}
		buf = append(buf, hexDigits[v>>4], hexDigits[v&0x0f])
	}
	return string(buf)
}

// mgtvGet GET JSON 应答（带 UA 与站内 Referer——芒果接口都校验 Referer）。
func mgtvGet(ctx context.Context, hc *http.Client, pageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36")
	req.Header.Set("Referer", MgtvReferer)
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w：HTTP %d", ErrUpstream, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	return body, nil
}
