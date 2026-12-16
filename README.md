# tg-finish · TG 频道完结收尾

监控 Telegram 资源频道的「完结」消息，解析影片分类/名称/年份/TMDB ID，比对 115 网盘本地库，
对已完结的片子生成归档与清理计划；转存与删除默认只出清单、不动手。

仓库：`https://github.com/Desire5864/tg-finish`（private）

部署：Docker Compose，容器 `tg-finish`，端口映射 `8897:8897`，状态页 `http://<NAS-IP>:8897/`。
容器内访问宿主的 NanShare（8115）与 CloudDrive2（19798）走 `host.docker.internal`。

---

## 1. 已验证的能力（2026-12-13 实测）

| 环节 | 状态 | 实测证据 |
|---|---|---|
| TG 账号复用 | ✅ | 复用 NanShare 已登录账号（`tg_5b4e04b5`，Wolffy），session 直连成功 |
| 频道监听 | ✅ | 轮询「剧迷115影视完结频道（私有）」`-1004322674194`，每 180s 拉最新 80 条，游标落库防重复（爱影频道已移除） |
| 消息解析 | ✅ | `🎥 国产剧: 疾风劲草 (2026) {tmdb-300451}` → 分类/名称/年份/TMDB/季集/体积/评分全字段 |
| 完结判定 | ✅ | **以 TG 频道的完结标记为准**（`S01E01-E21 · 完结`），TMDB 状态常滞后只作证据；判定前先过分类白名单 + 类型黑名单 |
| 本地库检索 | ✅ | `/CloudNAS/CloudDrive/115open/Emby` 扫出 **910** 个条目，按 `{tmdb-ID}` 精确匹配 |
| 完结包取链接 | ✅ | 「📥 领取资源」按钮指向 `@gimy115_user_bot?start=claim_xxx`，发 `/start claim_xxx` 后从回复里取 115 正文链接，结果发到「剧迷Gimy｜会员中心」；带本地缓存，同一 claim 只领一次 |
| 分类过滤 | ✅ 可勾选 | 状态页「分类筛选」卡片，勾收录/排除，保存后写库即时生效（DB 优先于 config.yaml）；不在白名单的消息只入库、不判定、不领取 |
| 归档计划 | ✅ | 自动生成 `/Emby/<分类>/<名称 (年份) {tmdb-ID}>` 目标路径 |
| 转存再分享 | ✅ 实测通过 | `POST /api/strm/share/submit {content, enable_reshare:true, path_index}`。345397 实测：13.05 秒完成，转存 + 生成 4 个 strm 到 `/movie_strm/share_strm/纪录片/纪录片剧集/一支叫西班牙的球队：世界冠军 (2026) {tmdb-345397}/`，直链 302 有效（`/api/share115/swll03n3fwj/...`） |
| 分享目录映射 | ✅ | 面板「STRM 生成目录」13 项，按**目录名**匹配取 `path_index`（不硬编码索引，面板调整顺序也不会错） |
| 清理计划 | ✅ | dry-run 统计体积，含**集数保护**：本地 1/15 集的《傲风》被拒绝，不删 |
| 状态页 | ✅ | `http://192.168.3.36:8897/`，KPI / 条目 / 消息 / 动作日志，15s 自刷新 |

当前库里：4 条消息、3 个条目（剧迷频道 12-12 之后），已判定完结 2 个。本地库索引 910 条。

剧迷完结频道近 300 条的分类分布（实测，用于确定白名单）：

| 分类 | 消息 | 其中完结 | | 分类 | 消息 | 其中完结 |
|---|---|---|---|---|---|---|
| 外语电影 | 68 | 0 | | 国漫 | 10 | 9 |
| 欧美剧 | 60 | 60 | | 日韩泰电影 | 10 | 0 |
| 纪录片 | 33 | 13 | | 日漫 | 9 | 8 |
| 华语电影 | 26 | 0 | | 综艺 | 9 | 8 |
| 国产剧 | 21 | 21 | | 泰印剧 | 9 | 9 |
| 国产短剧 | 14 | 14 | | 日剧 | 8 | 7 |
| 动画电影 | 14 | 0 | | 韩剧 | 5 | 5 |
|  |  |  | | 儿童 | 3 | 3 |

