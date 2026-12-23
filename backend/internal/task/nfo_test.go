package task

// nfo_test.go：下载落盘 NFO 伴随文件的生成规则。
//
// NFO 是 Kodi/Jellyfin/Emby/Plex 四家媒体库通用的伴生元数据格式：
// 与视频同名的 .nfo（根节点 <episodedetails>），媒体库扫描时优先用它，
// 不再联网刮削。元数据底档来自 yt-dlp --write-info-json 的逐条目产物，
// 缺失字段时回退到任务/解析结果（NFOFallback）。

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/huluohu/raccoon/internal/engine"
)

// nfoDoc 解析 XML 供字段级断言（绕开字符串匹配对空白/顺序的依赖）。
type nfoDoc struct {
	XMLName  xml.Name `xml:"episodedetails"`
	Title    string   `xml:"title"`
	Show     string   `xml:"showtitle"`
	Plot     string   `xml:"plot"`
	Studio   string   `xml:"studio"`
	Aired    string   `xml:"aired"`
	Season   int      `xml:"season"`
	Episode  int      `xml:"episode"`
	Runtime  int      `xml:"runtime"`
	Thumb    string   `xml:"thumb"`
	UniqueID struct {
		Type    string `xml:"type,attr"`
		Default string `xml:"default,attr"`
		Value   string `xml:",chardata"`
	} `xml:"uniqueid"`
}

func parseNFO(t *testing.T, raw []byte) nfoDoc {
	t.Helper()
	var doc nfoDoc
	if err := xml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("NFO XML 非法: %v\n%s", err, raw)
	}
	return doc
}

// 全字段：info.json 齐全（合集第 3 条）时逐字段映射正确。
func TestBuildEpisodeNFOFullFields(t *testing.T) {
	raw := []byte(`{
		"id": "abc123",
		"title": "\"A Friend\" Song",
		"description": "Line1\n<b>bold</b> & \"quoted\"",
		"uploader": "小小萌工厂",
		"upload_date": "20261219",
		"duration": 3725,
		"thumbnail": "https://i.ytimg.com/vi/abc/maxres.jpg",
		"playlist_title": "春动画学英语",
		"playlist_index": 3,
		"extractor_key": "Youtube"
	}`)
	out := mustBuild(t, raw, NFOFallback{})
	doc := parseNFO(t, out)
	if doc.Title != `"A Friend" Song` {
		t.Errorf("title = %q", doc.Title)
	}
	if doc.Show != "春动画学英语" {
		t.Errorf("showtitle = %q", doc.Show)
	}
	if doc.Plot != "Line1\n<b>bold</b> & \"quoted\"" {
		t.Errorf("plot = %q", doc.Plot)
	}
	if doc.Studio != "小小萌工厂" {
		t.Errorf("studio = %q", doc.Studio)
	}
	if doc.Aired != "2026-12-19" {
		t.Errorf("aired = %q（upload_date 须转 yyyy-mm-dd）", doc.Aired)
	}
	if doc.Runtime != 62 {
		t.Errorf("runtime = %d（3725 秒须转 62 分钟）", doc.Runtime)
	}
	if doc.Thumb != "https://i.ytimg.com/vi/abc/maxres.jpg" {
		t.Errorf("thumb = %q", doc.Thumb)
	}
	if doc.UniqueID.Type != "youtube" || doc.UniqueID.Value != "abc123" || doc.UniqueID.Default != "true" {
		t.Errorf("uniqueid = %+v", doc.UniqueID)
	}
	if doc.Season != 1 || doc.Episode != 3 {
		t.Errorf("season/episode = %d/%d（合集条目缺季号时按 Season 1 + playlist_index）", doc.Season, doc.Episode)
	}
	if !strings.HasPrefix(string(out), `<?xml version="1.0" encoding="utf-8"?>`) {
		t.Errorf("缺 XML 声明头")
	}
}

