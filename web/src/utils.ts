/** 字节数格式化为人类可读大小（1024 进制，保留 1 位小数） */
export function formatBytes(n: number): string {
    if (n < 1024) {
        return n + " B";
    }
    const units: string[] = ["KB", "MB", "GB", "TB", "PB"];
    let v = n;
    let i = -1;
    do {
        v /= 1024;
        i++;
    } while (v >= 1024 && i < units.length - 1);
    return v.toFixed(1) + " " + units[i];
}

/** Unix 秒格式化为本地时间字符串 */
export function formatTime(sec: number): string {
    if (sec <= 0) {
        return "-";
    }
    return new Date(sec * 1000).toLocaleString("zh-CN", { hour12: false });
}
