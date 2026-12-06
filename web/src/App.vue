<script setup lang="ts">
import { onMounted, ref, watch } from "vue";
import { ElMessage } from "element-plus";
import "element-plus/es/components/message/style/css";
import { InfoFilled, EditPen, CopyDocument, FolderDelete, Files, Camera } from "@element-plus/icons-vue";
import { fetchFsList } from "@/api/client";
import { useRename } from "@/composables/useRename";
import { pickDirectory, prewarmHost, setWindowTitle } from "@/api/trimSdk";
import RenameConfigCard from "@/components/RenameConfigCard.vue";
import RenamePreviewCard from "@/components/RenamePreviewCard.vue";
import DedupPanel from "@/components/DedupPanel.vue";
import EmptyDirsPanel from "@/components/EmptyDirsPanel.vue";
import LargeFilesPanel from "@/components/LargeFilesPanel.vue";
import OrganizerPanel from "@/components/OrganizerPanel.vue";
import FileContextMenu from "@/components/FileContextMenu.vue";

const activeTab = ref("rename");

/** 各功能名（无顶部导航栏，随 tab 切换显示到应用窗口标题） */
const TAB_TITLE: Record<string, string> = { rename: "文件重命名", dedup: "文件去重", emptydirs: "空文件夹清理", largefiles: "大文件扫描", organizer: "照片归类" };

// 切换功能时把功能名同步到宿主窗口标题（首加载 immediate 立即设置一次）
watch(
    activeTab,
    (tab) => {
        void setWindowTitle("文件管家 · " + (TAB_TITLE[tab] || tab));
    },
    { immediate: true },
);

const { renameDir, renamePreview, previewed, clearPreview } = useRename();

// 解析 URL 查询参数（右键入口由 fnOS 追加 ?path=...）
function queryParam(name: string): string {
    const m = new RegExp("[?&]" + name + "=([^&]*)").exec(location.search);
    return m ? decodeURIComponent(m[1]) : "";
}

/** 打开 fnOS 系统目录选择器（官方 pickUserFile，选择即授权），成功后设为当前目录 */
async function chooseFolder(): Promise<void> {
    try {
        const dir = await pickDirectory();
        if (dir) {
            renameDir.value = dir;
            clearPreview();
        }
    } catch (e) {
        ElMessage.error((e as Error).message || "选择目录失败");
    }
}

onMounted(() => {
    prewarmHost(); // 预热宿主连接：把握手超时消化在加载期，用户点「选择目录」时已就绪
    // 右键入口：fnOS 追加 ?path=，可能是文件或目录
    const initPath = queryParam("path");
    if (initPath) {
        void (async () => {
            try {
                await fetchFsList(initPath);
                renameDir.value = initPath.replace(/\/+$/, "");
            } catch {
                // 不是目录则当作文件，取其所在目录
                const dir = initPath.replace(/\/[^/]*$/, "");
                if (dir && dir !== initPath) {
                    renameDir.value = dir;
                    ElMessage.info("已定位到文件所在目录：" + dir);
                }
            }
        })();
    }
});
</script>

<template>
    <div class="main-container">
        <!-- 主内容区（无顶部导航栏：功能名随 tab 显示在应用窗口标题上） -->
        <main class="content">
            <div class="page">
                <!-- 目录选择（各功能共享当前目录） -->
                <el-card class="config-card dir-card">
                    <div class="dir-row">
                        <span class="dir-label">
                            文件目录
                            <el-tooltip content="目录对所有功能共享；「批量命名」页点「预览效果」后还可按目录实际扩展名筛选" placement="top">
                                <el-icon class="hint-icon"><InfoFilled /></el-icon>
                            </el-tooltip>
                        </span>
                        <el-input v-model="renameDir" placeholder="点击选择目录" class="dir-input" @change="clearPreview()">
                            <template #append>
                                <el-button @click="chooseFolder()">选择</el-button>
                            </template>
                        </el-input>
                    </div>
                </el-card>

                <el-tabs v-model="activeTab" class="main-tabs">
                    <el-tab-pane name="rename">
                        <template #label><span class="tab-label"><el-icon><EditPen /></el-icon>批量命名</span></template>
                        <!-- 规则配置 -->
                        <RenameConfigCard />

                        <!-- 预览结果 -->
                        <RenamePreviewCard />

                        <el-empty v-if="previewed && renamePreview.length === 0" description="目录下没有匹配的文件"></el-empty>
                    </el-tab-pane>
                    <el-tab-pane name="dedup">
                        <template #label><span class="tab-label"><el-icon><CopyDocument /></el-icon>文件去重</span></template>
                        <DedupPanel />
                    </el-tab-pane>
                    <el-tab-pane name="emptydirs">
                        <template #label><span class="tab-label"><el-icon><FolderDelete /></el-icon>空文件夹清理</span></template>
                        <EmptyDirsPanel />
                    </el-tab-pane>
                    <el-tab-pane name="largefiles">
                        <template #label><span class="tab-label"><el-icon><Files /></el-icon>大文件扫描</span></template>
                        <LargeFilesPanel />
                    </el-tab-pane>
                    <el-tab-pane name="organizer">
                        <template #label><span class="tab-label"><el-icon><Camera /></el-icon>照片归类</span></template>
                        <OrganizerPanel />
                    </el-tab-pane>
                </el-tabs>
            </div>
        </main>
    </div>

    <!-- 扫描结果的文件/目录右键菜单（全局单例，各面板共用） -->
    <FileContextMenu />
</template>
