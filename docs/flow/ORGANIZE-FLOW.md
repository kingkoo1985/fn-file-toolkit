# 照片归档（organize）全流程审核文档

本文档描述「文件管家 → 照片智能归档」功能的完整生命周期，供重新审核。以当前代码实际行为为准（非变更日志）。

## 1. 功能概览

把用户选定的 NAS 目录里的媒体文件，按「拍摄时间信号链」归档到 `前缀+YYYYMM`（month 模板，另有 day/year）目录；无日期线索的落入 `前缀+待归类`；归档目录永久带前缀（便于识别归档产物、避免与前次整理冲突，不再需要时可在文件管理器中手动改名）。

**涉及代码**（`apps/fn-file-toolkit/` 下）：

| 文件 | 职责 |
|---|---|
| `src/organize.go` | 计划扫描、预览聚合、执行移动、取消、undo、HTTP 端点 |
| `src/organize_dates.go` | 五级信号源的日期解析（EXIF/视频/文件名/目录名/mtime）+ 抽样机型备注 |
| `src/organize_noreplace_linux*.go` | renameat2(RENAME_NOREPLACE) 系统调用封装（amd64=316 / arm64=276） |
| `src/organize_noreplace_other.go` | 非 Linux 平台降级实现（Lstat 探测 + Rename） |
| `web/src/components/OrganizerPanel.vue` | 前端交互（预览→执行→报告→撤销） |

## 2. 端点与生命周期总览

| 端点 | 模式 | 说明 |
|---|---|---|
| `POST /api/organize/preview` | 后台任务（202 + 轮询） | 只读扫描，产出聚合预览，不移动任何文件 |
| `POST /api/organize/execute` | 后台任务（202 + 轮询） | 按计划逐项移动，写批次文件与报告 |
| `POST /api/organize/cancel` | 同步 | 取消进行中的后台任务（preview/execute/undo） |
| `GET /api/organize/status` | 轮询 | 进度骨架 + 详情（按 uid 归属隔离） |
| `GET /api/organize/batches` | 同步 | 历史批次列表（uid 隔离）；mtime 超过 30 天的批次连同报告在列时自动清理（过期即放弃还原线索） |
| `DELETE /api/organize/batches/{opID}` | 同步 | 删除单个历史批次（归属校验与 undo 同语义，删除即放弃还原线索） |
| `POST /api/organize/undo` | 后台任务（202 + 轮询） | 按批次文件逆序还原 |
| `GET /api/settings` | 同步 | 读整份应用配置 settings.json（按模块分键，前端取 organize 键恢复上次设置） |
| `PUT /api/settings/organize` | 同步 | 保存归档面板配置（前缀/模板/递归/信号源；execute 启动时后端亦兜底写入） |

运行互斥：全进程同一把 `organizeMu` + `Running` 标志，preview/execute/undo 任何时刻只有一个在跑（409 拒绝并发）。

```mermaid
stateDiagram-v2
    [*] --> previewing: preview
    previewing --> preview_done
    preview_done --> [*]: 前端停止轮询
    [*] --> scanning: execute
    scanning --> moving
    moving --> done
    moving --> done: cancel（rep.cancelled=true）
    moving --> error
    [*] --> undoing: undo
    undoing --> done
    undoing --> error
```

## 3. 计划扫描（planOrganize，preview 与 execute 共用）

两遍遍历，**不移动任何文件**：

**第一遍（目录）**：建立「目录 → 最近一层命中 `parseDirDate` 的日期」继承表（自身目录名是日期则用之，否则沿用最近命中祖先）；隐藏目录、以整理前缀开头的目录整棵排除（已归档区不重扫，root 一级者计入 `prefixed`）；**root 一级日期命名的目录（如手动去前缀后的 `202605`）同样视为已归档区整棵排除**（计入 `archived`，深层日期目录不排——dirname 信号与相册导出场景依赖它们）。

**第二遍（文件）**，逐文件过闸：

1. **点开头（`.`）的隐藏文件/目录与 `@` 开头的 fnOS 系统条目整体排除**（`.sync*` 同步残件、`.DS_Store`、`.kkprobe` 等，`walkFiles` 的 `skipScanEntry` 在两遍遍历源头挡下，绝不进计划绝不移动）；不以点开头但以 `.tmp` / `.kkpart` 结尾的残件同样跳过；非 recursive 只扫 root 一级；
2. `size==0` 或 mtime 距今不足 60 秒（稳定窗口）→ 整项跳过本轮（**不计任何统计**），下轮再收；
3. **日期信号链**（见 §3.1）决定目标目录：命中 → `前缀+YYYYMM`；全不命中 → `前缀+待归类`（source=pending）；
4. **冲突预判**：目标已存在同名且 size 相同 → 双侧 quickHash(md5)：
   - 全同 → 计入 `Duplicates`，不产生移动项（源留原地，零删除）；
   - 不同 → 照常进 items（序号留执行期 `uniqueDest` 处理）；
   - 任一侧哈希读失败 → **有意安全降级**：不判重、照常进 items、计 `HashFailures` 让用户可感知——宁可多一步重命名，不在不确定时丢移动项。

