import { ref } from "vue";
import { ElMessage, ElMessageBox } from "element-plus";
import "element-plus/es/components/message/style/css";
import "element-plus/es/components/message-box/style/css";
import { fetchRenameHistory, fetchRenameUndo } from "@/api/client";
import type { HistoryItem } from "@/types";

// 模块级单例状态：重命名历史
const renameHistory = ref<HistoryItem[]>([]);

async function loadRenameHistory(): Promise<void> {
    try {
        const data = await fetchRenameHistory(20);
        renameHistory.value = data.history || [];
    } catch (e) {
        console.error("加载重命名历史失败", e);
    }
}

/** 撤销一次重命名操作（确认后恢复原名），完成后刷新历史 */
async function undoRename(operationId: string): Promise<void> {
    try {
        await ElMessageBox.confirm("确定要撤销此重命名操作吗？文件将恢复原名。", "确认撤销", { type: "warning" });
    } catch {
        return;
    }
    try {
        const data = await fetchRenameUndo(operationId);
        if (data.success) {
            ElMessage.success("成功撤销 " + data.success_count + " 个文件");
        } else {
            ElMessage.warning("部分文件撤销失败，请检查文件是否已被移动或再次改名");
        }
        await loadRenameHistory();
    } catch (e) {
        ElMessage.error("撤销失败: " + ((e as Error).message || "未知错误"));
    }
}

export function useRenameHistory() {
    return { renameHistory, loadRenameHistory, undoRename };
}