// info.json 里 description 含 XML 特殊字符，生成物必须可安全回读。
func TestBuildEpisodeNFOEscaping(t *testing.T) {
	raw := []byte(`{"id":"x1","title":"T","description":"a<b & c>d 'e' \"f\""}`)
	doc := parseNFO(t, mustBuild(t, raw, NFOFallback{}))
	if doc.Plot != `a<b & c>d 'e' "f"` {
		t.Errorf("plot 回读不一致: %q", doc.Plot)
	}
}

// 极简 info.json（只有标题）+ 兜底字段：缺的就不写，不能臆造季/集号。
func TestBuildEpisodeNFOMinimal(t *testing.T) {
	raw := []byte(`{"id":"x2","title":"单视频标题"}`)
	doc := parseNFO(t, mustBuild(t, raw, NFOFallback{
		ShowTitle: "任务标题", Studio: "某UP主", Thumb: "https://t.jpg", Duration: 130,
	}))
	if doc.Title != "单视频标题" {
		t.Errorf("title = %q", doc.Title)
	}
	if doc.Show != "" {
		t.Errorf("单视频不该有 showtitle: %q", doc.Show)
	}
	if doc.Studio != "某UP主" || doc.Thumb != "https://t.jpg" {
		t.Errorf("兜底字段未生效: studio=%q thumb=%q", doc.Studio, doc.Thumb)
	}
	if doc.Runtime != 2 {
		t.Errorf("runtime = %d（兜底 130 秒 → 2 分钟）", doc.Runtime)
	}
	if doc.Season != 0 || doc.Episode != 0 {
		t.Errorf("非合集不写季/集号: %d/%d", doc.Season, doc.Episode)
	}
	if doc.Aired != "" {
		t.Errorf("无 upload_date 不该写 aired: %q", doc.Aired)
	}
}

// info.json 显式给了 season_number/episode_number 时优先于 playlist_index 推断。
func TestBuildEpisodeNFOExplicitSeason(t *testing.T) {
	raw := []byte(`{"id":"x3","title":"T","season_number":2,"episode_number":4,"playlist_index":9}`)
	doc := parseNFO(t, mustBuild(t, raw, NFOFallback{}))
	if doc.Season != 2 || doc.Episode != 4 {
		t.Errorf("season/episode = %d/%d", doc.Season, doc.Episode)
	}
}

// WriteNFOFiles：只给视频/音频写；元数据取同名 .info.json，缺失用兜底；封面图不写。
func TestWriteNFOFiles(t *testing.T) {
	dir := t.TempDir()
	v1 := filepath.Join(dir, "第一集.mp4")
	write(t, v1, "video")
	write(t, filepath.Join(dir, "第一集.info.json"), `{"id":"e1","title":"第一集","description":"简介"}`)

	v2 := filepath.Join(dir, "第二集.webm")
	write(t, v2, "video") // 没有 info.json → 全走兜底
	write(t, filepath.Join(dir, "封面.jpg"), "jpg")
	write(t, filepath.Join(dir, "字幕.srt"), "srt")
	write(t, filepath.Join(dir, "第一集.info.json.bak"), "{}")

	fb := NFOFallback{ShowTitle: "任务标题", Studio: "UP", Thumb: "https://t.jpg", Duration: 60}
	n := WriteNFOFiles([]engine.DownloadedFile{
		{Path: v1}, {Path: v2},
		{Path: filepath.Join(dir, "封面.jpg")}, {Path: filepath.Join(dir, "字幕.srt")},
	}, fb)

	if n != 2 {
		t.Fatalf("写入数量 = %d， want 2", n)
	}
	b, err := os.ReadFile(filepath.Join(dir, "第一集.nfo"))
	if err != nil {
		t.Fatalf("第一集.nfo 未生成: %v", err)
	}
	if doc := parseNFO(t, b); doc.Title != "第一集" {
		t.Errorf("第一集 title = %q", doc.Title)
	}
	b2, err := os.ReadFile(filepath.Join(dir, "第二集.nfo"))
	if err != nil {
		t.Fatalf("第二集.nfo 未生成（info.json 缺失时应用兜底）: %v", err)
	}
	if doc := parseNFO(t, b2); doc.Title != "任务标题" || doc.Studio != "UP" {
		t.Errorf("第二集兜底未生效: title=%q studio=%q", doc.Title, doc.Studio)
	}
	if _, err := os.Stat(filepath.Join(dir, "封面.nfo")); !os.IsNotExist(err) {
		t.Errorf("封面图不该生成 NFO")
	}
}

