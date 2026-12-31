package resolve

// live.go：斗鱼 / 虎牙直播开播探测与取流（2026-12-31 线上实测）。
//
// 为什么自研：yt-dlp 斗鱼提取器已失效（页面改版，Unable to extract room id），
// 虎牙提取器能列格式但真实直播间下载 403（防盗链参数算法过期）。
// 两平台公开接口仍可用：
//   - 斗鱼：open.douyucdn.cn RoomApi 查 room_status；
//     getEncryption + getH5PlayV1 签名取 FLV 直链（multirates 给档位码率）。
//   - 虎牙：mp.huya.com profileRoom 查 liveStatus；
//     防盗链参数需按页面 stream 数据重算（见 huyaAntiCode）。
//
// 铁律同包内其他解析器：fixture 来自线上真实响应，失败如实分类。

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const liveUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

// LiveRoom 直播间探测/取流结果。
type LiveRoom struct {
	Platform  string
	RoomID    string
	Title     string
	Uploader  string
	Thumbnail string
	Live      bool
	// StreamURL FLV 直链（仅 ResolveLiveStream 填充，带防盗链时效）。
	StreamURL string
	// StreamURLs 全部 CDN 直链（虎牙多节点，防盗链各算各的；首个同 StreamURL）。
	// 录制断流时轮换节点续拉，单节点死了不整段失败。
	StreamURLs []string
	// BitrateKbps 选中档位码率（kbps，0=未知/原画）。
	BitrateKbps int
	// Qualities 可用档位名（展示用）。
	Qualities []string
	Referer   string
}

func liveClient(hc *http.Client) *http.Client {
	if hc == nil {
		hc = &http.Client{Timeout: RequestTimeout}
	}
	return hc
}

func liveGet(ctx context.Context, hc *http.Client, target string) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", liveUA)
	resp, err := liveClient(hc).Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%w：请求失败 %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, nil, fmt.Errorf("%w：读取响应失败 %v", ErrUpstream, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, fmt.Errorf("%w：接口返回 %d", ErrUpstream, resp.StatusCode)
	}
	return body, resp.Header, nil
}

// ---- 斗鱼 ----

type douyuRoomResp struct {
	Error int `json:"error"`
	Data  struct {
		RoomID     string `json:"room_id"`
		RoomName   string `json:"room_name"`
		RoomStatus string `json:"room_status"` // "1" 开播 "2" 未开播
		OwnerName  string `json:"owner_name"`
		RoomThumb  string `json:"room_thumb"`
	} `json:"data"`
}

// ProbeDouyu 斗鱼开播探测（RoomApi 公开接口）。
func ProbeDouyu(ctx context.Context, roomID string, hc *http.Client) (*LiveRoom, error) {
	room := strings.TrimSpace(roomID)
	if room == "" {
		return nil, fmt.Errorf("%w：房间号缺失", ErrUnsupported)
	}
	body, _, err := liveGet(ctx, hc, "https://open.douyucdn.cn/api/RoomApi/room/"+url.PathEscape(room))
	if err != nil {
		return nil, err
	}
	return parseDouyuRoom(body, room)
}

func parseDouyuRoom(body []byte, room string) (*LiveRoom, error) {
	var r douyuRoomResp
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("%w：斗鱼房间接口响应不可解析", ErrUpstream)
	}
	if r.Error != 0 {
		return nil, fmt.Errorf("%w：斗鱼房间 %s 不存在或接口错误 error=%d", ErrNotFound, room, r.Error)
	}
	return &LiveRoom{
		Platform: "douyu", RoomID: room, Title: r.Data.RoomName,
		Uploader: r.Data.OwnerName, Thumbnail: r.Data.RoomThumb,
		Live: r.Data.RoomStatus == "1", Referer: "https://www.douyu.com/",
	}, nil
}

const douyuDID = "10000000000000000000000000001501"

type douyuEncResp struct {
	Error int `json:"error"`
	Data  *struct {
		Key       string `json:"key"`
		RandStr   string `json:"rand_str"`
		EncTime   int    `json:"enc_time"`
		EncData   string `json:"enc_data"`
		IsSpecial int    `json:"is_special"`
	} `json:"data"`
}