另：root 一级存在 `.sync*` 隐藏目录（Syncthing 等）→ `SyncHint=true`，前端提示整理期间可能产生同步冲突。

### 3.1 日期信号链（decideDate）

```mermaid
flowchart TD
    A["文件"] --> B{"扩展名属 exifDateExts<br/>(jpg/jpeg/heic/heif/tif/tiff)"}
    B -- 是 --> C["readEXIFDate<br/>Original 优先、DateTime 回落<br/>经 parseEXIFTimestamp 拒脏值"]
    C --> Z{"saneDate 护栏<br/>1980 ≤ 年份 ≤ now+1天"}
    Z -- 通过 --> R1["source=exif"]
    B -- 否/失败 --> D{"扩展名属 videoDateExts<br/>(mp4/mov/m4v)"}
    Z -- 不通过 --> D
    D -- 是 --> E["readVideoDate（mvhd 创建时间）"]
    E --> Z2{"saneDate"}
    Z2 -- 通过 --> R2["source=video"]
    D -- 否/失败 --> F["parseFilenameDate 文件名时间戳"]
    Z2 -- 不通过 --> F
    F --> Z3{"saneDate"}
    Z3 -- 通过 --> R3["source=filename"]
    F -- 否/失败 --> G{"dirname 信号开 且<br/>祖先目录名是日期"}
    Z3 -- 不通过 --> G
    G -- 是且 saneDate --> R4["source=dirname"]
    G -- 否 --> H{"mtime 信号开"}
    H -- 是且 saneDate --> R5["source=mtime"]
    H -- 否 --> P["source=pending → 前缀+待归类"]
```

要点：

- **链上每一级都要过 `saneDate` 护栏**（年份 ≥1980 且不晚于 now+1 天），脏值沿链降级，而不是整体失败。
- EXIF 内部：`parseEXIFTimestamp` 精确拒绝 `0000:00:00 00:00:00`、`1970:01:01*`、`1904:01:01*`（epoch 误差占位值），其余交 `time.Parse` 校验日期真实性；**Original 无效自动回落 DateTime**。
- IO 策略：EXIF/视频均只读头窗（1MB / 2MB）+ 必要时尾窗，大文件不整读；HEIC 的 Exif item 越出头窗且文件 ≤64MB 才回退全量读。
- 已知局限（设计取舍）：相机**时钟漂移**（如尼康 D5200 慢 8 个月）是源数据错误，EXIF 本身合法、护栏拦不住——程序不猜真值，把判断材料摆到预览抽样里（§4 的 meta 备注）交用户人工核对。

## 4. 预览（preview）

`planOrganize` 产出后经 `buildPreviewResult` 聚合：

- **groups**：按目标目录分组，正常项不逐行返回，每目录只带 `count` + **抽样 ≤5 条**（`src/organize.go:506-511`）；
- **归档痕迹提示**：counts 附 `prefixed`（root 一级当前前缀目录数——上次整理未还原，execute 将 400）与 `archived`（root 一级日期命名目录数——已视为归档区跳过），前端预览区以警示条呈现，教育用户先还原/换前缀；
- 抽样中 `source=exif` 的项附加 **meta 备注**：`readEXIFMetaNote` 读同文件 EXIF 的 Make/Model + 拍摄时刻，拼成 `"NIKON CORPORATION NIKON D5200 03:57"`：
  - 时刻与归档信号**同源同校验**——同样走 `parseEXIFTimestamp`（拒绝全零/1970/1904 脏值、Original 无效回落 DateTime），只取 `HH:MM`；
  - 机型缺失只给时刻，全缺给空串（前端不展示）；
  - 只在抽样项上读（每目录 ≤5 条、头窗 1MB），IO 增量可控；批次文件与执行路径不使用 meta；
- **pending / duplicates**：明细全列；
- 所有切片字段保证非 nil（空时序列化为 `[]` 而非 `null`，防前端 `.length` 崩溃）。

## 5. 执行（execute）