当前白名单（按你的口径，只留 8 类）：**国产剧 / 纪录片 / 日漫 / 日番 / 国漫 / 欧美漫 / 儿童 / 综艺**，黑名单为空。
其中 TG 侧「儿童」对应本地「少儿」目录。电影类不会自动判完结（消息里没有完结标记）。

## 2. 开关状态

| 项 | 默认 | 说明 |
|---|---|---|
| 真实转存 | `transfer.enabled: true` `dry_run: false` | 已开启。实测：324799 非你之物 提交→「转存再分享」→ strm 落到 `电视剧/国产剧1`；345397 → `纪录片/纪录片剧集` |
| 再分享 STRM | `transfer.reshare.enabled: false` | `/api/strm/share/submit {content,enable_reshare,path_index}` 参数语义未实测，暂不启用 |
| 真实删除 | `cleanup.enabled: false` | 删除 115 实体文件不可逆，先长期 dry-run |
| TG 实时事件 | `tg.listen: false` | Telethon 事件注册在本环境会卡住，改用 180s 轮询；完结消息时效性足够 |

**当前没有任何一步在未确认的情况下改过网盘文件。**

## 3. 目录与文件

```
/vol1/1000/docker/tg-finish/
├── app/                 # 服务代码
│   ├── main.py          # 入口：状态页 + 监听 + 定时任务
│   ├── tglistener.py    # Telethon 轮询与游标
│   ├── parser.py        # 频道消息 / 按钮解析
│   ├── linkbot.py       # 向 @ayclub_bot 换取 115 链接（带缓存）
│   ├── tmdb.py          # TMDB 查询与完结判定
│   ├── library.py       # 115 库扫描、集数统计、目标路径
│   ├── pipeline.py      # 编排：判定 → 比对 → 归档/转存/清理计划
│   ├── cleanup.py       # 白名单删除（默认 dry-run）
│   ├── transfer.py      # 转存适配层（默认 none）
│   ├── store.py         # SQLite
│   └── web.py           # 状态页
├── data/
│   ├── config.yaml      # 运行配置（改这里）
│   ├── secret.env       # 凭据（600，勿外传）
│   ├── state.db         # 消息/条目/动作/库索引
│   ├── link_cache.json  # 已换取的 115 链接缓存
│   └── tg.session       # 复用的 Telegram 登录态
├── backfill.py          # 一次性回填：搜频道「完结」消息跑全链路
├── docker-compose.yml
└── Dockerfile
```

## 4. 状态页（侧边栏分页）

`http://192.168.3.36:8897/`，左侧导航六个页面（窄屏自动变顶部标签）：

| 页面 | 内容 |
|---|---|
| 概览 | KPI（消息/条目/本地库/已完结）+ 最近动作（已过滤库扫描等噪声） |
| 分类与映射 | 单栏勾选，行内显示 STRM 生成目录与本地归档；未配置禁勾 |
| 转存记录 | 按天查询当天完成的转存再分享 |
| 完结判定 | 12 列：标题 / 时间 / 年份 / TMDB / 季集 / 规格 / 文件 / 大小 / 分类 / 网盘源文件 / 分享 / 状态。状态列正常只显示「已完结」，异常显示具体原因；需要手动删源时「清理」按钮出现在状态列右侧（自动清理已覆盖常规场景，此按钮仅作补救） |
| 分享有效性巡检 | 115 会因违规取消分享。后台每 30 分钟批量校验到期链接（单条 6 小时复检一次），调 `webapi.115.com/share/snap` 判断，失效标红「已失效」并附服务端原文；有效显示「已分享」可点击打开 |
| 消息 | 频道最近抓取 |
| 动作日志 | 判定/转存/清理全量记录 |

- **KPI**：消息 / 条目 / 本地库 / 已完结
- **监控分类与目录映射**：单栏勾选，勾上=监控并处理；同一行直接显示该分类的「STRM 生成目录」和「本地归档目录」
  - 未配置映射的分类显示红色「未配置」，勾选框禁用
  - 顶部开关「隐藏未配置映射的分类」，状态记在浏览器本地
  - 保存即写库并改内存配置，无需重启
