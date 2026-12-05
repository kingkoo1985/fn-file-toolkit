import { onUnmounted } from "vue";

/** 单次轮询任务的参数 */
export interface PollParams<T> {
    /** 每轮调用的取数函数（通常是 API client 的 fetch 封装） */
    fetcher: () => Promise<T>;
    /** 轮询间隔（毫秒） */
    intervalMs: number;
    /** 结束条件：返回 true 停止轮询（并触发 onEnd(null)） */
    until: (value: T) => boolean;
    /** 每轮结果回调（先于 until 判定，用于刷新界面状态） */
    onResult: (value: T) => void;
    /** 结束回调：正常结束 err=null；取数失败或卡死超时为 Error */
    onEnd: (err: Error | null) => void;
    /** 进展签名：签名变化视为有进展、刷新计时起点 */
    signature: (value: T) => string;
    /** 无进展上限：签名连续不变超过该毫秒数则报错停止 */
    stallLimitMs: number;
}

/** 可复用轮询 helper：preview/execute/undo 等 status 轮询共用；组件卸载（onUnmounted）自动清理全部定时器防泄漏，
 * 连续 stallLimitMs 毫秒「进展签名」无变化视为任务卡死，报错停止。同一组件内可并发多个互不干扰的轮询。
 * 在途防重入：轮询间隔小于请求耗时（如 NAS 扫描 IO 重、status 请求超 2s）时会有多轮请求同时在途——
 * 每轮闭包捕获自增序号，仅「最新一轮」的响应有效，迟到旧响应一律丢弃；结束后（ended）一切在途响应作废。
 * 由此杜绝两类竞态：旧响应把已结束的进度回退为 running（busy 永久卡死）、两轮都见结束条件导致 onEnd 重复触发。 */
export function usePolling(): { start: <T>(params: PollParams<T>) => void } {
    const stops = new Set<() => void>();

    onUnmounted(() => {
        for (const stop of stops) {
            stop();
        }
        stops.clear();
    });

    function start<T>(params: PollParams<T>): void {
        let lastSig = "";
        let lastChangeAt = Date.now();
        let ended = false; // 结束标志：置位后所有在途响应（含卸载后的迟到回调）全部丢弃
        let seq = 0; // 在途序号：每轮自增，仅最新一轮的响应允许生效
        let timerId = 0;
        // 结束并触发 onEnd（正常结束 err=null；取数失败或卡死超时为 Error）
        const finish = (err: Error | null): void => {
            ended = true;
            window.clearInterval(timerId);
            stops.delete(stopFn);
            params.onEnd(err);
        };
        // 静默停止（组件卸载路径）：置 ended 但不触发 onEnd，与既有卸载语义一致
        const stopFn = (): void => {
            ended = true;
            window.clearInterval(timerId);
            stops.delete(stopFn);
        };
        timerId = window.setInterval(() => {
            const mySeq = ++seq; // 本轮序号；此后再有新轮启动则 seq 前移，本轮响应成为「旧响应」
            void (async () => {
                let value: T;
                try {
                    value = await params.fetcher();
                } catch (e) {
                    if (ended || mySeq !== seq) {
                        return; // 迟到旧轮的失败：最新轮已接管或任务已结束，交给有效轮/结束态处理
                    }
                    finish(e as Error);
                    return;
                }
                if (ended || mySeq !== seq) {
                    return; // 迟到旧响应丢弃：防回退状态与重复 onEnd（如 tick N+1 已触发 finish，tick N 旧响应才返回）
                }
                params.onResult(value);
                const sig = params.signature(value);
                if (sig !== lastSig) {
                    lastSig = sig;
                    lastChangeAt = Date.now();
                } else if (Date.now() - lastChangeAt > params.stallLimitMs) {
                    finish(new Error("任务长时间无进展，已停止轮询（可刷新页面查看后台任务实际状态）"));
                    return;
                }
                if (params.until(value)) {
                    finish(null);
                }
            })();
        }, params.intervalMs);
        stops.add(stopFn);
    }

    return { start };
}
