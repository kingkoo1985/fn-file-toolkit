<script setup lang="ts">
/**
 * 扫描结果文件/目录的右键菜单（全局单例，App.vue 挂一份）：调 fnOS 系统
 * 「默认方式打开 / 文件管理器定位 / 文件详情」。状态在 useFileContextMenu，各面板共用。
 */
import { fileMenuTarget } from "@/composables/useFileContextMenu";
import { openFile, openFileManager, showFileDetails } from "@/api/trimSdk";

function close(): void {
    fileMenuTarget.value = null;
}

function run(action: "open" | "manager" | "details"): void {
    const t = fileMenuTarget.value;
    close();
    if (!t) return;
    if (action === "open") {
        void openFile(t.path);
    } else if (action === "manager") {
        void openFileManager(t.path, t.isDir);
    } else {
        void showFileDetails([t.path]);
    }
}
</script>

<template>
    <Teleport to="body">
        <div v-if="fileMenuTarget" class="file-ctx-mask" @contextmenu.prevent @click="close()" @mousedown="close()"></div>
        <div v-if="fileMenuTarget" class="file-ctx-menu" :style="{ left: fileMenuTarget.x + 'px', top: fileMenuTarget.y + 'px' }" @contextmenu.prevent.stop>
            <div v-if="!fileMenuTarget.isDir" class="file-ctx-item" @click="run('open')">打开</div>
            <div class="file-ctx-item" @click="run('manager')">{{ fileMenuTarget.isDir ? "在文件管理器中打开" : "在文件管理器中显示" }}</div>
            <div class="file-ctx-item" @click="run('details')">属性</div>
        </div>
    </Teleport>
</template>

<style scoped>
.file-ctx-mask {
    position: fixed;
    inset: 0;
    z-index: 3000;
}
.file-ctx-menu {
    position: fixed;
    z-index: 3001;
    min-width: 180px;
    padding: 4px;
    background: var(--el-bg-color-overlay, #fff);
    border: 1px solid var(--el-border-color-light, #dcdfe6);
    border-radius: 4px;
    box-shadow: var(--el-box-shadow-light, 0 2px 12px rgba(0, 0, 0, 0.1));
    font-size: 13px;
}
.file-ctx-item {
    padding: 6px 14px;
    border-radius: 3px;
    cursor: pointer;
    color: var(--el-text-color-primary, #303133);
}
.file-ctx-item:hover {
    background: var(--el-fill-color-light, #f5f7fa);
    color: var(--el-color-primary, #409eff);
}
</style>
