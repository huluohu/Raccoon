package task

// nfo.go：下载落盘时的 NFO 伴随文件（Kodi/Jellyfin/Emby/Plex 通用元数据）。
//
// 与视频同名的 .nfo（根节点 <episodedetails>），媒体库扫描优先用它、不再
// 联网刮削——元数据随文件交付，NAS 目录拖进 Jellyfin/Emby 直接带标题、
// 简介、UP主、日期、封面。数据底档是 yt-dlp --write-info-json 落的逐条目
// <名字>.info.json；没有它（如 ffmpeg 直取旁路的产物）时回退任务/解析结果。
//
// 字段约定（Kodi Wiki NFO_files/TV_shows，Jellyfin/Emby/Plex 兼容）：
//   - <runtime> 单位是分钟；<aired> 格式 yyyy-mm-dd；
//   - <uniqueid type="站点" default="true"> 为站点原生 ID；
//   - 零值字段一律不写（omitempty）：缺数据不臆造，让媒体库按缺省处理。

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/huluohu/raccoon/internal/engine"
)

// NFOFallback info.json 缺失或字段不全时的兜底来源（任务标题/解析结果）。
//
// 直链场景（抖音/芒果TV/视频号）引擎会关掉 --write-info-json：generic 写的
// json 里 title/id 是 302 目标 CDN URL 的派生脏值（E2E 实测 2026-12-23），
// NFO 必须整体走本兜底——所以字段要带全 Description/AiredAt/VideoID。
type NFOFallback struct {
	ShowTitle   string // 任务标题（无 info.json 时兼作 title）
	Studio      string // UP主/频道
	Thumb       string // 封面 URL
	Duration    int64  // 秒
	Description string // 简介（resolver 带回）
	AiredAt     int64  // 发布时间 unix 秒
	VideoID     string // 平台原生 ID（uniqueid 值）
	Platform    string // 平台标识（uniqueid type，如 douyin/mgtv）
}

// nfoInfo 只取 info.json 里 NFO 用得到的字段（其余忽略）。
type nfoInfo struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Uploader      string `json:"uploader"`
	Channel       string `json:"channel"`
	UploadDate    string `json:"upload_date"` // yyyyMMdd
	Duration      int64  `json:"duration"`
	Thumbnail     string `json:"thumbnail"`
	PlaylistTitle string `json:"playlist_title"`
	Series        string `json:"series"`
	SeasonNumber  int    `json:"season_number"`
	EpisodeNumber int    `json:"episode_number"`
	PlaylistIndex int    `json:"playlist_index"`
	ExtractorKey  string `json:"extractor_key"`
}

type nfoUniqueID struct {
	Type    string `xml:"type,attr"`
	Default string `xml:"default,attr"`
	Value   string `xml:",chardata"`
}

type nfoEpisodeXML struct {
	XMLName   xml.Name     `xml:"episodedetails"`
	Title     string       `xml:"title,omitempty"`
	ShowTitle string       `xml:"showtitle,omitempty"`
	Plot      string       `xml:"plot,omitempty"`
	Studio    string       `xml:"studio,omitempty"`
	Aired     string       `xml:"aired,omitempty"`
	Season    int          `xml:"season,omitempty"`
	Episode   int          `xml:"episode,omitempty"`
	Runtime   int          `xml:"runtime,omitempty"` // 分钟（Kodi 约定）
	Thumb     string       `xml:"thumb,omitempty"`
	UniqueID  *nfoUniqueID `xml:"uniqueid,omitempty"`
}

// buildEpisodeNFO 从 info.json 字节 + 兜底生成 episodedetails XML。
func buildEpisodeNFO(raw []byte, fb NFOFallback) ([]byte, error) {
	var info nfoInfo
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &info); err != nil {
			return nil, err
		}
	}
	nfo := nfoEpisodeXML{
		Title:     firstStr(info.Title, fb.ShowTitle),
		ShowTitle: firstStr(info.PlaylistTitle, info.Series),
		Plot:      firstStr(info.Description, fb.Description),
		Studio:    firstStr(info.Uploader, info.Channel, fb.Studio),
		Aired:     airedFrom(info.UploadDate),
		Thumb:     firstStr(info.Thumbnail, fb.Thumb),
	}
	if nfo.Aired == "" && fb.AiredAt > 0 {
		nfo.Aired = time.Unix(fb.AiredAt, 0).UTC().Format("2006-01-02")
	}
	dur := info.Duration
	if dur == 0 {
		dur = fb.Duration
	}
	nfo.Runtime = int(dur / 60)

	// 季/集号：显式字段优先；合集条目缺季号按 Season 1 + playlist_index；
	// 非合集（两者皆无）不写，媒体库按文件名解析或当普通视频处理。
	switch {
	case info.SeasonNumber > 0 || info.EpisodeNumber > 0:
		nfo.Season, nfo.Episode = info.SeasonNumber, info.EpisodeNumber
	case info.PlaylistIndex > 0:
		nfo.Season, nfo.Episode = 1, info.PlaylistIndex
	}
	// uniqueid：站点 extractor 的 ID 优先；直链兜底用 resolver 带回的平台 ID。
	uid, uidType := info.ID, strings.ToLower(info.ExtractorKey)
	if uid == "" && fb.VideoID != "" {
		uid, uidType = fb.VideoID, fb.Platform
	}
	if uid != "" {
		if uidType == "" {
			uidType = "home" // Kodi 对非刮削内容的约定值
		}
		nfo.UniqueID = &nfoUniqueID{Type: uidType, Default: "true", Value: uid}
	}
	body, err := xml.MarshalIndent(nfo, "", "  ")
	if err != nil {
		return nil, err
	}
	// xml.Header 是大写 UTF-8；Sonarr/Jellyfin 生态通用小写 utf-8，两者皆合法。
	return append([]byte("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n"), append(body, '\n')...), nil
}

// WriteNFOFiles 为产物中的视频/音频写同名 .nfo，返回成功写入数。
// 已存在的 .nfo 不覆盖（用户可能手改过）；封面图/字幕等非媒体文件跳过；
// 单个文件失败只跳过自身，不影响任务终态。
func WriteNFOFiles(files []engine.DownloadedFile, fb NFOFallback) int {
	written := 0
	for _, f := range files {
		switch guessKind(filepath.Ext(f.Path)) {
		case "video", "audio":
		default:
			continue
		}
		base := strings.TrimSuffix(f.Path, filepath.Ext(f.Path))
		nfoPath := base + ".nfo"
		if _, err := os.Stat(nfoPath); err == nil {
			continue
		}
		var raw []byte
		if b, err := os.ReadFile(base + ".info.json"); err == nil {
			raw = b
		}
		xmlBytes, err := buildEpisodeNFO(raw, fb)
		if err != nil {
			continue // info.json 损坏：宁可缺元数据也不吞掉已下载的视频
		}
		if err := os.WriteFile(nfoPath, xmlBytes, 0o644); err == nil {
			written++
		}
	}
	return written
}

// airedFrom yyyyMMdd → yyyy-mm-dd；解析失败返回空串（不写标签）。
func airedFrom(uploadDate string) string {
	if t, err := time.Parse("20060102", uploadDate); err == nil {
		return t.Format("2006-01-02")
	}
	return ""
}

func firstStr(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}