- **完结判定与动作**、**最近消息**、**动作日志**：15 秒自刷新

## 5. 部署

```bash
git clone https://github.com/Desire5864/tg-finish.git
cd tg-finish
cp secret.env.example secret.env    # 填 TG / TMDB / NanShare / CD2 凭据
mkdir -p data
cp config.example.yaml data/config.yaml   # 按需改频道、分类白名单、目录映射
docker compose up -d --build
```

`docker-compose.yml` 关键项：

```yaml
ports:
  - "8897:8897"                 # 状态页
extra_hosts:
  - "host.docker.internal:host-gateway"   # 容器内访问宿主上的 NanShare / CD2
volumes:
  - ./data:/data                # 配置、SQLite、session、链接缓存
  - /path/to/CloudNAS:/CloudNAS # CD2 挂载的 115 目录（清理/归档需要）
  - /path/to/media:/media       # Symedia 的 strm 根（仅用于提示；同步删除由 SA 做）
```

改了代码后：`docker build -t tg-finish:1.0.0 . && docker compose up -d --force-recreate`。
BuildKit 若因镜像源鉴权失败，用 `DOCKER_BUILDKIT=0 docker build -t tg-finish:1.0.0 .`。

## 6. 常用操作

```bash
cd /vol1/1000/docker/tg-finish

# 看运行状态
docker ps --filter name=tg-finish
docker logs --tail 50 tg-finish
curl -s http://127.0.0.1:8897/api/stats

# 改配置后生效
vi data/config.yaml
docker compose restart

# 重新扫描本地库（也可点状态页，或等每小时自动）
curl -X POST http://127.0.0.1:8897/api/scan

# 手动判定某部片
curl -X POST "http://127.0.0.1:8897/api/judge?tmdb=300451"

# 清理清单（只出清单）
curl "http://127.0.0.1:8897/api/cleanup/plan?tmdb=300451,292044"

# 回填频道历史完结消息
docker run --rm --network host \
  -v /vol1/1000/docker/tg-finish:/code \
  -v /vol1/1000/docker/tg-finish/data:/data \
  -v /vol1/1000/CloudNAS:/CloudNAS \
  --env-file secret.env -e CONFIG_PATH=/data/config.yaml -e LIMIT=15 \
  tg-finish:1.0.0 python /code/backfill.py
```

## 7. 转存再分享怎么工作

面板的「STRM 生成目录」13 项就是"对应文件夹"，`path_index` 指向其中一项：

| 分类 | 目录名 | index | | 分类 | 目录名 | index |
|---|---|---|---|---|---|---|
| 国产剧 | 国产剧1 | 0 | | 日番 | 日番 | 6 |
| 欧美剧 | 欧美剧 | 1 | | 日漫 | **日番** | 6 |
| 日剧/韩剧/泰印剧 | 日韩剧 | 2 | | 纪录片 | 纪录片剧集 | 8 |
| 欧美漫 | 欧美漫 | 3 | | 特摄剧 | 特摄剧剧集 | 9 |
| 国漫 | 国漫 | 4 | | 综艺 | 综艺 | 10 |
| 少儿 | 少儿 | 5 | | 哔哩哔哩 | 哔哩哔哩 | 11 |
|  |  |  | | 洗版 | 洗版 | 12 |

调用链：`submit(content=115链接, enable_reshare=true, path_index=N)` → NanShare 转存到自己的 115 → 用自己的分享生成 STRM → 落到对应目录 → 清理临时文件夹 → TG 推送。

实测观察：115 网盘上不保留独立实体目录（临时副本被 NanShare 清理），strm 指向自己的分享直链，所以这部分不额外占可见空间。若要保留实体副本到分类目录，把 `transfer.strategy` 改成 `transfer`（走 `POST /api/discover/tg/transfer` + `target_cid`）。

## 8. 关键配置

`data/config.yaml`：

