package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMovePreservesRelativeDirectory(t *testing.T) {
	workspace := t.TempDir()
	sourceRoot := filepath.Join(workspace, "source")
	destination := filepath.Join(workspace, "destination")
	sourceDirectory := filepath.Join(sourceRoot, "sub", "deep")
	sourceFile := writeFixture(t, filepath.Join(sourceDirectory, "file.txt"), []byte("content"))
	if err := os.MkdirAll(destination, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := moveFilePreservingRelative(sourceFile, sourceRoot, destination); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sourceFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("源文件仍然存在：%v", err)
	}
	moved := filepath.Join(destination, "sub", "deep", "file.txt")
	data, err := os.ReadFile(moved)
	if err != nil || string(data) != "content" {
		t.Fatalf("目标文件内容错误：%v %q", err, data)
	}
}

func TestMoveDoesNotOverwrite(t *testing.T) {
	workspace := t.TempDir()
	sourceRoot := filepath.Join(workspace, "source")
	destination := filepath.Join(workspace, "destination")
	sourceFile := writeFixture(t, filepath.Join(sourceRoot, "file.txt"), []byte("source"))
	writeFixture(t, filepath.Join(destination, "file.txt"), []byte("destination"))

	err := moveFilePreservingRelative(sourceFile, sourceRoot, destination)
	if !errors.Is(err, errDestinationExists) {
		t.Fatalf("应拒绝覆盖目标文件，实际 %v", err)
	}
	data, readErr := os.ReadFile(sourceFile)
	if readErr != nil || string(data) != "source" {
		t.Fatal("移动失败后源文件应保持不变")
	}
	data, _ = os.ReadFile(filepath.Join(destination, "file.txt"))
	if string(data) != "destination" {
		t.Fatal("目标文件不应被修改")
	}
}

func TestMoveInsideScannedRootIsRejected(t *testing.T) {
	workspace := t.TempDir()
	sourceRoot := filepath.Join(workspace, "source")
	sourceFile := writeFixture(t, filepath.Join(sourceRoot, "file.txt"), []byte("content"))
	destination := filepath.Join(sourceRoot, "backup")
	if err := os.Mkdir(destination, 0o755); err != nil {
		t.Fatal(err)
	}

	err := moveFilePreservingRelative(sourceFile, sourceRoot, destination)
	if !errors.Is(err, errDestinationInside) {
		t.Fatalf("应拒绝移动到扫描目录内部，实际 %v", err)
	}
	if _, statErr := os.Stat(sourceFile); statErr != nil {
		t.Fatal("被拒绝后源文件应保持不变")
	}
}

func TestTrashRestoreRoundTrip(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "volume")
	source := writeFixture(t, filepath.Join(root, "share", "nested", "file.txt"), []byte("keep me"))
	manager, err := newTrashManager(filepath.Join(workspace, "data"))
	if err != nil {
		t.Fatal(err)
	}

	entry, err := manager.Add(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("移入回收站后源文件仍存在")
	}
	entries, err := manager.List()
	if err != nil || len(entries) != 1 || entries[0].ID != entry.ID {
		t.Fatalf("回收站列表错误：%v %+v", err, entries)
	}
	if _, err := manager.Restore(entry.ID, []string{root}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(source)
	if err != nil || string(data) != "keep me" {
		t.Fatalf("恢复失败：%v %q", err, data)
	}
	entries, _ = manager.List()
	if len(entries) != 0 {
		t.Fatal("恢复后回收站条目应被移除")
	}
}

func TestTrashRestoreDoesNotOverwrite(t *testing.T) {
	workspace := t.TempDir()
	root := filepath.Join(workspace, "volume")
	source := writeFixture(t, filepath.Join(root, "file.txt"), []byte("old"))
	manager, err := newTrashManager(filepath.Join(workspace, "data"))
	if err != nil {
		t.Fatal(err)
	}
	entry, err := manager.Add(source)
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, source, []byte("new"))
	if _, err := manager.Restore(entry.ID, []string{root}); !errors.Is(err, errDestinationExists) {
		t.Fatalf("恢复时不应覆盖新文件，实际 %v", err)
	}
	entries, _ := manager.List()
	if len(entries) != 1 {
		t.Fatal("恢复失败后回收站条目应保留")
	}
}

func TestDirectoryPermissionErrorIncludesDSMGuidance(t *testing.T) {
	message, ok := directoryPermissionMessage(os.ErrPermission)
	if !ok || !strings.Contains(message, "控制面板 → 共享文件夹") ||
		!strings.Contains(message, "Find Repetition 应用账号") ||
		!strings.Contains(message, "读取/写入") ||
		!strings.Contains(message, "无法删除或移动文件") ||
		strings.Contains(message, "增加“只读”或") {
		t.Fatalf("目录权限提示不完整：ok=%v message=%q", ok, message)
	}
	formatted := formatDirectoryError("/volume1/musics", os.ErrPermission)
	if !strings.Contains(formatted, "/volume1/musics") || !strings.Contains(formatted, "Find Repetition 应用账号") {
		t.Fatalf("扫描错误未包含目录和授权指引：%q", formatted)
	}
	if _, ok := directoryPermissionMessage(errors.New("disk I/O error")); ok {
		t.Fatal("普通 I/O 错误不应误报为权限问题")
	}
}
