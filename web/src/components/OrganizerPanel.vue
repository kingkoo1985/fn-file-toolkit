<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from "vue";
import { InfoFilled } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import { fetchAppSettings, fetchOrganizeBatchDelete, fetchOrganizeBatches, fetchOrganizeCancel, fetchOrganizeExecute, fetchOrganizePreview, fetchOrganizeStatus, fetchOrganizeUndo, saveOrganizeSettings } from "@/api/client";
import { deletePaths } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import { fileContextMenu } from "@/composables/useFileContextMenu";
import { usePolling } from "@/composables/usePolling";
import { formatTime } from "@/utils";
import type { OrganizeBatchEntry, OrganizeItem, OrganizeOptions, OrganizePhase, OrganizePreviewResult, OrganizeProgress, OrganizeReport, OrganizeSignals, OrganizeTemplate, OrganizeUndoResult } from "@/types";
import DeleteConfirmDialog from "@/components/DeleteConfirmDialog.vue";

// R2 裁决：preview/status 轮询统一 2s 间隔；10 分钟无进展（phase/done/total 签名不变）视为卡死报错停
const POLL_INTERVAL_MS = 2000;
const STALL_LIMIT_MS = 10 * 60 * 1000;
// 待定/重复明细全量分页渲染，防几万行卡死
const PAGE_SIZE = 50;

const { renameDir } = useRename();
const polling = usePolling();

// ---------- 表单 ----------
const prefix = ref("KK");
const template = ref<OrganizeTemplate>("month");
const recursive = ref(true);
const signals = reactive<OrganizeSignals>({ exif: true, video: true, filename: true, dirname: true, mtime: true });
// 其它配置（收尾动作，执行期按移动后的实际目录分布进行，预览不可见）
const cleanEmptyDirs = ref(false);
const mergeSmallDirs = ref(false);
const smallDirMin = ref(10);

/** 元数据合并开关：照片 EXIF 与视频元数据并为一项，勾/取消时两个后端信号同开同关（内部仍 EXIF 优先、视频次之） */
const metaSignal = computed({
    get: (): boolean => signals.exif || signals.video,
    set: (v: boolean) => {
        signals.exif = v;
        signals.video = v;
    },
});

/** 信号源勾选项：key 绑定 signals 字段，hint 为一句人话说明 */
const SIGNAL_ITEMS: { key: keyof OrganizeSignals; label: string; hint: string }[] = [
    { key: "filename", label: "文件名", hint: "从文件名里认出日期（比如 IMG_20260520_101010.jpg 这种带日期的文件名）" },
    { key: "dirname", label: "目录名", hint: "从文件所在的文件夹名字里取日期（比如 202605 这样的相册导出文件夹）" },
    { key: "mtime", label: "修改时间", hint: "用文件的最后修改时间估算（前面几种都认不出日期时才用它）" },
];

/** 信号来源文案（预览/报告明细行用） */
const SOURCE_TEXT: Record<string, string> = { exif: "照片时间", video: "视频时间", filename: "文件名", dirname: "目录名", mtime: "修改时间", pending: "待定", duplicate: "内容重复" };

function sourceText(source: string): string {
    return SOURCE_TEXT[source] ?? source;
}

const PHASE_TEXT: Record<OrganizePhase, string> = { "": "", previewing: "正在扫描预览", preview_done: "预览完成", scanning: "正在扫描执行计划", moving: "正在移动文件", finishing: "正在收尾（合并小目录/清理空目录）", undoing: "正在还原", done: "已完成", error: "任务失败" };

// ---------- 任务状态（轮询驱动） ----------
const progress = ref<OrganizeProgress | null>(null);
const preview = ref<OrganizePreviewResult | null>(null);
const report = ref<OrganizeReport | null>(null);
const undoResult = ref<OrganizeUndoResult | null>(null);
const currentOpId = ref("");
// 预览结果只在本次发起的预览轮询中采纳（重复轮询同份结果不会重置勾选）
let awaitingPreview = false;

const busy = computed(() => progress.value?.running === true);
const showProgress = computed(() => progress.value !== null && ["previewing", "scanning", "moving", "finishing", "undoing"].includes(progress.value.phase));
const progressPercent = computed(() => {
    const p = progress.value;
    if (!p || p.total <= 0) return 0;
    return Math.min(100, Math.round((p.done / p.total) * 100));
});

/** 把 status 轮询结果落到本地状态：报告/undo 结果一经出现持续保留（后续 phase 不清空） */
function applyStatus(st: OrganizeProgress): void {
    progress.value = st;
    if (st.report) report.value = st.report;
    if (st.undo) undoResult.value = st.undo;
    if (st.preview && awaitingPreview) {
        preview.value = st.preview;
        awaitingPreview = false;
        selectedDups.value = st.preview.duplicates.map((d) => d.from);
        dupPage.value = 1;
        pendingPage.value = 1;
    }
}

