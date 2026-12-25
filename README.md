# tg-finish · TG 频道完结收尾（Go 版）

监听 TG 完结频道 → 判定完结 → 「转存再分享」拿 115 分享链接 → 延迟（默认 2 小时）后通过 CD2 gRPC 删除网盘源文件（进 115 回收站）。
单二进制、纯 Go（无 CGO），SQLite 状态库，自带状态页 `http://<NAS>:8897/`。

仓库：`https://github.com/Desire5864/tg-finish`（private）

## 口径

- **以 TG 完结频道为准**：消息标「完结」即认完结（`message_ended`）；TMDB status 常滞后，只作证据。
- **集数以 Emby 为准**：按 TMDB id 匹配 Series → 取剧集 → 校验 strm 文件真实存在；取不到才回落目录计数。
- **分类/类型闸**：`finish.include_categories` 白名单、`exclude_genres` 黑名单；定时/手动判定同样过闸。
- **纪录片只收剧集**：消息首行 `[电影]` 或 TMDB 链接为 `/movie/` 的「纪录片」直接跳过（入库消息但不建条目，判定闸返回 `documentary_movie`）。
- **ED2K 链接不转存**：bot 回复/正文/按钮是 `telegra.ph`、`telegraph.ph` 或 `ed2k://`（这类页面放 ed2k 资源，不是 115 分享）时跳过转存：`watching`/`finished` 条目标 `skipped` / 备注 `ed2k_skip`，日志 `transfer_plan` 结果 `ed2k_skip`；其它非 115 链接标 `not_115_share`。**已 `archived` / `cleaned` 的条目不会被覆盖主状态**，不会因此退出自动清理。
- **转存再分享**：`transfer.strategy: reshare`，调 NanShare `/api/strm/share/submit`；本地已有副本也照样执行（`always_reshare`）。
- **删源**：`cleanup.auto_delay_minutes: 120`（转存入库后等 2 小时），走 CD2 `DeleteFile`（115 回收站可恢复）；CD2 未就绪/失败时保留源文件，不回退永久删除。
- **两道等待保护**：`归档/自动推送`、`归档/整理` 里还有该剧文件（`wait_archive`），或源目录 20 分钟内有变动（`quiet_minutes`）→ 先不删。
- **本地 strm 不归本程序删**：CD2 删除后通知 Symedia 同步删；程序只在清理计划里提示 `strm_roots`。
- **分享巡检**：每 30 分钟查一批到期的 115 分享（`webapi.115.com/share/snap`）；状态页只显示「长期 / 违规 / —」。
- `no_source`（当时库索引没扫到）在 `library_cache` 收录该 tmdb 后允许重试；`auto_failed` 冷却 15 分钟后自动重试，不再永久放弃。判完结但转存失败的 `finished` 条目冷却 15 分钟以上，在每次完结巡检时自动重试转存。
- **编辑消息感知**：轮询历史窗口内已入库且 `EditDate` 非空的消息，若原文变化（如「热更」改成「完结」或改链接）会自动更新入库并重新判定。

## 目录

```
main.go        入口（常驻 / login / health）
config.go      YAML + 环境变量配置（默认值内嵌）
store.go       SQLite（modernc.org/sqlite，WAL）
parser.go      频道消息解析（爱影 / 剧迷 Gimy 两种格式）
tmdb.go        TMDB 查询与完结判定
library.go     本地媒体库扫描、集数统计、目标路径
emby.go        Emby 集数校验
transfer.go    NanShare 适配（登录/建目录/转存/再分享）
sharecheck.go  115 分享有效性巡检
cd2.go         CD2 gRPC（raw protobuf + grpc-go，无 protoc 依赖）
cleanup.go     源目录清理（白名单/前缀校验/计划/执行）
pipeline.go    编排：消息 → 判定 → 转存 → 自动清理 → 巡检
tg.go          gotd/td MTProto 客户端：轮询、bot 换链、通知、交互登录
web.go         状态页 + JSON API（web/index.html 内嵌）
app_test.go    回归测试（go test ./...）
```

## 构建与部署（NAS Docker）

