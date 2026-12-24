//go:build linux && amd64

package main

import (
	"runtime"
	"syscall"
	"unsafe"
)

const renameNoReplaceFlag = 1
const sysRenameat2 = 316 // Linux x86_64 的 renameat2 系统调用编号。

// renameNoReplace 调用 Linux renameat2(RENAME_NOREPLACE)，由内核保证不覆盖已有文件。
func renameNoReplace(source, destination string) error {
	sourcePointer, err := syscall.BytePtrFromString(source)
	if err != nil {
		return err
	}
	destinationPointer, err := syscall.BytePtrFromString(destination)
	if err != nil {
		return err
	}
	atFDCWD := ^uintptr(99) // -100
	_, _, errno := syscall.Syscall6(
		sysRenameat2,
		atFDCWD,
		uintptr(unsafe.Pointer(sourcePointer)),
		atFDCWD,
		uintptr(unsafe.Pointer(destinationPointer)),
		renameNoReplaceFlag,
		0,
	)
	runtime.KeepAlive(sourcePointer)
	runtime.KeepAlive(destinationPointer)
	if errno != 0 {
		return errno
	}
	return nil
}
