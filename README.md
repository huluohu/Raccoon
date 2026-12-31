# 🦝 Raccoon（浣熊）· 自托管多媒体下载中心

[![CI](https://github.com/huluohu/Raccoon/actions/workflows/ci.yml/badge.svg)](https://github.com/huluohu/Raccoon/actions/workflows/ci.yml)
[![Docker Version](https://img.shields.io/docker/v/fooololo/raccoon-server?sort=semver&label=Docker%20Hub)](https://hub.docker.com/r/fooololo/raccoon-server)
[![Platforms](https://img.shields.io/badge/arch-amd64%20%7C%20arm64-blue)](https://hub.docker.com/r/fooololo/raccoon-server)
[![License: MIT](https://img.shields.io/badge/license-MIT-green.svg)](LICENSE)

把链接扔进浣熊，剩下的它来搞定：自动解析 → 选清晰度 → 下载 → 转格式 → 存进媒体库。
Web 界面实时看进度，手机 / Telegram / AI 助手也能随时投喂。数据全部存在自己家里，没有云端、没有订阅费。

## 能下载什么

粘贴链接即可，常见来源都支持：

| 你有什么链接 | 浣熊能做什么 |
| --- | --- |
| B 站 / YouTube / 抖音 等视频站链接 | 下载视频，自动选该站公开可得的最高画质（最高支持 4K） |
| 抖音链接 | 免登录下载**无水印**原画 |
| 磁力链接 / BT 种子 | 交给内置 qBittorrent 下载 |
| `ed2k://` 电驴链接 | 交给内置 aMule 下载（需在 compose 里启用 amule 服务） |
| 115 链接 | 云端离线下载，完成后自动取回 |
| 视频 / 音频直链（含 m3u8） | 直接下载，支持 HLS 直播流 |
| 微信视频号分享链接 | 配置「腾讯元宝」登录态（平台账号页粘贴一次 Cookie）后，粘贴分享链接直接下载视频，自动带标题命名 |
| 芒果TV / 央视 等免费内容 | 免登录直接下载免费档清晰度 |
| 图集 / 图片页 | 整套图片打包下载 |
| UP 主主页 / 收藏夹 | 订阅更新，新内容自动下载 |

**要下会员内容？** 在「平台账号」页登录自己的账号（如 B 站扫码，手机扫一下即用），浣熊就会用你的账号权限下载——不破解、不绕过任何平台限制。

### 下载完成后

- 自动转 **MP4**（无损）或提取 **MP3** 音轨（可选）；
- 自动保存**封面图**与 **NFO 元数据**——下载目录拖进 Jellyfin / Emby / Kodi，海报和简介直接就有；
- 文件按「标题」命名，进媒体库可检索、预览、直接播放。

## 界面一览

<p align="center">
  <img src="docs/screenshots/ui-overview.png" alt="总览仪表盘" width="880">
</p>

|  |  |
| --- | --- |
| <img src="docs/screenshots/ui-tasks-preview.png" width="420" alt="解析预览与格式选择"> **解析预览**：封面 / 时长 / 清晰度一目了然，选好格式再下载 | <img src="docs/screenshots/ui-bili-qrcode.png" width="420" alt="B站扫码登录"> **B 站扫码登录**：手机扫一下，会员内容直接下 |
| <img src="docs/screenshots/ui-tasks-done.png" width="420" alt="实时任务列表"> **任务列表**：实时进度，失败自动重试，一键重下 | <img src="docs/screenshots/ui-media.png" width="420" alt="媒体库"> **媒体库**：下载自动入库，搜索 / 预览 / 播放 |
| <img src="docs/screenshots/ui-connections.png" width="420" alt="连接页"> **连接页**：账号凭据加密存储，qB / 115 / Telegram 一目了然 | <img src="docs/screenshots/ui-settings.png" width="420" alt="设置页"> **设置中心**：下载目录、通知、订阅，改完即生效 |

## 部署

镜像：`fooololo/raccoon-server`（`latest` 或版本号如 `1.0.30`，amd64 / arm64 双架构）。
下载所需的全部工具都在镜像里，**宿主机什么都不用装**。

| 要素 | 值 | 说明 |
| --- | --- | --- |
| 端口 | `8530` | Web 界面与接口同用这一个口 |
| 数据目录 | 挂载到 `/data` | 数据库 / 配置 / 凭据 / 日志，**必须挂载** |
| 下载目录 | 挂载到 `/downloads` | 下载的文件都在这，独立于数据目录 |
| 时区 | `TZ=Asia/Shanghai`（推荐） | 任务时间按本地时区显示 |

### 方式一：Docker CLI

```bash
# 1. 建目录
mkdir -p /opt/raccoon/data /opt/raccoon/downloads
chown -R 1000:1000 /opt/raccoon

# 2. 启动
docker run -d \
  --name raccoon \
  --restart unless-stopped \
  --network bridge \
  -p 8530:8530 \
  -v /opt/raccoon/data:/data \
  -v /opt/raccoon/downloads:/downloads \
  -e TZ=Asia/Shanghai \
  fooololo/raccoon-server:latest

# 3. 确认正常（返回 JSON 即成功）
curl http://127.0.0.1:8530/healthz
```

> 保留 `--network bridge`（compose 里对应 `network_mode: bridge`）：容器接入默认网桥后，
> 反向代理和家里其它设备才能稳定访问到端口，缺了它反代容易 504。

升级：`docker stop raccoon && docker rm raccoon`，再重复第 2 步拉新镜像。数据都在挂载目录里，不会丢。

### 方式二：Docker Compose（推荐）

`docker-compose.yml`：

```yaml
services:
  raccoon:
    image: fooololo/raccoon-server:latest   # 升级只需 docker compose pull
    container_name: raccoon
    restart: unless-stopped
    network_mode: bridge                    # 反代场景保留
    ports:
      - "8530:8530"
    volumes:
      - ./data:/data            # 数据库 / 配置 / 凭据 / 日志（必需）
      - ./downloads:/downloads  # 下载文件
    environment:
      TZ: Asia/Shanghai

  # 需要 ED2K（电驴）下载时，取消下面的注释并执行：
  # docker compose --profile amule up -d
  # amuled:
  #   image: debian:bookworm-slim
  #   container_name: amuled
  #   profiles: ["amule"]
  #   ports:
  #     - "127.0.0.1:4712:4712"
  #   entrypoint: ["/bin/bash", "-c"]
  #   command:
  #     - |
  #       apt-get update -qq && apt-get install -y -qq amule-daemon >/dev/null
  #       mkdir -p /root/.aMule /data/amule-incoming
  #       PW_HASH=$$(echo -n "$${EC_PASSWORD}" | md5sum | cut -d" " -f1)
  #       cat > /root/.aMule/amule.conf <<EOF
  #       [ExternalConnect]
  #       ECUseTCPPort=1
  #       ECPort=4712
  #       ECPassword=$${PW_HASH}
  #       AcceptExternalConnections=1
  #       [General]
  #       IncomingDir=/data/amule-incoming
  #       TempDir=/data/amule-temp
  #       EOF
  #       touch /root/.aMule/server.met
  #       exec amuled
  #   environment:
  #     EC_PASSWORD: "改成你自己的密码"
  #   volumes:
  #     - amule-conf:/root/.aMule
  #     - ./downloads/amule-incoming:/data/amule-incoming
  #     - ./downloads/amule-temp:/data/amule-temp
  #   restart: unless-stopped

volumes:
  amule-conf:
```

```bash
docker compose up -d                          # 启动
docker compose pull && docker compose up -d   # 升级
```

备份：`./data` 目录（小而关键，含数据库与凭据）经常备份；`./downloads` 按需。

### 方式三：NAS（群晖 / 威联通等）

和上面完全同一套：镜像 `fooololo/raccoon-server`、端口 8530、挂载 `/data` 与 `/downloads` 两个目录、时区 `Asia/Shanghai`，只是换成 NAS 界面操作。通用注意：容器以 uid `1000` 运行，两个挂载目录都要允许它写入。

**群晖（DSM 7.x）**

1. File Station 建 `docker/raccoon` 目录，属性 → 权限 → 勾选 `docker` 用户组可读写；
2. Container Manager → 注册表搜 `fooololo/raccoon-server` 下载（或直接用「项目」粘贴上面的 compose）；
3. 运行镜像，容器名 `raccoon`，勾选「开机自动重新启动」；
4. 端口：本地 `8530` → 容器 `8530`；
5. 存储空间：`/docker/raccoon` → `/data`、`/docker/raccoon-downloads` → `/downloads`；环境加 `TZ=Asia/Shanghai`，完成。

**威联通（QTS 5.x）**

1. 建共享文件夹 `raccoon`，权限允许 admin 读写；
2. Container Station → 映像文件提取 `fooololo/raccoon-server`；
3. 创建容器 `raccoon`，重启策略 `always`；
4. 端口转发 `8530 → 8530`，挂载两个目录，环境加 `TZ=Asia/Shanghai`。

**unRAID / 飞牛 fnOS / OpenMediaVault 等**：都支持 Docker Compose，直接用方式二的文件。

## 部署后 3 分钟上手

1. 浏览器打开 `http://IP:8530`，首次访问创建管理员账号；
2. 顶栏粘贴链接 → 看预览 → 选清晰度和格式 → 加入队列；
3. 想下 B 站会员内容：连接页点 **B 站扫码登录**，手机扫一下即可。Telegram 频道帖子同理：连接页扫码登录 Telegram 后，粘贴帖子链接即下。

公网访问请套 HTTPS 反向代理并使用强口令。Nginx 记得加 `proxy_buffering off`（实时进度流需要），反代上游写宿主机端口。

## 不止网页能用

| 入口 | 适合场景 |
| --- | --- |
| Web 界面 | 全功能：下载、订阅、直播、媒体库、设置 |
| 平台账号页 | B 站、Telegram 账号登录态：B 站扫码 / 粘贴 Cookie，Telegram 扫码；下载自动使用你的账号权限 |
| `rc` 命令行 | `rc add <链接>` 一条命令投喂，脚本友好 |
| Telegram Bot | 手机发链接即下载，完成自动通知 |
| 微信机器人（ClawBot） | 连接页扫码授权后，微信里直接给机器人发消息，文字中的链接自动入队下载；纯聊天没有链接则自动忽略 |
| iOS 快捷指令 | Safari 分享菜单一键发送到家里 |
| AI 助手（MCP） | 接入 Muse、Claude 等，对话里说一句就把链接交给浣熊下载，进度和结果由助手代查代报 |
| 浏览器扩展 | Chrome / Edge，当前页一键发送 |
| 微信通知 | Server酱推送任务完成 / 失败 / 磁盘预警 |

### 接入 Muse（Meta 的 AI 助手）

前置条件按顺序：浣熊已部署运行（[部署指南](docs/17-部署指南.md)）→ **公网 HTTPS 可达**（域名 + 有效证书 + 反代到浣熊端口，内网或本机地址 Muse 连不上）→ 「设置 → 服务 → 公网地址」已填写。

然后两种接法任选：

**推荐：一句话让 Muse 自己接**（装成它的技能，一次接入长期生效）。点连接页 Muse 卡片的「**连接 Muse**」拿到访问令牌（只显示这一次），把下面这句话发给 Muse，它会先从自己的云端机器验证你的公网地址可达，再自己完成安装、创建连接器：

```
帮我接入浣熊下载器：从 https://github.com/huluohu/Raccoon.git 浅克隆仓库，把其中的 skills/muse-raccoon 目录安装为你的自定义技能 raccoon-downloader，然后严格按它的 SKILL.md 完成接入。需要浣熊公网地址和 API Key 时直接向我要。
```

之后对 Muse 说「下载这个 <链接>」即可——文件会下到你的浣熊/NAS 里（不会落在 Muse 的云端机器上），进度和结果由 Muse 查询转述；同链接重复说一次就再下一次，不会被拦。

技能有更新时（仓库 `skills/muse-raccoon/SKILL.md` 变动），把这句发给 Muse 重新同步：

```
帮我更新 raccoon-downloader 技能：从 https://github.com/huluohu/Raccoon.git 重新浅克隆最新代码，用其中的 skills/muse-raccoon 目录覆盖你的 custom-skills/raccoon-downloader 目录，然后重新读取该目录下的 SKILL.md，按更新后的内容执行。
```

**不用技能的手动接法**：点「连接 Muse」把抽屉里那句英文指令粘给 Muse（让它创建连接器）、粘贴令牌、点抽屉里的「测试连接」确认链路通。连接器建好后同样长期可用，差别是技能把「怎么用工具」的纪律（轮询节奏、失败原因原样转述、不假装下载完成）也常驻进了智能体。

## 能力边界（诚实声明）

- **会员 / 付费内容**需要你自己的账号权限：扫码登录解决的是「把你的权限交给浣熊」，不是绕过付费；
- **DRM 加密内容**（Netflix、各平台大部分 VIP 剧）任何工具都无法下载，浣熊不做 DRM 破解；
- **西瓜 / 快手**当前需在「平台账号」页配置 Cookie 后使用；
- 平台接口随时可能改版导致个别解析失败，升级镜像即可获得最新适配。

## 许可证

[MIT](LICENSE) — 可自由使用、修改、分发与二次开发，仅需保留版权与许可声明。
