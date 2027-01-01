# MediaSorter 缓存系统：源码审查与改造计划

> 对应需求：《MediaSorter 新需求文档》V1.0（Go + SQLite，File Scan Cache + AI Parse Cache）
> 范围：只做两个缓存模块及后端集成；缓存设置页提供开关、保存时间、容量与缺失确认配置（不提供命中率图表/重建按钮）；不引入 Redis、不改 ONNX 模型与现有解析输出结构。

## 一、开发前源码审查

### 1.1 现有架构与关键调用链

```text
cmd/mediasorter/main.go
  ├─ config.Load(config.json)                     internal/config/config.go
  ├─ ai.InitORT(model, threads, runtimeDLL)       internal/ai/ort.go
  ├─ ai.LoadModelAssets(model, vocabPath)         internal/ai/parser.go
  ├─ store.Manager.SyncAll(cfg.Storages)          internal/store/*
  └─ api.NewServer(cfg, mgr, sch, token)          internal/api/server.go

扫描/整理（手动 POST /api/scan、定时任务 scheduler → runScheduledTask）
  └─ Server.scanAndOrganizeFull(...)
       ├─ 防重入 scanMu（同一进程串行）
       ├─ scanner.Reset() / 设置 TitleResolver、DirTitleLevels、TitleOverrides、Excluded
       ├─ 每个启用存储：scanner.ScanStorage(ctx, b, root, nil)
       │     ├─ b.Walk(root) 收集视频扩展名文件           store.Entry{Name,Path,Size,ModTime}
       │     ├─ ai.Parse(f.Name)                          ONNX 推理，失败回退规则解析
       │     ├─ 目录名补片名（DirTitleLevels）             internal/ai/fallback.go
       │     ├─ 手动片名覆盖（TitleOverrides）
       │     ├─ TitleResolver（TMDB 校验/中文名替换）      Server.titleResolverFor
       │     └─ 进入 scanner.Index；未通过校验进入 Skipped
       ├─ engine.RunRules(ctx, Index, dryRun, rules)      internal/organize/organizer.go
       │     ├─ 重名组处理（handleDuplicate）
       │     └─ 规则匹配 → 目标模板 → 移动/原地重命名/跨后端复制删除
       └─ 汇总 RuleRunResult、写系统日志

规则预览 POST /api/rules/preview
  └─ 独立 Scanner（无全局锁、只读）→ engine.PreviewRules（不写日志、不动文件）
```

### 1.2 可复用组件

- **SQLite**：项目目前没有数据库，仅 `data/config.json`、`logs.jsonl` 等文件；需求建议的 `modernc.org/sqlite` 为纯 Go 驱动，与现有 CGO/ONNX 构建兼容，无需新增容器或系统库。
- **存储遍历**：`store.Backend.Walk` 已递归列出视频文件并给出 `Size/ModTime`；WebDAV 的 `gowebdav.File` 已解析 ETag，只需透传到 `store.Entry`。
- **解析入口**：`ai.Parse(filename)` 根据 `Ready()` 选择 ONNX，失败回退规则解析；`parseWithAI` 内部再用规则补齐技术字段。缓存只包裹这一次调用，不改变输入输出与模型加载方式。
- **并发模型**：同一进程的扫描由 `Server.scanMu` 串行；ONNX 推理在 `RunFloat32` 内已有互斥锁。解析缓存仍用 `singleflight` 合并同一 cache_key 的并发请求，防止预览/未来并行任务重复推理。
- **配置与日志**：`config.ConfigStore` + `json` 标签可直接新增 `cache` 段；旧配置缺字段时由 `Default()` 补齐默认值。日志走标准库 `log`，同时可把缓存统计写入现有系统日志（`engine.AddSystemLog`）。

### 1.3 改造风险点

1. **整理引擎每次全量处理 Index**：重复执行会把已完成的文件再次移动/重命名（目标内追加 `_dupN`）。因此扫描缓存命中且整理上下文一致的 `completed` 文件**不能再进入整理**；但为不破坏重名检测，它们以“仅作重名参照（KeeperOnly）”的方式进入索引，不参与第一遍的重复项处理，也不进入第二遍归档。
2. **扫描范围**：单条规则可只扫描某个 `source_dir` 子目录；缺失标记必须限制在本次扫描的存储内路径前缀，不能波及同存储其他目录或其他存储。
3. **不完整扫描**：`Walk` 出错、`ctx` 取消、整理失败时不得标记 `missing`；只记录批次失败/取消/部分状态并保留历史记录。
4. **ONNX 回退**：`parseWithAI` 失败时 `Parse` 会回退正则（Engine 变为 `regex`）。这种回退结果不能写入 `onnx` 键，否则模型可用后会命中错误结果；缓存写入前校验实际引擎与请求引擎一致。
5. **模型指纹**：`LoadModelAssets` 实际只加载启用的 ONNX 文件、按候选顺序选中的 tokenizer 与 labels（缺失时使用默认标签）；指纹必须基于实际加载的文件及默认标签内容计算，只在加载时算一次，不能依赖未启用的 `model.onnx`。
6. **人工修正不可污染 AI 原始结果**：手动片名在解析缓存之后应用；文件扫描缓存保存的是“最终整理用的结构化结果”，只用于重名参照，不会作为 AI 解析结果回写解析缓存。
7. **预览只读**：`/api/rules/preview` 使用独立 Scanner，不挂缓存服务，不写缓存库、不改变文件状态。

### 1.4 关键设计决定

- **AI 解析缓存保存“原始解析结果”**：`ai.Parse` 产出的 `MediaInfo`（解析器原始字段），不含目录名补片名、手动片名、TMDB 标题/ID。
- **缓存键**：`SHA256(parser_version + engine_type + model_fingerprint + normalized_filename + parent_context_fingerprint + parse_config_fingerprint)`。
  - `parent_context_fingerprint`：目录补片名启用时取文件所在目录向上 N 层目录名（N=补片名层数）；未启用时为固定值（解析结果与目录无关）。
  - `parse_config_fingerprint`：仅包含影响解析结果的配置（目录补片名启用与层数）。TMDB Key/语言、归档规则不在其中。
