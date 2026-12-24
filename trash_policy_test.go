package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTrashPolicyDefaultsValidationAndPersistence(t *testing.T) {
	workspace := t.TempDir()
	share := filepath.Join(workspace, "volume1")
	dataDir := filepath.Join(workspace, "data")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	app, err := newApp("test", []string{share}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	policy := app.TrashPolicy()
	if !policy.Enabled || policy.RetentionDays != 30 {
		t.Fatalf("默认策略应为启用并保留 30 天：%+v", policy)
	}
	if _, err := app.UpdateTrashPolicy(true, 0); err == nil {
		t.Fatal("0 天应被拒绝")
	}
	if _, err := app.UpdateTrashPolicy(true, 366); err == nil {
		t.Fatal("366 天应被拒绝")
	}
	if _, err := app.UpdateTrashPolicy(true, 365); err != nil {
		t.Fatalf("365 天应允许：%v", err)
	}
	app.Shutdown()

	reloaded, err := newApp("test", []string{share}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer reloaded.Shutdown()
	policy = reloaded.TrashPolicy()
	if !policy.Enabled || policy.RetentionDays != 365 {
		t.Fatalf("设置未持久化：%+v", policy)
	}
}

func TestExpiredTrashCleanupRemovesOnlyOldEntries(t *testing.T) {
	workspace := t.TempDir()
	dataDir := filepath.Join(workspace, "data")
	manager, err := newTrashManager(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	oldSource := writeFixture(t, filepath.Join(workspace, "old.txt"), []byte("old"))
	recentSource := writeFixture(t, filepath.Join(workspace, "recent.txt"), []byte("recent"))
	oldEntry, err := manager.Add(oldSource)
	if err != nil {
		t.Fatal(err)
	}
	oldEntry.DeletedAt = now.Add(-31 * 24 * time.Hour)
	if err := manager.writeMetadata(filepath.Join(manager.root, oldEntry.ID), oldEntry); err != nil {
		t.Fatal(err)
	}
	recentEntry, err := manager.Add(recentSource)
	if err != nil {
		t.Fatal(err)
	}

	app := &App{
		trash:       manager,
		trashPolicy: TrashPolicy{Enabled: true, RetentionDays: 30},
	}
	removed, failures := app.CleanupExpiredTrash(now)
	if removed != 1 || len(failures) != 0 {
		t.Fatalf("应只清理 1 个过期条目：removed=%d failures=%v", removed, failures)
	}
	entries, err := manager.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != recentEntry.ID {
		t.Fatalf("未过期条目应保留：%+v", entries)
	}
	if _, err := os.Stat(filepath.Join(manager.root, oldEntry.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("过期条目目录应被删除：%v", err)
	}
}

func TestDisabledTrashPolicyKeepsExpiredEntries(t *testing.T) {
	workspace := t.TempDir()
	manager, err := newTrashManager(filepath.Join(workspace, "data"))
	if err != nil {
		t.Fatal(err)
	}
	source := writeFixture(t, filepath.Join(workspace, "old.txt"), []byte("old"))
	entry, err := manager.Add(source)
	if err != nil {
		t.Fatal(err)
	}
	entry.DeletedAt = time.Now().Add(-400 * 24 * time.Hour)
	if err := manager.writeMetadata(filepath.Join(manager.root, entry.ID), entry); err != nil {
		t.Fatal(err)
	}
	app := &App{trash: manager, trashPolicy: TrashPolicy{Enabled: false, RetentionDays: 30}}
	removed, failures := app.CleanupExpiredTrash(time.Now())
	if removed != 0 || len(failures) != 0 {
		t.Fatalf("关闭自动清理后不应删除：%d %v", removed, failures)
	}
	entries, _ := manager.List()
	if len(entries) != 1 {
		t.Fatalf("关闭策略后条目应保留：%+v", entries)
	}
}
