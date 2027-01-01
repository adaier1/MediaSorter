# MediaSorter — 影视整理服务

基于 **Go** 的影视文件自动整理服务：扫描本地 / WebDAV / SMB 存储中的视频文件，
用我自己训练的 **AI 识别小模型** 识别文件名中的片名、季集、分辨率等信息（只要不是太离谱的名称都能识别），
按规则归档到媒体库，并把**重名文件转移到指定文件夹**，支持 **Docker** 一键部署。

## 功能特性

- **AI 文件名识别（CPU）**：内置我自己训练的 CPU 推理小模型（字符级 BERT，BIO 序列标注：片名 / 季 / 集 / 分辨率 / 来源 / 发布组），不像别的项目那样调用 API 大模型来识别——大炮打蚊子，还浪费钱；模型缺失时自动降级到内置规则解析器，服务始终可用。
- **目录名补片名**：文件名没有片名、乱码或只有序号（如 `001.mkv`）时，自动从文件所在文件夹向上最多读取 3 层目录名确定片名；默认启用，可在 WebUI「识别设置 → 目录名补片名」中调整层数或关闭，保存后即时生效。
- **TMDB 片名校验与中文化**：提取片名后先查 The Movie Database，命中才继续整理、未命中则跳过该文件；英文片名可以选择自动替换为 TMDB 的中文字译名（可在 WebUI「识别设置 → TMDB」中自行填写 API Key，保存后无需重启即可生效）。如果没有配置 TMDB，则无法使用校验和替换功能，按模型识别出的名称直接重命名。
- **多存储后端**：本地目录、WebDAV、SMB（NTLM 认证），可混合添加。
- **自动扫描**：递归遍历存储中的视频文件（mkv/mp4/avi/ts/...），建立重名索引。
- **扫描 / 解析缓存（SQLite）**：持久化文件扫描指纹与 AI 解析结果；未变化且上次已完成整理的文件直接跳过，相同输入与模型版本直接复用结构化解析结果，模型 / tokenizer / labels 变化自动换用新键，缓存故障自动降级原有流程，详见[扫描与解析缓存](#扫描与解析缓存sqlite)。
- **WebDAV / SMB 元数据缓存**：持久化远程文件属性（大小 / 修改时间 / ETag）并减少重复 Stat / List 请求；远端短暂不可用时只读 Stat 可用缓存降级，完整遍历始终以真实远端为准，详见[扫描与解析缓存](#扫描与解析缓存sqlite)。
- **重名转移**：按「规范化标题 + SxxExx（剧集）/ 标题 + 年份（电影）」识别重复，
  保留最新一份，其余移动到重名文件夹（可配置 move / skip / overwrite）。
- **规则归档**：按标题、年份、分辨率、类型（电影/剧集）匹配规则，
  目标路径支持模板变量，剧集自动落入 `Title/Season N/` 目录结构。
- **定时任务**：支持「每天定时触发」与「间隔触发」；整理任务绑定一条整理规则，**预扫描任务**只遍历更新缓存、不移动文件，防重入，可随时启停或编辑。
- **系统日志**：记录文件整理动作与关键系统事件（启动、扫描、规则/定时任务变更等），持久化保留最近 500 条，超出后自动删除最旧记录。
- **现代 WebUI**：单页应用，苹果风格浅色 / 深色双主题（右上角一键切换），无需任何前端框架，覆盖总览 / 存储 / 整理规则 / 定时任务 / 识别设置 / 缓存设置 / 日志 / 设置。
- **登录鉴权**：打开页面先登录（默认 `admin` / `admin123`），账号密码可在「设置」页直接修改；密码以 bcrypt 哈希存储，详见[登录与安全](#登录与安全)。

## 界面截图

| 登录 | 识别设置 |
| --- | --- |
| ![登录](docs/screenshots/01-login.png) | ![识别设置](docs/screenshots/06-ai-settings.png) |

| 定时任务 | 系统日志 |
| --- | --- |
| ![定时任务](docs/screenshots/05-schedule.png) | ![日志](docs/screenshots/07-logs.png) |

| 缓存设置 | 设置（登录账号） |
| --- | --- |
| ![缓存设置](docs/screenshots/11-cache-settings.png) | ![设置](docs/screenshots/08-login-settings.png) |

| 总览 · 缓存管理 |
| --- |
| ![总览缓存管理](docs/screenshots/12-dashboard-cache.png) |

| 登录页（深色主题） |
| --- |
| ![深色登录](docs/screenshots/10-login-dark.png) |

> 总览、存储、整理规则页的截图因包含真实媒体库数据与服务器地址，未随仓库发布。

## 整理规则与模板

规则匹配条件：标题关键词、年份范围、最低分辨率、类型（电影/剧集）。
目标路径 `move_to` 支持模板变量：

| 变量 | 含义 |
| --- | --- |
| `{{title}}` | 片名 |
| `{{year}}` | 年份 |
| `{{season}}` | 季号 |
| `{{episode}}` | 集号 |
| `{{resolution}}` | 分辨率 |
| `{{ext}}` | 扩展名 |
| `{{name}}` | 原始文件名 |
| `{{data_dir}}` | 数据目录绝对路径 |
| `{{type}}` | 英文类型（movie / episode） |
| `{{media_type}}` | 中文类型（电影 / 剧集） |
| `{{tmdb_id}}` | TMDB 作品 ID（需启用 TMDB 片名校验；未启用或未命中时为空） |

- **电影 · 自动创建文件夹（`dir_template_movie`）**：仅对识别为电影的文件生效，未设置或留空时默认 `{{title}}({{year}}){{{tmdb_id}}}`。
- **剧集 · 自动创建文件夹（`dir_template_episode`）**：仅对识别为剧集的文件生效，未设置或留空时默认 `{{title}}({{year}}){{{tmdb_id}}}/season {{season}}`。
- **电影 · 文件名模板（`name_template_movie`）**：仅对电影生效，未设置或留空时默认 `{{title}}({{year}})`（扩展名自动保留）。
- **剧集 · 文件名模板（`name_template_episode`）**：仅对剧集生效，未设置或留空时默认 `{{title}}.S{{season}}E{{episode}}`（扩展名自动保留）。
- **目录模板只有显式写 `/` 才会创建多级文件夹**：`{{title}}/{{year}}/{{tmdb_id}}` 建 3 层，`{{title}}{{year}}{{tmdb_id}}` 拼成同一层（如 `寒战2012137409`），不会自动按变量拆目录。
- **文件名模板中的 `/`（及 `\`）一律忽略**：模板里写 `{{title}}/{{year}}` 只会得到 `片名年份.ext`，不会创建子目录。
- 取值优先级：电影/剧集专用字段 → 旧配置中的通用 `dir_template` / `name_template`（兼容回退）→ 内置默认模板。在 WebUI 保存一次规则后会自动迁移到对应专用字段。

示例：

- **电影**：目录模板 `{{title}}({{year}}){{{tmdb_id}}}`、文件名模板 `{{title}}({{year}})`
  → `骆小海(2012){137409}/骆小海(2012).mp4`
- **剧集**：目录模板 `{{title}}/season {{season}}`、文件名模板 `{{title}}S{{season}}E{{episode}}`
  → `骆小海/season 02/骆小海S02E02.mp4`

若希望目录或文件名带上 TMDB ID，可在「目录模板」/「文件名模板」中点击 `{{tmdb_id}}` 变量插入，
例如剧集目录模板 `{{title}} [tmdb={{tmdb_id}}]/Season {{season}}`、文件名模板 `{{title}} - {{season}}{{episode}} [{{tmdb_id}}]`。

重名处理 `duplicate_action`：`move`（移动到 `duplicate_to`）/ `skip`（跳过）/ `overwrite`（覆盖）。

WebUI「整理规则」操作列的眼睛图标可打开**整理计划预览**：只读扫描并套用该规则（含目录名补片名与 TMDB 校验），按 TMDB ID / 片名分组展示「原名 → 最终新名」与**归档路径（含目录模板生成的文件夹层级）**，不移动任何文件；「重新生成」刷新计划，「确认执行」按该规则正式启动扫描整理。编辑规则弹窗中的「预览效果」可直接预览未保存的模板草稿。
预览中每条记录的铅笔按钮为「修改识别出的片名」：手动填写片名后会以该片名重新查询 TMDB 并刷新预览，后续整理（目录/文件名模板、TMDB ID）均以手动片名为准且不会被 TMDB 译名覆盖；点击「确认执行」时同样携带这些手动片名生效。
TMDB 未命中的文件也会列出（标记「暂不整理」），点击其分组右侧的「重试」按钮即可修改片名并重新在 TMDB 中搜索校验，命中后自动回到待整理列表。

## 识别模型下载

项目自带我自训练的识别小模型 **MediaSorterV6A**（字符级 BERT 导出 ONNX，含 fp32 与 int8 量化两版及配套词表/标签），已随仓库发布在 `models/MediaSorterV6A/` 目录，可直接下载：

- 模型文件夹：<https://github.com/adaier1/MediaSorter/tree/main/models/MediaSorterV6A>
- `model.onnx`（fp32，约 19 MB）：<https://raw.githubusercontent.com/adaier1/MediaSorter/main/models/MediaSorterV6A/model.onnx>
- `model.int8.onnx`（int8 量化，约 4.8 MB）：<https://raw.githubusercontent.com/adaier1/MediaSorter/main/models/MediaSorterV6A/model.int8.onnx>
- `tokenizer.json` / `labels.json`（词表与 BIO 标签）：见上面模型文件夹

把 4 个文件放入宿主机 `./models/MediaSorterV6A/`（即 compose 挂载进容器的 `/models` 下的同名子目录），在 WebUI「识别设置 → 识别模型」中点「刷新模型目录」选择即可，保存并重启服务后生效；不提供模型时服务自动降级到内置规则解析器。

## 定时任务

在 WebUI「定时任务」中启用并填写 cron 表达式（标准 5 段，如 `0 3 * * *` 表示每天 03:00），
或调用 `POST/PUT /api/schedules`。支持「立即执行」与启停。

两类任务：

| 任务类型 | 说明 |
| --- | --- |
| **整理任务** | 绑定一条整理规则，到点按规则扫描并归档文件（原有行为，兼容旧配置） |
| **预扫描任务** | 遍历所选文件夹，提前填充文件扫描索引、AI 解析缓存与远程元数据缓存；**不移动、不重命名、不删除任何文件**，适合在整理任务前预热缓存 |

预扫描任务无需绑定规则；在「新建定时任务」弹窗中把任务类型切换为「预扫描」即可，并**必须通过目录选择器指定扫描范围**（存储 + 文件夹，如 `local-media:/电影`），避免全量遍历远程存储。列表「▶」按钮对该任务只预扫描所选范围；也可用 `POST /api/prescan {"scope":"storageID:路径"}` 手动触发。

## 快速开始（Docker）

### docker-compose.yml

```yaml
services:
  mediasorter:
    image: ghcr.io/adaier1/mediasorter:latest
    container_name: mediasorter
    restart: unless-stopped
    ports:
      - "8090:8090"
    environment:
      # 可选：旧版 API 访问令牌（X-Auth-Token / ?token=），作为登录之外的旁路凭证；WebUI 默认使用 admin/admin123 登录
      MEDIASORTER_TOKEN: ""
      # AI 推理 CPU 线程数（0=自动）
      MEDIASORTER_THREADS: "0"
      TZ: Asia/Shanghai
    volumes:
      # 应用数据目录
      - ./data:/data
      # 识别模型目录
      - ./models:/models
      # 本地媒体目录
      - ./media:/media
    healthcheck:
      test: ["CMD", "wget", "-qO-", "http://127.0.0.1:8090/api/health"]
      interval: 30s
      timeout: 5s
      retries: 3
      start_period: 10s
```

### 启动

```bash
# 拉取预构建镜像并启动
docker compose pull
docker compose up -d

# 查看日志
docker compose logs -f mediasorter
```

打开浏览器访问 **http://localhost:8090**，用默认账号 **admin / admin123** 登录即可使用 WebUI（建议尽快在「设置」页修改）。

### 预构建镜像（GitHub Actions）

仓库内置手动发布工作流 `.github/workflows/docker-publish.yml`：在仓库 **Actions** 页面选择「构建并推送 Docker 镜像」→ **Run workflow**，填写版本号（如 `v1.0.0`），即自动构建并推送到 GHCR，同时更新 `latest` 标签。

发布后的镜像：

- `ghcr.io/adaier1/mediasorter:<版本号>`
- `ghcr.io/adaier1/mediasorter:latest`

不想本地构建时可直接拉取运行（私有仓库需先 `docker login ghcr.io`）：

```bash
docker pull ghcr.io/adaier1/mediasorter:latest
```

`docker-compose.yml` 默认 `image: ghcr.io/adaier1/mediasorter:latest`，直接 `docker compose pull && docker compose up -d` 即用预构建镜像；需要本地构建时在 services 下加回 `build: .`，再执行 `docker compose up -d --build`（镜像架构为 linux/amd64，ARM 设备需自行本地构建）。

### 挂载目录

| 宿主机目录（默认） | 容器路径 | 说明 |
| --- | --- | --- |
| `./data` | `/data` | 应用数据：配置文件、系统日志、重名转移默认目录、SQLite 缓存库 `cache.db`（含 `-wal` / `-shm`），不存放媒体文件 |
| `./models` | `/models` | 识别模型目录：放置 `.onnx` 模型及词表/标签文件 |
| `./media` | `/media` | 本地媒体目录：整理规则的源目录与目标目录都在这里，读写挂载 |

三个目录在 `docker-compose.yml` 的 `volumes` 中分别映射、互不混用。需要整理本机已有媒体目录时，可把宿主机侧 `./media` 改为实际路径（例如 `D:/Media:/media`），容器内统一使用 `/media`。

容器启动时会自动检测 `/media` 目录并注册本地存储「本地媒体」（`id=local-media`，路径 `/media`），**无需在 WebUI 手动添加本地存储**。如果配置里已经存在指向 `/media` 的本地存储（例如已有的 `bendi`），不会重复添加。规则可直接引用这个本地存储的路径：例如 `local-media:/1` 对应宿主机 `./media/1`，`local-media:/2` 对应 `./media/2`。

### 环境变量

| 变量 | 说明 |
| --- | --- |
| `MEDIASORTER_TOKEN` | 可选：旧版 API 旁路令牌（`X-Auth-Token` 头 / `?token=` 查询参数），供脚本调用免登录；WebUI 使用账号密码登录，见[登录与安全](#登录与安全) |
| `MEDIASORTER_THREADS` | AI 推理 CPU 线程数（0 = 自动） |
| `MEDIASORTER_CONFIG` | 配置文件路径（默认 `/data/config.json`） |
| `MEDIASORTER_DATA` | 数据目录（默认 `/data`） |
| `TMDB_BASE_URL` | 可选，覆盖 TMDB API 地址（默认 `https://api.themoviedb.org/3`，可用于镜像或测试） |

## 扫描与解析缓存（SQLite）

文件扫描、AI 解析、TMDB 查询与远程元数据缓存共用同一个 SQLite 数据库（默认 `/data/cache.db`，位于持久化挂载目录）；左侧「识别设置」下方新增「**缓存设置**」页面，可配置开关、保存时间、容量与缺失确认，保存后立即生效：

| 模块 | 作用 |
| --- | --- |
| **File Scan Cache** | 记录每个文件的存储 ID、规范化相对路径、大小、修改时间、ETag、指纹、扫描状态、最近扫描批次；`scan_runs` 记录每个扫描批次的统计与结果；未变化且上次已完成整理的文件不再重复解析/整理 |
| **AI Parse Cache** | 持久化规则解析 / ONNX 解析的原始结构化结果 `MediaInfo`；缓存键 = SHA256(解析器版本 + 引擎类型 + 模型/规则指纹 + 标准化文件名 + 目录上下文指纹 + 解析配置指纹)；相同键的并发请求用 `singleflight` 合并 |
| **TMDB Cache** | 持久化整理 / 预览时 TMDB 成功命中的片名、年份、TMDB ID；缓存键 = SHA256(小写查询片名 + 媒体类型 + 年份线索 + 语言)。命中时直接复用且不请求 TMDB API，重启后仍有效；未找到与查询失败不缓存 |

### 默认配置

旧版 `config.json` 没有 `cache` 字段时自动采用以下默认值并写回完整配置，无需手动迁移：

```json
{
  "cache": {
    "enabled": true,
    "database_path": "/data/cache.db",
    "file_scan": {
      "enabled": true,
      "incremental": true,
      "persist": true,
      "verify_interval": 0,
      "detect_missing": true,
      "missing_retention_days": 0
    },
    "ai_parse": {
      "enabled": true,
      "persist": true,
      "cache_rule_parser": true,
      "cache_onnx_parser": true,
      "invalidate_on_model_change": true,
      "max_entries": 100000,
      "retention_days": 0
    },
    "tmdb": {
      "enabled": true,
      "persist": true
    }
  }
}
```

「缓存设置」页对应字段与生效方式：

| 分组 | 设置项 | 说明 |
| --- | --- | --- |
| 缓存系统 | 启用缓存系统 | 总开关；关闭后各类缓存都不参与，回退原有流程 |
| TMDB 缓存 | 启用 / 持久化 | 对应 `cache.tmdb`（默认均启用）；关闭后不使用也不写入持久化结果，回退 TMDB 原有查询与内存缓存 |
| 文件扫描缓存 | 启用 / 增量扫描 / 持久化 / 确认已删除文件 | 仅完整成功批次才确认 `missing`；关闭增量或持久化后重新检查全部文件 |
| 文件扫描缓存 | 强制完整核对间隔（小时） | 0 表示不按时间强制；到期后下轮扫描重新核对全部未变化文件（解析缓存仍可命中） |
| 文件扫描缓存 | 缺失记录保留天数 | 按最近更新时间清理已确认 `missing` 的扫描记录，0 表示永久保留；不影响在用的文件索引 |
| AI 解析缓存 | 启用 / 持久化 / 缓存规则解析 / 缓存 ONNX 推理 | ONNX 与规则解析结果隔离，互不混用 |
| AI 解析缓存 | 最大缓存记录数 | 对应 `max_entries`（0=不限制），超出时优先淘汰最久未使用的记录；不影响文件扫描索引 |
| AI 解析缓存 | 解析记录保存天数 | 胶囊分段选择 **30天 / 60天 / 90天 / 永久**，对应 `retention_days`（永久=0），按最后使用时间计算，保存设置、启动与后续解析时清理；旧配置中的自定义天数打开页面时就近归入档位（≤30→30、≤60→60、其余→90），保存后写回档位值 |
| WebDAV / SMB 元数据缓存 | 启用 / 持久化 / 元数据有效期（分钟） | 对应 `cache.metadata`（默认启用、3600 秒）；仅作用于远程存储，写入/改名/删除自动失效对应路径 |

每张设置卡片（缓存系统总开关、TMDB 缓存、文件扫描缓存、AI 解析缓存、WebDAV / SMB 元数据缓存）都有独立的保存按钮，只保存本卡片对应的配置段；`PUT /api/config` 的 `cache` 支持局部提交并合并到当前配置，未提交的段保持原值，旧版整段提交仍然兼容。保存后立即热更新缓存服务（开关、增量、引擎缓存下一轮生效；容量与保留天数立即清理过期记录）；负数或运行中修改数据库路径会被拒绝。`persist=false` 或 `enabled=false` 时除 TMDB 外的模块直接回退原有完整流程（本期不提供纯内存缓存）；TMDB 关闭时回退 TMDB 客户端原有的查询与内存缓存。

### 关键行为与安全边界

- **指纹**：`SHA256(storage_id + 规范化相对路径 + file_size + mod_time + etag)`，不读取视频内容做 SHA256；ETag 缺失用空值；本地 / SMB 无 ETag，WebDAV 从 PROPFIND 透传 `getetag`；大小 / 修改时间 / ETag 任一变化即重新处理；三项属性全部缺失时永不视为未变化。
- **只有完整成功的扫描批次才能确认缺失**：WebDAV 超时、SMB 断开、目录遍历失败、任务取消、整理失败等只把批次记为 `failed` / `cancelled` / `partial`，**不会**把历史记录标为 `missing`；`missing` 只针对本批次扫描的存储与路径前缀。
- **未变化不等于跳过未完成的整理**：只有指纹一致 + 上次 `completed`/`unchanged` + 整理上下文指纹一致才跳过；上次失败 / 待重试 / 演练 / 被预览排除 / 未完成的整理都会重试。规则、TMDB 生效开关或语言、目录补片名、数据目录、`max_move_mb`、模型 / 解析器版本变化都会改变整理上下文指纹，让未变化文件重新进入整理（AI 解析缓存仍可命中，除非模型/解析器本身变化）。
- **未变化文件仍参与重名检测**：被跳过的已完成文件以“仅作重名参照（KeeperOnly）”进入索引，不参与归档/重命名，但可作为重名分组的正本参照，避免新增重复文件漏判。
- **人工修正不污染 AI 原始结果**：目录名补片名、手动改片名、TMDB 校验/中文名替换均在 AI 解析缓存之后应用；AI 原始结果单独保存，手动改片名只影响本次整理结果并强制重新整理。
- **模型指纹**：加载模型时对实际启用的 ONNX 文件 + 实际加载的 tokenizer + labels（缺失时用默认标签集）各算 SHA256 后组合；未启用的 `model.onnx` 不参与；仅在模型加载时计算一次，重启换模型自动生成新缓存键；tokenizer / labels / 规则解析器版本变化同样失效。
- **故障降级**：数据库损坏时自动隔离为 `cache.db.corrupt-<时间戳>` 并重建空库继续运行（本次完整扫描）；数据库路径不可写等情况禁用缓存并回退原有流程；解析缓存读/写失败只记日志与指标，不影响解析结果返回；启动时遗留的 `running` 批次记 `failed`、`processing` 文件退回 `pending` 等待重试。
- **单实例**：SQLite 使用 WAL + `synchronous=NORMAL` + `busy_timeout=5000`，单连接串行写入；**不要让多个容器同时操作同一个 `/data/cache.db`**。

### 日志与备份

日志示例（同时汇总写入系统日志页一条「扫描缓存 / 解析缓存」统计）：

```text
[Cache] SQLite 已打开 path=/data/cache.db journal=WAL
[ScanCache] scan started scan_id=scan_20270101_001 storage=local root=/media
[ScanCache] scan completed scan_id=scan_20270101_001 storage=local total=1000 new=12 changed=5 unchanged=983 retried=0 missing=0
[ParseCache] hit filename=电影A.mkv engine=onnx key=xxxx
[ParseCache] miss filename=电影B.mkv engine=onnx key=yyyy
[ParseCache] inference engine=onnx filename=电影B.mkv
[ParseCache] saved key=yyyy filename=电影B.mkv engine=onnx
```

### TMDB 查询缓存

`internal/cache/tmdb` 在扫描整理和规则预览共用的 `titleResolverFor` 中生效：

- **缓存键**：归一后的查询片名（小写、压缩空白）、媒体类型（movie / tv / 自动）、年份线索与目标语言；同一剧集不同集数、分辨率和来源在解析出相同片名、类型与年份线索时复用一条结果，同名不同年份、类型或语言互不复用。
- **只缓存成功命中**：`Found=true` 且 TMDB ID 有效的完整结果（含 TMDB 片名、原始查询片名、年份、媒体类型等）写入 `tmdb_cache`；未找到、网络错误、上下文取消均不写入。
- **命中与回写**：同一缓存键的并发查询用 `singleflight` 合并；命中直接应用持久化结果，不调用 TMDB API；未命中且配置 API Key 才调用 TMDB 并回写。每次命中更新 `hit_count` 与 `last_used_at`（两者不参与缓存键）。
- **结果应用**：命中缓存与实时查询共用 `applyTMDBResult`；仍遵循「替换片名」开关和手动片名优先规则；文件名没有年份线索时应用 TMDB 年份。命中片名的变化不受「缓存内容」清理影响，清理后下一次整理会重新查询。
- **无 API Key**：已存在的缓存结果仍可复用；缓存未命中时保持原有「跳过 TMDB 校验」行为，不请求 API、不伪造命中。
- **降级**：缓存关闭、持久化关闭或数据库不可用时直接回退 TMDB 查询；读库失败、结果损坏（JSON 损坏、ID/片名/年份与列不一致）按未命中重新查询并回写修复；写库失败只计指标并记日志，不影响整理结果。
- **界面与 API**：缓存设置页「设置」提供启用 / 持久化开关；「缓存设置」导航下新增「TMDB 缓存」标签，以 `名称 | 年份 | id` 三列分页展示持久化结果（名称为 TMDB 解析出的片名，查询片名不同时在名称下方标注），支持搜索、刷新和翻页。`GET /api/cache/tmdb?q=&limit=&offset=` 返回 `total` 与 `items`（`title`、`resolved_title`、`year`、`tmdb_id` 等）；`POST /api/cache/clear {scope:"tmdb"}` 只清空 TMDB 缓存并重置 TMDB 指标，`scope:"all"` 同时清空它。
- **数据库迁移**：schema v3 新增 `tmdb_cache`（`cache_key` 主键 + JSON 结果与可读字段）及 `cache_metrics` 的 `tmdb_hit` / `tmdb_miss` / `tmdb_store` / `tmdb_write_error`；旧库升级保留全部旧数据；综合命中率口径保持原三路不变，`GET /api/cache/stats` 的 `tmdb` 字段独立提供条目数与命中统计。

### 总览页「缓存管理」与元数据缓存

总览页新增「**缓存管理**」卡片：顶部摘要行展示综合命中率、缓存容量与扫描批次；下方三个独立矩形框分别展示**文件扫描缓存**（命中率、索引记录、未变化跳过、缺失记录）、**AI 解析缓存**（命中率、缓存记录、命中 / 未命中、实际解析次数）与**远程元数据缓存**（命中率、缓存记录、有效期、断线降级），并提供：

- **刷新**：重新拉取最新统计；
- **清理**：按范围（全部 / AI 解析缓存 / 文件扫描缓存 / 远程元数据缓存）删除缓存记录，媒体文件不受影响；
- **重建缓存**：清空全部缓存后自动启动一次**只读预扫描**重建索引（同样不移动文件）。

对应 API：`GET /api/cache/stats`（命中率 / 容量 / 记录数，含独立 `tmdb` 统计）、`POST /api/cache/clear {scope: all|scan|parse|metadata|tmdb}`、`POST /api/prescan`。

**WebDAV / SMB 元数据缓存**（`cache.metadata` 段，默认启用、TTL 3600 秒）：

- 仅作用于 WebDAV / SMB 后端，本地目录不受影响；缓存大小 / 修改时间 / ETag，减少重复的 Stat / List 请求；
- 写入、重命名、删除、建目录成功后自动失效对应路径与父目录缓存；
- 远端短暂断开时，只读 `Stat` 可降级返回最近一次缓存的元数据（含过期缓存，作为最后手段），完整目录遍历（Walk）始终以真实远端为准并原样上抛错误——**绝不伪造遍历结果**，避免扫描批次误判文件缺失；
- SMB 无 ETag 时，若缓存中存有同路径同属性记录的 ETag，会自动补齐用于文件指纹。

数据库与 `-wal` / `-shm` 位于同一个持久化目录（如 NAS 本地盘 `/volume1/docker/mediasorter/data`）；**不要**把数据库放到 WebDAV / SMB 远程挂载。备份可在容器停止时复制 `cache.db*`，或在运行中使用 SQLite 在线备份（如 `sqlite3 /data/cache.db ".backup /tmp/cache-backup.db"`）。缓存是可重建数据，丢失后首次扫描会自动重建。完整设计与验收记录见 [docs/cache-system.md](docs/cache-system.md)。

## 登录与安全

- **默认账号**：`admin` / `admin123`。首次打开 WebUI 会显示登录页，登录成功后进入控制台。
- **修改账号密码**：左侧导航「日志」下方的「**设置**」页，填写当前密码 + 新账号 / 新密码即可保存（新密码至少 6 个字符）。
- **会话机制**：登录后下发 HttpOnly Cookie 会话（有效期 30 天）。会话保存在内存中，**重启容器后需重新登录**。
- **密码存储**：修改后的密码以 bcrypt 哈希写入 `data/config.json` 的 `auth` 段，API 返回时脱敏；从未改过密码时始终使用默认密码。
- **改密踢出**：修改密码会使其他设备的会话立即失效（当前设备保持登录），需用新密码重新登录。
- **旧版令牌旁路**：`MEDIASORTER_TOKEN` 配置的令牌仍可作为 `X-Auth-Token` / `?token=` 凭证访问 API，便于脚本集成；留空则只有登录会话可用。
- **健康检查**：`GET /api/health` 免登录，供 Docker HEALTHCHECK 与外部监控使用。

## 本地运行

需要 Go ≥ 1.26 与 C 编译器（CGO）。Windows 下还需 `onnxruntime.dll`
（放在可执行文件同目录）；Linux 下需 `libonnxruntime.so`。

```bash
# 编译（Linux 示例）
CGO_ENABLED=1 \
CGO_CFLAGS="-I third_party/onnxruntime-linux-x64-1.32.0/include" \
CGO_LDFLAGS="-L third_party/onnxruntime-linux-x64-1.32.0/lib -lonnxruntime" \
go build -o bin/mediasorter ./cmd/mediasorter

# 运行
./bin/mediasorter -config config.json -data ./data
```

命令行参数：

```
-config   配置文件路径（默认 config.json）
-data     数据目录（默认 data）
-model    AI 模型文件路径（.onnx），覆盖配置中的 model_path
-threads  AI 推理 CPU 线程数（0=自动）
-token    旧版 API 旁路令牌（X-Auth-Token / ?token=；WebUI 登录默认 admin/admin123）
-version  打印版本
```

## AI 模型配置

内置解析器开箱即用（规则正则）。本仓库已自带自训练的 MediaSorterV6A 模型（见上文「识别模型下载」）；
若要换用其他模型，需符合以下约定：

- 输入：`input_ids` `int64[1,128]`、`attention_mask` `int64[1,128]`
- 输出：`logits` `float32[1,128,15]`（BIO 标签：TITLE/SEASON/EPISODE/GROUP/RESOLUTION/SOURCE/SPECIAL）

把模型放到 `/models`（Docker）或配置 `ai.model_path` 指向的文件路径，
重启服务后 `/api/status` 的 `ai_engine` 会变为 `onnx`。

> 说明：也可自行训练识别模型，导出为上述 ONNX 格式后放入模型目录。

## 目录名补片名

当文件名缺少可用片名、出现乱码，或只有序号（如 `001.mkv`、`EP05.mp4`、`å¤±æ¢¦ç©ºé—´.mkv`）时，
扫描器会从**文件所在文件夹开始向外最多读取 3 层**目录名，逐层解析出有效片名并合并季/集/年份信息。
例如 `盗梦空间 (2010)/Season 02/001.mkv` 会得到片名「盗梦空间」、年份 2010、季号 2。

- 自动跳过纯序号、乱码、只有单字及通用目录名（如 `Movies`、`Season 02`、`下载`）。
- 该规则在 TMDB 校验**之前**执行，补出的片名会继续参与 TMDB 中文化、中文名替换与 `{{tmdb_id}}` 模板。
- 默认启用、最多 3 层；可在 WebUI「识别设置 → 目录名补片名」中修改，保存后立即生效。
- 每次扫描结束会在系统日志记录补全数量与示例。

配置示例（旧配置未写该字段时也默认启用）：

```json
{
  "title_fallback": { "enabled": true, "max_levels": 3 }
}
```

## TMDB 片名校验与中文名

在 TMDB 注册账号后，进入 **设置 → API**
申请 **API Key (v3 auth)** 或 **Read Access Token (v4 auth)**，然后在 WebUI
「**识别设置 → TMDB 片名校验**」卡片中开启校验、填入 Key 并选择中文标题语言（默认 `zh-CN`），
点击「测试连接」确认可用后保存。保存后立即生效，无需重启服务。

启用后的整理流程：

1. 扫描视频文件，用 AI / 规则解析器提取片名、季集、年份。
2. 用提取出的片名请求 TMDB（电影查 `/search/movie`，剧集查 `/search/tv`，
   不确定时两类都查；按相关性阈值过滤模糊结果）。
3. **搜不到**：跳过该文件，不移动、不重命名，也不参与重名分组（系统日志会汇总跳过数量与示例）。
4. **搜到**：继续后续规则归档；若片名或 TMDB 结果含中文自动使用中文片名
   （英文片名在 TMDB 有中文译名时自动替换，`info.original_title` 保留原始英文名），
   缺失年份时可用 TMDB 年份补齐。中英文文件名的同一作品会统一成同一中文名，重名检测更准确。

API Key 在 `/api/config`、`/api/tmdb` 返回时均做脱敏（`******`）；更新时留空或保持
`******` 表示保留原 Key。配置也可直接写入 `config.json`：

```json
{
  "tmdb": {
    "enabled": true,
    "api_key": "你的 TMDB v3 API Key 或 v4 Read Access Token",
    "language": "zh-CN"
  }
}
```

为避免重复请求，客户端按「片名 + 类型 + 语言 + 年份」缓存查询结果（默认 6 小时，单次扫描内复用）。

## 存储配置示例

在 WebUI「存储」页面添加，或直接编辑 `/data/config.json`：

```json
{
  "storages": [
    { "id": "local",  "name": "本地媒体库", "type": "local", "enabled": true, "path": "/media" },
    { "id": "nas",    "name": "群晖 WebDAV", "type": "webdav", "enabled": true,
      "url": "http://192.168.1.10:5005", "username": "user", "password": "pass", "path": "/media" },
    { "id": "openlist", "name": "OpenList", "type": "webdav", "enabled": true,
      "url": "http://192.168.1.30:5244", "token": "OpenList 管理后台的管理员 API 令牌", "path": "/" },
    { "id": "smb",    "name": "Windows 共享", "type": "smb", "enabled": true,
      "host": "192.168.1.20", "share": "media", "username": "user", "password": "pass", "sub_dir": "movies" }
  ]
}
```

- **本地**：`path` 为容器内可见路径（建议用 compose 挂载）。
- **WebDAV**：`url` 为服务器地址，`path` 为服务器内根路径。`token` 为可选的管理员 API 令牌（OpenList/AList 支持）；填写后每个请求直接使用 `Authorization: Bearer <令牌>` 预认证，优先于 `username/password`，不会累计基础认证失败次数，可避免因错误次数过多触发 OpenList 的 429 五分钟锁定。未填 `token` 时使用 `username` + `password`。
- **SMB**：`host` + `share` 为共享位置，`sub_dir` 为共享内扫描根目录。

## API 概览

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | `/api/login` | 登录（`{"username","password"}`），成功下发会话 Cookie |
| POST | `/api/logout` | 退出登录，销毁当前会话 |
| GET | `/api/auth/status` | 免鉴权：是否已登录、当前账号、密码是否已修改 |
| PUT | `/api/auth/account` | 修改登录账号 / 密码（需当前密码） |
| GET | `/api/health` | 免鉴权健康检查（Docker HEALTHCHECK 使用） |
| GET | `/api/status` | 运行状态（AI 引擎、存储数、最近扫描） |
| GET | `/api/ai/models` | 读取模型目录，列出可选择的 `.onnx` 模型及可用状态 |
| GET/PUT | `/api/tmdb` | 读取 / 更新 TMDB 设置（启用开关、API Key、中文语言，Key 脱敏） |
| POST | `/api/tmdb/test` | 测试 TMDB API Key 是否有效（可带待保存的 `api_key`） |
| POST | `/api/tmdb/search` | 片名搜索预览，返回是否命中与最终中文片名 |
| GET/POST | `/api/storages` | 存储列表 / 新增 |
| PUT/DELETE | `/api/storages/{id}` | 更新 / 删除存储 |
| POST | `/api/storages/test` | 测试存储连接 |
| GET/POST | `/api/rules` | 规则列表 / 新增 |
| PUT/DELETE | `/api/rules/{id}` | 更新 / 删除规则 |
| POST | `/api/rules/preview` | 只读生成整理计划预览（按 TMDB ID / 片名分组，返回原名→新名；可传 `rule` 草稿） |
| GET/POST | `/api/schedules` | 定时任务列表 / 新建（整理任务绑定 `rule_id`；预扫描任务传 `task_type: "prescan"` 无需规则；`trigger_type` 为 `daily` 或 `interval`） |
| PUT/DELETE | `/api/schedules/{id}` | 修改 / 删除单条定时任务 |
| POST | `/api/scan` | 触发扫描整理（`{"dry_run":true}` 为演练） |
| POST | `/api/scan/stop` | 停止当前扫描 |
| POST | `/api/prescan` | 触发只读预扫描（`{"scope":"storageID:路径"}` 可选指定范围；只更新缓存，不移动文件） |
| GET | `/api/cache/stats` | 缓存统计（综合 / 三路命中率、独立的 TMDB 缓存统计、容量、记录数） |
| GET | `/api/cache/tmdb` | TMDB 缓存列表（`q` 按查询片名或 TMDB 片名搜索，`limit` 1–200，`offset` 分页；返回 `total` 与 `items`） |
| POST | `/api/cache/clear` | 按范围清理缓存（`all` / `scan` / `parse` / `metadata` / `tmdb`，不触碰媒体文件） |
| GET | `/api/duplicates` | 重名分组 |
| GET | `/api/logs` | 日志（最新在前，最多返回最近 500 条） |
| GET | `/api/config` | 完整配置 |

除上表免鉴权接口外，其余 `/api/*` 需登录后携带会话 Cookie（浏览器自动处理），
或携带 `MEDIASORTER_TOKEN` 对应的 `X-Auth-Token` 头 / `?token=` 查询参数。

## 项目结构

```
mediasorter/
├── cmd/mediasorter/        # 入口（main.go + scheduler.go）
├── internal/
│   ├── ai/                 # ONNX Runtime 绑定 + 文件名解析（AI/regex）
│   ├── api/                # HTTP API + 内嵌 WebUI（dist/）
│   ├── cache/              # 缓存系统：SQLite 基础设施、scan/（文件扫描缓存）、parse/（AI 解析缓存）、tmdb/（TMDB 查询缓存）、metadata/（远程元数据缓存）、fp/（指纹）
│   ├── config/             # 配置加载与持久化（ConfigStore）
│   ├── organize/           # 整理引擎（规则匹配/模板渲染/重名转移）
│   ├── scan/               # 扫描器与重名索引
│   ├── scheduler/          # cron 定时任务
│   ├── store/              # 存储后端（local/webdav/smb）
│   └── tmdb/               # TMDB 片名校验与中文译名解析（带缓存）
├── docs/                   # 界面截图（README 用）与 cache-system.md（缓存设计与验收）
├── third_party/            # ONNX Runtime 头文件与动态库（Linux/Windows）
├── testdata/               # 端到端测试数据
├── Dockerfile              # 多阶段构建（golang 编译 + debian slim 运行，内置 libonnxruntime）
└── docker-compose.yml      # 一键部署
```

## 已知限制

- 未提供 AI 模型时自动降级到内置规则解析；自带模型见「识别模型下载」章节，也可自行训练并导出 ONNX 放入模型目录。
- WebDAV / SMB 后端已实现并编译验证，实机连通性请在你的网络环境测试。
- 大文件移动受 `max_move_mb` 限制可配置（0 = 不限制）。
- 启用 TMDB 校验需能访问 `api.themoviedb.org`；TMDB 请求失败时对应文件会被跳过，避免误整理。
- 缓存设置页提供开关、保存时间、容量与缺失确认配置；总览页「缓存管理」展示命中率 / 容量并支持清理与只读预扫描重建；暂不提供命中率历史图表。需要彻底重置时停止容器后删除 `data/cache.db*` 即可重新建立。
- 缓存数据库只支持单实例访问（同一时间一个 MediaSorter 容器）；不要把 `/data` 放到远程 WebDAV / SMB 挂载上。
