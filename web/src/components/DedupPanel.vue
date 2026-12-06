<script setup lang="ts">
import { ref, watch } from "vue";
import { InfoFilled } from "@element-plus/icons-vue";
import { ElMessage } from "element-plus";
import "element-plus/es/components/message/style/css";
import { fetchDedupScan } from "@/api/client";
import { deletePaths } from "@/api/fnosWs";
import { useRename } from "@/composables/useRename";
import { fileContextMenu } from "@/composables/useFileContextMenu";
import { formatBytes, formatTime } from "@/utils";
import type { DedupAlgo, DedupGroup, DedupSample, DedupScanResult } from "@/types";
import DeleteConfirmDialog from "@/components/DeleteConfirmDialog.vue";

const { renameDir } = useRename();

const algo = ref<DedupAlgo>("md5");
const sample = ref<DedupSample>("64k");
const loading = ref(false);
const result = ref<DedupScanResult | null>(null);
// 选中的待删除文件路径（默认每组保留第一个，其余勾选）
const selected = ref<string[]>([]);
// 扫描请求序号：目录变化会使旧响应失效，迟到响应不回写结果
let scanSeq = 0;

// 切换目录后旧目录的扫描结果失效，恢复初始状态（算法等配置保留）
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
    const seq = ++scanSeq;
    loading.value = true;
    result.value = null;
    selected.value = [];
    try {
        const data = await fetchDedupScan(renameDir.value, algo.value, sample.value);
        if (seq !== scanSeq) return; // 期间目录已变，丢弃旧结果
        result.value = data;
        // 默认勾选每组除第一个外的所有文件
        const paths: string[] = [];
        for (const g of result.value.groups) {
            for (let i = 1; i < g.files.length; i++) {
                paths.push(g.files[i].path);
            }
        }
        selected.value = paths;
        if (result.value.groups.length === 0) {
            ElMessage.success("没有发现重复文件");
        }
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        loading.value = false;
    }
}

/** 组内全选/清空待删项（保留参数为 true 时只保留每组第一个） */
function keepFirstOnly(): void {
    if (!result.value) return;
    selected.value = [];
}

function onSelectAll(): void {
    if (!result.value) return;
    const paths: string[] = [];
    for (const g of result.value.groups) {
        for (let i = 1; i < g.files.length; i++) {
            paths.push(g.files[i].path);
        }
    }
    selected.value = paths;
}

/** 一组内已被勾选的文件数 */
function groupSelectedCount(files: { path: string }[]): number {
    return files.filter((f) => selected.value.includes(f.path)).length;
}

const deleting = ref(false);
const showDeleteConfirm = ref(false);

/** 勾选项删除（toTrash=true 移入系统回收站，否则直接删除），成功后从结果中剔除（剩余不足 2 个的组不再构成重复） */
async function deleteSelected(toTrash: boolean): Promise<void> {
    if (selected.value.length === 0) {
        ElMessage.warning("请先勾选待删除的重复文件");
        return;
    }
    deleting.value = true;
    try {
        const { deleted, failed } = await deletePaths(selected.value, toTrash);
        const removed = new Set(deleted);
        const groups: DedupGroup[] = [];
        let totalWasted = 0;
        for (const g of result.value!.groups) {
            const files = g.files.filter((f) => !removed.has(f.path));
            if (files.length < 2) {
                continue;
            }
            const wasted = g.size * (files.length - 1);
            totalWasted += wasted;
            groups.push({ ...g, files, count: files.length, wasted });
        }
        result.value = { ...result.value!, groups, group_count: groups.length, total_wasted: totalWasted };
        if (deleted.length > 0) {
            ElMessage.success((toTrash ? "已移入回收站 " : "已删除 ") + deleted.length + " 个文件");
        }
        if (failed.length > 0) {
            ElMessage.warning("有 " + failed.length + " 个文件未能删除（可能无权限或被占用），可稍后重试");
        }
        onSelectAll();
    } catch (e) {
        ElMessage.error((e as Error).message);
    } finally {
        deleting.value = false;
    }
}
</script>