type douyuPlayResp struct {
	Error int    `json:"error"`
	Msg   string `json:"msg"`
	Data  *struct {
		RtmpURL    string `json:"rtmp_url"`
		RtmpLive   string `json:"rtmp_live"`
		Multirates []struct {
			Name string `json:"name"`
			Rate int    `json:"rate"`
			Bit  int    `json:"bit"`
		} `json:"multirates"`
	} `json:"data"`
}

// douyuAuth getH5PlayV1 签名：rand_str 经 enc_time 轮 md5(+key)，
// 再 md5(f+key+rid+ts)（is_special 时不带 rid+ts 后缀）。
func douyuAuth(rid string, ts int64, key, randStr string, encTime, isSpecial int) string {
	f := randStr
	for i := 0; i < encTime; i++ {
		sum := md5.Sum([]byte(f + key))
		f = hex.EncodeToString(sum[:])
	}
	suffix := ""
	if isSpecial != 1 {
		suffix = rid + strconv.FormatInt(ts, 10)
	}
	sum := md5.Sum([]byte(f + key + suffix))
	return hex.EncodeToString(sum[:])
}

// ResolveDouyuStream 取斗鱼 FLV 直链。maxBitrateKbps<=0 取原画；
// 否则在 multirates 里选码率不超过上限的最高档（全超限取最低档）。
func ResolveDouyuStream(ctx context.Context, roomID string, maxBitrateKbps int, hc *http.Client) (*LiveRoom, error) {
	room, err := ProbeDouyu(ctx, roomID, hc)
	if err != nil {
		return nil, err
	}
	if !room.Live {
		return room, nil
	}
	// 先以 rate=0 取档位表，再按上限选档（选中的非 0 档需重新签名取链）。
	first, err := douyuPlay(ctx, roomID, 0, hc)
	if err != nil {
		return nil, err
	}
	rate, bit := pickDouyuRate(first, maxBitrateKbps)
	data := first
	if rate != 0 {
		data, err = douyuPlay(ctx, roomID, rate, hc)
		if err != nil {
			return nil, err
		}
	}
	room.StreamURL = data.RtmpURL + "/" + data.RtmpLive
	room.StreamURLs = []string{room.StreamURL}
	room.BitrateKbps = bit
	for _, m := range first.Multirates {
		room.Qualities = append(room.Qualities, m.Name)
	}
	return room, nil
}

func pickDouyuRate(d *douyuPlayRespData, maxBitrateKbps int) (rate, bit int) {
	if maxBitrateKbps <= 0 || len(d.Multirates) == 0 {
		return 0, 0
	}
	bestRate, bestBit := -1, 0
	lowRate, lowBit := 0, 0
	for _, m := range d.Multirates {
		if m.Bit <= 0 {
			continue
		}
		if lowBit == 0 || m.Bit < lowBit {
			lowRate, lowBit = m.Rate, m.Bit
		}
		if m.Bit <= maxBitrateKbps && m.Bit > bestBit {
			bestRate, bestBit = m.Rate, m.Bit
		}
	}
	if bestRate >= 0 {
		return bestRate, bestBit
	}
	return lowRate, lowBit
}

type douyuPlayRespData = struct {
	RtmpURL    string `json:"rtmp_url"`
	RtmpLive   string `json:"rtmp_live"`
	Multirates []struct {
		Name string `json:"name"`
		Rate int    `json:"rate"`
		Bit  int    `json:"bit"`
	} `json:"multirates"`
}

