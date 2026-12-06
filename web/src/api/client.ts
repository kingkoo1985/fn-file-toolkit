import type { AppSettings, DedupAlgo, DedupSample, DedupScanResult, EmptyDirsScanResult, FsListResult, HistoryItem, LargeFilesScanResult, MeInfo, OrganizeBatchEntry, OrganizeOptions, OrganizeSavedSettings, OrganizeProgress, PreviewItem, RenameExecuteResult, RenameFileItem, RenameSubmitItem, RenameTemplate, RenameUndoResult } from "@/types";

// 网关前缀与页面同源，直接用绝对路径调用后端 API
const API_BASE = "/app/fn-file-toolkit/api";

interface ApiOptions {
    method?: string;
    body?: unknown;
}

/** 后端 API 统一封装：对象 body 自动 JSON 序列化，非 2xx 抛出后端 error 或 HTTP 状态码 */
async function api<T>(path: string, options: ApiOptions = {}): Promise<T> {
    const opts: RequestInit & { headers: Record<string, string> } = { method: options.method || "GET", headers: {} };
    if (options.body !== undefined) {
        opts.headers["Content-Type"] = "application/json";
        opts.body = JSON.stringify(options.body);
    }
    const res = await fetch(API_BASE + path, opts);
    let data: unknown = null;
    try {
        data = await res.json();
    } catch {
        data = null;
    }
    if (!res.ok) {
        const err = data as { error?: string } | null;
        throw new Error((err && err.error) || "HTTP " + res.status);
    }
    return data as T;
}

/** 获取当前登录用户 */
export function fetchMe(): Promise<MeInfo> {
    return api<MeInfo>("/me");
}

/** 读应用配置 settings.json（按模块分键，当前含 organize 归档设置） */
export function fetchAppSettings(): Promise<AppSettings> {
    return api<AppSettings>("/settings");
}

/** 保存归档面板配置（settings.json 的 organize 键，下次进入沿用） */
export function saveOrganizeSettings(s: OrganizeSavedSettings): Promise<{ saved: boolean }> {
    return api<{ saved: boolean }>("/settings/organize", { method: "PUT", body: s });
}

/** 列出目录（用于目录浏览对话框与右键入口路径探测） */
export function fetchFsList(path: string): Promise<FsListResult> {
    return api<FsListResult>("/fs/list?path=" + encodeURIComponent(path));
}

/** 列出目录下待重命名文件（extensions 为空列出全部） */
export function fetchRenameFiles(path: string, extensions: string): Promise<{ files: RenameFileItem[] }> {
    return api<{ files: RenameFileItem[] }>("/rename/files?path=" + encodeURIComponent(path) + "&extensions=" + extensions);
}

/** 按模板生成重命名预览 */
export function fetchRenamePreview(files: string[], template: RenameTemplate): Promise<{ preview: PreviewItem[] }> {
    return api<{ preview: PreviewItem[] }>("/rename/preview", { method: "POST", body: { files, template } });
}

/** 执行重命名 */
export function fetchRenameExecute(renameList: RenameSubmitItem[]): Promise<RenameExecuteResult> {
    return api<RenameExecuteResult>("/rename/execute", { method: "POST", body: { rename_list: renameList } });
}

/** 查询重命名历史 */
export function fetchRenameHistory(limit: number): Promise<{ history: HistoryItem[] }> {
    return api<{ history: HistoryItem[] }>("/rename/history?limit=" + limit);
}

/** 撤销一次重命名操作 */
export function fetchRenameUndo(operationId: string): Promise<RenameUndoResult> {
    return api<RenameUndoResult>("/rename/undo/" + encodeURIComponent(operationId), { method: "POST" });
}

/** 扫描目录下的重复文件（按大小分组后用所选算法与采样档位的采样哈希判定） */
export function fetchDedupScan(path: string, algo: DedupAlgo, sample: DedupSample): Promise<DedupScanResult> {
    return api<DedupScanResult>("/dedup/scan", { method: "POST", body: { path, algo, sample } });
}

/** 扫描目录下的空文件夹（含仅含垃圾文件的目录） */
export function fetchEmptyDirsScan(path: string): Promise<EmptyDirsScanResult> {
    return api<EmptyDirsScanResult>("/emptydirs/scan", { method: "POST", body: { path } });
}

/** 扫描目录下大于 minSizeMB 的大文件（按大小降序） */
export function fetchLargeFilesScan(path: string, minSizeMB: number): Promise<LargeFilesScanResult> {
    return api<LargeFilesScanResult>("/largefiles/scan", { method: "POST", body: { path, min_size_mb: minSizeMB } });
}

/** 启动归档预览后台任务（202 立即返回，结果经 status 轮询 phase=preview_done 取回） */
export function fetchOrganizePreview(opts: OrganizeOptions): Promise<{ started: boolean }> {
    return api<{ started: boolean }>("/organize/preview", { method: "POST", body: opts });
}

/** 启动归档执行后台任务（202 立即返回 operation_id，进度与报告经 status 轮询取回） */
export function fetchOrganizeExecute(opts: OrganizeOptions): Promise<{ operation_id: string }> {
    return api<{ operation_id: string }>("/organize/execute", { method: "POST", body: opts });
}

/** 轮询归档后台任务进度（running 实时进度 / preview_done 聚合预览 / done 报告与 undo 结果） */
export function fetchOrganizeStatus(): Promise<OrganizeProgress> {
    return api<OrganizeProgress>("/organize/status");
}

/** 取消正在执行的归档任务（下一项移动前停止，已完成项保留） */
export function fetchOrganizeCancel(): Promise<{ cancelled: boolean }> {
    return api<{ cancelled: boolean }>("/organize/cancel", { method: "POST" });
}

/** 列出历史归档批次（按时间倒序，附报告摘要；从未执行过返回空列表；超过 30 天的批次后端自动清理） */
export function fetchOrganizeBatches(): Promise<{ batches: OrganizeBatchEntry[] }> {
    return api<{ batches: OrganizeBatchEntry[] }>("/organize/batches");
}

/** 删除一个历史批次（批次与报告记录一并清除，删除后该批次无法再还原） */
export function fetchOrganizeBatchDelete(operationId: string): Promise<{ deleted: boolean }> {
    return api<{ deleted: boolean }>("/organize/batches/" + encodeURIComponent(operationId), { method: "DELETE" });
}

/** 还原一个归档批次（202 立即返回，结果经 status 轮询 phase=done 的 undo 字段取回） */
export function fetchOrganizeUndo(operationId: string): Promise<{ started: boolean; operation_id: string }> {
    return api<{ started: boolean; operation_id: string }>("/organize/undo/" + encodeURIComponent(operationId), { method: "POST" });
}
