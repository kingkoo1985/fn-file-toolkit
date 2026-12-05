//go:build !windows

package main

import (
	"os"
	"syscall"
)

// ownedByUser 判断路径的 POSIX 属主是否为指定 uid：os.Stat 取底层 stat 信息，
// 断言为 *syscall.Stat_t 后比对 Uid 字段。用于 checkUserACL 无显式授权条目时的属主兜底放行。
func ownedByUser(path string, uid int) bool {
	st, err := os.Stat(path)
	if err != nil {
		return false
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		return int(sys.Uid) == uid
	}
	return false
}
