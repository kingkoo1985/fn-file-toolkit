<script setup lang="ts">
import { InfoFilled } from "@element-plus/icons-vue";
import { useRename } from "@/composables/useRename";
import type { PreviewStatus, RenameSortKey } from "@/types";

const { renamePreview, executing, executeRename, sortKey, sortDesc, previewLoading, previewRename } = useRename();

const STATUS_TEXT: Record<PreviewStatus, string> = { ok: "✓", same: "同名", conflict: "冲突", error: "非法" };
const STATUS_TAG: Record<PreviewStatus, "success" | "info" | "danger"> = { ok: "success", same: "info", conflict: "danger", error: "danger" };

const SORT_LABEL: Record<RenameSortKey, string> = { name: "名称", mtime: "时间", size: "大小" };
const SORT_ORDER: RenameSortKey[] = ["name", "mtime", "size"];

function statusText(s: PreviewStatus): string {
    return STATUS_TEXT[s] || s;
}

function statusTagType(s: PreviewStatus): "success" | "info" | "danger" {
    return STATUS_TAG[s] || "info";
}

/** 点击列头循环切换排序并重新预览：名称↑→名称↓→时间↑→时间↓→大小↑→大小↓，编号顺序跟着排序走 */
function cycleSort(): void {
    if (!sortDesc.value) {
        sortDesc.value = true;
    } else {
        sortDesc.value = false;
        sortKey.value = SORT_ORDER[(SORT_ORDER.indexOf(sortKey.value) + 1) % SORT_ORDER.length];
    }
    void previewRename();
}
</script>

<template>
    <el-card v-if="renamePreview.length > 0" class="result-card">
        <template #header>
            <div class="result-head">
                <span>预览结果（共 {{ renamePreview.length }} 个文件）</span>
                <el-button type="success" :loading="executing" @click="executeRename()">确认重命名</el-button>
            </div>
        </template>
        <el-table :data="renamePreview" max-height="420">
            <el-table-column min-width="220" show-overflow-tooltip>
                <template #header>
                    <el-tooltip content="点击循环切换排序：名称↑→名称↓→时间↑→时间↓→大小↑→大小↓，编号顺序跟着排序走；时间为文件修改时间" placement="top">
                        <span :style="{ cursor: 'pointer', userSelect: 'none' }" @click="cycleSort()">原文件名 {{ SORT_LABEL[sortKey] }}{{ sortDesc ? "↓" : "↑" }}<span v-if="previewLoading" style="margin-left: 4px;">…</span></span>
                    </el-tooltip>
                </template>
                <template #default="{ row }">
                    <span style="color: #909399;">{{ row.original_name }}</span>
                </template>
            </el-table-column>
            <el-table-column label="" width="50" align="center">
                <template #default><span style="color: #67c23a;">→</span></template>
            </el-table-column>
            <el-table-column label="新文件名" min-width="220">
                <template #default="{ row }">
                    <el-input v-model="row.new_name" size="small" :class="{ 'is-error': row.status !== 'ok' && row.status !== 'same' }"></el-input>
                </template>
            </el-table-column>
            <el-table-column label="状态" width="90" align="center">
                <template #default="{ row }">
                    <el-tag :type="statusTagType(row.status)" size="small">{{ statusText(row.status) }}</el-tag>
                </template>
            </el-table-column>
        </el-table>
        <div class="hint-bar">
            <el-icon><InfoFilled /></el-icon>
            <span>提示：可以直接修改"新文件名"列中的内容，然后点击"确认重命名"；标记为"冲突/同名/非法"的行不会被改名（除非你先修正它）</span>
        </div>
    </el-card>
</template>