```mermaid
flowchart TD
    S["POST execute"] --> V["校验: 根存在 / 前缀非空无分隔符<br/>/ root 一级无同前缀目录(幂等防重跑冲突) / ACL 可写"]
    V --> L["持互斥置 Running, 202 返回 operation_id"]
    L --> PL["planOrganize 重扫计划"]
    PL --> LP{"逐项 (it) 循环"}
    LP -- "ctx 已取消" --> CX["rep.cancelled=true<br/>failed_list 记「剩余 N 项」<br/>保留已完成项, 中断"]
    LP -- 正常 --> M1["organizeMoveOne"]
    M1 --> M2{"目标名被占?"}
    M2 -- "是且内容全同<br/>(size+quickHash)" --> DUP["dup_skipped++ 进重复清单<br/>源留原地 (零删除)"]
    M2 -- "是且不同" --> SEQ["uniqueDest 加序号 (2)..(N)"]
    M2 -- 否 --> ST["resolveStaleCopy 残局闭环"]
    ST -- "源与目标内容全同" --> DEL["删源闭环, 计 moved, 记批次行"]
    ST -- "无残局" --> PR["目录权限预检 (按目录缓存)<br/>源父目录+目标目录各一次「建+删」探测"]
    PR -- 失败 --> F1["整项计 failed, 不执行移动"]
    PR -- 通过 --> MV["moveFileSafe → moveFileSafeEx"]
    SEQ --> PR
    MV --> RN{"renameNoReplace<br/>renameat2(RENAME_NOREPLACE)"}
    RN -- 成功 --> OK["moved++, 追加批次行"]
    RN -- "EEXIST 目标被外部抢占" --> F2["整项计 failed 提示「重跑自动判重或加序号」<br/>绝不覆盖"]
    RN -- "EXDEV 跨卷" --> CP["copy 路径: dst+'.kkpart' 临时名<br/>io.Copy → chmod 保源权限<br/>→ renameNoReplace 转正 → 删源"]
    CP -- "转正后删源失败" --> F3["残局: 提示「残留副本可稍后在重复清单中清理」<br/>不做自动闭环 (人工闭环优先)"]
    OK --> WR["报告落盘 reports/opID.json<br/>phase=done"]
    CX --> WR
    DUP --> LP
    F1 --> LP
    F2 --> LP
    OK --> LP2["下一项"]
```

**零覆盖核心（renameat2）**：所有移动/转正一律经 `renameNoReplace`——内核级原子语义，目标已存在返回 EEXIST 而绝不替换，消灭「先探测空闲、后 rename」两步之间被 SMB/文件管理器/同步软件抢占目标名的覆盖竞态。ENOSYS/EINVAL/ENOTSUP（老内核）降级为 Lstat+Rename 的 `renameFallback`（Windows 开发态也走此路径）。

**取消语义**：`cancel` 端点触发 context，每项移动前检查；被取消的批次 `cancelled=true`（独立字段，不算 failed），已完成项保留、批次文件完整——可 undo 部分还原，也可直接重跑（幂等）。

**幂等重跑**：前缀目录已存在时 execute 启动校验直接 400 拒绝（防同前缀重入）；换前缀或先 undo 后再跑。重扫时已归档区（前缀目录）整棵排除，重复内容自动判重。

## 6. 撤销（undo）

按批次文件（`history/opID.txt`，每行 `from\x1fto`）**逆序**还原：

| 情形 | 处理 |
|---|---|
| 新路径已不存在（外部已动过） | `skipped_new_missing++`，该对线索消耗 |
| 原路径已被占用 | **零覆盖铁律**：绝不覆盖，`skipped_src_taken++`，对保留 |
| 正常 | 重建原目录 → `moveFileSafe`（同样 renameNoReplace）还原，`restored++` |
| 取消 | `cancelled=true`，未处理对全部保留在批次文件 |
| 坏行（无 \x1f） | 原样保留回写，不丢数据 |

批次文件善后：全部成功（或已无可还原内容）→ 删除批次与报告文件；否则**原子重写**（临时名 + rename 转正，绝不 O_TRUNC 直写——防止崩溃丢全部剩余还原线索），`batch_kept=true` 可再次 undo。

## 7. 安全铁律汇总

| 铁律 | 落点 |
|---|---|
| **零覆盖** | 移动/转正/undo 全走 renameNoReplace（renameat2），EEXIST 即跳过计失败 |
| **零删除** | 程序唯一合法删除用户文件的场景是 `resolveStaleCopy`（删「已确认同内容的副本之源」）；其余一律不删 |
| **不确定即不动** | 哈希读失败不判重（降级进 items）、探测错误视为占用、mtime 不稳整项跳过 |
| **审计先行** | 每次成功移动先追加批次行（审计写失败只记日志不回滚——文件已动，不能为审计倒回） |
| **uid 归属隔离** | 进度详情/报告/批次列表按发起用户 uid 隔离，他人只见进度骨架 |
| **崩溃可恢复** | 批次文件逐行追加、undo 原子重写、报告落盘、强退重进回放最近报告 |

## 8. 数据落盘位置

- 批次文件：`pkgVar/organize/history/<opID>.txt`（`from\x1fto` 逐行）
- 执行报告：`pkgVar/organize/reports/<opID>.json`
- 应用配置：`pkgVar/settings.json`（`{"organize": {...}}` 按模块分键，原子写；后期其它模块可扩展自己的键）

---

作者：hehuosheng
版本：v1.1（2026-12-05，对应代码 src/organize.go / src/organize_dates.go 当前 master 工作区状态；v1.1 移除收尾 finalize 功能——归档目录保留前缀，不再需要时手动改名）
