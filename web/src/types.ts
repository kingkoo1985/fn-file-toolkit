/** 后端 /api/me 返回的当前登录用户信息 */
export interface MeInfo {
    uid: number;
    username: string;
    isadmin: boolean;
}

/** /api/fs/list 返回的子目录项 */
export interface FsDirItem {
    name: string;
    path: string;
}

/** /api/fs/list 返回结构 */
export interface FsListResult {
    current: string;
    parent: string;
    dirs: FsDirItem[];
}

/** /api/rename/files 返回的文件项 */
export interface RenameFileItem {
    name: string;
    path: string;
    size: number;
    mtime: number;
}

/** 编号顺序的排序方式：name=自然排序 mtime=修改时间 size=文件大小（均升序） */
export type RenameSortKey = "name" | "mtime" | "size";

/** 预览行状态：ok=可改名 same=同名 conflict=冲突 error=非法文件名 */
export type PreviewStatus = "ok" | "same" | "conflict" | "error";

/** /api/rename/preview 返回的预览行 */
export interface PreviewItem {
    original_path: string;
    original_name: string;
    new_name: string;
    status: PreviewStatus;
}

/** 重命名模式：series=批量命名 replace=文字替换 custom=添加前后缀 */
export type RenameMode = "series" | "replace" | "custom";

/** 序号位置：prefix=加在文件名前 suffix=加在扩展名前 */
export type NumberingPosition = "prefix" | "suffix";

/** 重命名规则模板（三种模式共用一个结构） */
export interface RenameTemplate {
    mode: RenameMode;
    series_name: string;
    season: number;
    start_episode: number;
    pattern: string;
    customPattern: string;
    auto_detect: boolean;
    prefix: string;
    suffix: string;
    replace_from: string;
    replace_to: string;
    numbering: boolean;
    numbering_start: number;
    numbering_digits: number;
    numbering_position: NumberingPosition;
}

/** /api/rename/execute 单文件执行结果 */
export interface RenameExecuteItemResult {
    ok: boolean;
    message: string;
}

/** /api/rename/execute 返回结构 */
export interface RenameExecuteResult {
    success_count: number;
    fail_count: number;
    results: RenameExecuteItemResult[];
}

/** 重命名提交项（original_path + 新文件名） */
export interface RenameSubmitItem {
    original_path: string;
    new_name: string;
}

/** 历史记录中的单文件明细 */
export interface HistoryFileItem {
    original_path: string;
    new_path: string;
}

/** /api/rename/history 返回的历史批次 */
export interface HistoryItem {
    operation_id: string;
    renamed_at: string;
    username: string;
    file_count: number;
    files: HistoryFileItem[];
}

/** /api/rename/undo 返回结构 */
export interface RenameUndoResult {
    success: boolean;
    success_count: number;
}

/** 扫描类接口（dedup/emptydirs/largefiles）返回的扫描统计 */
export interface ScanStats {
    scanned_files: number;
    scanned_dirs: number;
    scanned_bytes: number;
}

/** 去重哈希算法 */
export type DedupAlgo = "md5" | "sha256";

/** 去重采样段大小档位（头/中/尾各采一段；小于 3×档位的文件等效全量比对） */
export type DedupSample = "64k" | "1m" | "10m";

/** 去重组内的文件项 */
export interface DedupFileInfo {
    path: string;
    name: string;
    mtime: number;
}

/** 去重结果组（同一指纹的文件互为重复） */
export interface DedupGroup {
    fingerprint: string;
    size: number;
    count: number;
    wasted: number;
    files: DedupFileInfo[];
}

/** /api/dedup/scan 返回结构 */
export interface DedupScanResult {
    stats: ScanStats;
    groups: DedupGroup[];
    group_count: number;
    total_wasted: number;
    hash_error_count: number;
}

/** 空目录类型：empty=完全空 junk=仅含系统垃圾文件 */
export type EmptyDirKind = "empty" | "junk";

/** /api/emptydirs/scan 返回的目录项 */
export interface EmptyDirInfo {
    path: string;
    name: string;
    kind: EmptyDirKind;
}

/** /api/emptydirs/scan 返回结构 */
export interface EmptyDirsScanResult {
    stats: ScanStats;
    dirs: EmptyDirInfo[];
    dir_count: number;
}

/** /api/largefiles/scan 返回的文件项 */
export interface LargeFileInfo {
    path: string;
    name: string;
    size: number;
    mtime: number;
}

/** /api/largefiles/scan 返回结构 */
export interface LargeFilesScanResult {
    stats: ScanStats;
    files: LargeFileInfo[];
    file_count: number;
    total_size: number;
}

/** 归档日期信号链开关：决定后端为每个文件尝试哪些日期来源 */
export interface OrganizeSignals {
    exif: boolean;
    video: boolean;
    filename: boolean;
    dirname: boolean;
    mtime: boolean;
}

