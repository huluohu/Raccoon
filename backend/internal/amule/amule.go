package amule

// amule.go：aMule 外部通道客户端（ed2k 链接的提交/查询）。
//
// 为什么是 amulecmd 封装而不是原生 ed2k 客户端：eD2K 协议实现是周级工程
// （Gopeed 作者自述"比想象中硬核"），aMule 是成熟客户端——浣熊作为编排层
// 通过 EC 外部连接（amulecmd 非交互命令）复用其全部网络能力，与 qBittorrent
// 通道同构（docs/01 §5.8：外部服务不可用时仅相关任务失败）。
//
// 工作流（2026-12-28 一次性容器真机验证）：
//   amulecmd -h <host> -p <port> -P <pw> -c "add ed2k://|file|…"
//   amulecmd … -c "show DL"   → 两行一条目（hash+name、[pct%] done/size - 状态 - part.met）
//   amulecmd … -c "status"    → eD2k/Kad 连接状态
// 部署前提：aMule 侧 amule.conf 需要 AcceptExternalConnections=1 + ECPassword
// （md5 hash），见 compose 的 amuled sidecar（profiles: ["amule"]）。

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config aMule EC 连接配置。
type Config struct {
	Host     string // EC 主机（默认 127.0.0.1）
	Port     string // EC 端口（默认 4712）
	Password string // EC 明文密码（amulecmd 负责 hash 校验）
	CmdPath  string // amulecmd 二进制路径（空=PATH 查找）
	Timeout  time.Duration
}

// Client aMule 命令行客户端。
type Client struct {
	cfg Config
}

// New 构造；零值字段补默认。
func New(cfg Config) *Client {
	if cfg.Host == "" {
		cfg.Host = "127.0.0.1"
	}
	if cfg.Port == "" {
		cfg.Port = "4712"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 15 * time.Second
	}
	return &Client{cfg: cfg}
}

// Ed2kHash 提取 ed2k 链接的文件哈希（小写规范化）；非文件链接返回空串。
func Ed2kHash(rawURL string) string {
	if !IsEd2kLink(rawURL) {
		return ""
	}
	parts := strings.Split(strings.TrimSpace(rawURL), "|")
	return strings.ToLower(parts[4])
}

// IsEd2kLink 是否 ed2k 文件链接（ed2k://|file|name|size|hash|/）。
// server 链接（ed2k://|server|…）不是文件任务，不算。
func IsEd2kLink(rawURL string) bool {
	s := strings.TrimSpace(rawURL)
	if !strings.HasPrefix(strings.ToLower(s), "ed2k://") {
		return false
	}
	parts := strings.Split(s, "|")
	// ed2k://|file|name|size|hash|/ → 分裂后 [1]=file [2]=name [3]=size [4]=hash(32位)
	return len(parts) >= 5 && strings.EqualFold(parts[1], "file") && len(parts[4]) == 32
}

// Download show DL 的单条目快照。
type Download struct {
	Hash     string  // ed2k 文件哈希（32 hex）
	Name     string  // 文件名
	Percent  float64 // 完成百分比
	Done     int64   // 已完成字节
	Size     int64   // 总字节（未定大小时 0）
	Status   string  // 状态原文（Waiting/Downloading/…，如实透传）
	PartFile string  // aMule 侧 .part.met 临时文件名
}

// Status status 命令的网络状态快照。
type Status struct {
	Connected bool   // eD2k 网络已连接
	Server    string // 当前服务器名
	LowID     bool   // 低 ID（NAT/容器网络常见，如实标出）
	Raw       string
}

// Available 自检：amulecmd 存在 + EC 可连接（status 命令成功）。
func (c *Client) Available(ctx context.Context) error {
	if _, err := os.Stat(c.cmdPath()); err != nil {
		// CmdPath 为空时走 PATH 查找，Stat 失败不代表不存在——用 exec.LookPath 再验
		if _, lpErr := exec.LookPath(c.cmdPath()); lpErr != nil {
			return fmt.Errorf("amulecmd 不可用: %w", lpErr)
		}
	}
	_, err := c.run(ctx, "status")
	return err
}

