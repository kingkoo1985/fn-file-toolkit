/**
 * 扫描结果右键菜单的全局状态（FileContextMenu.vue 渲染，App.vue 挂一份，各面板共用）。
 * 用法：目标行上 @contextmenu.prevent="fileContextMenu($event, path, false)"（第三个参数 true 表示目录）。
 */
import { ref } from "vue";

/** 当前菜单目标（null=关闭）；x/y 为屏幕坐标 */
export const fileMenuTarget = ref<{ path: string; isDir: boolean; x: number; y: number } | null>(null);

/** 在鼠标位置为 path 弹出右键菜单（isDir=true 时菜单为目录版：无「打开」，定位即进入目录）。
 * 内部统一 preventDefault/stopPropagation：el-table 的 row-contextmenu 事件不会阻止浏览器原生菜单（会被原生菜单盖住），在这统一拦截 */
export function fileContextMenu(event: MouseEvent, path: string, isDir: boolean): void {
    event.preventDefault();
    event.stopPropagation();
    fileMenuTarget.value = { path, isDir, x: event.clientX, y: event.clientY };
}
