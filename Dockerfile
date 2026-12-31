# syntax=docker/dockerfile:1

# ---- 阶段 1：前端构建 ----
FROM node:20-bookworm-slim AS web-build
WORKDIR /w
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

# ---- 阶段 2：Go 构建（纯 Go 无 cgo，交叉编译友好）----
FROM golang:1.22-bookworm AS go-build
# TARGETOS/TARGETARCH 由 BuildKit 按目标平台自动注入（docs/dockerfile 自动平台参数）。
# ⚠️ 不能写默认值（如 ARG TARGETARCH=amd64）：阶段内带默认值的重声明会压过
# 平台注入值，多架构构建时 arm64 镜像里会被编进 amd64 二进制（exec format error，
# 2026-10-24 实测踩过）。不带默认值时若为空，go 回退构建容器本机平台，语义安全。
ARG TARGETOS
ARG TARGETARCH
# 应用版本（打进 server.version；发布命令见 Makefile docker-release / docs/17）。
ARG VERSION=1.0.0
WORKDIR /src
# Go 依赖单独一层：依赖文件不变时，改任何业务代码都不会重新下载模块
# （否则 COPY backend/ ./ 一变，整层的模块缓存就没了）。
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
# 前端产物进包（embed.FS，ADR-5）
COPY --from=web-build /w/dist ./internal/web/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -buildvcs=false -trimpath -ldflags "-s -w -X github.com/huluohu/raccoon/internal/server.version=${VERSION}" \
    -o /out/raccoon ./cmd/raccoon