```yaml
tg:
  channels: [-1004322674194]   # 剧迷115影视完结频道（私有）
  channel_bots:                # 频道 -> 领取机器人
    "-1004322674194": gimy115_user_bot
  poll_interval: 180           # 轮询秒数
  history_limit: 80            # 每次拉取条数

library:
  root: /CloudNAS/CloudDrive/115open/Emby
  hot_dir: 正在热更
  category_map:                # 频道分类 -> 归档目录
    国产剧: 电视剧/国产剧
    欧美剧: 电视剧/欧美剧
    日韩剧: 电视剧/日韩剧
    综艺: 综艺
    国漫: 动漫/国漫
    日漫: 动漫/日漫
    日番: 日番

finish:
  include_categories:          # 白名单：非空时只处理这些分类
    - 国产剧
    - 欧美剧
    - 日剧
    - 韩剧
    - 泰印剧
    - 日漫
    - 国漫
    - 纪录片
  exclude_categories: [综艺, 国产短剧, 儿童]
  require_keyword: true        # 必须带「完结」
  require_tmdb_ended: true     # TMDB 必须 Ended
  allow_episode_complete: true # 或集数已齐

transfer:
  enabled: false               # 改 true 才会真转存
  dry_run: true
  api:
    transfer_path: ""          # 待填 NanShare 转存端点

cleanup:
  enabled: false               # 改 true 才会真删
  dry_run: true
  allow_prefix: /CloudNAS/CloudDrive/115open/Emby   # 唯一允许删除的根
  require_complete: true       # 本地集数不足 TMDB 集数时拒绝删除
  max_per_run: 10
```

## 9. 清理源文件与记录

**清理**：默认自动。转存/分享入库成功、过 2 小时缓冲期后，`archived` 状态的条目会被自动删除网盘源文件。
状态页「完结判定」里仍保留「清理」按钮可手动立即删。

```yaml
cleanup:
  auto: true                 # 关掉就只留手动按钮
  auto_delay_minutes: 120    # 缓冲期：给 NanShare 转存与 Symedia 整理留余量
  require_archived: true     # 只删已转存的，未转存的一律不碰
  backend: cd2               # CD2 gRPC DeleteFile → 115 回收站，可恢复
```

自动删除失败（路径不在白名单、目录不存在、集数不全）会写 `auto_failed` 标记并停止重试，
不会每 30 秒刷一次日志。

- 删除走 CD2 gRPC `DeleteFile`，115 侧进回收站（`DeleteFilePermanently` 仅阿里云盘支持，
  对 115 不适用），删完网盘空间释放且可恢复
- **本地 strm 不归本程序删**：CD2 已配置「通知 Symedia」，删除源文件后 SA 侧同步移除对应
  strm 目录。`cleanup.strm_roots` 只在清理计划里提示会同步删哪些目录，程序不执行删除
- 实测：`不为人知的故事 (2026) {tmdb-292044}` 21 集 95.79GB → 转存再分享成功 → 缓冲期（现为 2 小时）后删除源文件，
  条目状态变 `cleaned`

**删除走哪条路**：`cleanup.backend`

| 值 | 行为 |
|---|---|
| `cd2`（默认） | CD2 gRPC `DeleteFile(path)` → 115 回收站，可恢复；失败或未就绪时**保留源文件并记 `failed`**，不回退 |
| `fuse` | 挂载点 `shutil.rmtree`，POSIX unlink，**永久删除**，仅调试用 |

CD2 gRPC 已实测：`GetSystemInfo` 免认证可用（返回 `version=1, user=zhan***.com`）；
`DeleteFile(FileRequest{path})` 需要 `authorization: Bearer <token>`，无 token 返回 `UNAUTHENTICATED`。
token 可由面板创建 API Token，或用 `GetToken(用户名, 密码)` 换取。
启用方式：`data/secret.env` 写 `CD2_ADDR=127.0.0.1:19798` 与 `CD2_TOKEN=<token>`，
config 里 `cleanup.backend: cd2`，重启即可；`cd2_path_prefix` 负责把 `/CloudNAS/CloudDrive`
剥成 CD2 视角的 `/115open/...`。

**记录**：状态页「转存记录（按天查询）」，选日期看当天每部片的分类、标题、落点目录、结果。