func douyuPlay(ctx context.Context, rid string, rate int, hc *http.Client) (*douyuPlayRespData, error) {
	body, header, err := liveGet(ctx, hc,
		"https://www.douyu.com/wgapi/livenc/liveweb/websec/getEncryption?did="+douyuDID)
	if err != nil {
		return nil, err
	}
	var enc douyuEncResp
	if err := json.Unmarshal(body, &enc); err != nil || enc.Error != 0 || enc.Data == nil {
		return nil, fmt.Errorf("%w：斗鱼取流加密参数获取失败", ErrUpstream)
	}
	ts := time.Now().Unix()
	if d := header.Get("Date"); d != "" {
		if t, perr := http.ParseTime(d); perr == nil {
			ts = t.Unix()
		}
	}
	auth := douyuAuth(rid, ts, enc.Data.Key, enc.Data.RandStr, enc.Data.EncTime, enc.Data.IsSpecial)
	form := url.Values{
		"enc_data": {enc.Data.EncData},
		"tt":       {strconv.FormatInt(ts, 10)},
		"did":      {douyuDID},
		"auth":     {auth},
		"cdn":      {""},
		"rate":     {strconv.Itoa(rate)},
		"hevc":     {"0"},
		"fa":       {"0"},
		"ive":      {"0"},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://www.douyu.com/lapi/live/getH5PlayV1/"+url.PathEscape(rid),
		strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", liveUA)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", "https://www.douyu.com/"+rid)
	resp, err := liveClient(hc).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w：斗鱼取流请求失败 %v", ErrUpstream, err)
	}
	defer resp.Body.Close()
	pbody, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var play douyuPlayResp
	if err := json.Unmarshal(pbody, &play); err != nil {
		return nil, fmt.Errorf("%w：斗鱼取流响应不可解析", ErrUpstream)
	}
	if play.Error != 0 || play.Data == nil || play.Data.RtmpURL == "" {
		return nil, fmt.Errorf("%w：斗鱼取流失败 error=%d %s", ErrUpstream, play.Error, play.Msg)
	}
	return play.Data, nil
}

// ---- 虎牙 ----

type huyaProfileResp struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	Data    *struct {
		LiveStatus string `json:"liveStatus"` // ON / OFF
		Profile    struct {
			Nick string `json:"nick"`
			// profileRoom 开播时是数字、未开播时是字符串（2026-12-31 实测），
			// 用 json.RawMessage 兼容，否则未开播整包解析失败误报上游异常。
			ProfileRoom json.RawMessage `json:"profileRoom"`
		} `json:"profileInfo"`
		LiveData struct {
			RoomName     string `json:"roomName"`
			Introduction string `json:"introduction"`
			Screenshot   string `json:"screenshot"`
			BitRateInfo  string `json:"bitRateInfo"`
		} `json:"liveData"`
		Stream struct {
			BaseSteamInfoList []huyaStreamInfo `json:"baseSteamInfoList"`
		} `json:"stream"`
	} `json:"data"`
}

type huyaStreamInfo struct {
	SCdnType      string `json:"sCdnType"`
	LPresenterUID int64  `json:"lPresenterUid"`
	SStreamName   string `json:"sStreamName"`
	SFlvURL       string `json:"sFlvUrl"`
	SFlvURLSuffix string `json:"sFlvUrlSuffix"`
	SFlvAntiCode  string `json:"sFlvAntiCode"`
}

var huyaRoomDataRe = regexp.MustCompile(`TT_ROOM_DATA\s*=\s*(\{.*?\});`)

// huyaProfileRoomID 房间标识 → profileRoom 数字 ID。
// 纯数字直接用；个性域名（lpl 等）抓房间页 TT_ROOM_DATA 里的 profileRoom。
func huyaProfileRoomID(ctx context.Context, roomID string, hc *http.Client) (string, error) {
	room := strings.TrimSpace(roomID)
	if room == "" {
		return "", fmt.Errorf("%w：房间号缺失", ErrUnsupported)
	}
	if _, err := strconv.ParseInt(room, 10, 64); err == nil {
		return room, nil
	}
	body, _, err := liveGet(ctx, hc, "https://www.huya.com/"+url.PathEscape(room))
	if err != nil {
		return "", err
	}
	m := huyaRoomDataRe.FindSubmatch(body)
	if m == nil {
		return "", fmt.Errorf("%w：虎牙房间 %s 页面无房间数据", ErrNotFound, room)
	}
	var data struct {
		ProfileRoom json.RawMessage `json:"profileRoom"`
	}
	if err := json.Unmarshal(m[1], &data); err != nil {
		return "", fmt.Errorf("%w：虎牙房间 %s 无法解析 profileRoom", ErrUpstream, room)
	}
	id := strings.Trim(string(data.ProfileRoom), `"`)
	if id == "" || id == "0" || id == "null" {
		return "", fmt.Errorf("%w：虎牙房间 %s 无法解析 profileRoom", ErrUpstream, room)
	}
	return id, nil
}