# ---- 阶段 3：运行镜像（非 root，内置引擎）----
FROM debian:bookworm-slim
#
# 缓存友好性（2026-10-28 实测修正）：
# BuildKit 里 ARG 会让**它之后的所有层**失效。所以版本号 ARG 必须紧挨着
# 用到它的那一层声明——声明在阶段顶部时，改一个 yt-dlp 版本号会让
# apt + ffmpeg + 三个 pip 全部重下（实测 160s / 几百 MB）。
# 下面每个 ARG 只服务于紧随其后的那一个 RUN，其余层不受影响。
#
# 引擎各装各的层：以前 apt + ffmpeg + 三个 pip 挤在同一个 RUN 里，
# 升级任何一个引擎都会让整层失效 → 每次发版都重下几百 MB。
#
# 层确定性（2026-12-29，Registry 逐层对比 + 解包 45/46 两版小层逐字段 diff 后定案）。
# 两个独立的非确定性来源，光 touch 文件不够：
#   ① 层 tar 记录每个文件的 mtime——apt/pip/curl 产生的新文件 mtime 是构建时刻，
#      即使内容逐字节相同，层 digest 也每次不同。实测一次更新用户拉 ~211MB：
#      apt 42MB + ffmpeg 142MB + pip 17.7MB + yt-dlp 2.8MB + quickjs 1.1MB 全部
#      「同尺寸不同 digest」。
#   ② 层 diff 里还包含「被写入的目录」自己的条目（overlayfs：往目录里加文件会
#      改目录 mtime → 目录 inode 进上层）——解包 45/46 的 COPY 层实测，usr/local/bin
#      目录条目的 mtime 每次都不同。所以 touch 文件没用，目录也要归一。
# 通用解法 = 时间戳标记文件：RUN 开头 touch /tmp/.ts（mtime=当下），结尾
# `find / -xdev -newer /tmp/.ts` 只找出本 RUN 真正动过的文件和目录（新文件/
# 新目录/被改写的 dpkg 数据库等，mtime 都晚于标记；deb/基础镜像自带的上游
# 稳定 mtime 早于标记，不会误伤——误伤会把基础层整份复制进本层 diff，v1.0.45
# 的全盘 touch 就是这么把 apt 层从 42MB 撑到 70.7MB 的），统一归一到 epoch。
# PYTHONDONTWRITEBYTECODE=1：pip/py3compile 不写 .pyc（mtime 同样是安装时刻），
# 层更小且确定；运行时 CPython 现场编译进内存，无感。
# 层内容字节级一致 → digest 相同 → Registry 直接复用，用户 pull 跳过该层。
ENV PYTHONDONTWRITEBYTECODE=1
# pip 安装时的显式 pyc 编译不受 PYTHONDONTWRITEBYTECODE 影响（那是 import 时
# 的开关），要关它得用 pip 自己的开关——不编译则层更小且完全确定（解包实测
# 543 个 pyc 内容随构建漂移：pyc 头里嵌的源 mtime 随解包行为漂移）。
ENV PIP_NO_COMPILE=1
# set -e：除 find（|| true 豁免）外任何一步失败立即中止；rm 清理标记永远执行。
RUN set -e; \
    touch /tmp/.ts; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      ca-certificates curl tzdata python3 python3-pip tar xz-utils gosu amule-utils; \
    rm -rf /var/lib/apt/lists/*; \
    # pkgcache.bin/srcpkgcache.bin 序列化了镜像源 Release 元数据（Date 字段随
    # 镜像站同步每次都变），内容必然逐次漂移；运行期用不到 apt，直接删。
    rm -f /var/cache/apt/pkgcache.bin /var/cache/apt/srcpkgcache.bin; \
    # apt 的 history/term/dpkg 日志正文里嵌了操作时刻，内容随构建漂移（实测
    # 44 字节级 digest 差异），日志无保留价值，写完即删。aux-cache 同理（ldconfig
    # 缓存的二进制里嵌运行时刻，解包实测），alternatives.log 也是文本时刻日志。
    rm -f /var/log/apt/history.log /var/log/apt/term.log /var/log/dpkg.log; \
    # eipp.log.xz 里嵌 APT-ID（包索引序号，随 Debian 仓库同步递增），解包
    # 1.0.63/1.0.64 两版该层逐文件 diff：唯一漂移文件就是它（40 处 APT-ID
    # 各 +1），导致 Chrome 库层每版 digest 变、用户多拉 7.4MB。apt 日志一并删。
    # fontconfig 缓存/日志同理（运行时首扫自动重建，字体层已有先例）。
    rm -f /var/log/apt/eipp.log.xz /var/log/fontconfig.log; \
    rm -rf /var/cache/fontconfig; \
    rm -f /var/log/alternatives.log /var/cache/ldconfig/aux-cache; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# Chrome headless-shell 运行时库（「存网页」引擎渲染/截图用）。
# 只装 headless-shell 实际链接+dlopen 的库（readelf 实测 NEEDED + deb.deps）；
# 官方 deb.deps 里的 libgtk-3-0 是完整 Chrome 的依赖（闭包 +154MB），
# headless-shell 不链接，不装。放在基础 apt 层之后、常升级引擎之前：
# 体积大变更少，升级 yt-dlp 不重下这 132MB zip。
RUN set -e; \
    touch /tmp/.ts; \
    apt-get update; \
    apt-get install -y --no-install-recommends \
      libasound2 libatk-bridge2.0-0 libatk1.0-0 libatspi2.0-0 libcairo2 \
      libcups2 libdbus-1-3 libdrm2 libexpat1 libfontconfig1 libgbm1 \
      libglib2.0-0 libnspr4 libnss3 libpango-1.0-0 libpangocairo-1.0-0 \
      libudev1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 \
      libxfixes3 libxkbcommon0 libxrandr2 libxshmfence1; \
    rm -rf /var/lib/apt/lists/*; \
    rm -f /var/cache/apt/pkgcache.bin /var/cache/apt/srcpkgcache.bin; \
    rm -f /var/log/apt/history.log /var/log/apt/term.log /var/log/dpkg.log; \
    # eipp.log.xz 里嵌 APT-ID（包索引序号，随 Debian 仓库同步递增），解包
    # 1.0.63/1.0.64 两版该层逐文件 diff：唯一漂移文件就是它（40 处 APT-ID
    # 各 +1），导致 Chrome 库层每版 digest 变、用户多拉 7.4MB。apt 日志一并删。
    # fontconfig 缓存/日志同理（运行时首扫自动重建，字体层已有先例）。
    rm -f /var/log/apt/eipp.log.xz /var/log/fontconfig.log; \
    rm -rf /var/cache/fontconfig; \
    rm -f /var/log/alternatives.log /var/cache/ldconfig/aux-cache; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# Chrome headless-shell（「存网页」渲染内核，双架构官方包）。
# 软链可用：Chrome 按 /proc/self/exe 真路径找同目录 .pak/.so。
# locales 只留 en-US/zh-CN/zh-TW（全量 53MB，页面渲染用不到其余语言包）。
ARG TARGETARCH
ARG BUILDARCH
ARG CHROME_VERSION=159.0.8154.112
RUN set -e; \
    touch /tmp/.ts; \
    case "${TARGETARCH}" in \
         amd64) CH_AR=linux64 ;; \
         arm64) CH_AR=linux-arm64 ;; \
         *) echo "不支持的架构: ${TARGETARCH}"; exit 1 ;; \
    esac; \
    curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors -o /tmp/chs.zip \
      "https://storage.googleapis.com/chrome-for-testing-public/${CHROME_VERSION}/${CH_AR}/chrome-headless-shell-${CH_AR}.zip"; \
    python3 -c "import zipfile; zipfile.ZipFile('/tmp/chs.zip').extractall('/opt')"; \
    mv "/opt/chrome-headless-shell-${CH_AR}" /opt/chrome-headless-shell; \
    chmod 0755 /opt/chrome-headless-shell/chrome-headless-shell; \
    find /opt/chrome-headless-shell/locales -name '*.pak' \
      ! -name 'en-US.pak' ! -name 'zh-CN.pak' ! -name 'zh-TW.pak' -delete; \
    ln -s /opt/chrome-headless-shell/chrome-headless-shell /usr/local/bin/chrome-headless-shell; \
    rm -f /tmp/chs.zip; \
    chrome-headless-shell --version; \
    if [ "${TARGETARCH}" = "${BUILDARCH}" ]; then \
      chrome-headless-shell --no-sandbox --disable-gpu \
        --user-data-dir=/tmp/chs-smoke --dump-dom about:blank >/dev/null; \
    else \
      echo "跨架构构建（QEMU 下 Chrome zygote 必崩），跳过渲染冒烟，仅验 --version"; \
    fi; \
    rm -rf /tmp/chs-smoke; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# 中文字体：单文件 Noto Sans CJK SC Regular（15.7MB），不用 apt 的
# fonts-noto-cjk（安装 89MB，含四语种双字重）。粗体由 Chrome 合成。
# 不跑 fc-cache：缓存嵌时间戳破坏层确定性；运行时 fontconfig 首扫自动建缓存。
ARG NOTO_CJK_COMMIT=f8d157532fbfaeda587e826d4cd5b21a49186f7c
RUN set -e; \
    touch /tmp/.ts; \
    mkdir -p /usr/share/fonts/opentype/noto; \
    curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors \
      -o /usr/share/fonts/opentype/noto/NotoSansCJKsc-Regular.otf \
      "https://github.com/notofonts/noto-cjk/raw/${NOTO_CJK_COMMIT}/Sans/OTF/SimplifiedChinese/NotoSansCJKsc-Regular.otf"; \
    ls -l /usr/share/fonts/opentype/noto/; \
    HOME=/tmp fc-cache -f /usr/share/fonts/opentype/noto; \
    HOME=/tmp fc-list | grep -i "Noto Sans CJK"; \
    HOME=/tmp fc-match ":lang=zh"; \
    rm -rf /tmp/.cache /var/cache/fontconfig; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# 静态 ffmpeg：按目标架构选包（amd64→linux64 / arm64→linuxarm64）
# ffmpeg 用 yt-dlp 社区的静态构建而非 Debian 包（2026-10-25 瘦身）：
# Debian 的 ffmpeg 会拖入 libgl1→mesa→libllvm15（109MB）+libz3（21MB）+mesa-dri（23MB)
# 一整条 GPU 依赖链（容器内无用，且 purge 会连带删掉 ffmpeg 本身）。
# 静态构建单二进制含全部编解码器（h264/mp3lame/aac），bin/ 里取 ffmpeg+ffprobe 两个文件。
ARG TARGETARCH
# 钉死日期 tag + 资产名（日期 release 的资产带 ffmpeg git hash，见下）：同一 tag
# 的资产不可变 → 这一层跨版本字节级一致 → Registry 层复用，日常发版用户不再重拉
# 这 ~142MB。实测（2026-12-29，1.0.43→1.0.44 Registry 逐层对比）：一次更新用户拉
# ~211MB，其中 142MB 全是这层——latest 指向的 master 构建每日轮换，层必变。
# 上游会定期清理旧日期 release（v1.0.38 教训：钉死会被清掉导致构建失败），所以
# 钉死 404 时经 GitHub API 现查 latest 的资产名回退：构建不断，只是那一次发版
# 这层会变、用户一次性重拉。升级 ffmpeg = 改下面两个 ARG（与其他引擎「升级引擎
# = 升级镜像」节奏一致；新资产名从 release 页或 API 查）。
ARG FFMPEG_TAG=autobuild-2026-12-29-02-25
ARG FFMPEG_ASSET=ffmpeg-N-131086-gad382e70c0
RUN set -e; \
    touch /tmp/.ts; \
    case "${TARGETARCH}" in \
         amd64) FF_AR=linux64 ;; \
         arm64) FF_AR=linuxarm64 ;; \
         *) echo "不支持的架构: ${TARGETARCH}"; exit 1 ;; \
    esac; \
    ( curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors -o /tmp/ff.tar.xz \
           "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/${FFMPEG_TAG}/${FFMPEG_ASSET}-${FF_AR}-gpl.tar.xz" \
      || { echo "钉死的 ffmpeg release 已被上游清理，回退 latest"; \
           FF_ASSET_NAME=$(curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors \
                 "https://api.github.com/repos/yt-dlp/FFmpeg-Builds/releases/latest" \
                 | python3 -c "import sys,json;print(next(a['name'] for a in json.load(sys.stdin)['assets'] if a['name'].startswith('ffmpeg-') and a['name'].endswith('-${FF_AR}-gpl.tar.xz')))") \
           && curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors -o /tmp/ff.tar.xz \
                 "https://github.com/yt-dlp/FFmpeg-Builds/releases/download/latest/${FF_ASSET_NAME}" ; } ); \
    mkdir -p /tmp/ff; \
    tar -xJf /tmp/ff.tar.xz -C /tmp/ff --strip-components=2 --wildcards '*/bin/ffmpeg' '*/bin/ffprobe'; \
    mv /tmp/ff/ffmpeg /tmp/ff/ffprobe /usr/local/bin/; \
    rm -rf /tmp/ff /tmp/ff.tar.xz; \
    ffmpeg -version | head -1; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# Python 引擎三个装在同一层：它们互不依赖、且都是几十 MB 级的 pip 包，
