package resolve

// douyin.go：抖音解析（分享页 _ROUTER_DATA 路线）。
//
// 链路（2026-12-23 线上实测）：v.douyin.com/{code} 302 到
// www.iesdouyin.com/share/video/{aweme_id}/，分享页 HTML 内嵌
// window._ROUTER_DATA——无签名、无 Cookie，移动 UA 即可拿到
// 标题/作者/封面/时长/发布时间与 play_addr；url_list[0] 是 /playwm/
// 带水印链，换成 /play/ 即无水印（实测 302 到 douyinvod.com mp4）。
// 不走 www.douyin.com/aweme/v1/web/aweme/detail/：该接口需要新鲜 Cookie
// 与签名（yt-dlp 也在此折头）。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// 线上基址，测试可注入替换（httptest 替身站）。
var (
	douyinShareBase = "https://www.iesdouyin.com"
	douyinShortBase = "https://v.douyin.com"
)

const douyinMobileUA = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"

var douyinIDRe = regexp.MustCompile(`/share/video/(\d+)/?|/video/(\d+)`)

// IsDouyinURL 判断是否**本层支持**的抖音页面入口。
// 刻意收窄：只收「短链」与「视频页」两种确定能解析的形态；
// 用户页/直播页/合集页等不收（回退 yt-dlp 走旧兜底，不劫持）。
// CDN 域名（douyinvod.com 等）天然不在此列——那是解析产物，不是任务 URL。
func IsDouyinURL(rawURL string) bool {
	host := strings.ToLower(hostOfURL(rawURL))
	switch {
	case host == "v.douyin.com":
		return true // 任意 code，302 后见分晓
	case host == "douyin.com" || strings.HasSuffix(host, ".douyin.com"),
		host == "iesdouyin.com" || strings.HasSuffix(host, ".iesdouyin.com"):
		// 域内只认带数字 ID 的视频路径（/video/{id}、/share/video/{id}/），
		// 其余形态（用户页/直播页/发现页）不劫持，回退 yt-dlp。
		return douyinIDRe.MatchString(strings.ToLower(rawURL))
	}
	return false
}

// ResolveDouyin 解析抖音视频，返回无水印直链与元数据。
// hc 传 nil 用默认客户端；短链会先跟随 302 取得 aweme_id。
func ResolveDouyin(ctx context.Context, rawURL string, hc *http.Client) (*Resolution, error) {
	if !IsDouyinURL(rawURL) {
		return nil, ErrNotDouyin
	}
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}

	id, err := douyinAwemeID(ctx, hc, rawURL)
	if err != nil {
		return nil, err
	}

	html, err := douyinFetch(ctx, hc, douyinShareBase+"/share/video/"+id+"/")
	if err != nil {
		return nil, err
	}
	items, err := douyinParseRouterData(html)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("%w：分享页未返回视频数据（链接可能已失效）", ErrNotFound)
	}
	it := items[0]
	if len(it.Images) > 0 {
		return nil, fmt.Errorf("%w：抖音图集暂不支持，当前仅支持视频", ErrUnsupported)
	}

	res := &Resolution{
		Platform:   "douyin",
		VideoID:    it.AwemeID,
		Title:      it.Desc,
		Uploader:   it.Author.Nickname,
		Duration:   it.Video.Duration / 1000, // 分享页给毫秒
		AiredAt:    it.CreateTime,
		IsImageSet: false,
	}
	if len(it.Video.Cover.URLList) > 0 {
		res.Thumbnail = it.Video.Cover.URLList[0]
	}
	// 无水印：url_list[0] 是 /playwm/，换 /play/；拿不到 url_list 就用 uri 现拼
	// （实测默认参数 ratio=720p&line=0 可用，302 到 douyinvod CDN）。
	switch {
	case len(it.Video.PlayAddr.URLList) > 0:
		res.MediaURL = strings.Replace(it.Video.PlayAddr.URLList[0], "/playwm/", "/play/", 1)
	case it.Video.PlayAddr.URI != "":
		res.MediaURL = "https://aweme.snssdk.com/aweme/v1/play/?video_id=" +
			url.QueryEscape(it.Video.PlayAddr.URI) + "&ratio=720p&line=0"
	default:
		return nil, fmt.Errorf("%w：分享页未给出可用的播放地址", ErrUpstream)
	}
	return res, nil
}