- **整理上下文指纹（`organize_fingerprint`）**：规则全集、TMDB 生效开关/替换开关/语言、目录补片名开关与层数、DataDir、MaxMoveMB、当前解析引擎/解析器版本/模型指纹。任一变化都会让未变化文件重新进入整理（AI 解析缓存仍可命中，模型升级则使用新键重新推理）。
- **文件状态机**：
  - `discovered`（新文件）→ `pending` → `processing` → `completed` / `failed`；指纹变化为 `changed`；同指纹但需要重新整理（规则变化、上次失败、上次未完成）为 `pending`。
  - 指纹相同、上次 `completed`/`unchanged`、整理上下文指纹一致 → `unchanged` 并跳过整理（KeeperOnly 参照）。
  - 仅完整成功批次把本存储本次扫描前缀内未出现的记录标为 `missing`。
- **缓存不可用即降级**：打开/迁移/校验失败时先隔离损坏文件重建空库；仍失败则禁用缓存，走原全量流程。解析缓存读写失败只记日志与指标，不影响返回解析结果。
- **配置**：`config.json` 新增 `cache` 段；旧配置自动补齐默认值（启用、`/data/cache.db`、WAL）。`persist=false` 或 `enabled=false` 时该模块回退原有流程（本期不实现纯内存缓存）。

## 二、四阶段实施计划

| 阶段 | 内容 | 完成标准 |
|---|---|---|
| Phase 1 | `internal/config` 增加 `cache` 配置；`internal/cache` 数据库打开、WAL/PRAGMA、迁移、启动恢复、损坏隔离重建 | 旧配置加载自动补默认值；SQLite 可持久化；损坏库自动降级/重建 |
| Phase 2 | `internal/cache/scan` 服务：指纹、批次（scan_runs）、文件状态（file_scan_cache）、增量判定、缺失安全规则 | 新增/修改/删除/改名/取消/中断测试通过 |
| Phase 3 | `internal/cache/parse` 服务 + `internal/ai` 指纹与引擎接口：缓存键、模型指纹、singleflight、命中计数、max_entries 清理 | 命中/失效/并发合并/写失败降级测试通过 |
| Phase 4 | 接入 `scan.Scanner` 与 `api.Server.scanAndOrganizeFull`（结果回写、KeeperOnly 重名参照、日志与指标）、ETag 透传、全量回归与 1000 文件性能对比 | 容器内 `go build/vet/test ./...` 全绿；性能数据留档；本地 Docker 构建部署 healthy |

## 三、实施与验收记录

### 3.1 实际落地结构

```text
internal/
├── ai/
│   ├── fingerprint.go          # 模型/规则指纹（加载时计算一次）、引擎版本、ActiveEngine/ParseWithEngine
│   └── parser.go               # ParseWithEngine；LoadModelAssets 记录实际加载的 tokenizer/labels 并计算指纹
├── cache/
│   ├── manager.go              # 缓存总开关、按需打开 SQLite、服务生命周期
│   ├── database.go             # modernc.org/sqlite（纯 Go）、WAL/NORMAL/busy_timeout/外键、quick_check、损坏隔离重建、启动恢复
│   ├── migration.go            # PRAGMA user_version 迁移（v1：file_scan_cache / scan_runs / ai_parse_cache 及索引）
│   ├── fp/fingerprint.go       # 文件指纹、目录上下文指纹、解析配置指纹、整理上下文指纹
│   ├── scan/                   # File Scan Cache：types/repository/service
│   └── parse/                  # AI Parse Cache：key/types/service（singleflight、命中计数、max_entries 清理）
├── scan/scanner.go             # 增量判定 → 缓存解析 → 目录补片名/人工修正/TMDB → Index；KeeperOnly；FinalizeCache
├── organize/organizer.go       # KeeperOnly 只作重名参照；ReasonRenameNoop 常量
├── store/{store,webdav}.go     # Entry.ETag 透传（WebDAV getetag）
├── api/{server,cache}.go       # 接入 scanAndOrganizeFull；结果回写；缓存统计日志
├── config/config.go            # CacheConfig 及默认值、ResolveDatabasePath、旧配置兼容
└── cmd/mediasorter/main.go     # 启动初始化缓存、退出关闭数据库
```

在文档表结构基础上仅追加了实现必需的列（均带默认值，`CREATE TABLE IF NOT EXISTS` 兼容）：

| 表 | 追加列 | 用途 |
| --- | --- | --- |
| `file_scan_cache` | `organize_fingerprint` | 记录文件上次完成整理时的整理上下文指纹，判断未变化文件能否跳过 |
| `file_scan_cache` | `parsed_result_json` | 已完成文件的最终结构化整理信息，仅用于未变化文件的 KeeperOnly 重名参照（不写回 AI 解析缓存） |
| `scan_runs` | `root_path` | 本批次的存储内扫描范围前缀（`source_dir` 子目录隔离，避免误标范围外记录） |

### 3.2 文件状态机

```text
首次发现 ──────────────► discovered ─► pending ─► processing ─┬─► completed（整理成功/原地名称已规范/重名跳过）
                                                              ├─► failed（整理失败/TMDB未命中）─► 下次 pending 重试
                                                              └─► pending（演练/预览排除/未命中任何规则/中断）
指纹变化 / missing 重现 ─► changed ─► pending ─► processing ─► completed / failed
同指纹 + 上次 completed|unchanged + 整理上下文一致 ─► unchanged（跳过处理，KeeperOnly 参照）
完整成功批次结束时仍未发现 ─► missing（仅限本存储 + 本扫描范围前缀）
```

扫描批次 `scan_runs.status`：`running` → `completed`（完整成功）/ `partial`（发现完整但带错误信息）/ `failed`（遍历失败等）/ `cancelled`（ctx 取消）；只有 `completed` 才确认 `missing`。