<template>
    <div>
        <el-alert type="info" show-icon :closable="false" title="文件去重" description="找出内容完全相同的文件，统计它们占用的空间。先按文件大小分组，大小相同的文件再抽查开头、中间、结尾三小段内容来判断是否真的重复，不用整个读取大文件，所以速度快又不容易认错。抽查的段落大小由下方「采样深度」决定：选得越大判断越稳，但扫描越慢；比较小的文件会自动改为整个读一遍，绝对不会认错。删除的文件进入系统回收站，随时可以还原。" style="margin-bottom: 12px;" />
        <el-card class="config-card" style="margin-bottom: 12px;">
            <div style="display: flex; align-items: center; gap: 12px; flex-wrap: wrap;">
                <span>比对方式：</span>
                <el-radio-group v-model="algo">
                    <el-radio-button value="md5">快速（MD5）</el-radio-button>
                    <el-radio-button value="sha256">更严格（SHA256）</el-radio-button>
                </el-radio-group>
                <span>采样深度：</span>
                <el-radio-group v-model="sample">
                    <el-radio-button value="64k">最快（64K）</el-radio-button>
                    <el-radio-button value="1m">均衡（1MB）</el-radio-button>
                    <el-radio-button value="10m">最稳（10MB）</el-radio-button>
                </el-radio-group>
                <el-button type="primary" :loading="loading" @click="scan()">开始扫描</el-button>
            </div>
        </el-card>

        <el-card v-if="result" class="result-card">
            <template #header>
                <div class="result-head">
                    <span>扫描结果：{{ result.group_count }} 组重复，可释放 {{ formatBytes(result.total_wasted) }}（已勾选 {{ selected.length }} 个文件）</span>
                    <div class="result-actions">
                        <el-button size="small" @click="keepFirstOnly()">清空勾选</el-button>
                        <el-button size="small" @click="onSelectAll()">默认勾选</el-button>
                        <el-button size="small" type="danger" :loading="deleting" :disabled="selected.length === 0" @click="showDeleteConfirm = true">删除（{{ selected.length }}）</el-button>
                    </div>
                </div>
            </template>
            <el-table :data="result.groups" max-height="480" empty-text="没有发现重复文件">
                <el-table-column type="expand">
                    <template #default="{ row }">
                        <div style="padding: 6px 24px;">
                            <el-checkbox-group v-model="selected">
                                <div v-for="(f, idx) in row.files" :key="f.path" style="padding: 4px 0; display: flex; align-items: center; gap: 8px; cursor: default;" @contextmenu.prevent="fileContextMenu($event, f.path, false)">
                                    <el-checkbox :value="f.path" style="margin-right: 0;">
                                        <span :style="{ color: idx === 0 ? '#67c23a' : '', fontWeight: idx === 0 ? '600' : '400' }">{{ idx === 0 ? '保留' : '待删' }}｜{{ f.path }}</span>
                                    </el-checkbox>
                                    <span style="color: #909399; font-size: 12px;">{{ formatTime(f.mtime) }}</span>
                                </div>
                            </el-checkbox-group>
                        </div>
                    </template>
                </el-table-column>
                <el-table-column label="指纹" min-width="240" show-overflow-tooltip>
                    <template #default="{ row }"><span style="color: #909399; font-size: 12px;">{{ row.fingerprint }}</span></template>
                </el-table-column>
                <el-table-column label="文件数" width="80" align="center">
                    <template #default="{ row }">{{ row.count }}</template>
                </el-table-column>
                <el-table-column label="单个大小" width="110">
                    <template #default="{ row }">{{ formatBytes(row.size) }}</template>
                </el-table-column>
                <el-table-column label="可释放" width="110">
                    <template #default="{ row }"><span style="color: #e6a23c; font-weight: 600;">{{ formatBytes(row.wasted) }}</span></template>
                </el-table-column>
                <el-table-column label="已勾选" width="80" align="center">
                    <template #default="{ row }">{{ groupSelectedCount(row.files) }}</template>
                </el-table-column>
            </el-table>
            <div class="hint-bar">
                <el-icon><InfoFilled /></el-icon>
                <span>展开每组可调整「保留/待删」：默认保留每组第一个文件（绿色），勾选其余为待删；在文件上点右键可直接打开、定位到文件管理器或查看属性；删除默认移入系统回收站（可还原），取消勾选则直接删除</span>
            </div>
        </el-card>
        <el-empty v-else-if="!loading" description="选择目录后点击「开始扫描」，查找内容重复的文件"></el-empty>
        <DeleteConfirmDialog v-model="showDeleteConfirm" :text="'将把勾选的 ' + selected.length + ' 个重复文件删除。'" @confirm="deleteSelected" />
    </div>
</template>