/** 归档目录模板：month=YYYYMM 按月 day=YYYYMMDD 按日 year=YYYY 按年 */
export type OrganizeTemplate = "month" | "day" | "year";

/** 一次归档预览/执行的参数；clean_empty_dirs=归档后清理被搬空的源目录 merge_small_dirs=归档后并小目录 small_dir_min=小目录最小值（收尾两项在执行期生效，预览不可见） */
export interface OrganizeOptions {
    root: string;
    prefix: string;
    template: OrganizeTemplate;
    recursive: boolean;
    signals: OrganizeSignals;
    clean_empty_dirs: boolean;
    merge_small_dirs: boolean;
    small_dir_min: number;
}

/** 归档单文件计划项：from=原路径 to=目标路径 source=命中的信号源（exif|video|filename|dirname|mtime|pending|duplicate）；meta=预览抽样备注「机型 HH:MM」（仅 exif 项，帮用户核对相机时钟漂移） */
export interface OrganizeItem {
    from: string;
    to: string;
    source: string;
    meta?: string;
}

/** 归档计划统计：planned=按日期归档 duplicates=内容重复跳过 pending=待归类 hash_failures=判重降级次数 archived=已视为归档区跳过的日期命名目录数 prefixed=当前前缀的已有目录数（上次整理未还原） */
export interface OrganizeCounts {
    planned: number;
    duplicates: number;
    pending: number;
    hash_failures: number;
    archived: number;
    prefixed: number;
}

/** 预览聚合形态的单个目标目录分组：正常项不逐行返回，按目录聚合 + 每目录抽样最多 5 条 */
export interface OrganizePreviewGroup {
    dir: string;
    count: number;
    sample: OrganizeItem[];
}

/** /api/organize/preview 的聚合预览结果（经 status 轮询取回） */
export interface OrganizePreviewResult {
    groups: OrganizePreviewGroup[];
    pending: OrganizeItem[];
    duplicates: OrganizeItem[];
    counts: OrganizeCounts;
    sync_hint: boolean;
}

/** 一次执行的完整结果；uid=发起用户（后端归属隔离用，前端仅回显）；merged/cleaned=收尾并小目录/清理空目录计数（旧报告无此键，按缺省 0） */
export interface OrganizeReport {
    uid?: number;
    cancelled?: boolean;
    moved: number;
    dup_skipped: number;
    pending: number;
    failed: number;
    merged?: number;
    cleaned?: number;
    failed_list: string[];
    dup_list: string[];
}

/** undo 还原结果计数与明细（经 status 轮询的 undo 字段取回）；cleaned_dirs=还原后顺手清理的空产物目录数（旧报告无此键按 0） */
export interface OrganizeUndoResult {
    restored: number;
    skipped_new_missing: number;
    skipped_src_taken: number;
    failed: number;
    cleaned_dirs?: number;
    cancelled: boolean;
    batch_kept: boolean;
    detail: string[];
}

/** 归档后台任务阶段：previewing|preview_done|scanning|moving|finishing|undoing|done|error（空串=尚无任务；finishing=收尾并小目录/清理空目录） */
export type OrganizePhase = "" | "previewing" | "preview_done" | "scanning" | "moving" | "finishing" | "undoing" | "done" | "error";

/** /api/organize/status 轮询返回的进度（preview/execute/undo 共用一份）；uid=发起用户（后端归属隔离用，前端仅回显） */
export interface OrganizeProgress {
    running: boolean;
    phase: OrganizePhase;
    done: number;
    total: number;
    uid?: number;
    report: OrganizeReport | null;
    preview: OrganizePreviewResult | null;
    undo: OrganizeUndoResult | null;
}

/** /api/organize/batches 列表单条：一个历史批次文件的摘要 */
export interface OrganizeBatchEntry {
    operation_id: string;
    mtime: number;
    lines: number;
    bad_lines: number;
    report: OrganizeReport | null;
}

/** 归档面板持久化配置（settings.json 的 organize 键）：下次进入沿用上次设置。
 *  字段全部可选——后期新增配置键后，旧 settings.json 缺该键，恢复端须回落默认值（见 OrganizerPanel 恢复逻辑）。 */
export interface OrganizeSavedSettings {
    prefix?: string;
    template?: OrganizeTemplate;
    recursive?: boolean;
    signals?: Partial<OrganizeSignals>;
    clean_empty_dirs?: boolean;
    merge_small_dirs?: boolean;
    small_dir_min?: number;
}

/** 应用配置文件 settings.json：按模块分键，后期其它模块可扩展自己的键 */
export interface AppSettings {
    organize?: OrganizeSavedSettings;
}