### 3.3 自动化测试覆盖

测试在 `golang:1.26` 容器内（CGO + Linux ONNX Runtime 1.32.0）执行，`go build ./...`、`go vet ./...`、`go test ./...` 全部通过（原有测试 + 新增测试）。

| 需求验收项 | 测试（文件） | 结果 |
| --- | --- | --- |
| 首次扫描 1000 文件全部建索引；第二次无变化全部跳过；新增 10 只处理 10；修改 5 只处理 5；删除 5 完整成功后 missing | `TestIncrementalLifecycle1000`（cache/scan/service_test.go） | 通过：new=1000 → unchanged=1000 → new=10/changed=5/unchanged=990/missing=5 |
| 失败 / 取消 / partial 批次不得误标删除 | `TestIncompleteScansNeverMarkMissing`、`TestScannerWalkErrorKeepsHistory`、`TestScannerCancelledMidwayKeepsHistoryAndResumes` | 通过：WebDAV 超时/SMB 断开的遍历错误、ctx 取消、partial 均未改历史状态；恢复后完整成功才 missing |
| 改名：新路径 discovered，旧路径完整扫描后 missing | `TestRenameNewPathAndOldMissing` | 通过 |
| 路径规范化去重（反斜杠/前导斜杠/重复斜杠） | `TestNormalizedPathDedup`、`TestNormalizePath` | 通过 |
| ETag 变化触发 changed；大小/时间/ETag 任一变化指纹变化；全部属性缺失不视为 unchanged | `TestFingerprintChangesForceReprocess`、`TestUnreliableAttributesNeverUnchanged`、`TestFileFingerprintSensitivity` | 通过 |
| 规则 / 人工修正 / 整理目标变化重新整理但可复用解析缓存 | `TestFingerprintChangesForceReprocess`、`TestScanCacheFailureRetriesAndRuleChangeReprocesses`、`TestScanCacheManualOverrideDoesNotTouchAIParseCache` | 通过：规则或人工修正后实际解析次数不增加（命中缓存） |
| 上次失败 / 演练 / 预览排除的文件必须重试，不能因缓存跳过未完成整理 | `TestScanCacheDryRunIsNotCompleted`、`TestScanCacheExcludedFileStaysPendingAndRetries`、`TestScanCacheFailureRetriesAndRuleChangeReprocesses` | 通过：dry-run 真实执行前状态 pending，失败重试后 completed |
| 已完成的未变化文件仍参与重名检测（KeeperOnly） | `TestScanCacheKeeperOnlyParticipatesInDuplicateDetection` | 通过：keeper 原位不动，新重名文件被移到 dups |
| 服务重启恢复持久化缓存 | `TestScanCacheSecondRunSkipsInferenceAndSurvivesRestart`、`TestPersistenceAcrossReopen` | 通过：重启后第二次扫描 unchanged 且解析调用 0 次 |
| 数据库损坏安全降级/重建；路径不可用回退原流程 | `TestOpenDatabaseCorruptRecovery`、`TestScanCacheCorruptDatabaseRecovers`、`TestScanCacheUnavailableDegradesToLegacyFlow`、`TestManagerDisabledAndUnavailableFallback` | 通过：损坏库隔离为 `.corrupt-*` 后重建空库并完成扫描；不可用路径下原有整理仍正常改名 |
| 启动恢复：遗留 running 批次 failed、processing 文件 pending | `TestRecoverInterruptedStateOnOpen` | 通过 |
| 首次解析推理并写缓存；相同输入命中；命中计数 | `TestFirstParseMissThenHit` | 通过：compute 1 次；hit_count 0→1；结果字段完整还原 |
| 同文件名不同目录上下文区分；配置/文件名/引擎/版本/指纹任一变化换键 | `TestContextAndFilenameIsolation`、`TestEngineAndModelFingerprintIsolation`、`TestNormalizeFilenameAndBuildKey`、`TestContextFingerprint`、`TestOrganizeFingerprint` | 通过（TMDB API Key 值变化不改变解析键与整理上下文） |
| ONNX / 规则解析结果隔离，ONNX 回退正则的结果不写入 onnx 键 | `TestEngineAndModelFingerprintIsolation`、`TestEngineFallbackResultNotStoredUnderWrongEngine` | 通过 |
| 模型 / tokenizer / labels 变化指纹失效；未启用模型不影响指纹；默认标签集 | `TestModelFingerprintTracksActiveAssets`（ai/fingerprint_test.go） | 通过：仅改未启用的 `model.onnx` 时指纹不变；切换启用模型 / 修改任一实际依赖指纹改变 |
| 两个任务并发解析相同输入合并为一次推理 | `TestSingleflightConcurrentSameKey` | 通过：16 并发 → compute 1 次、inference=1、写入 1 行 |
| 缓存数据库不可写仍正常返回解析结果 | `TestCacheFailureFallsBackToParser` | 通过：返回 compute 结果且 write_error 计数增加 |
| max_entries 只清理解析缓存；清理后重建 | `TestMaxEntriesPrunesOldestAndRebuilds`、`TestPurgeRebuildsCache` | 通过：上限 3 时保留最近 3 条；淘汰/清空后重新解析并回填 |
| 旧配置缺 cache 字段自动默认；部分覆盖保留嵌套默认 | `TestCacheConfigDefaultsAndLegacyCompat`、`TestCacheConfigPartialOverride`、`TestResolveDatabasePath` | 通过 |
| 整理引擎 KeeperOnly 不重复归档但参与重名参照 | 上述集成测试 + 原有 `internal/organize` 测试 | 通过 |

### 3.4 1000 文件性能对比（本地容器实测）

测试：`TestCachePerformance1000`（`internal/api/cache_perf_test.go`，环境变量 `MEDIASORTER_PERF_TEST=1` 开启），同一批 1000 个文件名已规范的视频文件、规则为原地重命名；数据目录 / 缓存库为临时本地目录。

