<script setup lang="ts">
import { useRenameHistory } from "@/composables/useRenameHistory";
import type { HistoryFileItem } from "@/types";

// v-model 控制对话框显隐；打开时由父组件先加载历史
const visible = defineModel<boolean>({ default: false });

const { renameHistory, undoRename } = useRenameHistory();

function basename(p: string): string {
    return p.split("/").filter(Boolean).pop() || p;
}

function fileLine(f: HistoryFileItem): string {
    return basename(f.original_path) + " → " + basename(f.new_path);
}
</script>

<template>
    <el-dialog v-model="visible" title="重命名历史" width="700px">
        <el-table :data="renameHistory">
            <el-table-column prop="renamed_at" label="时间" width="160"></el-table-column>
            <el-table-column prop="username" label="用户" width="100"></el-table-column>
            <el-table-column prop="file_count" label="文件数" width="80"></el-table-column>
            <el-table-column label="明细" min-width="200">
                <template #default="{ row }">
                    <div v-for="f in row.files.slice(0, 3)" :key="f.original_path" style="font-size: 12px; color: #909399; word-break: break-all;">{{ fileLine(f) }}</div>
                    <div v-if="row.files.length > 3" style="font-size: 12px; color: #c0c4cc;">...共 {{ row.files.length }} 个</div>
                </template>
            </el-table-column>
            <el-table-column label="操作" width="90">
                <template #default="{ row }">
                    <el-button type="warning" size="small" @click="undoRename(row.operation_id)">撤销</el-button>
                </template>
            </el-table-column>
        </el-table>
        <el-empty v-if="renameHistory.length === 0" description="暂无重命名历史"></el-empty>
        <template #footer>
            <el-button @click="visible = false">关闭</el-button>
        </template>
    </el-dialog>
</template>
