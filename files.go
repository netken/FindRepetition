package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var (
	errDestinationExists = errors.New("目标文件已存在")
	errNotRegularFile    = errors.New("只能操作普通文件")
	errOutsideScanRoot   = errors.New("文件不在指定的扫描根目录中")
	errDestinationInside = errors.New("不能将文件移动到正在扫描的目录中")
	errSamePath          = errors.New("源文件和目标文件路径相同")
)

const directoryPermissionHint = "当前应用没有访问该目录的权限。请在 DSM“控制面板 → 共享文件夹 → 编辑 → 权限”中，为 Find Repetition 应用账号增加“读取/写入”权限后重试（仅“只读”权限可以扫描，但无法删除或移动文件）。"

func directoryPermissionMessage(err error) (string, bool) {
	if errors.Is(err, fs.ErrPermission) {
		return directoryPermissionHint, true
	}
	return "", false
}

func isSameOrChildPath(candidate, parent string) bool {
	candidate = filepath.Clean(candidate)
	parent = filepath.Clean(parent)
	relative, err := filepath.Rel(parent, candidate)
	if err != nil {
		return false
	}
	return relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)))
}

// canonicalAllowedPath 解析路径中的符号链接，并验证结果位于允许的根目录内。
func canonicalAllowedPath(raw string, allowedRoots []string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("路径不能为空")
	}
	if !filepath.IsAbs(raw) {
		return "", errors.New("必须使用绝对路径")
	}
	cleaned := filepath.Clean(raw)
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", errors.New("目录不存在")
		}
		return "", fmt.Errorf("无法访问路径：%s", readableError(err))
	}
	resolved = filepath.Clean(resolved)
	for _, root := range allowedRoots {
		if isSameOrChildPath(resolved, root) {
			return resolved, nil
		}
	}
	return "", errors.New("路径不在允许访问的共享目录范围内")
}

// moveFilePreservingRelative 将扫描根目录中的文件移动到目标目录，并保留相对目录结构。
func moveFilePreservingRelative(source, sourceRoot, destination string) error {
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("文件不存在")
		}
		return fmt.Errorf("无法读取源文件：%s", readableError(err))
	}
	if sourceInfo.Mode()&os.ModeSymlink != 0 || !sourceInfo.Mode().IsRegular() {
		return errNotRegularFile
	}

	canonicalRoot, err := filepath.EvalSymlinks(sourceRoot)
	if err != nil {
		return errors.New("扫描根目录不存在或无法访问")
	}
	canonicalRoot = filepath.Clean(canonicalRoot)
	canonicalSource, err := filepath.EvalSymlinks(source)
	if err != nil {
		return fmt.Errorf("无法解析源文件路径：%s", readableError(err))
	}
	if !isSameOrChildPath(canonicalSource, canonicalRoot) || canonicalSource == canonicalRoot {
		return errOutsideScanRoot
	}

	canonicalDestination, err := filepath.EvalSymlinks(destination)
	if err != nil {
		return errors.New("目标目录不存在或无法访问")
	}
	destinationInfo, err := os.Stat(canonicalDestination)
	if err != nil || !destinationInfo.IsDir() {
		return errors.New("目标路径不是目录")
	}
	if isSameOrChildPath(canonicalDestination, canonicalRoot) {
		return errDestinationInside
	}

	relativeFile, err := filepath.Rel(canonicalRoot, canonicalSource)
	if err != nil || relativeFile == ".." || strings.HasPrefix(relativeFile, ".."+string(filepath.Separator)) {
		return errOutsideScanRoot
	}
	relativeDirectory := filepath.Dir(relativeFile)
	targetDirectory, err := prepareDirectoryNoSymlink(canonicalDestination, relativeDirectory)
	if err != nil {
		return err
	}
	targetFile := filepath.Join(targetDirectory, filepath.Base(canonicalSource))
	if filepath.Clean(targetFile) == filepath.Clean(canonicalSource) {
		return errSamePath
	}
	if _, err := os.Lstat(targetFile); err == nil {
		return fmt.Errorf("%w：%s", errDestinationExists, targetFile)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("无法检查目标文件：%s", readableError(err))
	}

	if err := moveRegularFileNoOverwrite(canonicalSource, targetFile); err != nil {
		return err
	}

	// 输出目录中新建的空目录如果失败不影响源文件，因此这里只忽略清理失败。
	_ = targetDirectory
	return nil
}