```text
[PERF] engine=onnx int8（MediaSorterV6A，单会话） files=1000
       first=4.579s  second=21ms  speedup=219.60x
       scan_first : Runs=1 Total=1000 New=1000 Changed=0 Unchanged=0 Missing=0
       scan_second_delta : Runs=1 Unchanged=1000 New=0 Changed=0 Missing=0
       parse_first : Hit=0 Miss=1000 Inference=1000 WriteError=0
       parse_second_delta : Hit=0 Miss=0 Inference=0 WriteError=0
       parse_cache_entries=1000  cache_files_bytes=5185136
       model_fingerprint=fb30d0a8090014fdacbcd803bb5cadd8fe26d825167a6ef2d74a9b49d430f1c8

[PERF] engine=regex（内置规则解析器） files=1000
       first=957ms  second=20ms  speedup=47.38x
       scan_first : Runs=1 Total=1000 New=1000 Changed=0 Unchanged=0 Missing=0
       scan_second_delta : Runs=1 Unchanged=1000 New=0 Changed=0 Missing=0
       parse_first : Hit=0 Miss=1000 Inference=1000 WriteError=0
       parse_second_delta : Hit=0 Miss=0 Inference=0 WriteError=0
       parse_cache_entries=1000  cache_files_bytes=5176920
```

结论（基于本次本地容器合成数据，非生产 NAS 承诺值）：

- 首次扫描 1000 个文件全部建立索引（1000/1000），并实际解析 / 推理 1000 次、写入 1000 条解析缓存；第二次扫描未变化文件的重复解析/推理为 **0 次**（文件扫描缓存直接跳过，未进入解析阶段）。
- 实测耗时（含 SQLite 首次打开/迁移，第二次为已打开连接）：ONNX int8 **4.579s → 21ms（约 220×）**；规则解析器 **957ms → 20ms（约 47×）**。耗时受磁盘、CPU、文件系统与数据库状态影响，仅供参考。
- 解析缓存总体积约 5.18 MB（含 `-wal` / `-shm`，1000 条记录）。
- 注：本次实测未覆盖真实 WebDAV/SMB 远程目录遍历耗时；远程场景仍需遍历目录获取属性，缓存主要节省后续解析/推理与重复处理。

### 3.5 日志与指标

- 程序日志：`[Cache]`（初始化/降级/损坏重建/本轮统计）、`[ScanCache]`（scan started / scan completed/failed/cancelled/partial）、`[ParseCache]`（hit / miss / inference / saved / write failed / skip store）。
- 系统日志页：每次扫描结束后追加一条汇总，例如「扫描缓存：批次 1，文件 1000（新增 1000，变化 0，未变化跳过 0，待重试 0，缺失 0）；解析缓存：命中 0，未命中 1000，实际解析 1000，写入失败 0」。
- 观测字段：scan_total/new/changed/unchanged/missing（`scan_runs` 落库，`Snapshot()` 可取进程累计）；parse_cache_hit/miss、parse_inference_count、cache_write_error（`parse.Stats`）；数据库文件大小约为 `cache.db` + `-wal` + `-shm`（运维侧查看）。

### 3.6 本地 Docker 构建与部署记录

以下均为 2027-01-01 本地构建与部署，未推送 GitHub、未触发 GHCR Actions（发布边界保持不变）。

```text
回滚镜像：mediasorter:rollback-before-cache-v1  (= 旧 mediasorter:local-preview-retry)
          镜像 ID sha256:980d0c556280…（完整：980d0c556280d1e1203faf0f3b9076de6d096561f8a9672bf7fb292a34bc8ee3）
新镜像  ：mediasorter:local-cache-v1
          镜像 ID sha256:9bc467652aaf…（完整：9bc467652aaf55951a5919fabc56df602a471c88c731e0e627e319e7279c1ffa）
构建方式：docker build -t mediasorter:local-cache-v1 .
```

**构建/启动验证**：镜像内 `go build ./...`、`go vet ./...`、`go test ./...` 全绿；新增 `modernc.org/sqlite v1.64.0` 与 `golang.org/x/sync v0.25.0` 依赖，无新增系统库或容器。

**隔离冒烟（独立临时数据/媒体目录，端口 18090，默认账号登录）**：

- 启动日志：`[ai] ONNX 模型已加载`、`[Cache] SQLite 已打开 path=/data/cache.db journal=WAL`，容器 healthy。
- 首轮扫描（2 个文件：`Smoke Film.2020.mkv`、`Second (2021).mkv`）：`total=2 new=2 missing=0`，解析 `miss=2 inference=2`；第一个文件被原地重命名为 `Smoke Film (2020).mkv`（规则生效），第二个无操作完成。
- 第二轮：`total=2 new=1 unchanged=1 missing=1` —— 旧路径 `Smoke Film.2020.mkv` 被标 missing（改名后完整成功扫描才确认），新路径重新发现并解析；未变化的 `Second (2021).mkv` 跳过（无解析日志）。
- 第三轮：`total=2 new=0 changed=0 unchanged=2 missing=0`，无任何 `[ParseCache]` 日志（未变化文件完全跳过解析）。
- 停止容器后用只读校验程序查看冒烟库：`journal_mode=wal user_version=1`，`scan_runs=3`、`file_scan_cache=3`（两条 unchanged：`Second (2021).mkv`、`Smoke Film (2020).mkv`；一条 missing：`Smoke Film.2020.mkv`，每条 fp/org 指纹长度 64、parsed JSON 非空）、`ai_parse_cache=3`（全部 `engine=onnx`）。

**正式容器替换（原运行合同逐项保持一致）**：

```text
container : mediasorter
image     : mediasorter:local-cache-v1
ports     : 8090:8090
restart   : unless-stopped
network   : bridge
binds     : mediasorter/data:/data、mediasorter/models:/models、mediasorter/media:/media（宿主机路径不变）
env       : MEDIASORTER_TOKEN=（空）、MEDIASORTER_THREADS=0、TZ=Asia/Shanghai（其余 LD_LIBRARY_PATH / MEDIASORTER_CONFIG / MEDIASORTER_DATA 来自镜像默认）
```

