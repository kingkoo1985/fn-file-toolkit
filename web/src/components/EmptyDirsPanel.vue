<script setup lang="ts">
import { ref } from "vue";
import { InfoFilled, Folder } from "@element-plus/icons-vue";
import { ElMessage, ElMessageBox } from "element-plus";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import { fetchEmptyDirsScan } from "@/api/client";
import { moveToTrashbin } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import type { EmptyDirsScanResult } from "@/types";

const { renameDir } = useRename();

const loading = ref(false);
const result = ref<EmptyDirsScanResult | null>(null);
const selected = ref<string[]>([]);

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
    loading.value = true;
    result.value = null;
    selected.value = [];
    try {
        result.value = await fetchEmptyDirsScan(renameDir.value);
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

/** 勾选目录移入 fnOS 系统回收站，成功后自动重新扫描（删除子目录后父目录可能变空） */
async function deleteSelected(): Promise<void> {
    if (selected.value.length === 0) {
        ElMessage.warning("请先勾选待删除的目录");
        return;
    }
    try {
        await ElMessageBox.confirm("将把勾选的 " + selected.value.length + " 个目录（含其中的垃圾文件）移入 fnOS 系统回收站，可随时还原。确定继续？", "移入回收站", { type: "warning", confirmButtonText: "移入回收站", cancelButtonText: "取消" });
    } catch {
        return;
    }
    deleting.value = true;
    try {
        const { deleted, failed } = await moveToTrashbin(selected.value);
        if (deleted.length > 0) {
            ElMessage.success("已移入回收站 " + deleted.length + " 个目录");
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
        <el-card class="config-card" style="margin-bottom: 12px;">
            <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
                <el-button type="primary" :loading="loading" @click="scan()">扫描空文件夹</el-button>
                <el-tooltip content="「完全空」= 目录内没有任何内容；「仅垃圾文件」= 目录内只有系统生成的文件（.DS_Store / Thumbs.db / desktop.ini）。注意：只包含空子目录的外层目录不会被标记，删除内层后重新扫描即可" placement="top">
                    <el-icon class="hint-icon"><InfoFilled /></el-icon>
                </el-tooltip>
            </div>
        </el-card>

        <el-card v-if="result" class="result-card">
            <template #header>
                <div class="result-head">
                    <span>扫描结果：{{ result.dir_count }} 个可清理目录（已勾选 {{ selected.length }} 个）</span>
                    <el-button size="small" type="danger" :loading="deleting" :disabled="selected.length === 0" @click="deleteSelected()">移入回收站（{{ selected.length }}）</el-button>
                </div>
            </template>
            <el-table :data="result.dirs" max-height="480" empty-text="没有发现空文件夹" @selection-change="(rows: { path: string }[]) => (selected = rows.map((row) => row.path))">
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
                <span>删除即移入 fnOS 系统回收站（可还原）；删除后自动重新扫描，新变空的父目录会出现在结果中</span>
            </div>
        </el-card>
        <el-empty v-else-if="!loading" description="选择目录后点击「扫描空文件夹」，查找空目录与仅含垃圾文件的目录"></el-empty>
    </div>
</template>
