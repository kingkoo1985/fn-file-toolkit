//go:build linux

package main

import (
	"syscall"
	"unsafe"
)

// renameNoReplaceSyscall Linux 原生实现：renameat2(RENAME_NOREPLACE) 由内核原子保证
// 「目标已存在即失败、绝不替换」，彻底消灭 Lstat 探测与 rename 之间被外部进程
//（SMB 会话、文件管理器、同步软件）抢占目标名的竞态窗口（Critical 审查：零覆盖铁律）。
// 老内核（<3.15）或不支持的文件系统返回 ENOSYS/EINVAL/ENOTSUP 时降级 renameFallback
//（探测窗口重新打开但功能不中断；fnOS 生产内核 5.x+ 走原生路径）。
// 其余错误（含 EEXIST）原样返回：syscall.Errno 实现 errors.Is，EEXIST 自动匹配 fs.ErrExist。
// 系统调用号经 sysRenameat2Num 按架构选定（Go 标准 syscall 包未暴露该常量，照 x/sys/unix 手写）。
func renameNoReplaceSyscall(src, dst string) error {
	sp, err := syscall.BytePtrFromString(src)
	if err != nil {
		return err
	}
	dp, err := syscall.BytePtrFromString(dst)
	if err != nil {
		return err
	}
	// AT_FDCWD = -100；RENAME_NOREPLACE = 1（目标存在返回 EEXIST 而非替换）
	_, _, errno := syscall.Syscall6(sysRenameat2Num, ^uintptr(99), uintptr(unsafe.Pointer(sp)), ^uintptr(99), uintptr(unsafe.Pointer(dp)), 1, 0)
	if errno == 0 {
		return nil
	}
	switch errno {
	case syscall.ENOSYS, syscall.EINVAL, syscall.ENOTSUP:
		return renameFallback(src, dst)
	default:
		return errno // EEXIST 经 errors.Is(err, fs.ErrExist) 可判「目标被占用」
	}
}