**正式容器线上验收（未触发任何真实扫描/整理，避免触碰用户媒体文件）**：

- 容器 `Up (healthy)`，日志显示 ONNX 模型加载成功、`[Cache] SQLite 已打开 path=/data/cache.db journal=WAL`、服务监听 `:8090`。
- `GET /api/health` → 200 `{"ok":true}`；`POST /api/login`（admin）→ 200；`GET /api/config`（带会话）：`storages=2、rules=1、schedules=0、tmdb_enabled=true`，原有配置完整保留；新增 `cache.enabled=true、database_path=/data/cache.db、file_scan.enabled=true、ai_parse.enabled=true` 已自动写入 `data/config.json`；`/api/status` 显示 `ai_ready=true、ai_engine=onnx-cpu`。
- 启动时 `OpenCache()` 已创建 `/data/cache.db`（另有 `-wal` / `-shm`）；对运行中库做快照副本校验：`journal_mode=wal user_version=1`，三张表存在且为空（尚无真实扫描），确认新实例就绪。

**回滚方法**（保持同一挂载与参数）：

```bash
docker rm -f mediasorter
docker run -d --name mediasorter --restart unless-stopped -p 8090:8090 \
  -v "<数据目录>/data:/data" \
  -v "<数据目录>/models:/models" \
  -v "<数据目录>/media:/media" \
  -e MEDIASORTER_TOKEN= -e MEDIASORTER_THREADS=0 -e TZ=Asia/Shanghai \
  mediasorter:rollback-before-cache-v1
```

（旧版本会忽略 `config.json` 中新增的 `cache` 段；缓存库文件可保留，也可停止容器后删除 `data/cache.db*` 重置缓存。）

### 3.7 使用注意

- 首次升级后，**第一次真实扫描**会完整建立文件索引与 AI 解析缓存（因此可能比平常略慢，属预期）；后续扫描仅处理新增/变化/待重试文件。
- 缓存命中后不会跳过未完成的整理：演练、上次失败、被预览排除、TMDB 未命中的文件保持待处理并在下次重试；规则 / TMDB 语言 / 目录补片名 / 模型变化会触发重新整理（仍尽量复用解析缓存）。
- 修改启用中的模型 / tokenizer / labels 后需重启容器才会重新加载并产生新的模型指纹；不重启时缓存键保持旧指纹，与内存中实际加载的模型一致。
- 缓存设置页在左侧「识别设置」下方（`#view-cache`），修改开关、保存时间、容量与缺失确认后通过 `PUT /api/config` 热更新：开关/增量/引擎缓存下一轮生效，容量与保留天数立即清理过期记录；页面不展示数据库路径，路径保存在 `config.json` 的 `cache.database_path` 中，修改需编辑该文件并重启。无命中率图表 / 一键清理 / 重建索引按钮；如需清空缓存，停止容器后删除 `data/cache.db`、`data/cache.db-wal`、`data/cache.db-shm` 再启动即可重建。
- 命中率、容量、缓存写入错误可通过程序日志 `[Cache]` / `[ScanCache]` / `[ParseCache]` 与系统日志汇总观察（`scan_runs` 与 `ai_parse_cache` 也持久化了统计与命中次数）。

### 3.8 缓存设置页（2027-01-01 追加）

在左侧导航「识别设置」下方新增「缓存设置」，视觉沿用 `.settings-wrap` 居中窄栏与苹果式 `.switch-row`：

| 卡片 | 控件 | 对应配置 |
| --- | --- | --- |
| 缓存系统 | 启用缓存系统 | `cache.enabled`（`database_path` 保留在配置中，页面不展示） |
| 文件扫描缓存 | 启用、增量扫描、持久化、确认已删除文件、强制完整核对间隔（小时）、缺失记录保留天数 | `file_scan.enabled/incremental/persist/detect_missing/verify_interval`（UI 小时 ×3600 落盘为秒）/`missing_retention_days` |
| AI 解析缓存 | 启用、持久化、缓存规则解析、缓存 ONNX 推理、最大缓存记录数、解析记录保存天数 | `ai_parse.enabled/persist/cache_rule_parser/cache_onnx_parser/max_entries/retention_days` |

热更新实现：`Manager.UpdateConfig()` 更新两个服务的配置副本，并立即按新 `retention_days` / `max_entries` 清理解析缓存、按 `missing_retention_days` 清理过期 `missing` 扫描记录；启动时 `OpenCache()` 同样执行清理。`ParseCache.lookup` 读取已过期的旧记录时，写入路径 `pruneParseCacheTx` 也会顺带清理。

前端校验：数字字段需为非负（保留天数与记录数为整数），强制核对间隔换算为整数秒；主开关关闭时子控件禁用并同步「已关闭」徽章；保存时沿用当前 `database_path`，服务端拒绝运行时变更数据库路径。

验收：

- 新增 `TestCacheSettingsAPIPersistAndValidation`、`TestCacheSettingsLiveApply`、`TestCacheSettingsPruneImmediately`、`TestCacheSettingsPageAssets`、`TestRetentionMaxEntriesLiveUpdate`、`TestMissingRetentionPrune`，全量 `go test ./...` 通过；`node --check` 通过。
- 无头 Chrome 实测（临时容器，18090）：导航顺序「识别设置 → 缓存设置 → 日志」，页面标题/副标题与 3 张卡片渲染正确；主开关关闭后子项禁用、徽章「已关闭」，重新打开恢复；非法保存天数前端报错且不写库；有效设置（保留 15 天、缺失保留 3 天、核对间隔 2 小时、最大 50000、关闭 ONNX 缓存）保存后 `/api/config` 与页面回填一致，并已恢复默认值。
- 新镜像：`mediasorter:local-cache-settings`（sha256:b34d0de76662…），回滚标签 `mediasorter:rollback-before-cache-settings`（= `mediasorter:local-cache-v1`，sha256:9bc467652aaf…）；正式容器 `mediasorter` 按原合同替换后 healthy，页面 `/` 与 `app.js` 已包含缓存设置入口，生产配置保持默认（增量/ONNX 缓存启用、保留天数 0）。

