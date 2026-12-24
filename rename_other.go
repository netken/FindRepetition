//go:build !linux || !amd64

package main

import (
	"io/fs"
	"os"
)

// 非 Linux 环境用于本机测试；先检查目标不存在，再执行重命名。
func renameNoReplace(source, destination string) error {
	if _, err := os.Lstat(destination); err == nil {
		return fs.ErrExist
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Rename(source, destination)
}
