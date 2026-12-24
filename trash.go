package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const trashMetadataName = "entry.json"
const trashPayloadName = "payload.bin"

// TrashEntry 描述一个由本程序管理的回收站条目。
type TrashEntry struct {
	ID           string    `json:"id"`
	OriginalPath string    `json:"originalPath"`
	Size         int64     `json:"size"`
	ModTime      time.Time `json:"modTime"`
	DeletedAt    time.Time `json:"deletedAt"`
}

type TrashManager struct {
	root string
	mu   sync.Mutex
}

func newTrashManager(dataDir string) (*TrashManager, error) {
	root := filepath.Join(dataDir, "trash")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("无法创建回收站目录：%s", readableError(err))
	}
	return &TrashManager{root: root}, nil
}

func newTrashID(now time.Time) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%s", now.UTC().Format("20060102T150405.000000000"), hex.EncodeToString(random)), nil
}

// Add 将普通文件移动到程序管理的回收站中。
func (manager *TrashManager) Add(source string) (TrashEntry, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	info, err := os.Lstat(source)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return TrashEntry{}, errors.New("文件不存在")
		}
		return TrashEntry{}, fmt.Errorf("无法读取文件：%s", readableError(err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return TrashEntry{}, errNotRegularFile
	}
	now := time.Now().UTC()
	id, err := newTrashID(now)
	if err != nil {
		return TrashEntry{}, fmt.Errorf("无法生成回收站标识：%s", readableError(err))
	}
	entryDir := filepath.Join(manager.root, id)
	if err := os.Mkdir(entryDir, 0o700); err != nil {
		return TrashEntry{}, fmt.Errorf("无法创建回收站条目：%s", readableError(err))
	}

	entry := TrashEntry{
		ID:           id,
		OriginalPath: filepath.Clean(source),
		Size:         info.Size(),
		ModTime:      info.ModTime().UTC(),
		DeletedAt:    now,
	}
	payloadPath := filepath.Join(entryDir, trashPayloadName)
	if err := moveRegularFileNoOverwrite(source, payloadPath); err != nil {
		_ = os.Remove(entryDir)
		return TrashEntry{}, err
	}
	if err := manager.writeMetadata(entryDir, entry); err != nil {
		// 尽量把文件放回原位置，避免产生无法在界面中恢复的条目。
		if rollbackErr := moveRegularFileNoOverwrite(payloadPath, source); rollbackErr == nil {
			_ = os.Remove(entryDir)
		}
		return TrashEntry{}, fmt.Errorf("无法写入回收站记录：%s", readableError(err))
	}
	return entry, nil
}

func (manager *TrashManager) writeMetadata(entryDir string, entry TrashEntry) error {
	data, err := json.MarshalIndent(entry, "", "  ")
	if err != nil {
		return err
	}
	temporary := filepath.Join(entryDir, trashMetadataName+".tmp")
	final := filepath.Join(entryDir, trashMetadataName)
	if err := os.WriteFile(temporary, data, 0o600); err != nil {
		return err
	}
	if err := os.Rename(temporary, final); err != nil {
		_ = os.Remove(temporary)
		return err
	}
	return nil
}

// List 返回可恢复的回收站条目，最新的排在最前面。
func (manager *TrashManager) List() ([]TrashEntry, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()
	return manager.listLocked()
}

func (manager *TrashManager) listLocked() ([]TrashEntry, error) {
	items, err := os.ReadDir(manager.root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []TrashEntry{}, nil
		}
		return nil, err
	}
	entries := make([]TrashEntry, 0)
	for _, item := range items {
		if !item.IsDir() || item.Type()&os.ModeSymlink != 0 {
			continue
		}
		entry, ok := manager.readEntry(item.Name())
		if ok {
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].DeletedAt.Equal(entries[j].DeletedAt) {
			return entries[i].DeletedAt.After(entries[j].DeletedAt)
		}
		return entries[i].ID > entries[j].ID
	})
	return entries, nil
}

func (manager *TrashManager) readEntry(id string) (TrashEntry, bool) {
	if id == "" || filepath.Base(id) != id {
		return TrashEntry{}, false
	}
	entryDir := filepath.Join(manager.root, id)
	data, err := os.ReadFile(filepath.Join(entryDir, trashMetadataName))
	if err != nil {
		return TrashEntry{}, false
	}
	var entry TrashEntry
	if err := json.Unmarshal(data, &entry); err != nil || entry.ID != id || !filepath.IsAbs(entry.OriginalPath) {
		return TrashEntry{}, false
	}
	payloadInfo, err := os.Lstat(filepath.Join(entryDir, trashPayloadName))
	if err != nil || payloadInfo.Mode()&os.ModeSymlink != 0 || !payloadInfo.Mode().IsRegular() {
		return TrashEntry{}, false
	}
	entry.Size = payloadInfo.Size()
	return entry, true
}

