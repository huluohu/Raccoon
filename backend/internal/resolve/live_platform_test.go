package resolve

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fixture 形态来自 2026-12-31 线上真实响应（斗鱼 9999 / 虎牙 11342412）。

func TestParseDouyuRoom(t *testing.T) {
	live, err := parseDouyuRoom([]byte(`{"error":0,"data":{"room_id":"9999","room_name":"陪伴每一天！","room_status":"1","owner_name":"yyfyyf"}}`), "9999")
	if err != nil || !live.Live || live.Uploader != "yyfyyf" {
		t.Fatalf("开播解析不对：%+v err=%v", live, err)
	}
	off, err := parseDouyuRoom([]byte(`{"error":0,"data":{"room_id":"9999","room_status":"2"}}`), "9999")
	if err != nil || off.Live {
		t.Fatalf("未开播应 Live=false：%+v err=%v", off, err)
	}
	if _, err := parseDouyuRoom([]byte(`{"error":1,"data":{}}`), "x"); err == nil {
		t.Fatal("error!=0 应报错")
	}
}

func TestDouyuAuth(t *testing.T) {
	a := douyuAuth("9999", 1798711320, "key123", "randabc", 1, 0)
	if a != douyuAuth("9999", 1798711320, "key123", "randabc", 1, 0) || len(a) != 32 {
		t.Fatal("签名应确定且为 md5 hex")
	}
	if douyuAuth("9999", 1798711320, "key123", "randabc", 1, 1) == a {
		t.Fatal("is_special 应改变签名")
	}
}

func TestPickDouyuRate(t *testing.T) {
	d := &douyuPlayRespData{}
	d.Multirates = []struct {
		Name string `json:"name"`
		Rate int    `json:"rate"`
		Bit  int    `json:"bit"`
	}{{"原画2K60", 0, 20169}, {"蓝光8M", 8, 8000}, {"蓝光4M", 4, 4000}, {"超清", 3, 2000}, {"高清", 2, 900}}
	if rate, bit := pickDouyuRate(d, 4000); rate != 4 || bit != 4000 {
		t.Fatalf("1080p 上限应选蓝光4M，得到 %d/%d", rate, bit)
	}
	if rate, _ := pickDouyuRate(d, 0); rate != 0 {
		t.Fatalf("无上限应原画，得到 %d", rate)
	}
	if rate, bit := pickDouyuRate(d, 500); rate != 2 || bit != 900 {
		t.Fatalf("全超限应最低档，得到 %d/%d", rate, bit)
	}
}

const huyaFixture = `{"status":200,"message":"","data":{"liveStatus":"ON","profileInfo":{"nick":"周星星","profileRoom":11342412},"liveData":{"roomName":"星爷经典不间断","screenshot":"https://example.com/a.jpg","bitRateInfo":"[{\"sDisplayName\":\"蓝光6M\",\"iBitRate\":0},{\"sDisplayName\":\"蓝光4M\",\"iBitRate\":4000},{\"sDisplayName\":\"超清\",\"iBitRate\":2000},{\"sDisplayName\":\"流畅\",\"iBitRate\":500}]"},"stream":{"baseSteamInfoList":[{"sCdnType":"AL","lPresenterUid":1394575534,"sStreamName":"1394575534-1394575534-5989656310331736064-2789274524-10057-A-0-1","sFlvUrl":"http://al.flv.huya.com/src","sFlvUrlSuffix":"flv","sFlvAntiCode":"wsSecret=53a37521ae2be25f40651ad9adad02e1&wsTime=6b37797b&fm=RFdxOEJjSjNoNkRKdDZUWV8kMF8kMV8kMl8kMw%3D%3D&ctype=tars_mp&fs=bgct&t=102"}]}}}`

type rewriteTransport struct{ target string }

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base, _ := http.NewRequest(http.MethodGet, rt.target, nil)
	u := *req.URL
	u.Scheme, u.Host = base.URL.Scheme, base.URL.Host
	req2 := req.Clone(req.Context())
	req2.URL = &u
	return http.DefaultTransport.RoundTrip(req2)
}

func huyaClient(t *testing.T, body string) *http.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return &http.Client{Transport: rewriteTransport{target: srv.URL}}
}

func TestProbeHuya(t *testing.T) {
	room, err := ProbeHuya(context.Background(), "11342412", huyaClient(t, huyaFixture))
	if err != nil || !room.Live || room.Uploader != "周星星" {
		t.Fatalf("开播探测不对：%+v err=%v", room, err)
	}
	off := strings.Replace(huyaFixture, `"liveStatus":"ON"`, `"liveStatus":"OFF"`, 1)
	room, err = ProbeHuya(context.Background(), "11342412", huyaClient(t, off))
	if err != nil || room.Live {
		t.Fatalf("未开播应 Live=false：%+v err=%v", room, err)
	}
	// 未开播真实形态：profileRoom 是字符串且无 stream 字段（虎牙 520520 实测），
	// 不能整包解析失败误报上游异常。
	offReal := `{"status":200,"message":"","data":{"liveStatus":"OFF","profileInfo":{"nick":"骚男","profileRoom":"520520"},"liveData":{"roomName":"","introduction":"骚男直播间"}}}`
	room, err = ProbeHuya(context.Background(), "520520", huyaClient(t, offReal))
	if err != nil || room.Live || room.Uploader != "骚男" {
		t.Fatalf("未开播真实形态解析不对：%+v err=%v", room, err)
	}
}

func TestResolveHuyaStream(t *testing.T) {
	room, err := ResolveHuyaStream(context.Background(), "11342412", 4000, huyaClient(t, huyaFixture))
	if err != nil {
		t.Fatal(err)
	}
	if room.BitrateKbps != 4000 {
		t.Fatalf("应选 4000k，得到 %d", room.BitrateKbps)
	}
	for _, want := range []string{"al.flv.huya.com", "ratio=4000", "wsSecret=", "seqid=", "uuid="} {
		if !strings.Contains(room.StreamURL, want) {
			t.Fatalf("流地址缺 %s：%s", want, room.StreamURL)
		}
	}
	if strings.Contains(room.StreamURL, "53a37521ae2be25f40651ad9adad02e1") {
		t.Fatal("wsSecret 必须重算，直用 CDN 403")
	}
}

func TestIsLivePlatformURL(t *testing.T) {
	cases := []struct {
		url, platform, room string
		ok                  bool
	}{
		{"https://www.douyu.com/9999", "douyu", "9999", true},
		{"https://www.douyu.com/topic/9999?rid=1", "douyu", "9999", true},
		{"https://www.huya.com/lpl", "huya", "lpl", true},
		{"https://www.huya.com/333003", "huya", "333003", true},
		{"https://www.huya.com/video/play/123.html", "", "", false},
		{"https://live.bilibili.com/23058", "", "", false},
	}
	for _, c := range cases {
		p, r, ok := IsLivePlatformURL(c.url)
		if p != c.platform || r != c.room || ok != c.ok {
			t.Errorf("%s = %s/%s/%v want %s/%s/%v", c.url, p, r, ok, c.platform, c.room, c.ok)
		}
	}
}

func TestQualityBitrateCap(t *testing.T) {
	for q, want := range map[string]int{"": 0, "best": 0, "1080p": 4000, "720p": 2000, "480p": 900, "2160p": 8000} {
		if got := QualityBitrateCap(q); got != want {
			t.Errorf("QualityBitrateCap(%q)=%d want %d", q, got, want)
		}
	}
}