func huyaProfile(ctx context.Context, roomID string, hc *http.Client) (*huyaProfileResp, string, error) {
	profileID, err := huyaProfileRoomID(ctx, roomID, hc)
	if err != nil {
		return nil, "", err
	}
	body, _, err := liveGet(ctx, hc,
		"https://mp.huya.com/cache.php?m=Live&do=profileRoom&roomid="+url.QueryEscape(profileID))
	if err != nil {
		return nil, profileID, err
	}
	var r huyaProfileResp
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, profileID, fmt.Errorf("%w：虎牙房间接口响应不可解析", ErrUpstream)
	}
	if r.Status != 200 || r.Data == nil {
		return nil, profileID, fmt.Errorf("%w：虎牙房间 %s 不存在或接口错误 status=%d", ErrNotFound, roomID, r.Status)
	}
	return &r, profileID, nil
}

// ProbeHuya 虎牙开播探测（profileRoom 接口 liveStatus==ON）。
func ProbeHuya(ctx context.Context, roomID string, hc *http.Client) (*LiveRoom, error) {
	r, profileID, err := huyaProfile(ctx, roomID, hc)
	if err != nil {
		return nil, err
	}
	return &LiveRoom{
		Platform: "huya", RoomID: profileID, Title: firstNonEmptyStr(r.Data.LiveData.RoomName, r.Data.LiveData.Introduction),
		Uploader: r.Data.Profile.Nick, Thumbnail: r.Data.LiveData.Screenshot,
		Live: r.Data.LiveStatus == "ON", Referer: "https://www.huya.com/",
	}, nil
}

// huyaAntiCode 重算虎牙 FLV 防盗链参数。
// 接口给的 sFlvAntiCode 不能直用（CDN 403）；须按播放器算法生成
// u/seqid/uuid 并重算 wsSecret（2026-12-31 实测直用 403、重算后可拉流）。
func huyaAntiCode(antiCode string, presenterUID int64, streamName string, ratioKbps int) (string, error) {
	params, err := url.ParseQuery(strings.ReplaceAll(antiCode, "&amp;", "&"))
	if err != nil {
		return "", err
	}
	wsTimeHex := params.Get("wsTime")
	wsTime, err := strconv.ParseInt(wsTimeHex, 16, 64)
	if err != nil {
		return "", fmt.Errorf("wsTime 不可解析")
	}
	ct := float64(wsTime) + rand.Float64()
	var uid int64
	if !strings.HasPrefix(streamName, strconv.FormatInt(presenterUID, 10)) {
		uid = presenterUID
	} else {
		uid = int64(ct/1e7*1e6) % 0xffffffff
	}
	u := (uid &^ 0xffffffff) | ((uid & 0xffffffff) >> 24) | ((uid & 0xffffff) << 8)
	seqID := int64(ct*1000) + uid
	params.Set("u", strconv.FormatInt(u, 10))
	params.Set("seqid", strconv.FormatInt(seqID, 10))
	params.Set("ver", "1")
	params.Set("uuid", strconv.FormatInt(int64(ct/1e7*1e6)%0xffffffff, 10))
	params.Set("t", "100")
	if ratioKbps > 0 {
		params.Set("ratio", strconv.Itoa(ratioKbps))
	} else {
		params.Del("ratio")
	}
	fmRaw, err := base64.StdEncoding.DecodeString(params.Get("fm"))
	if err != nil {
		return "", fmt.Errorf("fm 不可解析")
	}
	fm := strings.SplitN(string(fmRaw), "_", 2)[0]
	ssSum := md5.Sum([]byte(strings.Join([]string{
		params.Get("seqid"), params.Get("ctype"), params.Get("t"),
	}, "|")))
	ss := hex.EncodeToString(ssSum[:])
	secretSum := md5.Sum([]byte(strings.Join([]string{
		fm, params.Get("u"), streamName, ss, wsTimeHex,
	}, "_")))
	params.Set("wsSecret", hex.EncodeToString(secretSum[:]))
	return params.Encode(), nil
}