// Restore 将回收站条目还原到原路径，目标已存在时不会覆盖。
func (manager *TrashManager) Restore(id string, allowedRoots []string) (TrashEntry, error) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	entry, ok := manager.readEntry(id)
	if !ok {
		return TrashEntry{}, errors.New("回收站条目不存在或已损坏")
	}
	var matchedRoot string
	for _, root := range allowedRoots {
		if isSameOrChildPath(entry.OriginalPath, root) {
			matchedRoot = root
			break
		}
	}
	if matchedRoot == "" {
		return TrashEntry{}, errors.New("原路径不在允许访问的共享目录范围内，拒绝恢复")
	}
	original := filepath.Clean(entry.OriginalPath)
	if _, err := os.Lstat(original); err == nil {
		return TrashEntry{}, fmt.Errorf("%w：%s", errDestinationExists, original)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return TrashEntry{}, fmt.Errorf("无法检查原路径：%s", readableError(err))
	}

	relativeDirectory, err := filepath.Rel(matchedRoot, filepath.Dir(original))
	if err != nil {
		return TrashEntry{}, errors.New("无法计算恢复目录")
	}
	if _, err := prepareDirectoryNoSymlink(matchedRoot, relativeDirectory); err != nil {
		return TrashEntry{}, err
	}

	entryDir := filepath.Join(manager.root, id)
	payloadPath := filepath.Join(entryDir, trashPayloadName)
	if err := moveRegularFileNoOverwrite(payloadPath, original); err != nil {
		return TrashEntry{}, err
	}
	_ = os.Remove(filepath.Join(entryDir, trashMetadataName))
	_ = os.Remove(entryDir)
	return entry, nil
}

// Empty 永久清空程序管理的回收站。
func (manager *TrashManager) Empty() (int, []string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	items, err := os.ReadDir(manager.root)
	if err != nil {
		return 0, []string{readableError(err)}
	}
	removed := 0
	failures := make([]string, 0)
	for _, item := range items {
		id := item.Name()
		if !item.IsDir() || item.Type()&os.ModeSymlink != 0 || strings.ContainsAny(id, `/\`) {
			continue
		}
		entryDir := filepath.Join(manager.root, id)
		payloadPath := filepath.Join(entryDir, trashPayloadName)
		payloadInfo, statErr := os.Lstat(payloadPath)
		if statErr == nil {
			if payloadInfo.Mode()&os.ModeSymlink != 0 || !payloadInfo.Mode().IsRegular() {
				failures = append(failures, fmt.Sprintf("%s：回收站内容不是普通文件", id))
				continue
			}
			if err := os.Remove(payloadPath); err != nil {
				failures = append(failures, fmt.Sprintf("%s：%s", id, readableError(err)))
				continue
			}
		} else if !errors.Is(statErr, fs.ErrNotExist) {
			failures = append(failures, fmt.Sprintf("%s：%s", id, readableError(statErr)))
			continue
		}
		_ = os.Remove(filepath.Join(entryDir, trashMetadataName))
		if err := os.Remove(entryDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, fmt.Sprintf("%s：%s", id, readableError(err)))
			continue
		}
		removed++
	}
	return removed, failures
}

// CleanupOlderThan 永久删除早于 cutoff 的回收站条目。
func (manager *TrashManager) CleanupOlderThan(cutoff time.Time) (int, []string) {
	manager.mu.Lock()
	defer manager.mu.Unlock()

	entries, err := manager.listLocked()
	if err != nil {
		return 0, []string{readableError(err)}
	}
	removed := 0
	failures := make([]string, 0)
	for _, entry := range entries {
		if entry.DeletedAt.After(cutoff) {
			continue
		}
		entryDir := filepath.Join(manager.root, entry.ID)
		payloadPath := filepath.Join(entryDir, trashPayloadName)
		if err := os.Remove(payloadPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, fmt.Sprintf("%s：%s", entry.ID, readableError(err)))
			continue
		}
		_ = os.Remove(filepath.Join(entryDir, trashMetadataName))
		if err := os.Remove(entryDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failures = append(failures, fmt.Sprintf("%s：%s", entry.ID, readableError(err)))
			continue
		}
		removed++
	}
	return removed, failures
}