NAS 上多阶段 `DOCKER_BUILDKIT=0 docker build` 会报 `COPY --from=build: No such image`，所以拆成两步：

```bash
cd /vol1/1000/docker/tg-finish

# 1) 用 golang 镜像编译出 Linux 二进制（模块/构建缓存挂到宿主机复用）
docker run --rm -v /vol1/1000/docker/tg-finish:/src -w /src \
  -v /vol1/1000/docker/gomodcache:/go/pkg/mod \
  -v /vol1/1000/docker/gobuildcache:/root/.cache/go-build \
  -e GOPROXY=https://goproxy.cn,direct -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 \
  golang:1.26-alpine sh -c "go build -trimpath -ldflags='-s -w' -o tg-finish-linux ."

# 2) 打运行镜像（Dockerfile 只做 COPY 到 alpine:3.20）
DOCKER_BUILDKIT=0 docker build -q -t tg-finish:1.0.0 .
docker compose up -d --force-recreate
```

`docker-compose.yml`：`network_mode: host`，挂载 `./data:/data`、`/vol1/1000/CloudNAS:/CloudNAS`、`/vol1/1000/media:/media`、`/vol1/1000/movie_strm/share_strm:/strm:ro`、`/vol1/1000/docker/nanshare/config:/seed:ro`。

运行时镜像 `alpine:3.20`（含 ca-certificates、tzdata）+ 单个静态二进制；实测约 121MB 镜像、常驻内存约 9MB。

## 配置

`/data/config.yaml`（挂载自 `./data/config.yaml`），示例见 `config.example.yaml`。

- 敏感值只从环境变量读（`secret.env`）：`TG_API_ID`、`TG_API_HASH`、`TG_PROXY`、`TMDB_API_KEY`、`NS_USER`、`NS_PASS`、`CD2_ADDR`、`CD2_TOKEN`、`EMBY_URL`、`EMBY_KEY`
- `CONFIG_PATH`（默认 `/data/config.yaml`），`PORT` 可覆盖 `app.port`
- 分类筛选以状态页保存为准（DB `kv` 优先于 yaml）

## TG 会话

- 旧版 Telethon 的 `tg.session`（SQLite）启动时会自动迁移为 gotd JSON 会话（原文件备份为 `tg.session.telethon.bak`），同一 auth_key 可直接复用。
- 若会话失效/需要重新登录：

```bash
docker exec -it tg-finish /app/tg-finish login
# 依次输入：手机号（+86...）、Telegram 验证码、两步验证密码（如有）
```

- 未授权时监听记录 `TG session 未授权` 并每 300 秒重试；状态页仍可用。

## 状态页 API

`GET /healthz`（免鉴权健康检查）、`/api/stats`、`/api/items?days=N|date=YYYY-MM-DD`（不传参数默认 `days=1` 只返回当天；显式 `?days=0` 查全部）、`/api/messages`、`/api/categories`、`/api/records?date=`、`/api/actions`、`/api/cleanup/plan?tmdb=`

`POST /api/scan`、`/api/judge?tmdb=`（后台 202）、`/api/categories`、`/api/cleanup/execute`（支持 JSON body `{"tmdb":123}` 或 `?tmdb=`）

安全约束：
- `POST` 一律要求 `Content-Type: application/json`；带 `Origin` / `Sec-Fetch-Site` 时必须是同源（`Sec-Fetch-Site` 不允许 `cross-site`/`same-site`），防止跨站表单 CSRF。
- `app.auth_token`（或环境变量 `AUTH_TOKEN`）为空时仅允许局域网/本机访问；非空时要求请求头 `X-Token: <token>`、`Authorization: Bearer <token>`（兼容 `?token=`）。状态页前端自动把 URL 里的 `?token=` 转为 `X-Token` 头并从地址栏移除。

## 测试

```bash
go test ./...
```

覆盖：解析（Gimy/经典格式、简介「完结」不误判、emoji UTF-16 偏移）、清理前缀/越界/标题 `/`、`daily_records` 取最新、WAL、`archived_before` 缓冲期、待归档与近期变动保护、CD2 未就绪不删、TG 标完结口径。
