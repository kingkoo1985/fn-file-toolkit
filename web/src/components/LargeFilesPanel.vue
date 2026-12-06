<script setup lang="ts">
import { ref, watch } from "vue";
import { InfoFilled } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import "element-plus/es/components/message/style/css";
import { fetchLargeFilesScan } from "@/api/client";
import { deletePaths } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import { fileContextMenu } from "@/composables/useFileContextMenu";
import { formatBytes, formatTime } from "@/utils";
import DeleteConfirmDialog from "@/components/DeleteConfirmDialog.vue";
import type { LargeFilesScanResult } from "@/types";

const { renameDir } = useRename();

const minSizeMB = ref(100);
const loading = ref(false);
const result = ref<LargeFilesScanResult | null>(null);
const selected = ref<string[]>([]);
// 扫描请求序号：目录变化会使旧响应失效，迟到响应不回写结果
let scanSeq = 0;

// 切换目录后旧目录的扫描结果失效，恢复初始状态（大小阈值等配置保留）
watch(renameDir, () => {
    scanSeq++;
    result.value = null;
    selected.value = [];
});

async function scan(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.warning("请先在上方选择目录");
        return;
    }
    if (!Number.isFinite(minSizeMB.value) || minSizeMB.value < 1 || minSizeMB.value > 1048576) {
        ElMessage.warning("大小阈值需在 1 ~ 1048576 MB 之间");
        return;
    }
    const seq = ++scanSeq;
    loading.value = true;
    result.value = null;
    selected.value = [];
    try {
        const data = await fetchLargeFilesScan(renameDir.value, Math.floor(minSizeMB.value));
        if (seq !== scanSeq) return; // 期间目录已变，丢弃旧结果
        result.value = data;
        if (result.value.files.length === 0) {
            ElMessage.success("没有发现超过阈值的大文件");
        }
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        loading.value = false;
    }
}

/** 勾选的文件总大小 */
function selectedSize(): number {
    if (!result.value) return 0;
    return result.value.files.filter((f) => selected.value.includes(f.path)).reduce((sum, f) => sum + f.size, 0);
}

const deleting = ref(false);
const showDeleteConfirm = ref(false);

/** 勾选文件删除（toTrash=true 移入系统回收站，否则直接删除），成功后从结果中剔除并重算统计 */
async function deleteSelected(toTrash: boolean): Promise<void> {
    if (selected.value.length === 0) {
        ElMessage.warning("请先勾选待删除的文件");
        return;
    }
    deleting.value = true;
    try {
        const { deleted, failed } = await deletePaths(selected.value, toTrash);
        const removed = new Set(deleted);
        const files = result.value!.files.filter((f) => !removed.has(f.path));
        result.value = { ...result.value!, files, file_count: files.length, total_size: files.reduce((sum, f) => sum + f.size, 0) };
        selected.value = [];
        if (deleted.length > 0) {
            ElMessage.success((toTrash ? "已移入回收站 " : "已删除 ") + deleted.length + " 个文件");
        }
        if (failed.length > 0) {
            ElMessage.warning("有 " + failed.length + " 个文件未能删除（可能无权限或被占用），可稍后重试");
        }
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        deleting.value = false;
    }
}
</script>

<template>
    <div>
        <el-card class="config-card" style="margin-bottom: 12px;">
            <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
                <span>查找大于</span>
                <el-input-number v-model="minSizeMB" :min="1" :max="1048576" :step="50" style="width: 140px;" />
                <span>MB 的文件</span>
                <el-button type="primary" :loading="loading" @click="scan()">开始扫描</el-button>
            </div>
        </el-card>

        <el-card v-if="result" class="result-card">
            <template #header>
                <div class="result-head">
                    <span>扫描结果：{{ result.file_count }} 个大文件，共 {{ formatBytes(result.total_size) }}（已勾选 {{ selected.length }} 个 / {{ formatBytes(selectedSize()) }}）</span>
                    <el-button size="small" type="danger" :loading="deleting" :disabled="selected.length === 0" @click="showDeleteConfirm = true">删除（{{ selected.length }}）</el-button>
                </div>
            </template>
            <el-table :data="result.files" max-height="480" empty-text="没有发现超过阈值的大文件" @selection-change="(rows: { path: string }[]) => (selected = rows.map((row) => row.path))" @row-contextmenu="(row: { path: string }, _col: unknown, ev: MouseEvent) => fileContextMenu(ev, row.path, false)">
                <el-table-column type="selection" width="50" align="center" />
                <el-table-column label="文件名" min-width="220" show-overflow-tooltip>
                    <template #default="{ row }">{{ row.name }}</template>
                </el-table-column>
                <el-table-column label="大小" width="110" sortable :sort-method="(a: { size: number }, b: { size: number }) => a.size - b.size">
                    <template #default="{ row }"><span style="color: #e6a23c; font-weight: 600;">{{ formatBytes(row.size) }}</span></template>
                </el-table-column>
                <el-table-column label="修改时间" width="170">
                    <template #default="{ row }"><span style="color: #909399;">{{ formatTime(row.mtime) }}</span></template>
                </el-table-column>
                <el-table-column label="路径" min-width="260" show-overflow-tooltip>
                    <template #default="{ row }"><span style="color: #909399;">{{ row.path }}</span></template>
                </el-table-column>
            </el-table>
            <div class="hint-bar">
                <el-icon><InfoFilled /></el-icon>
                <span>在文件行上点右键可直接打开、定位到文件管理器或查看属性；删除默认移入系统回收站（可还原），不会直接释放空间；确认无需保留时可再到系统回收站清空</span>
            </div>
        </el-card>
        <el-empty v-else-if="!loading" description="选择目录后点击「开始扫描」，按大小从大到小列出大文件"></el-empty>
        <DeleteConfirmDialog v-model="showDeleteConfirm" :text="'将把勾选的 ' + selected.length + ' 个文件（共 ' + formatBytes(selectedSize()) + '）删除。'" @confirm="deleteSelected" />
    </div>
</template>