func prepareDirectoryNoSymlink(base, relative string) (string, error) {
	base = filepath.Clean(base)
	if relative == "" || relative == "." {
		return base, nil
	}
	if filepath.IsAbs(relative) {
		return "", errors.New("目录层级无效")
	}
	current := base
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("目录层级无效")
		}
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			if mkdirErr := os.Mkdir(current, 0o755); mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
				return "", fmt.Errorf("无法创建目标目录：%s", readableError(mkdirErr))
			}
			info, err = os.Lstat(current)
		}
		if err != nil {
			return "", fmt.Errorf("无法访问目标目录：%s", readableError(err))
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", errors.New("目标目录中包含符号链接或非目录项")
		}
	}
	return current, nil
}

func moveRegularFileNoOverwrite(source, destination string) error {
	linkErr := os.Link(source, destination)
	if linkErr == nil {
		if removeErr := os.Remove(source); removeErr != nil {
			_ = os.Remove(destination)
			return fmt.Errorf("无法移除源文件：%s", readableError(removeErr))
		}
		return nil
	}
	if errors.Is(linkErr, fs.ErrExist) {
		return fmt.Errorf("%w：%s", errDestinationExists, destination)
	}

	renameErr := renameNoReplace(source, destination)
	if renameErr == nil {
		return nil
	}
	if errors.Is(renameErr, fs.ErrExist) {
		return fmt.Errorf("%w：%s", errDestinationExists, destination)
	}

	// 跨卷移动或文件系统不支持硬链接时，使用独占创建复制，确保绝不覆盖目标。
	if copyErr := copyFileExclusiveAndRemove(source, destination); copyErr != nil {
		return copyErr
	}
	return nil
}

func copyFileExclusiveAndRemove(source, destination string) error {
	sourceInfo, err := os.Lstat(source)
	if err != nil {
		return fmt.Errorf("无法读取源文件：%s", readableError(err))
	}
	if sourceInfo.Mode()&os.ModeSymlink != 0 || !sourceInfo.Mode().IsRegular() {
		return errNotRegularFile
	}
	input, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("无法打开源文件：%s", readableError(err))
	}
	defer input.Close()

	output, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, sourceInfo.Mode().Perm())
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w：%s", errDestinationExists, destination)
		}
		return fmt.Errorf("无法创建目标文件：%s", readableError(err))
	}
	closed := false
	copied := false
	defer func() {
		if !closed {
			_ = output.Close()
		}
		if !copied {
			_ = os.Remove(destination)
		}
	}()

	buffer := make([]byte, hashBufferSize)
	if _, err := io.CopyBuffer(output, input, buffer); err != nil {
		return fmt.Errorf("复制文件失败：%s", readableError(err))
	}
	if err := output.Sync(); err != nil {
		return fmt.Errorf("同步目标文件失败：%s", readableError(err))
	}
	if err := output.Chmod(sourceInfo.Mode().Perm()); err != nil {
		return fmt.Errorf("设置目标文件权限失败：%s", readableError(err))
	}
	if err := output.Close(); err != nil {
		closed = true
		return fmt.Errorf("关闭目标文件失败：%s", readableError(err))
	}
	closed = true
	if err := os.Chtimes(destination, time.Now(), sourceInfo.ModTime()); err != nil {
		return fmt.Errorf("保留目标文件时间失败：%s", readableError(err))
	}
	if err := os.Remove(source); err != nil {
		return fmt.Errorf("无法移除源文件：%s", readableError(err))
	}
	copied = true
	return nil
}

func removeRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return errors.New("文件不存在")
		}
		return fmt.Errorf("无法读取文件：%s", readableError(err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errNotRegularFile
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("删除失败：%s", readableError(err))
	}
	return nil
}
