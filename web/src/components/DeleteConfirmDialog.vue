<script setup lang="ts">
/**
 * 删除确认对话框（各扫描面板共用）：内置「移入 fnOS 系统回收站」勾选项（默认勾选，可还原），
 * 取消勾选则直接删除、无法恢复。text 由调用方传入描述文案（含数量/大小），
 * 确认时回调 confirm(toTrash)。
 */
import { ref, watch } from "vue";
import "element-plus/es/components/dialog/style/css";
import "element-plus/es/components/checkbox/style/css";

const visible = defineModel<boolean>({ default: false });
const props = defineProps<{ text: string }>();
const emit = defineEmits<{ (e: "confirm", toTrash: boolean): void }>();

// 每次打开重置为勾选「移入回收站」——保守默认，避免上次取消勾选的状态残留到下次误删
const toTrash = ref(true);
watch(visible, (v) => {
    if (v) toTrash.value = true;
});

function onConfirm(): void {
    visible.value = false;
    emit("confirm", toTrash.value);
}
</script>

<template>
    <el-dialog v-model="visible" title="删除" width="440px">
        <div style="line-height: 1.7;">{{ props.text }}</div>
        <el-checkbox v-model="toTrash" style="margin-top: 10px;">移入 fnOS 系统回收站（可随时还原）</el-checkbox>
        <div v-if="!toTrash" style="color: #f56c6c; margin-top: 6px; font-weight: 600;">未勾选将直接删除，不进回收站，删除后无法恢复！</div>
        <template #footer>
            <el-button @click="visible = false">取消</el-button>
            <el-button type="danger" @click="onConfirm()">删除</el-button>
        </template>
    </el-dialog>
</template>
