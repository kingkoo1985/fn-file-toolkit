<script setup lang="ts">
import { ref, watch } from "vue";
import { InfoFilled, Folder } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import "element-plus/es/components/message/style/css";
import { fetchEmptyDirsScan } from "@/api/client";
import { deletePaths } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import { fileContextMenu } from "@/composables/useFileContextMenu";
import type { EmptyDirsScanResult } from "@/types";
import DeleteConfirmDialog from "@/components/DeleteConfirmDialog.vue";

const { renameDir } = useRename();

const loading = ref(false);
const result = ref<EmptyDirsScanResult | null>(null);
const selected = ref<string[]>([]);
// 扫描请求序号：目录变化会使旧响应失效，迟到响应不回写结果
let scanSeq = 0;

// 切换目录后旧目录的扫描结果失效，恢复初始状态
watch(renameDir, () => {
    scanSeq++;
    result.value = null;
    selected.value = [];
});

/** 目录类型文案（参数用 string 适配表格 slot 的 row 类型） */
function kindText(kind: string): string {
    return kind === "junk" ? "仅垃圾文件" : "完全空";
}

/** 目录类型标签颜色 */
function kindTag(kind: string): "success" | "warning" {
    return kind === "junk" ? "warning" : "success";
}

async function scan(): Promise<void> {
    if (!renameDir.value) {
        ElMessage.warning("请先在上方选择目录");
        return;
    }
    const seq = ++scanSeq;
    loading.value = true;
    result.value = null;
    selected.value = [];
    try {
        const data = await fetchEmptyDirsScan(renameDir.value);
        if (seq !== scanSeq) return; // 期间目录已变，丢弃旧结果
        result.value = data;
        if (result.value.dirs.length === 0) {
            ElMessage.success("没有发现空文件夹");
        } else {
            selected.value = result.value.dirs.map((d) => d.path);
        }
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        loading.value = false;
    }
}

const deleting = ref(false);
const showDeleteConfirm = ref(false);

/** 勾选目录删除（toTrash=true 移入系统回收站，否则直接删除），成功后自动重新扫描（删除子目录后父目录可能变空） */
async function deleteSelected(toTrash: boolean): Promise<void> {
    if (selected.value.length === 0) {
        ElMessage.warning("请先勾选待删除的目录");
        return;
    }
    deleting.value = true;
    try {
        const { deleted, failed } = await deletePaths(selected.value, toTrash);
        if (deleted.length > 0) {
            ElMessage.success((toTrash ? "已移入回收站 " : "已删除 ") + deleted.length + " 个目录");
        }
        if (failed.length > 0) {
            ElMessage.warning("有 " + failed.length + " 个目录未能删除（可能无权限或被占用），可稍后重试");
        }
        await scan();
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        deleting.value = false;
    }
}
</script>

<template>
    <div>
        <el-alert type="info" show-icon :closable="false" title="空文件夹清理" description="扫描两类可清理的文件夹：「完全空」（里面什么都没有）和「仅垃圾文件」（里面只有系统自动生成的文件，如 .DS_Store、Thumbs.db）。注意：只包含空子文件夹的外层文件夹不会出现在结果里，删掉里面的空文件夹后重新扫描，它自己就会出现。" style="margin-bottom: 12px;" />
        <el-card class="config-card" style="margin-bottom: 12px;">
            <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
                <el-button type="primary" :loading="loading" @click="scan()">扫描空文件夹</el-button>
            </div>
        </el-card>

        <el-card v-if="result" class="result-card">
            <template #header>
                <div class="result-head">
                    <span>扫描结果：{{ result.dir_count }} 个可清理目录（已勾选 {{ selected.length }} 个）</span>
                    <el-button size="small" type="danger" :loading="deleting" :disabled="selected.length === 0" @click="showDeleteConfirm = true">删除（{{ selected.length }}）</el-button>
                </div>
            </template>
            <el-table :data="result.dirs" max-height="480" empty-text="没有发现空文件夹" @selection-change="(rows: { path: string }[]) => (selected = rows.map((row) => row.path))" @row-contextmenu="(row: { path: string }, _col: unknown, ev: MouseEvent) => fileContextMenu(ev, row.path, true)">
                <el-table-column type="selection" width="50" align="center" />
                <el-table-column label="目录路径" min-width="300" show-overflow-tooltip>
                    <template #default="{ row }"><span class="dir-cell"><el-icon><Folder /></el-icon>{{ row.path }}</span></template>
                </el-table-column>
                <el-table-column label="类型" width="130" align="center">
                    <template #default="{ row }">
                        <el-tag :type="kindTag(row.kind)" size="small">{{ kindText(row.kind) }}</el-tag>
                    </template>
                </el-table-column>
            </el-table>
            <div class="hint-bar">
                <el-icon><InfoFilled /></el-icon>
                <span>在目录行上点右键可在文件管理器中打开或查看属性；删除默认移入系统回收站（可还原）；删除后自动重新扫描，新变空的父目录会出现在结果中</span>
            </div>
        </el-card>
        <el-empty v-else-if="!loading" description="选择目录后点击「扫描空文件夹」，查找空目录与仅含垃圾文件的目录"></el-empty>
        <DeleteConfirmDialog v-model="showDeleteConfirm" :text="'将把勾选的 ' + selected.length + ' 个目录（含其中的垃圾文件）删除。'" @confirm="deleteSelected" />
    </div>
</template>
