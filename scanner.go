package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const hashBufferSize = 1024 * 1024

// isExcludedDirectory 识别群晖保留目录。@eaDir 保存缩略图和扩展属性，
// #recycle/#snapshot 保存回收站与快照数据，都不应参与重复文件清理。
func isExcludedDirectory(name string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "@") {
		return true
	}
	switch lower {
	case "#recycle", "#snapshot", ".synologyworkingdirectory":
		return true
	default:
		return false
	}
}

// containsExcludedDirectory 检查路径相对允许根目录的每一级名称。
func containsExcludedDirectory(path, root string) bool {
	relative, err := filepath.Rel(root, path)
	if err != nil || relative == "." {
		return false
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part != "" && part != "." && isExcludedDirectory(part) {
			return true
		}
	}
	return false
}

type scannedFile struct {
	path         string
	relativePath string
	size         int64
	modTime      time.Time
	creationTime time.Time
}

// scanRoot 递归扫描目录，仅对大小相同的文件计算 MD5，并按原程序规则保留每组最早的原始文件。
func scanRoot(ctx context.Context, root string, progress func(ScanProgress)) (*ScanResultData, error) {
	started := time.Now()
	report := func(phase string, percent int, message string, current, total int) {
		if progress == nil {
			return
		}
		if percent < 0 {
			percent = 0
		}
		if percent > 100 {
			percent = 100
		}
		progress(ScanProgress{
			Phase:   phase,
			Percent: percent,
			Message: message,
			Current: current,
			Total:   total,
		})
	}

	root = filepath.Clean(root)
	rootInfo, err := os.Stat(root)
	if err != nil {
		if permissionHint, isPermission := directoryPermissionMessage(err); isPermission {
			return nil, fmt.Errorf("无法访问目录：%s", permissionHint)
		}
		return nil, fmt.Errorf("目录不存在或无法访问：%s", root)
	}
	if !rootInfo.IsDir() {
		return nil, fmt.Errorf("扫描路径不是目录：%s", root)
	}

	result := &ScanResultData{
		Groups: make([]Group, 0),
		Errors: make([]string, 0),
	}
	report("enumerating", 0, "正在枚举目录和文件...", 0, 0)

	files := make([]scannedFile, 0, 256)
	lastEnumerationReport := time.Time{}
	walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil {
			result.Summary.Skipped++
			result.Errors = append(result.Errors, formatDirectoryError(path, walkErr))
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}

		// WalkDir 不会跟随符号链接。这里只接受普通文件，链接和特殊文件一律跳过。
		if entry.Type()&os.ModeSymlink != 0 {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() && isExcludedDirectory(entry.Name()) {
			return filepath.SkipDir
		}

		info, infoErr := entry.Info()
		if infoErr != nil {
			result.Summary.Skipped++
			result.Errors = append(result.Errors, formatDirectoryError(path, infoErr))
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}

		relativePath, relErr := filepath.Rel(root, path)
		if relErr != nil {
			relativePath = filepath.Base(path)
		}
		files = append(files, scannedFile{
			path:         path,
			relativePath: relativePath,
			size:         info.Size(),
			modTime:      info.ModTime().UTC(),
			creationTime: fileCreationTime(info).UTC(),
		})
		if len(files) == 1 || len(files)%250 == 0 || time.Since(lastEnumerationReport) >= 400*time.Millisecond {
			lastEnumerationReport = time.Now()
			report("enumerating", 0, fmt.Sprintf("正在枚举目录和文件，已发现 %d 个文件...", len(files)), len(files), 0)
		}
		return nil
	})
	if walkErr != nil {
		if errors.Is(walkErr, context.Canceled) || errors.Is(walkErr, context.DeadlineExceeded) {
			return nil, walkErr
		}
		result.Summary.Skipped++
		result.Errors = append(result.Errors, formatDirectoryError(root, walkErr))
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	report("metadata", 15, fmt.Sprintf("已找到 %d 个文件，正在读取信息...", len(files)), len(files), len(files))
	filesBySize := make(map[int64][]scannedFile)
	var totalBytes int64
	for index, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		filesBySize[file.size] = append(filesBySize[file.size], file)
		totalBytes += file.size
		if len(files) > 0 {
			report("metadata", 15+index*15/len(files), "正在整理文件大小...", index+1, len(files))
		}
	}

	sizes := make([]int64, 0, len(filesBySize))
	candidateCount := 0
	for size, sameSize := range filesBySize {
		if len(sameSize) > 1 {
			sizes = append(sizes, size)
			candidateCount += len(sameSize)
		}
	}
	sort.Slice(sizes, func(i, j int) bool { return sizes[i] > sizes[j] })

	hashedCount := 0
	groups := make([]Group, 0)
	duplicateFiles := 0
	var reclaimable int64

	for _, size := range sizes {
		sameSize := filesBySize[size]
		byHash := make(map[string][]scannedFile)
		for _, file := range sameSize {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			percent := 30
			if candidateCount > 0 {
				percent = 30 + hashedCount*70/candidateCount
			}
			report("hashing", percent, "正在计算文件哈希："+file.path, hashedCount, candidateCount)

			hash, err := hashFile(ctx, file)
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return nil, err
				}
				result.Summary.Skipped++
				result.Errors = append(result.Errors, fmt.Sprintf("%s：%s", file.path, readableError(err)))
				hashedCount++
				continue
			}
			file := file
			byHash[hash] = append(byHash[hash], file)
			hashedCount++
		}

		hashes := make([]string, 0, len(byHash))
		for hash := range byHash {
			hashes = append(hashes, hash)
		}
		sort.Strings(hashes)
		for _, hash := range hashes {
			matching := byHash[hash]
			if len(matching) < 2 {
				continue
			}
			ordered := orderByOldest(matching)
			group := Group{
				Hash:  hash,
				Size:  size,
				Files: make([]FileEntry, 0, len(ordered)),
			}
			for index, file := range ordered {
				group.Files = append(group.Files, FileEntry{
					Path:         file.path,
					RelativePath: file.relativePath,
					Size:         file.size,
					ModTime:      file.modTime,
					CreationTime: file.creationTime,
					Hash:         hash,
					Original:     index == 0,
				})
			}
			groups = append(groups, group)
			duplicateFiles += len(ordered) - 1
			reclaimable += int64(len(ordered)-1) * size
		}
	}

	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Size != groups[j].Size {
			return groups[i].Size > groups[j].Size
		}
		return groups[i].Hash < groups[j].Hash
	})

	duration := time.Since(started)
	result.Groups = groups
	result.Summary = ScanSummary{
		Root:             root,
		TotalFiles:       len(files),
		TotalBytes:       totalBytes,
		DuplicateFiles:   duplicateFiles,
		DuplicateGroups:  len(groups),
		ReclaimableBytes: reclaimable,
		Skipped:          result.Summary.Skipped,
		DurationMs:       duration.Milliseconds(),
		CompletedAt:      time.Now().UTC(),
	}
	report("completed", 100, "扫描完成。", len(files), len(files))
	return result, nil
}