# 合在一起升级任一个版本只会重来这一层（而不是三层链式重跑）。
# gallery-dl：图片/图集站点引擎；pip 装进系统 python3，构建期以 root 安装、
# 运行期降级 raccoon 用户只读使用。
# curl_cffi：TLS 指纹伪装。部分站点（PornHub 等）对非浏览器 TLS 指纹直接
# 返回 410 Gone，yt-dlp 提示 "The extractor is attempting impersonation,
# but no impersonate target is available"。装上后 yt-dlp 会自动走 impersonation。
# mutagen：yt-dlp --embed-metadata 写 mp4/m4a 标签时用它（mkv/webm 走 ffmpeg）。
# 没它时 mp4 元数据内嵌会以后处理器告警失败。
ARG GALLERYDL_VERSION=1.32.17
ARG CURLCFFI_VERSION=0.16.3
RUN set -e; \
    touch /tmp/.ts; \
    pip3 install --no-cache-dir --break-system-packages "gallery-dl==${GALLERYDL_VERSION}"; \
    gallery-dl --version; \
    pip3 install --no-cache-dir --break-system-packages "curl_cffi==${CURLCFFI_VERSION}"; \
    python3 -c "import curl_cffi; print('curl_cffi', curl_cffi.__version__)"; \
    pip3 install --no-cache-dir --break-system-packages "mutagen==1.47.0"; \
    python3 -c "import mutagen; print('mutagen', mutagen.version_string)"; \
    # PySocks：gallery-dl 的 socks5 代理要靠它（底层是 requests，没装 PySocks 时
    # 配 socks5:// 会直接 InvalidSchema 失败——同一份 net.proxy 在 yt-dlp 上正常，
    # 在图片站任务上却挂，2026-10-28 定位）
    pip3 install --no-cache-dir --break-system-packages "PySocks==1.7.1"; \
    python3 -c "import socks; print('PySocks ok')"; \
    # 兜底清理 pyc：pyc 头里嵌「源 .py 的 mtime」，pip 解包行为让该值随构建漂移，
    # 触碰文件时间救不了已编译进头里的值——PIP_NO_COMPILE 拦截生成，这里再兜底
    # 删除任何残余，保证层内无不确定性载体。
    find /usr/local/lib/python3.11 -name '__pycache__' -type d -exec rm -rf {} + 2>/dev/null || true; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# monolith：网页内联为单文件 HTML（「存网页」引擎，双架构单二进制，