// douyinAwemeID 从三种入口形态提取 aweme_id；短链先跟随 302。
func douyinAwemeID(ctx context.Context, hc *http.Client, rawURL string) (string, error) { //nolint:revive
	u := strings.TrimSpace(rawURL)
	host := strings.ToLower(hostOfURL(u))
	if host == "v.douyin.com" {
		// 短链：按基址重组后跟随 302（基址可注入，测试用替身站），
		// 从最终 URL 提取 aweme_id。
		pu, err := url.Parse(u)
		if err != nil {
			return "", fmt.Errorf("%w：%v", ErrUpstream, err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, douyinShortBase+pu.Path, nil)
		if err != nil {
			return "", fmt.Errorf("%w：%v", ErrUpstream, err)
		}
		req.Header.Set("User-Agent", douyinMobileUA)
		resp, err := hc.Do(req)
		if err != nil {
			return "", fmt.Errorf("%w：短链展开失败 %v", ErrUpstream, err)
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<10))
		u = resp.Request.URL.String()
	}
	m := douyinIDRe.FindStringSubmatch(u)
	if m == nil {
		return "", fmt.Errorf("%w：未能从链接中提取视频 ID（%s）", ErrUnsupported, u)
	}
	if m[1] != "" {
		return m[1], nil
	}
	return m[2], nil
}

// douyinFetch GET 分享页 HTML（移动 UA；桌面 UA 会拿到渲染壳）。
func douyinFetch(ctx context.Context, hc *http.Client, pageURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	req.Header.Set("User-Agent", douyinMobileUA)
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", fmt.Errorf("%w：分享页 404", ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w：分享页 HTTP %d", ErrUpstream, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return "", fmt.Errorf("%w：%v", ErrUpstream, err)
	}
	return string(body), nil
}

// douyinParseRouterData 从分享页 HTML 提取 item_list。
// loaderData 的键名形如 "video_(id)/page"（含动态段），按值反查。
func douyinParseRouterData(html string) ([]douyinItem, error) {
	m := routerDataRe.FindStringSubmatch(html)
	if m == nil {
		return nil, fmt.Errorf("%w：页面无 _ROUTER_DATA（风控或改版）", ErrRiskControl)
	}
	var router struct {
		LoaderData map[string]json.RawMessage `json:"loaderData"`
	}
	if err := json.Unmarshal([]byte(m[1]), &router); err != nil {
		return nil, fmt.Errorf("%w：_ROUTER_DATA 解析失败 %v", ErrUpstream, err)
	}
	for _, raw := range router.LoaderData {
		var page struct {
			VideoInfoRes struct {
				ItemList []douyinItem `json:"item_list"`
			} `json:"videoInfoRes"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			continue // 不是视频页的 loaderData 键（ua/abParams 等），跳过
		}
		if page.VideoInfoRes.ItemList != nil {
			return page.VideoInfoRes.ItemList, nil
		}
	}
	return nil, nil
}

var routerDataRe = regexp.MustCompile(`window\._ROUTER_DATA\s*=\s*(\{.*?\})\s*</script>`)

// douyinItem 分享页 item_list[0] 中解析所需字段（其余忽略）。
type douyinItem struct {
	AwemeID    string `json:"aweme_id"`
	Desc       string `json:"desc"`
	CreateTime int64  `json:"create_time"` // unix 秒
	Author     struct {
		Nickname string `json:"nickname"`
		UniqueID string `json:"unique_id"`
	} `json:"author"`
	Video struct {
		Duration int64 `json:"duration"` // 毫秒
		PlayAddr struct {
			URI     string   `json:"uri"`
			URLList []string `json:"url_list"`
		} `json:"play_addr"`
		Cover struct {
			URLList []string `json:"url_list"`
		} `json:"cover"`
	} `json:"video"`
	Images []json.RawMessage `json:"images"` // 非空 = 图集
}