### 3.9 第二批功能（2027-01-01 追加）：元数据缓存、定时预扫描、总览缓存管理

**WebDAV / SMB 元数据缓存**（`internal/cache/metadata`，schema v2 新表 `remote_metadata_cache`）：

- `metacache.Wrap(backend, svc)` 装饰 WebDAV / SMB 后端（本地后端与其他类型原样返回）；`store.Manager.SetDecorator` 在注册时自动包装，`Server.OpenCache()` 启动时重新 `SyncAll` 使存量后端也套上装饰器。
- 行为：`List` / `Walk` 透传真实远端结果并顺带回填缓存；`Stat` 先查未过期缓存，未命中查远端并回填；远端失败且有缓存（含过期缓存）时只读降级并计 `metadata_fallback`；`Write/Rename/Remove/MkdirAll` 成功后失效对应路径与父目录；`EnrichETag` 为 SMB 从同路径同属性缓存补齐 ETag。
- **安全边界**：远端遍历（Walk/List）失败时错误原样上抛，绝不伪造目录内容，避免扫描批次误判 `missing`；配置 `cache.metadata { enabled, persist, ttl_seconds }`（默认启用 / 3600 秒），UI「缓存设置」新增第三张卡片（分钟粒度 TTL），热更新即时生效。

**定时预扫描任务**：

- `config.Schedule` 新增 `task_type`（`organize` 默认 / `prescan`），旧配置自动补 `organize`；预扫描任务不绑定规则、不因规则删除而被清理（normalizeConfig 特判）。
- `scheduler.Scheduler` 新增 `SyncTyped` / `TypedJob`，`TaskSpec.TaskType` 透传到回调；旧 `Sync` 兼容包装。
- `Server.preScan()`：遍历全部启用存储，只填充文件扫描缓存、AI 解析缓存与元数据缓存，所有整理结果回写为 `pending`（保证后续真实整理仍处理），**不移动/重命名/删除任何文件**；与整理任务共用 `scanMu` 防重入；遍历失败按批次安全规则不标 `missing`。
- UI：定时任务页「+ 新建预扫描任务」；编辑弹窗新增「任务类型」页签（整理 / 预扫描），预扫描模式隐藏规则选择；列表任务副行显示「预扫描 · 只更新缓存」徽章；▶ 按钮对预扫描任务调用 `POST /api/prescan`。

### 3.10 预扫描范围选择（2027-01-01 追加）

按用户反馈调整：移除定时任务页独立的「+ 新建预扫描任务」按钮（统一走「新建定时任务」，弹窗内任务类型页签切换）；预扫描任务新增**扫描范围**（`Schedule.ScanScope`，格式 `storageID:路径`，与规则 source_dir 同一套解析）：

- 弹窗在预扫描类型下显示「扫描范围」字段，复用目录选择器（openPicker 增加 `prescan` 目标）；保存时前端强制要求选择范围，避免全量遍历远程存储。
- 后端 `validateScheduleInput` 校验范围格式与存储存在性；整理任务的 `scan_scope` 强制清空；启停开关保留范围。
- `preScan(ctx, scope)` 按范围过滤存储并用存储内相对路径遍历（与规则 source_dir 语义一致）；`runScheduledTaskTyped` 按 taskID 从配置读取范围；`POST /api/prescan` 支持可选 `scope` 并做同样校验；日志与系统日志显示「范围 存储名 · 路径」。
- 列表副行显示「预扫描 · 范围」；`POST /api/prescan` 对无范围旧任务兼容（全部存储）。

验收：新增 `TestPrescanScopeOnlyScansSelectedFolder`（范围外文件不进缓存、媒体文件不动、非法范围/不存在存储 400、整理任务清空范围、手动 API 范围预扫描）；全量 `go vet/build/test`、`node --check` 通过。

### 3.11 总览缓存管理三框布局（2027-01-01 追加）

按用户反馈，总览「缓存管理」从 6 格平铺改为**摘要条 + 三个独立矩形框**：

- 摘要条：综合命中率、缓存容量（`cache.db*` 文件大小）、扫描批次；
- 「文件扫描缓存」框：启用徽章、命中率、索引记录、未变化跳过（unchanged/total）、缺失记录；
- 「AI 解析缓存」框：启用徽章、命中率、缓存记录、命中 / 未命中次数、实际解析次数；
- 「远程元数据缓存」框：启用徽章、命中率、缓存记录、有效期（分钟）、断线降级次数。

CSS：`.cache-summary` / `.cache-box` / `.cache-box-stats`（框内 2×2 小格），移动端三框纵向堆叠；各框徽章随缓存开关实时变化（灰=关闭）。清理 / 重建按钮与范围下拉保留在卡片头部。

验收：`TestNewFeaturePageAssets` 更新断言（新 ID、`.cache-box` 结构）；`go test` 全绿、`node --check` 通过；部署 `mediasorter:local-cache-boxes`（sha256:8ca938ce1a90…，回滚标签 `mediasorter:rollback-before-cache-boxes`）后无头 Chrome 实测三框渲染与真实数据（索引 1 / 解析 1 / 元数据 1617，容量 4.79MB，批次 2）一致。

**总览页「缓存管理」卡片**：

- `GET /api/cache/stats`：综合命中率 + 三路命中率（扫描 = unchanged/total、解析与元数据来自 `cache_metrics` 表，schema v2 持久化，重启不丢失）、`cache.db*` 容量、三路记录数与扫描批次统计；不暴露数据库路径。
- `POST /api/cache/clear {scope: all|scan|parse|metadata}`：按范围删除缓存记录并重置对应指标；`POST /api/prescan` 手动预扫描；「重建缓存」= 清空全部 + 只读预扫描。
- UI：总览页新增卡片，6 项统计（综合/扫描/解析/元数据命中率、容量、记录数）+ 刷新按钮 + 清理范围下拉（custom-select）+ 清理/重建按钮（`appConfirm` 二次确认）；统计随总览自动加载。