/** R2 统一轮询：preview/execute/undo 共用一份 status 轮询（2s 间隔 + 卡死上限 + 卸载自动清理） */
function startStatusPolling(): void {
    polling.start<OrganizeProgress>({
        fetcher: fetchOrganizeStatus,
        intervalMs: POLL_INTERVAL_MS,
        signature: (st) => st.phase + "/" + st.done + "/" + st.total,
        stallLimitMs: STALL_LIMIT_MS,
        until: (st) => !st.running,
        onResult: applyStatus,
        onEnd: (err) => {
            if (err) {
                ElMessage.error(err.message);
                return;
            }
            const st = progress.value;
            if (!st) return;
            if (st.phase === "error") {
                ElMessage.error("后台任务失败，请检查目录与权限后重试");
                return;
            }
            if (st.phase === "preview_done") {
                ElMessage.success("预览完成");
                return;
            }
            if (st.phase === "done" && st.report) {
                if (st.report.failed > 0) ElMessage.warning("归档完成，有 " + st.report.failed + " 项失败，详见报告");
                else if (st.report.cancelled) ElMessage.warning("归档被取消：已移动 " + st.report.moved + " 项，剩余未处理");
                else ElMessage.success("归档完成：移动 " + st.report.moved + " 项");
            }
            if (st.phase === "done" && st.undo) {
                const un = st.undo;
                const skipped = un.skipped_new_missing + un.skipped_src_taken;
                if (un.failed > 0 || un.cancelled) ElMessage.warning("还原完成：成功 " + un.restored + " 对，失败 " + un.failed + " 对");
                else ElMessage.success("还原完成：成功 " + un.restored + " 对" + (skipped > 0 ? "，跳过 " + skipped + " 对" : ""));
            }
            void refreshBatches();
        },
    });
}

function optionsPayload(): OrganizeOptions {
    return { root: renameDir.value, prefix: prefix.value.trim(), template: template.value, recursive: recursive.value, signals: { ...signals }, clean_empty_dirs: cleanEmptyDirs.value, merge_small_dirs: mergeSmallDirs.value, small_dir_min: mergeSmallDirs.value ? smallDirMin.value : 0 };
}

// ---------- 配置记忆（settings.json 的 organize 键：改了前缀/模板等下次进入沿用） ----------
let settingsLoaded = false; // 挂载恢复期间的赋值不触发保存（避免把刚读到的值原样写回）
let settingsSaveTimer: ReturnType<typeof setTimeout> | null = null;

/** 配置变化即防抖保存（500ms 合并连击；失败静默——配置记忆是锦上添花，不打扰用户；开始归档时后端还会兜底写一次） */
function scheduleSettingsSave(): void {
    if (settingsSaveTimer !== null) clearTimeout(settingsSaveTimer);
    settingsSaveTimer = setTimeout(() => {
        settingsSaveTimer = null;
        void saveOrganizeSettings({ prefix: prefix.value.trim(), template: template.value, recursive: recursive.value, signals: { ...signals }, clean_empty_dirs: cleanEmptyDirs.value, merge_small_dirs: mergeSmallDirs.value, small_dir_min: smallDirMin.value }).catch(() => undefined);
    }, 500);
}

watch([prefix, template, recursive, signals, cleanEmptyDirs, mergeSmallDirs, smallDirMin], () => {
    if (settingsLoaded) scheduleSettingsSave();
});

// 影响归档计划的配置（前缀/模板/递归/信号源）任一变化，旧预览即与将执行的计划不符：清掉预览结果，
// 「开始归档」回到禁用，强制重新预览核对（「其它配置」是执行期收尾动作，预览不体现，无需失效）
watch([prefix, template, recursive, signals], () => {
    preview.value = null;
    selectedDups.value = [];
    pendingPage.value = 1;
    dupPage.value = 1;
});

/** 任务发起成功（202）后立即本地乐观置位 running（审查 [85]）：busy 由 progress.running 派生，而首轮轮询 tick 最长
 * 要等一个轮询间隔才到——不置位则该窗口内按钮未被禁用，双击/连点第二个操作会吃到后端 409 困惑报错。
 * phase 取后端该任务的起始相位，首个真实 status 响应到达即被覆盖（applyStatus 整体替换 progress）。 */
function optimisticRunning(phase: OrganizePhase): void {
    progress.value = { running: true, phase, done: 0, total: 0, report: null, preview: null, undo: null };
}