# 只依赖 libc/libm/libgcc_s，基础镜像自带）。
ARG MONOLITH_VERSION=2.12.0
RUN set -e; \
    touch /tmp/.ts; \
    case "${TARGETARCH}" in \
         amd64) MO_ASSET=monolith-cli-linux-x86_64 ;; \
         arm64) MO_ASSET=monolith-cli-linux-aarch64 ;; \
         *) echo "不支持的架构: ${TARGETARCH}"; exit 1 ;; \
    esac; \
    curl -fsSL --retry 4 --retry-delay 10 --retry-all-errors \
      -o /usr/local/bin/monolith \
      "https://github.com/Y2Z/monolith/releases/download/v${MONOLITH_VERSION}/${MO_ASSET}"; \
    chmod 0755 /usr/local/bin/monolith; \
    monolith --version; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# yt-dlp 固定版本（升级引擎=升级镜像，docs/02 §8）。
# 放在最后：层是链式的，改这一层只会让**它之后**的层失效——
# yt-dlp 是发版时最常升级的引擎（单文件 3MB、5 秒），放末尾最省。
ARG YTDLP_VERSION=2026.10.21
RUN set -e; \
    touch /tmp/.ts; \
    curl -fsSL -o /usr/local/bin/yt-dlp \
      "https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp"; \
    chmod 0755 /usr/local/bin/yt-dlp; \
    yt-dlp --version; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# JS 运行时（quickjs-ng）：**免登录高画质的必要条件**（2026-10-29 实测）。
