/**
 * fnOS 网页文件通道 WebSocket 客户端（协议逆向自网页前端，供「移入系统回收站」使用）。
 * 流程：连接 wss://host/websocket?type=file（cookie 携带登录态）→ 明文 util.getSI 取 si → HMAC 签名 user.authToken(si) 完成认证；
 * 业务帧格式为 base64(HMAC-SHA256(base64decode(localStorage['fnos-Secret']), JSON)) + JSON 前缀拼接，响应为明文 JSON，按 reqid 匹配。
 * 依赖与 fnOS 网页同源（可读 localStorage 的 fnos-Secret、连接时自动携带 cookie）。
 */

/** fnOS WS 响应帧（仅声明用到的字段，其余忽略） */
interface FnosWsResponse {
    result?: string;
    errno?: number;
    reqid?: string;
    si?: string;
}

/** 待响应的业务请求 */
interface PendingEntry {
    resolve: (v: FnosWsResponse) => void;
    reject: (e: Error) => void;
    timer: number;
}

const pending = new Map<string, PendingEntry>();
// 握手阶段逐条等待下一条消息（连接刚建立，消息顺序与请求一致）
let handshakeWaiter: ((v: FnosWsResponse) => void) | null = null;
let ws: WebSocket | null = null;
let authed = false;
let connecting: Promise<void> | null = null;

/** 生成请求 id（fnOS 对格式无要求，带 fn-file-toolkit 前缀便于服务端日志辨认） */
function newReqid(): string {
    return "fn-file-toolkit-" + Date.now().toString(36) + "-" + Math.random().toString(36).slice(2, 10);
}

/** 从 localStorage 取登录密钥并 base64 解码为 HMAC key 字节 */
function secretKeyBytes(): Uint8Array<ArrayBuffer> {
    const secret = localStorage.getItem("fnos-Secret");
    if (!secret) {
        throw new Error("未找到 fnOS 登录密钥（fnos-Secret），无法使用系统回收站；请从 fnOS 桌面重新打开文件管家");
    }
    const bin = atob(secret);
    const bytes = new Uint8Array(bin.length);
    for (let i = 0; i < bin.length; i++) {
        bytes[i] = bin.charCodeAt(i);
    }
    return bytes;
}

/** 字节数组转 base64（签名结果编码用） */
function bytesToBase64(bytes: Uint8Array): string {
    let bin = "";
    for (let i = 0; i < bytes.length; i++) {
        bin += String.fromCharCode(bytes[i]);
    }
    return btoa(bin);
}

/** 计算帧签名：base64(HMAC-SHA256(key=fnos-Secret 解码字节, 消息=JSON 字符串)) */
async function signFrame(payload: string): Promise<string> {
    const key = await crypto.subtle.importKey("raw", secretKeyBytes(), { name: "HMAC", hash: "SHA-256" }, false, ["sign"]);
    const sig = await crypto.subtle.sign("HMAC", key, new TextEncoder().encode(payload));
    return bytesToBase64(new Uint8Array(sig));
}

/** 单条消息分发：握手期交给握手等待者，否则按 reqid 唤醒对应请求（无 reqid 的服务端推送忽略） */
function handleMessage(data: string): void {
    let msg: FnosWsResponse;
    try {
        msg = JSON.parse(data) as FnosWsResponse;
    } catch {
        return;
    }
    if (handshakeWaiter) {
        const waiter = handshakeWaiter;
        handshakeWaiter = null;
        waiter(msg);
        return;
    }
    if (msg.reqid && pending.has(msg.reqid)) {
        const entry = pending.get(msg.reqid)!;
        pending.delete(msg.reqid);
        window.clearTimeout(entry.timer);
        entry.resolve(msg);
    }
}

/** 连接断开时重置状态并唤醒所有等待中的请求，下次调用会自动重连 */
function resetConnection(): void {
    authed = false;
    ws = null;
    connecting = null;
    stopHeartbeat();
    for (const [, entry] of pending) {
        window.clearTimeout(entry.timer);
        entry.reject(new Error("fnOS WebSocket 连接已断开"));
    }
    pending.clear();
}

/** 心跳间隔与网页前端一致（15s），避免连接空闲时被反向代理掐断 */
const HEARTBEAT_INTERVAL_MS = 15000;
let heartbeatTimer: number | null = null;

/** 启动心跳：定期签名发送 {"req":"ping"}，服务端回 {"res":"pong"}（无 reqid，handleMessage 自动忽略） */
function startHeartbeat(): void {
    stopHeartbeat();
    heartbeatTimer = window.setInterval(() => {
        const json = JSON.stringify({ req: "ping" });
        void signFrame(json)
            .then((sig) => {
                if (ws && ws.readyState === WebSocket.OPEN) {
                    ws.send(sig + json);
                }
            })
            .catch(() => void 0);
    }, HEARTBEAT_INTERVAL_MS);
}

function stopHeartbeat(): void {
    if (heartbeatTimer !== null) {
        window.clearInterval(heartbeatTimer);
        heartbeatTimer = null;
    }
}