// ---------- 第一步：预览 → 执行 ----------
async function startPreview(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.warning("请先在上方选择目录");
        return;
    }
    try {
        awaitingPreview = true;
        await fetchOrganizePreview(optionsPayload());
    } catch (e) {
        awaitingPreview = false;
        ElMessage.error((e as Error).message);
        return;
    }
    // 新预览开始：清掉上一轮的预览结果/报告/还原结果，预览期间只显示进度（旧预览表格不再残留上方）
    preview.value = null;
    selectedDups.value = [];
    pendingPage.value = 1;
    dupPage.value = 1;
    report.value = null;
    undoResult.value = null;
    optimisticRunning("previewing");
    startStatusPolling();
}

async function startExecute(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.warning("请先在上方选择目录");
        return;
    }
    const moved = preview.value ? preview.value.counts.planned : 0;
    const tip = "预览计划将移动约 " + moved + " 个文件";
    try {
        await ElMessageBox.confirm(tip + "，移动到「前缀+日期」目录（目录带前缀隔离、可随时还原）。确定继续？", "开始归档", { type: "warning", confirmButtonText: "开始归档", cancelButtonText: "取消" });
    } catch {
        return;
    }
    try {
        const data = await fetchOrganizeExecute(optionsPayload());
        currentOpId.value = data.operation_id;
    } catch (e) {
        ElMessage.error((e as Error).message);
        return;
    }
    // 新批次开始：清掉上一轮的报告/还原结果，tab 内呈现「预览 → 进度 → 新报告」的连续流
    report.value = null;
    undoResult.value = null;
    activeTab.value = "preview";
    optimisticRunning("scanning");
    startStatusPolling();
}

async function cancelTask(): Promise<void> {
    try {
        const data = await fetchOrganizeCancel();
        if (data.cancelled) ElMessage.success("已请求取消，将在当前文件处理完后停止（已完成项保留）");
        else ElMessage.warning("当前没有可取消的任务");
    } catch (e) {
        ElMessage.error((e as Error).message);
    }
}

// ---------- 预览结果：分组聚合 + 待定/重复明细（分页） ----------
const pendingPage = ref(1);
const dupPage = ref(1);

const pagedPending = computed<OrganizeItem[]>(() => {
    const list = preview.value?.pending ?? [];
    return list.slice((pendingPage.value - 1) * PAGE_SIZE, pendingPage.value * PAGE_SIZE);
});

// 重复明细勾选（默认全勾第二份）：与去重面板同款「删除」交互
const selectedDups = ref<string[]>([]);
const deletingDups = ref(false);
const showDupDeleteConfirm = ref(false);

async function deleteDups(toTrash: boolean): Promise<void> {
    if (selectedDups.value.length === 0) {
        ElMessage.warning("请先勾选要清理的重复文件");
        return;
    }
    deletingDups.value = true;
    try {
        const { deleted, failed } = await deletePaths(selectedDups.value, toTrash);
        const removed = new Set(deleted);
        if (preview.value) {
            const duplicates = preview.value.duplicates.filter((d) => !removed.has(d.from));
            preview.value = { ...preview.value, duplicates, counts: { ...preview.value.counts, duplicates: duplicates.length } };
            selectedDups.value = selectedDups.value.filter((p) => !removed.has(p));
        }
        if (deleted.length > 0) ElMessage.success((toTrash ? "已移入回收站 " : "已删除 ") + deleted.length + " 个文件");
        if (failed.length > 0) ElMessage.warning("有 " + failed.length + " 个文件未能删除（可能无权限或被占用），可稍后重试");
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        deletingDups.value = false;
    }
}

// ---------- 第二步：报告 + 还原 ----------
function reportTitle(rep: OrganizeReport): string {
    const cancelled = rep.cancelled ? " · 被取消" : "";
    const merged = rep.merged ? " · 合并小目录 " + rep.merged : "";
    const cleaned = rep.cleaned ? " · 清理空目录 " + rep.cleaned : "";
    return "归档报告：移动 " + rep.moved + " · 内容重复跳过 " + rep.dup_skipped + " · 待定 " + rep.pending + " · 失败 " + rep.failed + merged + cleaned + cancelled;
}

async function startUndo(opId: string): Promise<void> {
    if (!opId) {
        ElMessage.warning("批次 ID 缺失，可从下方批次列表还原");
        return;
    }
    try {
        await ElMessageBox.confirm("将把该批次已移动的文件/目录还原回原位置（原路径被占用或已被外部移动的对会跳过并保留线索）。确定继续？", "还原批次", { type: "warning", confirmButtonText: "还原", cancelButtonText: "取消" });
    } catch {
        return;
    }
    try {
        undoResult.value = null;
        await fetchOrganizeUndo(opId);
    } catch (e) {
        ElMessage.error((e as Error).message);
        return;
    }
    optimisticRunning("undoing");
    startStatusPolling();
}

// ---------- 历史批次（batches：还原与删除入口） ----------
const batches = ref<OrganizeBatchEntry[]>([]);
const batchesLoading = ref(false);
// 结果区两个 tab：预览结果 / 历史记录（批次列表与还原、删除入口）
const activeTab = ref<"preview" | "history">("preview");

