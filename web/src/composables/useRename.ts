import { reactive, ref, watch } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import { fetchRenameExecute, fetchRenameFiles, fetchRenamePreview } from "@/api/client";
import type { PreviewItem, RenameFileItem, RenameSortKey, RenameTemplate } from "@/types";

// 模块级单例状态：重命名核心状态被 App/规则配置/预览结果多个组件共享
const renameDir = ref("");
const renamePreview = ref<PreviewItem[]>([]);
const previewLoading = ref(false);
const executing = ref(false);
const previewed = ref(false);
// 目录中实际存在的扩展名（预览时刷新）与用户勾选的扩展名（空=全部文件）
const dirExts = ref<string[]>([]);
const selectedExts = ref<string[]>([]);
// 编号顺序排序方式：决定传给后端预览的文件顺序，编号跟着该顺序走
const sortKey = ref<RenameSortKey>("name");
const sortDesc = ref(false);

const renameTemplate = reactive<RenameTemplate>({
    mode: "series",
    series_name: "",
    season: 1,
    start_episode: 1,
    pattern: "{series_name}.S{season:02d}E{episode:03d}.{ext}",
    customPattern: "{series_name}.S{season:02d}E{episode:03d}.{ext}",
    auto_detect: true,
    prefix: "",
    suffix: "",
    replace_from: "",
    replace_to: "",
    numbering: false,
    numbering_start: 1,
    numbering_digits: 2,
    numbering_position: "prefix"
});

/** 从文件名提取小写扩展名（不含点），无扩展名返回空串 */
function fileExt(name: string): string {
    const m = /\.([^.]+)$/.exec(name);
    return m ? m[1].toLowerCase() : "";
}

/** 统计目录文件里实际出现的扩展名并按用户勾选过滤（未勾选=不过滤） */
function filterByExt(files: RenameFileItem[]): RenameFileItem[] {
    const extSet = new Set<string>();
    for (const f of files) {
        const e = fileExt(f.name);
        if (e) extSet.add(e);
    }
    dirExts.value = [...extSet].sort();
    if (selectedExts.value.length === 0) return files;
    return files.filter((f) => selectedExts.value.includes(fileExt(f.name)));
}

/** 按当前排序方式排文件列表（决定编号顺序）：name 用后端自然排序（倒序时反转），mtime/size 按升降序 */
function sortFiles(files: RenameFileItem[]): RenameFileItem[] {
    const dir = sortDesc.value ? -1 : 1;
    if (sortKey.value === "mtime") return [...files].sort((a, b) => (a.mtime - b.mtime) * dir);
    if (sortKey.value === "size") return [...files].sort((a, b) => (a.size - b.size) * dir);
    return sortDesc.value ? [...files].reverse() : files;
}

// 切换目录后旧扩展名列表失效，清空列表与勾选
watch(renameDir, () => {
    dirExts.value = [];
    selectedExts.value = [];
});

/** 组装提交给后端的模板：自定义格式时用 customPattern 覆盖 pattern */
function templatePayload(): RenameTemplate {
    const t: RenameTemplate = { ...renameTemplate };
    if (t.mode === "series" && t.pattern === "custom") {
        t.pattern = t.customPattern || "{series_name}.S{season:02d}E{episode:03d}.{ext}";
    }
    return t;
}

/** 预览重命名效果 */
async function previewRename(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.error("请选择文件目录");
        return;
    }
    if (renameTemplate.mode === "series" && !renameTemplate.series_name.trim()) {
        ElMessage.error("请填写名称");
        return;
    }
    previewLoading.value = true;
    try {
        const filesData = await fetchRenameFiles(renameDir.value, "");
        const files = sortFiles(filterByExt(filesData.files || []));
        if (files.length === 0) {
            renamePreview.value = [];
            previewed.value = true;
            ElMessage.warning("目录下没有匹配的文件");
            return;
        }
        const data = await fetchRenamePreview(files.map((f) => f.path), templatePayload());
        renamePreview.value = data.preview || [];
        previewed.value = true;
    } catch (e) {
        ElMessage.error("预览失败: " + ((e as Error).message || "未知错误"));
    } finally {
        previewLoading.value = false;
    }
}

/** 确认并执行重命名（过滤空名与未变化的行），完成后自动刷新预览 */
async function executeRename(): Promise<void> {
    if (renamePreview.value.length === 0) return;
    try {
        await ElMessageBox.confirm("确定要执行重命名操作吗？", "确认", { type: "warning" });
    } catch {
        return;
    }
    executing.value = true;
    try {
        const renameList = renamePreview.value.filter((item) => item.new_name.trim() !== "" && item.new_name !== item.original_name).map((item) => ({ original_path: item.original_path, new_name: item.new_name.trim() }));
        if (renameList.length === 0) {
            ElMessage.warning("没有需要改名的文件（名称均未变化，可先编辑「新文件名」列）");
            return;
        }
        const data = await fetchRenameExecute(renameList);
        if (data.fail_count > 0) {
            const firstFail = (data.results || []).find((r) => !r.ok);
            ElMessage.warning("成功 " + data.success_count + " 个，失败 " + data.fail_count + " 个：" + (firstFail ? firstFail.message : ""));
        } else {
            ElMessage.success("成功重命名 " + data.success_count + " 个文件");
        }
        renamePreview.value = [];
        await previewRename();
    } catch (e) {
        ElMessage.error("重命名失败: " + ((e as Error).message || "未知错误"));
    } finally {
        executing.value = false;
    }
}

/** 清空预览（切换目录/模式时调用） */
function clearPreview(): void {
    renamePreview.value = [];
    previewed.value = false;
}

export function useRename() {
    return { renameDir, renameTemplate, renamePreview, previewLoading, executing, previewed, dirExts, selectedExts, sortKey, sortDesc, previewRename, executeRename, clearPreview };
}
