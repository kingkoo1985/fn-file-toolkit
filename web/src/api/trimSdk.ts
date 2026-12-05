/**
 * 飞牛官方前端 JS SDK（@trimjs/web-app）封装。
 * 官方文档：https://developer.fnnas.com/api/ ；SDK 依赖 manifest 声明 micro_app=true（工具箱已声明）。
 * pickUserFile 会打开 fnOS 系统原生文件选择器，用户选择目录后系统自动把该目录 ACL 授权给应用（选择即授权，后端立即可访问），
 * 授权结果可在后端用 trim.file.getUserAccessibleFolders 按用户 uid 查询。
 */
import TrimApp from "@trimjs/web-app";

let instance: TrimApp | null = null;

/** 获取 SDK 单例（懒初始化；appName 需与 manifest 的 appname 一致，宿主据此定位应用做授权绑定） */
function getSsdk(): TrimApp {
    if (!instance) {
        instance = new TrimApp({ appName: "fn-file-toolkit" });
    }
    return instance;
}

/** 页面加载即预热宿主连接：SDK 与 fnOS 桌主的握手有 1500ms 超时，iframe 刚加载时宿主可能未就绪导致
 * 首次点击「选择目录」报 "Connection timed out after 1500ms"。加载期先把握手做掉（失败静默，点击时会重连），
 * 用户点击时连接已就绪。 */
export function prewarmHost(): void {
    void getSsdk()
        .ready()
        .catch(() => {
            /* 宿主未就绪：留待 pickDirectory 里 reconnectHost 重试 */
        });
}

/** 打开 fnOS 系统目录选择器（左侧含「我的文件/团队文件」等分组，只显示当前用户有权访问的目录）。
 * 返回选中并已授权的目录绝对路径（如 /vol1/1000/photo）；用户取消时返回 null。 */
export async function pickDirectory(): Promise<string | null> {
    const sdk = getSsdk();
    try {
        await sdk.ready();
    } catch {
        // 首次握手超时（1500ms）后 SDK 会丢弃连接缓存，重连一次再弹选择器（约几百毫秒，好过直接报错）
        await sdk.reconnectHost();
    }
    if (sdk.isStandaloneWeb) {
        throw new Error("当前不在 fnOS 宿主环境中，请从 fnOS 桌面打开文件管家后再选择目录");
    }
    const result = await sdk.pickUserFile({ directory: true, title: "选择文件夹", okText: "选择此文件夹", sidebarGroup: ["myFiles", "team"] });
    if (!result) {
        return null;
    }
    if (result.code !== 0) {
        throw new Error(result.msg || "选择目录失败");
    }
    return result.data[0] ?? null;
}