// 切换目录后旧目录的预览/报告失效，恢复初始状态（前缀等配置与历史批次保留；运行中任务不打断，进度照常显示）
watch(renameDir, () => {
    awaitingPreview = false; // 旧目录的后台预览完成也不采纳其结果
    preview.value = null;
    report.value = null;
    undoResult.value = null;
    currentOpId.value = "";
    selectedDups.value = [];
    pendingPage.value = 1;
    dupPage.value = 1;
    activeTab.value = "preview";
});

async function refreshBatches(): Promise<void> {
    batchesLoading.value = true;
    try {
        batches.value = (await fetchOrganizeBatches()).batches ?? [];
    } catch (e) {
        // 失败保留旧列表（还原流程依赖批次列表做入口，静默清空会让用户误以为没有批次）并明示（审查 [85]）
        ElMessage.warning("获取归档批次失败：" + (e as Error).message + "（列表可能不是最新）");
    } finally {
        batchesLoading.value = false;
    }
}

/** 批次行的报告摘要文案（无报告返回占位符） */
function batchSummary(row: { report?: OrganizeReport | null }): string {
    const rep = row.report;
    if (!rep) return "—（无报告）";
    const parts: string[] = [];
    if (rep.moved > 0) parts.push("移动 " + rep.moved);
    if (rep.dup_skipped > 0) parts.push("重复 " + rep.dup_skipped);
    if ((rep.merged ?? 0) > 0) parts.push("合并 " + rep.merged);
    if ((rep.cleaned ?? 0) > 0) parts.push("清理 " + rep.cleaned);
    if (rep.failed > 0) parts.push("失败 " + rep.failed);
    return parts.length > 0 ? parts.join(" · ") : "无移动";
}

/** 点击历史批次 ID：切到「预览与报告」tab 展示该批次的落盘报告（currentOpId 随之指向该批次，「还原本批」可用） */
function viewBatchReport(row: OrganizeBatchEntry): void {
    if (!row.report) {
        ElMessage.warning("该批次没有落盘报告");
        return;
    }
    report.value = row.report;
    currentOpId.value = row.operation_id;
    undoResult.value = null;
    activeTab.value = "preview";
}

/** 删除历史批次：批次与报告记录一并清除，删除后无法再还原（二次确认明示） */
async function deleteBatch(opId: string): Promise<void> {
    try {
        await ElMessageBox.confirm("删除后该批次将无法再还原（还原线索与报告记录一并清除）。确定删除？", "删除批次", { type: "warning", confirmButtonText: "删除", cancelButtonText: "取消" });
    } catch {
        return;
    }
    try {
        await fetchOrganizeBatchDelete(opId);
        ElMessage.success("批次已删除");
        await refreshBatches();
    } catch (e) {
        ElMessage.error((e as Error).message);
    }
}

onMounted(async () => {
    // 恢复上次归档配置（settings.json：前缀/模板/递归/信号源；读失败静默用默认值）。
    // 约定：后期给 organize 键新增配置项时，恢复一律「有值才覆盖」（?? / 显式白名单 / Object.assign 不覆盖缺键），
    // 旧 settings.json 缺新键时回落表单默认值，绝不拿零值覆盖。
    try {
        const conf = (await fetchAppSettings()).organize;
        if (conf) {
            if (typeof conf.prefix === "string") prefix.value = conf.prefix; // 空串是显式保存的「无前缀」，须恢复；仅缺键（undefined）才回落默认 KK
            if (conf.template === "year" || conf.template === "month" || conf.template === "day") template.value = conf.template;
            recursive.value = conf.recursive ?? true;
            if (conf.signals) Object.assign(signals, conf.signals); // 缺的信号键不覆盖，保留默认 true
            cleanEmptyDirs.value = conf.clean_empty_dirs ?? false;
            mergeSmallDirs.value = conf.merge_small_dirs ?? false;
            if (typeof conf.small_dir_min === "number" && conf.small_dir_min >= 1 && conf.small_dir_min <= 100000) smallDirMin.value = conf.small_dir_min;
        }
    } catch {
        // 配置读失败不阻断页面，仅用默认值
    }
    settingsLoaded = true;
    // 强退重进：回放运行中任务进度、最近一次落盘报告与 preview_done 的预览结果
    try {
        const st = await fetchOrganizeStatus();
        awaitingPreview = true; // 挂载回放时也采纳 preview（F3：刷新页面后预览结果不再落回空态）
        applyStatus(st);
        if (!st.running) awaitingPreview = false; // 已完成的任务一次性采纳完毕；仍在跑的预览留给轮询采纳
        // 回放的全零报告（移动/重复/待定/失败/合并/清理全 0 且未被取消）没有任何可核对内容，只占版面——不进报告卡；
        // 需要时仍可从「历史记录」点批次 ID 查看。merged/cleaned 必须纳入：第二次归档开启收尾时常见
        // moved=0 但合并/清理实际动了文件，吞掉报告会让用户无从核对
        if (!st.running && st.report && st.report.moved === 0 && st.report.dup_skipped === 0 && st.report.pending === 0 && st.report.failed === 0 && (st.report.merged ?? 0) === 0 && (st.report.cleaned ?? 0) === 0 && !st.report.cancelled) {
            report.value = null;
        }
        if (st.running) startStatusPolling();
    } catch (e) {
        awaitingPreview = false;
        // 挂载回放失败明示（审查 [85]）：静默会让用户误判没有进行中的任务，运行中任务的进度也无处显示
        ElMessage.warning("获取归档状态失败：" + (e as Error).message + "（若有进行中的任务可刷新重试）");
    }
    await refreshBatches();
});
</script>