**验收**（golang:1.26 容器内全绿）：

- 新增 `internal/cache/metadata` 测试（命中/降级/失效/ETag 补齐/TTL 过期/本地不包装/清理）、API 测试（预扫描只读性、定时预扫描 API 与回调分发、缓存统计与清理、元数据配置热更新与装饰器、页面静态资源）、配置测试（metadata 默认值、prescan 兼容）。
- `go vet ./...`、`go build ./...`、`go test ./...`、`node --check` 全部通过。
- **构建与部署**：新镜像 `mediasorter:local-cache-features`（sha256:4b69c8965905…），回滚标签 `mediasorter:rollback-before-cache-features`（= `local-cache-ui-clean`，sha256:28ee65973dc3…）；正式容器 `mediasorter` 按原合同替换后 healthy，schema v2 迁移成功，原配置完整保留。
- **线上只读预扫描冒烟**：`POST /api/prescan` 后本地大文件（约 600MB）大小、修改时间与 MD5 完全不变；扫描批次 2（本地存储 1 文件 new、远程存储远端 404 → 批次 failed，未确认缺失未移动文件）；元数据缓存 1617 条、解析缓存 1 条、cache.db 约 4.8MB；总览缓存管理卡片实时显示三路命中率 / 容量 / 记录数。
- **无头 Chrome UI 实测**：总览缓存管理卡片与 4 个清理范围渲染正确；「新建预扫描任务」弹窗任务类型页签联动（预扫描隐藏规则选择、切回整理恢复）、保存后列表显示「预扫描 · 只更新缓存」徽章与下次运行时间；缓存设置页元数据卡片回填（启用 / 持久化 / 60 分钟）；测试创建的定时任务已删除，生产配置还原。

### 3.12 TMDB 查询缓存（2027-01-01 追加）

**目标**：整理时持久化 TMDB 查询结果（名称、年份、ID），相同名称再次整理直接复用、不重复请求 API；「缓存设置」新增 TMDB 开关，新增「TMDB 缓存」标签以 `名称 | 年份 | id` 表格展示。

**实现**：

- `config.CacheConfig` 新增 `TMDB TMDBCacheConfig`（`enabled` / `persist`，默认均为 `true`）；旧配置没有该段时由 `Default()` 补齐；保存缓存设置后 `Manager.UpdateConfig` 立即热更新。
- 新增 `internal/cache/tmdb` 服务：缓存键 = SHA256(小写并压缩空白的查询片名 + 归一媒体类型 movie/tv/自动 + 年份线索 + 语言)，各段以 NUL 分隔；同一片名的不同大小写、多余空白、不同分辨率/集数/来源在片名与年份线索一致时共用缓存；同名不同年份线索、类型、语言互相隔离。
- `Lookup` 先读缓存（命中直接返回并增加 `hit_count` / 刷新 `last_used_at`，不调用 compute），未命中才调用 TMDB 客户端并在相同键上提供 singleflight 合并；只将 `Found=true` 且 ID 有效的结果 UPSERT 到 `tmdb_cache`，未找到、查询失败和上下文取消不写入；读失败/缓存损坏回退 API，写失败只记指标与日志，不影响整理。
- `Get` 为无 API Key 场景提供只读缓存复用。`Server.titleResolverFor` 接入缓存：有 Key 时 `Lookup`，无 Key 时 `Get`（未命中按原有行为跳过 TMDB 校验）；扫描与预览共用；命中缓存或 API 都通过 `applyTMDBResult` 重新应用 `replace_title` 与手动片名优先规则。
- SQLite schema v3：新增 `tmdb_cache`（`cache_key` 主键、查询/解析片名、媒体类型、年份线索、年份、TMDB ID、语言、完整 `result_json`、创建/最近使用时间、命中次数）；`cache_metrics` 新增 `tmdb_hit` / `tmdb_miss` / `tmdb_store` / `tmdb_write_error`；旧库迁移保留原数据。
- API：新增 `GET /api/cache/tmdb`（`q` 搜索，`limit` 1–200 / `offset` 分页，返回 `total` 与 `items`）；`GET /api/cache/stats` 增加独立 `tmdb` 统计（不改变既有综合命中率的三路口径）；`POST /api/cache/clear` 支持 `scope:"tmdb"`，`all` 同时清空 TMDB 表与指标。
- WebUI：缓存设置页「设置」新增「TMDB 缓存」卡片（启用 / 持久化）；新增第三个标签「TMDB 缓存」，三列表格中「名称」以 TMDB 解析片名为主、查询片名不同时在单元格下方标注，支持搜索、刷新与上一页/下一页；总览清理下拉增加「TMDB 缓存」范围。

**测试**：

- `internal/cache/tmdb`：键归一与隔离、首次未命中→持久保存→再次命中不调用 compute、重开数据库后仍命中（含无 API Key 只读复用）、未找到与错误不缓存、并发 singleflight、损坏结果回退并修复、缓存禁用/关闭持久化旁路、写失败不影响结果。
- `internal/cache`：新表/指标列断言、v2→v3 迁移保留旧解析/扫描/元数据记录与旧指标。
- `internal/config`：TMDB 缓存默认值与保存输出。
- `internal/api`：同名二次解析与重启后复用（mock TMDB 请求计数不增加）、关闭开关/持久化后回退 API、替换片名关闭与手动片名优先、无 API Key 缓存复用且未命中保持跳过、列表鉴权/搜索/分页、清理 `tmdb`、统计字段、设置保存热更新、页面资产。

**验收结果**：`gofmt`、`go vet ./...`、`go test ./...` 全部通过（含上述新增测试与原缓存/扫描/整理/TMDB 回归）；`node --check internal/api/dist/app.js` 通过。

### 3.13 缓存设置按卡片独立保存（2027-01-01 追加）

