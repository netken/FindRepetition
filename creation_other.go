//go:build !linux

package main

import (
	"os"
	"time"
)

// 非 Linux 环境主要用于本机测试，使用修改时间作为稳定排序依据。
func fileCreationTime(info os.FileInfo) time.Time {
	return info.ModTime()
}