<template>
    <div>
        <!-- 重复明细的删除确认（默认移入回收站，取消勾选直接删除） -->
        <DeleteConfirmDialog v-model="showDupDeleteConfirm" :text="'将把勾选的 ' + selectedDups.length + ' 个重复文件删除。'" @confirm="deleteDups" />

        <!-- 功能说明（替代原三步指引卡：一行说明自适应换行，手机端不占竖向空间） -->
        <el-alert type="info" show-icon :closable="false" title="照片智能归档" description="按拍摄时间把照片和视频整理到带前缀的日期文件夹：先点「预览归档计划」核对，确认无误再点「开始归档」；整理过的文件夹带前缀好识别，30 天内随时可以整批还原。" style="margin-bottom: 12px;" />

        <!-- 归档设置 -->
        <el-card class="config-card" style="margin-bottom: 12px;">
            <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap; margin-bottom: 10px;">
                <span style="display: inline-flex; align-items: center; gap: 4px;">目录前缀：
                    <el-tooltip content="所有归档目录都会带上该前缀（如 KK202605、KK待归类），便于识别归档产物、避免与前次整理冲突" placement="top">
                        <el-icon class="hint-icon"><InfoFilled /></el-icon>
                    </el-tooltip>
                </span>
                <el-input v-model="prefix" style="width: 130px;" placeholder="如 KK" />
                <span>归档模板：</span>
                <el-radio-group v-model="template">
                    <el-radio-button value="year">按年</el-radio-button>
                    <el-radio-button value="month">按月</el-radio-button>
                    <el-radio-button value="day">按日</el-radio-button>
                </el-radio-group>
                <span>包含子目录：</span>
                <el-switch v-model="recursive" />
            </div>
            <div style="display: flex; align-items: center; gap: 18px; flex-wrap: wrap; margin-bottom: 12px;">
                <span style="display: inline-flex; align-items: center; gap: 4px;">信号源：
                    <el-tooltip placement="top">
                        <template #content>
                            <div style="max-width: 320px; line-height: 1.8;">
                                按顺序尝试，优先级从前到后，暂不支持调整顺序
                                <div style="height: 6px;"></div>
                                <b>元数据</b><br />读取照片、视频里记录的真实拍摄时间（最准确，优先使用）
                                <template v-for="s in SIGNAL_ITEMS" :key="s.key">
                                    <div style="height: 6px;"></div>
                                    <b>{{ s.label }}</b><br />{{ s.hint }}
                                </template>
                            </div>
                        </template>
                        <el-icon class="hint-icon"><InfoFilled /></el-icon>
                    </el-tooltip>
                </span>
                <span style="display: inline-flex; align-items: center; gap: 4px;">
                    <el-checkbox v-model="metaSignal">元数据</el-checkbox>
                </span>
                <span v-for="s in SIGNAL_ITEMS" :key="s.key" style="display: inline-flex; align-items: center; gap: 4px;">
                    <el-checkbox v-model="signals[s.key]">{{ s.label }}</el-checkbox>
                </span>
            </div>
            <div style="display: flex; align-items: center; gap: 18px; flex-wrap: wrap; margin-bottom: 12px;">
                <span style="display: inline-flex; align-items: center; gap: 4px;">其它配置
                    <el-tooltip placement="top">
                        <template #content>
                            <div style="max-width: 320px; line-height: 1.8;">
                                <b>清理旧目录</b><br />归档完成后，把已经搬空的旧文件夹删掉（连带删掉因此变空的上级文件夹）；里面还有文件的文件夹不会动
                                <div style="height: 6px;"></div>
                                <b>并小目录</b><br />归档完成后，照片数量太少的归档文件夹（少于「小目录最小值」）会被合并进后面第一个数量达标的文件夹<br />比如只拍了 1 张、2 张的文件夹，会一直并到后面第一个满 10 张（假设最小值为 10）的文件夹里<br />注意：合并发生在归档执行完之后，按实际结果进行，预览里看不到；合并的移动也记录在批次里，点「还原」可以整批回到归档前的样子
                            </div>
                        </template>
                        <el-icon class="hint-icon"><InfoFilled /></el-icon>
                    </el-tooltip>
                </span>
                <el-checkbox v-model="cleanEmptyDirs">清理旧目录</el-checkbox>
                <el-checkbox v-model="mergeSmallDirs">并小目录</el-checkbox>
                <span v-if="mergeSmallDirs" style="display: inline-flex; align-items: center; gap: 4px;">
                    小目录最小值
                    <el-input-number v-model="smallDirMin" :min="1" :max="100000" :step="1" step-strictly style="width: 130px;" />
                </span>
            </div>
            <div style="display: flex; gap: 12px; flex-wrap: wrap; align-items: center;">
                <el-button type="primary" :loading="busy" :disabled="busy" @click="startPreview()">预览归档计划</el-button>
                <el-button type="danger" :disabled="busy || !preview" @click="startExecute()">开始归档</el-button>
            </div>
        </el-card>

        <el-alert v-if="progress && progress.phase === 'error'" type="error" title="后台任务失败" description="请检查目录与权限后重试；若在执行中失败，已移动项可在「历史记录」中还原" show-icon :closable="false" style="margin-bottom: 12px;" />

        <!-- 结果区（两个 tab：预览结果 / 历史记录，历史批次与还原、删除入口都在历史记录 tab） -->
        <el-card class="result-card" style="margin-bottom: 12px;">
            <el-tabs v-model="activeTab">
                <el-tab-pane label="预览与报告" name="preview">
                    <template v-if="preview">
                        <div class="result-head" style="margin-bottom: 10px;">
                            <span style="font-weight: 600;">计划移动 {{ preview.counts.planned }} · 待定 {{ preview.counts.pending }} · 内容重复 {{ preview.counts.duplicates }}</span>
                            <span v-if="preview.counts.hash_failures > 0" style="color: #e6a23c; font-size: 12px;">判重降级 {{ preview.counts.hash_failures }} 次（不确定时保留移动）</span>
                        </div>
                        <el-alert v-if="preview.sync_hint" type="warning" title="疑似同步目录" description="所选目录里检测到同步软件的标记文件（如 .syncthing）。建议先等同步稳定后再归档，避免和同步软件互相干扰；也可以继续操作" show-icon :closable="false" style="margin-bottom: 10px;" />
                        <el-alert v-if="preview.counts.prefixed > 0" type="warning" title="该前缀已有未完成的整理" :description="'检测到 ' + preview.counts.prefixed + ' 个带「' + prefix + '」前缀的目录（上次归档尚未还原或清理）。预览不含其内容，但「开始归档」会被拒绝：请先在「历史记录」还原旧批次，或更换前缀。'" show-icon :closable="false" style="margin-bottom: 10px;" />
                        <el-alert v-if="preview.counts.archived > 0" type="info" title="已归档目录跳过" :description="'检测到 ' + preview.counts.archived + ' 个日期命名的已有目录（如 202605），已视为归档区：其内文件不再纳入移动计划，避免重复整理。'" show-icon :closable="false" style="margin-bottom: 10px;" />
            <el-table :data="preview.groups" max-height="480" empty-text="没有需要移动的文件" @row-contextmenu="(row: { dir: string }, _col: unknown, ev: MouseEvent) => fileContextMenu(ev, row.dir, true)">
                <el-table-column type="expand">
                    <template #default="{ row }">
                        <div style="padding: 6px 24px;">
                            <div v-for="it in row.sample" :key="it.from" style="padding: 2px 0; font-size: 12px; color: #606266; cursor: default;" @contextmenu.prevent="fileContextMenu($event, it.from, false)">{{ it.from }} <span style="color: #909399;">→</span> {{ it.to }}（{{ it.meta ? sourceText(it.source) + " · " + it.meta : sourceText(it.source) }}）</div>
                            <div v-if="row.count > row.sample.length" style="color: #909399; font-size: 12px; padding-top: 4px;">…其余 {{ row.count - row.sample.length }} 项类似</div>
                        </div>
                    </template>
                </el-table-column>
                <el-table-column label="目标目录" min-width="220" show-overflow-tooltip>
                    <template #default="{ row }">{{ row.dir }}</template>
                </el-table-column>
                <el-table-column label="文件数" width="90" align="center">
                    <template #default="{ row }">{{ row.count }}</template>
                </el-table-column>
            </el-table>

            <!-- 待定明细（全量分页） -->
            <template v-if="preview.pending.length > 0">
                <div style="font-weight: 600; margin: 14px 0 6px;">待定明细（无法判定日期，将移入「{{ prefix }}待归类」）</div>
                <el-table :data="pagedPending" max-height="480" @row-contextmenu="(row: { from: string }, _col: unknown, ev: MouseEvent) => fileContextMenu(ev, row.from, false)">
                    <el-table-column label="原路径" min-width="320" show-overflow-tooltip>
                        <template #default="{ row }">{{ row.from }}</template>
                    </el-table-column>
                    <el-table-column label="原因" width="100" align="center">
                        <template #default="{ row }"><el-tag size="small" type="warning">{{ sourceText(row.source) }}</el-tag></template>
                    </el-table-column>
                </el-table>
                <el-pagination v-if="preview.pending.length > PAGE_SIZE" v-model:current-page="pendingPage" :page-size="PAGE_SIZE" :total="preview.pending.length" layout="prev, pager, next, total" style="margin-top: 8px; justify-content: flex-end;" />
            </template>

            <!-- 内容重复明细（默认勾选第二份，可删除；与去重面板同款交互） -->
            <template v-if="preview.duplicates.length > 0">
                <div style="display: flex; justify-content: space-between; align-items: center; flex-wrap: wrap; gap: 8px; margin: 14px 0 6px;">
                    <span style="font-weight: 600;">内容重复明细（目标已存在同内容，未移动；已勾选 {{ selectedDups.length }} 个）</span>
                    <el-button size="small" type="danger" :loading="deletingDups" :disabled="busy || selectedDups.length === 0" @click="showDupDeleteConfirm = true">删除（{{ selectedDups.length }}）</el-button>
                </div>
                <el-checkbox-group v-model="selectedDups">
                    <div v-for="d in preview.duplicates.slice((dupPage - 1) * PAGE_SIZE, dupPage * PAGE_SIZE)" :key="d.from" style="padding: 4px 0; display: flex; align-items: center; gap: 8px; cursor: default;" @contextmenu.prevent="fileContextMenu($event, d.from, false)">
                        <el-checkbox :value="d.from" style="margin-right: 0;">
                            <span style="font-size: 12px;">{{ d.from }}</span>
                        </el-checkbox>
                        <span style="color: #909399; font-size: 12px;">与 {{ d.to }} 内容相同</span>
                    </div>
                </el-checkbox-group>
                <el-pagination v-if="preview.duplicates.length > PAGE_SIZE" v-model:current-page="dupPage" :page-size="PAGE_SIZE" :total="preview.duplicates.length" layout="prev, pager, next, total" style="margin-top: 8px; justify-content: flex-end;" />
            </template>
                        <div class="hint-bar">
                            <el-icon><InfoFilled /></el-icon>
                            <span>展开目录行可看抽样明细（每个目录最多显示 5 条）。预览不会移动任何文件，确认无误后点「开始归档」。如果目标文件夹里已有同名文件，会自动在后面加「 (2)」这样的序号；内容完全相同的文件则跳过不动</span>
                        </div>
                    </template>

                    <!-- 归档/还原进度（running 期间展示，完成后原地接报告） -->
                    <div v-if="showProgress" style="margin-top: 16px; border-top: 1px solid #ebeef5; padding-top: 14px;">
                        <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
                            <span style="font-weight: 600;">{{ progress ? PHASE_TEXT[progress.phase] : "" }}</span>
                            <span v-if="progress && progress.total > 0" style="color: #909399;">{{ progress.done }} / {{ progress.total }}</span>
                            <el-button v-if="progress && ['scanning', 'moving', 'finishing', 'undoing'].includes(progress.phase)" size="small" type="warning" @click="cancelTask()">取消任务</el-button>
                        </div>
                        <el-progress :percentage="progressPercent" style="margin-top: 10px;" />
                    </div>

                    <!-- 第二步：归档报告与还原结果（与预览同 tab，前后两步） -->
                    <div v-if="report" style="margin-top: 16px; border-top: 1px solid #ebeef5; padding-top: 14px;">
                        <div class="result-head" style="margin-bottom: 10px;">
                            <span style="font-weight: 600;">{{ reportTitle(report) }}</span>
                            <div class="result-actions">
                                <el-button size="small" :disabled="busy || !currentOpId" @click="startUndo(currentOpId)">还原本批</el-button>
                                <el-button size="small" @click="activeTab = 'history'">历史批次</el-button>
                            </div>
                            <el-tag v-if="report.cancelled" size="small" type="warning">被取消</el-tag>
                        </div>
                        <el-alert v-if="report.failed > 0" type="warning" :title="'有 ' + report.failed + ' 项失败'" show-icon :closable="false" style="margin-bottom: 8px;" />
                        <el-collapse v-if="report.failed_list.length > 0 || report.dup_list.length > 0">
                            <el-collapse-item v-if="report.failed_list.length > 0" :title="'失败明细（' + report.failed_list.length + '）'">
                                <div v-for="(ln, i) in report.failed_list" :key="i" class="list-line">{{ ln }}</div>
                            </el-collapse-item>
                            <el-collapse-item v-if="report.dup_list.length > 0" :title="'内容重复明细（' + report.dup_list.length + '）'">
                                <div v-for="(ln, i) in report.dup_list" :key="i" class="list-line">{{ ln }}</div>
                            </el-collapse-item>
                        </el-collapse>
                        <div class="hint-bar">
                            <el-icon><InfoFilled /></el-icon>
                            <span>报告已保存，关掉应用重新打开还能查看。点「还原本批」会把本批移动的所有文件放回原位置；如果不再需要前缀，可以到文件管理器里手动给目录改名</span>
                        </div>
                    </div>

                    <!-- 还原结果 -->
                    <div v-if="undoResult" style="margin-top: 16px; border-top: 1px solid #ebeef5; padding-top: 14px;">
                        <div class="result-head" style="margin-bottom: 10px;">
                            <span style="font-weight: 600;">还原结果：成功 {{ undoResult.restored }} 对 · 跳过 {{ undoResult.skipped_new_missing + undoResult.skipped_src_taken }} · 失败 {{ undoResult.failed }}<template v-if="(undoResult.cleaned_dirs ?? 0) > 0"> · 清理空目录 {{ undoResult.cleaned_dirs }}</template></span>
                            <el-tag v-if="undoResult.cancelled" size="small" type="warning">被取消</el-tag>
                        </div>
                        <div v-if="undoResult.batch_kept" style="font-size: 13px; color: #e6a23c;">有未还原项，批次文件已保留剩余行（还原线索不丢），可处理后再次还原</div>
                        <el-collapse v-if="undoResult.detail.length > 0" style="margin-top: 8px;">
                            <el-collapse-item :title="'未还原明细（' + undoResult.detail.length + '）'">
                                <div v-for="(ln, i) in undoResult.detail" :key="i" class="list-line">{{ ln }}</div>
                            </el-collapse-item>
                        </el-collapse>
                    </div>

                    <el-empty v-if="!preview && !report && !undoResult && !showProgress" description="选择目录后点「预览归档计划」：按拍摄时间把照片、视频整理到带前缀的日期目录，归档完还可以检查报告"></el-empty>
                </el-tab-pane>
                <el-tab-pane :label="batches.length > 0 ? '历史记录（' + batches.length + '）' : '历史记录'" name="history">
                    <div style="display: flex; justify-content: flex-end; margin-bottom: 8px;">
                        <el-button size="small" :loading="batchesLoading" @click="refreshBatches()">刷新批次</el-button>
                    </div>
                    <el-table :data="batches" max-height="480" empty-text="暂无归档批次（执行归档后生成）">
                        <el-table-column label="批次" min-width="170" show-overflow-tooltip>
                            <template #default="{ row }">
                                <el-button link type="primary" @click="viewBatchReport(row as OrganizeBatchEntry)">{{ row.operation_id }}</el-button>
                            </template>
                        </el-table-column>
                        <el-table-column label="时间" width="165">
                            <template #default="{ row }">{{ formatTime(row.mtime) }}</template>
                        </el-table-column>
                        <el-table-column label="可还原对数" width="100" align="center">
                            <template #default="{ row }">{{ row.lines }}<span v-if="row.bad_lines > 0" style="color: #e6a23c;">（+{{ row.bad_lines }} 坏行）</span></template>
                        </el-table-column>
                        <el-table-column label="报告摘要" min-width="170" show-overflow-tooltip>
                            <template #default="{ row }">{{ batchSummary(row) }}</template>
                        </el-table-column>
                        <el-table-column label="操作" width="150" align="center">
                            <template #default="{ row }">
                                <el-button size="small" :disabled="busy" @click="startUndo(row.operation_id)">还原</el-button>
                                <el-button size="small" type="danger" plain :disabled="busy" @click="deleteBatch(row.operation_id)">删除</el-button>
                            </template>
                        </el-table-column>
                    </el-table>
                    <div class="hint-bar">
                        <el-icon><InfoFilled /></el-icon>
                        <span>批次保留 30 天，到期自动清理（清理后无法再还原）。点批次编号可查看该批次的报告；点「还原」把该批次移动的文件放回原位置；点「删除」清除批次记录，之后无法再还原</span>
                    </div>
                </el-tab-pane>
            </el-tabs>
        </el-card>

    </div>
</template>

<style scoped>
/* 折叠清单/建议的明细行 */
.list-line { padding: 3px 0; font-size: 12px; color: #606266; line-height: 1.6; word-break: break-all; }
</style>