#
# 为什么必须有：yt-dlp 解析 YouTube 时靠 JS 解签名（nsig）。没有 JS 运行时，
# 它会退化成 _DEFAULT_JSLESS_CLIENTS = ('visionos',) —— **只剩 1 个 player
# client**；有运行时则是 _DEFAULT_CLIENTS = ('tv_samsung', 'visionos', 'web')
# —— 3 个。实测（容器内 yt-dlp --verbose）：
#
#   无运行时：[youtube] Downloading visionos player API JSON          ← 1 个
#   有运行时：[youtube] Downloading tv samsung player API JSON        ← 3 个
#                [youtube] Downloading visionos player API JSON
#
# client 少了 → 可用格式池变小 → 匿名下载拿不到高画质（tv_samsung 是
# 免登录能出高画质的主力 client）。yt-dlp 自己也警告：
# "YouTube extraction without a JS runtime has been deprecated, and some
# formats may be missing"。
#
# 为什么用 quickjs-ng 而不是官方推荐的 deno：
#   - deno 解压后 91MB，quickjs-ng 只有 2MB（镜像瘦身优先，见 v1.0.5 瘦身记录）；
#   - yt-dlp 的 EJS 只需要一个能跑 JS 的运行时，quickjs-ng 完全够用
#     （yt-dlp --verbose 显示 "JS runtimes: quickjs-ng-0.17.0"）；
#   - 二进制按架构取，amd64/arm64 都有官方 release。
#
# 放在 yt-dlp 之后：与 yt-dlp 同属「引擎」层，升级任一个都只重跑这一小段。
ARG QUICKJS_VERSION=0.17.0
RUN set -e; \
    touch /tmp/.ts; \
    case "${TARGETARCH}" in \
         amd64) QJS_ASSET=qjs-linux-x86_64 ;; \
         arm64) QJS_ASSET=qjs-linux-aarch64 ;; \
         *) echo "不支持的架构: ${TARGETARCH}"; exit 1 ;; \
    esac; \
    curl -fsSL -o /usr/local/bin/qjs \
         "https://github.com/quickjs-ng/quickjs/releases/download/v${QUICKJS_VERSION}/${QJS_ASSET}"; \
    chmod 0755 /usr/local/bin/qjs; \
    qjs --version; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