/** 等待下一条消息（带超时），仅握手阶段使用 */
function waitHandshakeMessage(timeoutMs: number): Promise<FnosWsResponse> {
    return new Promise<FnosWsResponse>((resolve, reject) => {
        const timer = window.setTimeout(() => {
            handshakeWaiter = null;
            reject(new Error("等待 fnOS 响应超时"));
        }, timeoutMs);
        handshakeWaiter = (v: FnosWsResponse) => {
            window.clearTimeout(timer);
            resolve(v);
        };
    });
}

/** 建立连接并完成三步握手（连接 → getSI → authToken） */
async function doConnect(): Promise<void> {
    const url = (location.protocol === "https:" ? "wss://" : "ws://") + location.host + "/websocket?type=file";
    const socket = new WebSocket(url);
    ws = socket;
    socket.onmessage = (ev: MessageEvent) => handleMessage(String(ev.data));
    socket.onclose = () => resetConnection();
    await new Promise<void>((resolve, reject) => {
        const timer = window.setTimeout(() => reject(new Error("连接 fnOS WebSocket 超时")), 8000);
        socket.onopen = () => {
            window.clearTimeout(timer);
            resolve();
        };
        socket.onerror = () => {
            window.clearTimeout(timer);
            reject(new Error("连接 fnOS WebSocket 失败"));
        };
    });
    // 第一步：明文请求会话标识（仅此一帧不签名）
    socket.send(JSON.stringify({ reqid: newReqid(), req: "util.getSI" }));
    const siResp = await waitHandshakeMessage(8000);
    if (siResp.result !== "succ" || !siResp.si) {
        throw new Error("获取 fnOS 会话标识失败：result=" + String(siResp.result) + " errno=" + String(siResp.errno));
    }
    // 第二步：签名认证（帧内只带 si，登录态由 cookie 携带）
    const authFrame = JSON.stringify({ reqid: newReqid(), req: "user.authToken", si: siResp.si });
    socket.send((await signFrame(authFrame)) + authFrame);
    const authResp = await waitHandshakeMessage(8000);
    if (authResp.result !== "succ") {
        throw new Error("fnOS WebSocket 认证失败：errno=" + String(authResp.errno));
    }
    authed = true;
    startHeartbeat();
}

/** 确保连接已建立（懒连接 + 并发去重），失败自动重置待重试 */
async function ensureConnected(): Promise<void> {
    if (authed && ws && ws.readyState === WebSocket.OPEN) {
        return;
    }
    if (!connecting) {
        connecting = doConnect().catch((e: Error) => {
            resetConnection();
            throw e;
        });
    }
    try {
        await connecting;
    } finally {
        connecting = null;
    }
}

/** 发送一个签名业务帧，不等待响应（仅供 request 内部使用；心跳直接 ws.send） */
async function sendFrame(frame: Record<string, unknown>): Promise<void> {
    await ensureConnected();
    const json = JSON.stringify(frame);
    ws!.send((await signFrame(json)) + json);
}

/** 发送一个签名业务帧并等待对应 reqid 的响应 */
async function request(req: string, params: Record<string, unknown>, timeoutMs: number): Promise<FnosWsResponse> {
    const reqid = newReqid();
    await sendFrame({ reqid, req, ...params });
    return await new Promise<FnosWsResponse>((resolve, reject) => {
        const timer = window.setTimeout(() => {
            pending.delete(reqid);
            reject(new Error("fnOS 响应超时：" + req));
        }, timeoutMs);
        pending.set(reqid, { resolve, reject, timer });
    });
}

/** 删除的结果：deleted=已受理删除的路径；failed 预留（file.rm 受理即整体成功，无逐文件回查，恒为空） */
export interface TrashResult {
    deleted: string[];
    failed: string[];
}

/** 删除文件/文件夹：与网页同一接口 file.rm，toTrash=true 移入 fnOS 系统回收站（可还原），false 直接删除（无法恢复）。
 * 逆向网页前端（useDeleteHandler）确认：file.rm 是有同步响应帧的请求，网页在 Promise resolve 后直接提示成功、不逐文件回查
 * （失败明细靠 taskId 进度推送，收不到推送的场景下失败文件会留在结果列表里，用户可见可重试）。
 * 入参为后端返回的绝对路径（/vol3/...），file.rm 帧内需去掉前导斜杠。 */
export async function deletePaths(paths: string[], toTrash: boolean): Promise<TrashResult> {
    if (paths.length === 0) {
        return { deleted: [], failed: [] };
    }
    const resp = await request("file.rm", { files: paths.map((p) => p.replace(/^\/+/, "")), moveToTrashbin: toTrash }, 60000);
    if (resp.result !== "succ") {
        throw new Error(toTrash ? "移入回收站失败：errno=" + String(resp.errno) : "删除失败：errno=" + String(resp.errno));
    }
    return { deleted: paths, failed: [] };
}