// ResolveHuyaStream 取虎牙 FLV 直链。maxBitrateKbps<=0 取原画；
// 否则按 bitRateInfo 选不超过上限的最高档（ratio 参数切档）。
func ResolveHuyaStream(ctx context.Context, roomID string, maxBitrateKbps int, hc *http.Client) (*LiveRoom, error) {
	r, profileID, err := huyaProfile(ctx, roomID, hc)
	if err != nil {
		return nil, err
	}
	room := &LiveRoom{
		Platform: "huya", RoomID: profileID, Title: firstNonEmptyStr(r.Data.LiveData.RoomName, r.Data.LiveData.Introduction),
		Uploader: r.Data.Profile.Nick, Thumbnail: r.Data.LiveData.Screenshot,
		Live: r.Data.LiveStatus == "ON", Referer: "https://www.huya.com/",
	}
	if !room.Live {
		return room, nil
	}
	if len(r.Data.Stream.BaseSteamInfoList) == 0 {
		return nil, fmt.Errorf("%w：虎牙房间已开播但接口未给流地址", ErrUpstream)
	}
	// 档位表：bitRateInfo 是 JSON 字符串，iBitRate=0 为原画。
	var rates []struct {
		Name string `json:"sDisplayName"`
		Bit  int    `json:"iBitRate"`
	}
	_ = json.Unmarshal([]byte(r.Data.LiveData.BitRateInfo), &rates)
	ratio := 0
	if maxBitrateKbps > 0 {
		best, low := -1, 0
		for _, q := range rates {
			room.Qualities = append(room.Qualities, q.Name)
			if q.Bit <= 0 {
				continue
			}
			if low == 0 || q.Bit < low {
				low = q.Bit
			}
			if q.Bit <= maxBitrateKbps && q.Bit > best {
				best = q.Bit
			}
		}
		if best > 0 {
			ratio = best
		} else {
			ratio = low
		}
	} else {
		for _, q := range rates {
			room.Qualities = append(room.Qualities, q.Name)
		}
	}
	// 全部 CDN 节点各算防盗链（参数与节点绑定，换 host 直用会 403 实测）。
	for _, st := range r.Data.Stream.BaseSteamInfoList {
		anti, err := huyaAntiCode(st.SFlvAntiCode, st.LPresenterUID, st.SStreamName, ratio)
		if err != nil {
			continue
		}
		room.StreamURLs = append(room.StreamURLs,
			st.SFlvURL+"/"+st.SStreamName+"."+st.SFlvURLSuffix+"?"+anti)
	}
	if len(room.StreamURLs) == 0 {
		return nil, fmt.Errorf("%w：虎牙防盗链参数重算失败", ErrUpstream)
	}
	room.StreamURL = room.StreamURLs[0]
	room.BitrateKbps = ratio
	return room, nil
}

// IsLivePlatformURL 判断 URL 是否斗鱼/虎牙直播间（引擎路由用）。
func IsLivePlatformURL(rawURL string) (platform, roomID string, ok bool) {
	host := hostOfURL(rawURL)
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", "", false
	}
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	switch {
	case host == "douyu.com" || host == "www.douyu.com" || host == "m.douyu.com":
		// 仅 /9999 或 /topic/9999 是房间；/directory/... 等分类页不误路由。
		if len(parts) == 1 {
			if _, err := strconv.ParseInt(parts[0], 10, 64); err == nil {
				return "douyu", parts[0], true
			}
		}
		if len(parts) == 2 && parts[0] == "topic" {
			if _, err := strconv.ParseInt(parts[1], 10, 64); err == nil {
				return "douyu", parts[1], true
			}
		}
	case host == "huya.com" || host == "www.huya.com" || host == "m.huya.com":
		// /<房间号或个性域名>；分类/视频等站内路径不是房间。
		if len(parts) == 1 {
			switch parts[0] {
			case "video", "g", "subscribe", "myfollow", "rank", "search":
				return "", "", false
			}
			return "huya", parts[0], true
		}
	}
	return "", "", false
}

// QualityBitrateCap 内部质量档 → 直播码率上限（kbps）。
// 直播平台档位以码率区分（斗鱼蓝光4M/虎牙蓝光4M ≈ 1080p），
// 高度档映射：1080p→4000、720p→2000、480p→900、best/空→0（原画）。
func QualityBitrateCap(quality string) int {
	q := strings.TrimSpace(strings.ToLower(quality))
	switch q {
	case "", "best":
		return 0
	}
	if strings.HasSuffix(q, "p") {
		if h, err := strconv.Atoi(strings.TrimSuffix(q, "p")); err == nil {
			switch {
			case h >= 1440:
				return 8000
			case h >= 1080:
				return 4000
			case h >= 720:
				return 2000
			case h >= 480:
				return 900
			default:
				return 500
			}
		}
	}
	return 0
}

func firstNonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