# 浣熊本体与 entrypoint 改用 bind mount + RUN 安装，不再用 COPY：COPY 会把
# 「构建时刻」写进文件与目录的 mtime（解包实测，内容完全相同的两次构建因
# mtime 漂移 digest 必变）；bind mount 不产生层内容，install 复制后由本层
# 标记归一收口，二进制内容本身已实测两次构建逐字节一致。
RUN --mount=type=bind,from=go-build,source=/out/raccoon,target=/mnt/raccoon \
    --mount=type=bind,source=backend/entrypoint.sh,target=/mnt/entrypoint.sh \
    set -e; \
    touch /tmp/.ts; \
    install -m 0755 /mnt/raccoon /usr/local/bin/raccoon; \
    install -m 0755 /mnt/entrypoint.sh /usr/local/bin/entrypoint.sh; \
    groupadd -g 1000 raccoon 2>/dev/null || true; \
    useradd --system --uid 1000 -g 1000 --create-home --home-dir /data raccoon 2>/dev/null || true; \
    # lastlog/faillog 的记录正文嵌登录时刻，useradd 每次写入都不同；清零即确定。
    truncate -s 0 /var/log/lastlog /var/log/faillog 2>/dev/null || true; \
    find / -xdev -newer /tmp/.ts -exec touch -h -d @946684800 {} + 2>/dev/null || true; \
    rm -f /tmp/.ts

WORKDIR /data
# 下载文件独立于数据目录：数据库/凭据/配置（/data）与视频文件（/downloads）分开挂载，
# 备份小体积的数据目录时不必背着媒体文件。路径由 env 锁定（设置页该项只读并标注来源），
# 挂载点由部署方决定——不挂载时文件落在容器可写层，容器删除即丢失，务必显式挂载。
ENV RACCOON_DATA_DIR=/data RACCOON_DOWNLOAD_DIR=/downloads RACCOON_SERVER_ADDR=:8530
EXPOSE 8530
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD curl -fsS http://127.0.0.1:8530/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
CMD ["/usr/local/bin/raccoon"]