- **问题**：原先整个「设置」面板只有一个「保存缓存设置」按钮，并且位于「AI 解析缓存」卡片底部，但它提交整份 `cache` 配置，包含文件扫描、TMDB、AI 解析和远程元数据缓存。用户容易误解元数据缓存与 AI 解析缓存共用同一保存动作，无法只保存其中一张卡片。
- **页面**：五张卡片底部各新增一个独立主按钮：`btnSaveCacheSystem`「保存缓存系统」、`btnSaveCacheTMDB`「保存 TMDB 缓存」、`btnSaveCacheFile`「保存文件扫描缓存」、`btnSaveCacheParse`「保存 AI 解析缓存」、`btnSaveCacheMeta`「保存元数据缓存」。移除原 `btnSaveCache` 和 `cacheSaveHint`。每张卡片都有说明：只保存本卡片设置，保存后立即生效。
- **提交范围**：前端 `readCacheNumber` 负责数值校验，`saveCachePatch` 只提交本卡片的配置段：总开关提交 `enabled`；TMDB 提交 `tmdb`；文件扫描提交 `file_scan`；解析提交 `ai_parse`；元数据提交 `metadata`。保存成功后只合并本地缓存中的本段配置，不重新加载并覆盖其他卡片尚未保存的输入。AI 采集卡片的 `cache_rule_parser`、`cache_onnx_parser`、`persist` 等开关仍按卡片内完整表单提交；`invalidate_on_model_change` 和 `database_path` 继续沿用当前值。
- **服务端**：`/api/config` 的 `cache` 改为 `cacheConfigPatch`，各字段为指针，`merge` 以当前完整配置为基准只覆写已提交的字段/段；空 `database_path` 继续表示不修改；未知字段忽略、整段旧客户端提交仍兼容。`cacheCfgMu` 保护「取配置→合并→校验→写盘→热更新缓存服务」完整流程，防止同时保存不同卡片时旧配置覆盖新配置。校验失败不会写入或热更新。
- **测试**：`TestCacheSettingsPerCardSavePreservesOtherSections` 依次保存元数据、文件扫描、AI 解析、TMDB、总开关卡片，验证只改变对应配置段，其他段和数据库路径不变；并检查配置落盘一致、关闭元数据即时生效、非法 TTL 整次拒绝。页面资产断言覆盖 5 个按钮的独立处理器、局部提交、无旧按钮残留。
- **验收**：`go vet ./...`、`go test ./...` 通过（VET_EXIT=0、TEST_EXIT=0）；`node --check internal/api/dist/app.js` 通过；HTML 284 个 ID 唯一、标签配平，CSS 花括号 658/658。使用临时 Docker 实例（`127.0.0.1:18090`）和隔离的无头 Chrome 实际登录、打开「缓存设置」并点击五个按钮：按钮均可见、属于对应卡片且不重叠，旧共用按钮不存在。网络请求核对：保存元数据只提交 `metadata`，随后保存 AI 解析、文件扫描、TMDB、总开关分别只提交 `ai_parse`、`file_scan`、`tmdb`、`enabled`；修改元数据 TTL 为 45 分钟并保存后生效为 2700 秒，未保存的「增量扫描」勾选状态保持不变，且随后单独保存 AI 解析时文件扫描配置没有被顺带写入。临时实例只操作临时数据目录，没有触发媒体扫描；验证后已停止无头 Chrome、删除临时容器和验证临时目录。
- **部署**：新镜像 `mediasorter:local-cache-content`（image ID `sha256:3cd4b9d95736…`），回滚标签 `mediasorter:rollback-before-cache-save-split`（旧镜像 `bd7559f56246…`）。正式容器 `mediasorter` 替换后 ID `879fc991bcc2…`，healthy；端口 8090、data/models/media 挂载、环境变量与重启策略保持不变。线上 HTML 与 app.js 已含五个独立保存按钮和局部提交逻辑，旧共用按钮不在线上资源中。正式环境只做登录与 GET 检查，未修改缓存设置、未触发媒体扫描；检查时线上原有元数据 TTL 与 TMDB 缓存数据保持不变。

### 3.14 解析记录保存天数改为胶囊分段（2027-01-01 追加）

- 「AI 解析缓存」卡片的「解析记录保存天数」由自由数字输入改为与「中文标题语言」一致的 `.seg-control` 胶囊分段控件（参考 TMDB 语言选择样式）：**30天 / 60天 / 90天 / 永久**，对应 `retention_days` 30 / 60 / 90 / 0（永久=不过期）。`index.html` 用隐藏 `<select id="cacheRetentionDays">` + `data-seg-label`，加入 `enhanceSegmented` 注册列表；保存仍走 `btnSaveCacheParse` 局部提交 `ai_parse`。
- 旧配置中的自定义天数（如 45）打开页面时就近归入档位（≤30→30、≤60→60、其余→90、0/负→永久），保存后写回档位值；后端字段与校验不变。
- `enhanceSegmented` 增强：拦截隐藏 `<select>` 的 `disabled` 赋值并同步 `seg-disabled` 类（半透明 + not-allowed + 点击无效），使「启用 AI 解析缓存」关闭时分段控件与其余子项一致置灰；重新启用恢复。
- 验收：`go vet ./...`、`go test ./...`、`node --check`、HTML/CSS 配平通过；页面资产测试断言四个档位与分段注册逻辑。临时实例 + 无头 Chrome 实测：默认渲染四档且高亮当前值，点「60天」保存后配置为 60，点「永久」保存后为 0，旧值 45 重新进入页面显示为「60天」高亮，关闭启用开关分段置灰（opacity 0.5）、重开恢复；临时容器与 Chrome 已清理。
- 部署：镜像重建（image ID `sha256:dc64bca5d71b…`），回滚标签 `mediasorter:rollback-before-retention-seg`（`3cd4b9d95736…`）；正式容器替换后 ID `07e3e4482bd6…`，healthy，挂载/端口/环境不变。线上资源已含四档分段；生产 `retention_days` 原本即为 0（永久），未修改任何生产配置。
