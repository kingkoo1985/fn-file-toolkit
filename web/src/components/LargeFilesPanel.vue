<script setup lang="ts">
import { ref } from "vue";
import { InfoFilled } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import { fetchLargeFilesScan } from "@/api/client";
import { moveToTrashbin } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import { formatBytes, formatTime } from "@/utils";
import type { LargeFilesScanResult } from "@/types";

const { renameDir } = useRename();

const minSizeMB = ref(100);
const loading = ref(false);
const result = ref<LargeFilesScanResult | null>(null);
const selected = ref<string[]>([]);

async function scan(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.warning("请先在上方选择目录");
        return;
    }
    if (!Number.isFinite(minSizeMB.value) || minSizeMB.value < 1 || minSizeMB.value > 1048576) {
        ElMessage.warning("大小阈值需在 1 ~ 1048576 MB 之间");
        return;
    }
    loading.value = true;
    result.value = null;
    selected.value = [];
    try {
        result.value = await fetchLargeFilesScan(renameDir.value, Math.floor(minSizeMB.value));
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

/** 勾选文件移入 fnOS 系统回收站，成功后从结果中剔除并重算统计 */
async function deleteSelected(): Promise<void> {
    if (selected.value.length === 0) {
        ElMessage.warning("请先勾选待删除的文件");
        return;
    }
    try {
        await ElMessageBox.confirm("将把勾选的 " + selected.value.length + " 个文件（共 " + formatBytes(selectedSize()) + "）移入 fnOS 系统回收站，可随时还原。确定继续？", "移入回收站", { type: "warning", confirmButtonText: "移入回收站", cancelButtonText: "取消" });
    } catch {
        return;
    }
    deleting.value = true;
    try {
        const { deleted, failed } = await moveToTrashbin(selected.value);
        const removed = new Set(deleted);
        const files = result.value!.files.filter((f) => !removed.has(f.path));
        result.value = { ...result.value!, files, file_count: files.length, total_size: files.reduce((sum, f) => sum + f.size, 0) };
        selected.value = [];
        if (deleted.length > 0) {
            ElMessage.success("已移入回收站 " + deleted.length + " 个文件");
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
                    <el-button size="small" type="danger" :loading="deleting" :disabled="selected.length === 0" @click="deleteSelected()">移入回收站（{{ selected.length }}）</el-button>
                </div>
            </template>
            <el-table :data="result.files" max-height="480" empty-text="没有发现超过阈值的大文件" @selection-change="(rows: { path: string }[]) => (selected = rows.map((row) => row.path))">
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
                <span>删除即移入 fnOS 系统回收站（可还原），不会直接释放空间；确认无需保留时可再到系统回收站清空</span>
            </div>
        </el-card>
        <el-empty v-else-if="!loading" description="选择目录后点击「开始扫描」，按大小从大到小列出大文件"></el-empty>
    </div>
</template>