func orderByOldest(files []scannedFile) []scannedFile {
	ordered := append([]scannedFile(nil), files...)
	sort.Slice(ordered, func(i, j int) bool {
		if !ordered[i].modTime.Equal(ordered[j].modTime) {
			return ordered[i].modTime.Before(ordered[j].modTime)
		}
		if !ordered[i].creationTime.Equal(ordered[j].creationTime) {
			return ordered[i].creationTime.Before(ordered[j].creationTime)
		}
		left := strings.ToLower(ordered[i].path)
		right := strings.ToLower(ordered[j].path)
		if left != right {
			return left < right
		}
		return ordered[i].path < ordered[j].path
	})
	return ordered
}

func hashFile(ctx context.Context, file scannedFile) (string, error) {
	handle, err := os.Open(file.path)
	if err != nil {
		return "", err
	}
	defer handle.Close()

	before, err := handle.Stat()
	if err != nil {
		return "", err
	}
	if !before.Mode().IsRegular() {
		return "", errors.New("文件已不再是普通文件")
	}

	digest := md5.New()
	buffer := make([]byte, hashBufferSize)
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		read, readErr := handle.Read(buffer)
		if read > 0 {
			_, _ = digest.Write(buffer[:read])
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", readErr
		}
	}

	after, err := handle.Stat()
	if err != nil {
		return "", err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) || after.Size() != file.size {
		return "", errors.New("文件在扫描期间发生变化")
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func readableError(err error) string {
	if err == nil {
		return ""
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) && pathErr.Err != nil {
		return pathErr.Err.Error()
	}
	return err.Error()
}

func formatDirectoryError(path string, err error) string {
	if permissionHint, isPermission := directoryPermissionMessage(err); isPermission {
		return fmt.Sprintf("%s：%s", path, permissionHint)
	}
	return fmt.Sprintf("%s：%s", path, readableError(err))
}