// Add 提交 ed2k 链接。成功以「无错误输出 + 命令退出 0」为准（amulecmd 的 add
// 无显式确认行），调用方可用 Downloads 按 hash 复核入队。
func (c *Client) Add(ctx context.Context, link string) error {
	out, err := c.run(ctx, "add "+link)
	if err != nil {
		return err
	}
	if addLookedFailed(out) {
		return fmt.Errorf("aMule 拒绝链接: %s", firstMeaningful(out))
	}
	return nil
}

// Downloads 下载队列快照（show DL 解析）。
func (c *Client) Downloads(ctx context.Context) ([]Download, error) {
	out, err := c.run(ctx, "show DL")
	if err != nil {
		return nil, err
	}
	return parseShowDL(out), nil
}

// Status 网络状态快照。
func (c *Client) Status(ctx context.Context) (*Status, error) {
	out, err := c.run(ctx, "status")
	if err != nil {
		return nil, err
	}
	return parseStatus(out), nil
}

// run 执行单条 amulecmd 命令。
func (c *Client) run(ctx context.Context, command string) (string, error) {
	cctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, c.cmdPath(),
		"-h", c.cfg.Host, "-p", c.cfg.Port, "-P", c.cfg.Password, "-c", command)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("amulecmd %q 失败: %w", command, err)
	}
	return stdout.String(), nil
}

func (c *Client) cmdPath() string {
	if c.cfg.CmdPath != "" {
		return c.cfg.CmdPath
	}
	return "amulecmd"
}

// addLookedFailed add 命令输出的失败特征（ERROR 行/连接失败）。
func addLookedFailed(out string) bool {
	low := strings.ToLower(out)
	return strings.Contains(low, "error") || strings.Contains(low, "failed to connect") ||
		strings.Contains(low, "unable to connect")
}

// firstMeaningful 摘第一行非横幅输出（错误提示用）。
func firstMeaningful(out string) string {
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "This is amulecmd") ||
			line == "Creating client..." || strings.HasPrefix(line, "Succeeded!") {
			continue
		}
		return line
	}
	return "未知错误"
}

var (
	reDLHash = regexp.MustCompile(`^ > ([0-9a-fA-F]{32}) (.+)$`)
	reDLStat = regexp.MustCompile(`\[([\d.]+)%\]\s+([\d\s]+)/\s*([\d\s]+)\s+-\s+(.+?)\s+-\s+(\S+\.part\.met)`)
	reStatus = regexp.MustCompile(`eD2k: (Connected|Not connected)(?: to (.+?) \[)?`)
)

// parseShowDL 解析 show DL 输出：条目为相邻两行（hash+name 行、进度行）。
func parseShowDL(out string) []Download {
	var dl []Download
	var cur *Download
	flush := func() {
		if cur != nil {
			dl = append(dl, *cur)
			cur = nil
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if m := reDLHash.FindStringSubmatch(line); m != nil {
			flush()
			cur = &Download{Hash: strings.ToLower(m[1]), Name: strings.TrimSpace(m[2])}
			continue
		}
		if cur != nil {
			if m := reDLStat.FindStringSubmatch(line); m != nil {
				pct, _ := strconv.ParseFloat(m[1], 64)
				done := parseDigits(m[2])
				size := parseDigits(m[3])
				cur.Percent = pct
				cur.Done = done
				cur.Size = size
				cur.Status = strings.TrimSpace(m[4])
				cur.PartFile = m[5]
			}
			// 进度行之后的非进度行：条目结束（hash 行才开新条目，这里仅收尾）
			if !reDLStat.MatchString(line) && !strings.HasPrefix(line, " >") {
				flush()
			}
		}
	}
	flush()
	return dl
}

// parseDigits 剥掉数字里的空白填充（amulecmd 对齐用空格，无千分位）。
func parseDigits(s string) int64 {
	clean := strings.ReplaceAll(s, " ", "")
	n, _ := strconv.ParseInt(clean, 10, 64)
	return n
}

// parseStatus 解析 status 输出的网络状态。
func parseStatus(out string) *Status {
	st := &Status{Raw: out}
	if m := reStatus.FindStringSubmatch(out); m != nil {
		st.Connected = m[1] == "Connected"
		st.Server = strings.TrimSpace(m[2])
		st.LowID = st.Connected && strings.Contains(out, "LowID")
	}
	return st
}