// 已存在的 .nfo 不覆盖：重复下载/重跑 post 不改写用户可能手改过的元数据。
func TestWriteNFOFilesNoOverwrite(t *testing.T) {
	dir := t.TempDir()
	v := filepath.Join(dir, "ep.mp4")
	write(t, v, "video")
	nfo := filepath.Join(dir, "ep.nfo")
	write(t, nfo, "<episodedetails><title>手改过的</title></episodedetails>")
	write(t, filepath.Join(dir, "ep.info.json"), `{"id":"e","title":"新标题"}`)

	if n := WriteNFOFiles([]engine.DownloadedFile{{Path: v}}, NFOFallback{}); n != 0 {
		t.Fatalf("已存在 .nfo 时写入数量 = %d， want 0", n)
	}
	b, _ := os.ReadFile(nfo)
	if !strings.Contains(string(b), "手改过的") {
		t.Errorf("已有 .nfo 被覆盖: %s", b)
	}
}

// guessKind 把 .nfo 归为 metadata：防它被当主文件登记进媒体库。
func TestGuessKindNFO(t *testing.T) {
	if got := guessKind(".nfo"); got != "metadata" {
		t.Errorf("guessKind(.nfo) = %q， want metadata", got)
	}
}

// ---- helpers ----

func mustBuild(t *testing.T, raw []byte, fb NFOFallback) []byte {
	t.Helper()
	b, err := buildEpisodeNFO(raw, fb)
	if err != nil {
		t.Fatalf("buildEpisodeNFO: %v", err)
	}
	return b
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写测试文件 %s: %v", path, err)
	}
}

// 直链场景（抖音/芒果TV/视频号）：generic 的 .info.json 是 CDN 脏名派生数据，
// 引擎侧会关掉 --write-info-json，NFO 完全走兜底——兜底字段必须足够干净丰富。
func TestBuildEpisodeNFOFallbackRich(t *testing.T) {
	raw := nil2nil()
	_ = raw
	b, err := buildEpisodeNFO(nil, NFOFallback{
		ShowTitle:   "#杨超越  小小水手带你去远航❤️",
		Studio:      "杨超越",
		Thumb:       "https://p-sign.douyinpic.com/c.jpg",
		Duration:    19,
		Description: "一段介绍",
		AiredAt:     1620905839,
		VideoID:     "6961737553342991651",
		Platform:    "douyin",
	})
	if err != nil {
		t.Fatalf("buildEpisodeNFO: %v", err)
	}
	doc := parseNFO(t, b)
	if doc.Title != "#杨超越  小小水手带你去远航❤️" {
		t.Errorf("title = %q（不得吃 CDN 脏名）", doc.Title)
	}
	if doc.Plot != "一段介绍" {
		t.Errorf("plot = %q", doc.Plot)
	}
	if doc.Aired != "2021-05-13" {
		t.Errorf("aired = %q（AiredAt unix 秒 → 日期）", doc.Aired)
	}
	if doc.UniqueID.Type != "douyin" || doc.UniqueID.Value != "6961737553342991651" {
		t.Errorf("uniqueid = %+v（type 用平台标识）", doc.UniqueID)
	}
	if doc.Runtime != 0 {
		t.Errorf("runtime = %d（19 秒 → 0 分钟，不虚标）", doc.Runtime)
	}
}

func nil2nil() []byte { return nil }
