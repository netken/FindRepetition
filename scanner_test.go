package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanGroupsAndKeepsOldest(t *testing.T) {
	root := t.TempDir()
	subdirectory := filepath.Join(root, "nested")
	if err := os.Mkdir(subdirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte("same-content")
	oldest := writeFixture(t, filepath.Join(root, "oldest.txt"), content)
	middle := writeFixture(t, filepath.Join(subdirectory, "middle.bin"), content)
	newest := writeFixture(t, filepath.Join(root, "newest.txt"), content)
	writeFixture(t, filepath.Join(root, "same-size-different.txt"), []byte("diff-content"))
	writeFixture(t, filepath.Join(root, "unique.txt"), []byte("x"))
	writeFixture(t, filepath.Join(root, "@eaDir", "thumb.jpg"), content)
	writeFixture(t, filepath.Join(subdirectory, "@eaDir", "nested-thumb.jpg"), content)
	writeFixture(t, filepath.Join(root, "#recycle", "old.txt"), content)
	writeFixture(t, filepath.Join(root, "#snapshot", "snapshot.txt"), content)

	setFixtureTime(t, oldest, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, middle, time.Date(2024, 1, 2, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, newest, time.Date(2024, 1, 3, 0, 0, 0, 0, time.UTC))

	result, err := scanRoot(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Summary.TotalFiles != 5 {
		t.Fatalf("系统目录不应计入扫描文件，总文件数：%d", result.Summary.TotalFiles)
	}
	if len(result.Groups) != 1 {
		t.Fatalf("应只有一个重复组，实际 %d", len(result.Groups))
	}
	group := result.Groups[0]
	if len(group.Files) != 3 {
		t.Fatalf("重复组应有 3 个文件，实际 %d", len(group.Files))
	}
	if group.Files[0].Path != oldest || !group.Files[0].Original {
		t.Fatalf("最早文件应保留为原始文件：%+v", group.Files[0])
	}
	if group.Files[1].Path != middle || group.Files[2].Path != newest {
		t.Fatalf("重复文件排序错误：%+v", group.Files)
	}
	if group.Files[1].Original || group.Files[2].Original {
		t.Fatal("副本不能标记为原始文件")
	}
	if group.Files[1].RelativePath != filepath.Join("nested", "middle.bin") {
		t.Fatalf("相对路径错误：%s", group.Files[1].RelativePath)
	}
	if result.Summary.DuplicateGroups != 1 || result.Summary.DuplicateFiles != 2 {
		t.Fatalf("重复文件统计错误：%+v", result.Summary)
	}
	expectedReclaimable := int64(2 * len(content))
	if result.Summary.ReclaimableBytes != expectedReclaimable {
		t.Fatalf("可释放空间错误：%d", result.Summary.ReclaimableBytes)
	}
}

func TestScanCancellation(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, filepath.Join(root, "a.txt"), []byte("a"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := scanRoot(ctx, root, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 context.Canceled，实际 %v", err)
	}
}

func TestScanMissingRoot(t *testing.T) {
	_, err := scanRoot(context.Background(), filepath.Join(t.TempDir(), "missing"), nil)
	if err == nil {
		t.Fatal("不存在的目录应返回错误")
	}
}

func TestScanReportsEnumerationProgress(t *testing.T) {
	root := t.TempDir()
	for size := 1; size <= 252; size++ {
		writeFixture(t, filepath.Join(root, fmt.Sprintf("file-%03d.bin", size)), make([]byte, size))
	}
	maxDiscovered := 0
	_, err := scanRoot(context.Background(), root, func(progress ScanProgress) {
		if progress.Phase == "enumerating" && progress.Current > maxDiscovered {
			maxDiscovered = progress.Current
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if maxDiscovered < 250 {
		t.Fatalf("枚举阶段应持续报告已发现文件数，实际最大 %d", maxDiscovered)
	}
}

func writeFixture(t *testing.T, path string, content []byte) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func setFixtureTime(t *testing.T, path string, timestamp time.Time) {
	t.Helper()
	if err := os.Chtimes(path, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}
}