**集数以 Emby 为准**：`app/emby.py` 按 TMDB id 找到该剧的 Series，取
`/emby/Shows/{id}/Episodes`，并用 Path 映射（`library.strm_map`：
`/movie_strm/share_strm` → 容器内 `/strm`）确认文件真实存在，得到「实际有多少集」。

数本地目录文件会漏：一部剧的两季常分散在不同 strm 目录（如 S01 在 `国产剧1`、
S02 在另一个目录），单看一个目录会得出「集数不全」的错误结论——
《飞常日志》就因此被误判过（实际 Emby 20/20，目录只有 10）。

服务端点与密钥放 `secret.env` 的 `EMBY_URL` / `EMBY_KEY`；查不到时自动退回目录计数。

**集数以 Emby 为准**：`app/emby.py` 按 TMDB id 找到该剧 Series，取
`/emby/Shows/{id}/Episodes`，把 Path 映射到容器路径（`library.strm_map`：
`/movie_strm/share_strm` → `/strm`）后只统计真实存在的集数。

为什么不数目录文件：一部剧的两季常分散在不同 strm 目录（S01 在 `国产剧1`、
S02 在别处），单看一个目录会得出「集数不全」的错误结论——《飞常日志》就因此被
误判过（Emby 实际 20/20，本地目录只有 10）。取不到 Emby 时自动退回目录计数。
端点与密钥放 `secret.env` 的 `EMBY_URL` / `EMBY_KEY`。

判定以 TG 频道的完结标记为准（`message_ended`），TMDB 状态只作证据记录。
TMDB 的 status 常滞后几天（剧已播完仍显示 Returning Series），集数也常把多季合并，
不再作为前置条件。

**监控起始时间**：`tg.start_from: "2026-12-14T08:00:00+08:00"`，早于该时间的消息直接跳过
（不入库、不判定、不领取），避免把频道历史全部重跑一遍。留空则不限。

## 10. 安全边界

**接口鉴权**：`app.auth_token` 为空时，只有局域网/本机可以访问（`ipaddress.is_private`
判断客户端 IP），外网请求一律 403；填了 token 则要求 `?token=` 或 `X-Token` 头。

**删除的四道闸**：

| 闸 | 作用 | 位置 |
|---|---|---|
| 状态闸 | 只允许 `archived`（已转存再分享）或 `cleaned`；`finished` 但没转存的直接拒 | `cleanup.require_archived` |
| 路径闸 | 真实路径必须在 `allow_prefix` 之下；**前缀为空时整条链拒绝**（防止 `realpath("")` 退化成当前目录） | `Cleaner.allowed` |
| 命名闸 | 目录名必须是 `名称 (年份) {tmdb-ID}` | `library.parse_dir_name` |
| 集数闸 | 本地集数 < TMDB 集数时拒绝 | `cleanup.require_complete` |

**其它**：凭据只在 `secret.env`（600），不进仓库；`.gitignore` 排除 `data/`、`secret.env`；
日志不打印 token/密码/分享链接以外的敏感值。


1. 删除只允许发生在 `/CloudNAS/CloudDrive/115open/Emby` 之下，且目录名必须是 `名称 (年份) {tmdb-ID}` 形态。
2. 集数不足（本地 < TMDB）一律拒绝删除。
3. 单次最多删 10 个，逐个写 `actions` 日志。
4. 凭据只在 `secret.env`（600），不进代码、不进日志、不进记忆。
5. 换取 bot 链接有缓存，同一 `start` 参数只请求一次（会扣 bot 剩余次数，当前约 996）。

## 11. 下一步

- **开转存**：`transfer.enabled: true`、`transfer.dry_run: false`，`docker compose restart`。已实测的接口是 `POST /api/discover/tg/transfer`，目标目录由 `library.category_map` 推导并自动创建。
- **开删除**：先跑一周 dry-run 对照状态页清单，再 `cleanup.enabled: true`。
- **归档执行**：目前只产出 `archive_plan`（从 `正在热更` 移到分类目录）。移动可用 CD2 的 `mv` 或 NanShare 的整理任务，需要你确认目录结构后再开。
