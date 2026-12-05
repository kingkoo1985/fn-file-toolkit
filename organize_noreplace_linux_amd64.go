//go:build linux && amd64

package main

// sysRenameat2Num linux/amd64 的 renameat2 系统调用号（fnOS x86 生产路径）。
const sysRenameat2Num = 316
