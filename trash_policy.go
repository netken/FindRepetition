package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"
)

const (
	defaultTrashRetentionDays = 30
	minTrashRetentionDays     = 1
	maxTrashRetentionDays     = 365
	trashCleanupInterval      = 24 * time.Hour
)

// TrashPolicy 是用户配置的回收站自动清理策略。
type TrashPolicy struct {
	Enabled       bool      `json:"enabled"`
	RetentionDays int       `json:"retentionDays"`
	UpdatedAt     time.Time `json:"updatedAt,omitempty"`
}

func defaultTrashPolicy() TrashPolicy {
	return TrashPolicy{Enabled: true, RetentionDays: defaultTrashRetentionDays}
}

func validateTrashPolicy(policy TrashPolicy) error {
	if policy.RetentionDays < minTrashRetentionDays || policy.RetentionDays > maxTrashRetentionDays {
		return fmt.Errorf("自动清理天数必须在 %d 到 %d 天之间", minTrashRetentionDays, maxTrashRetentionDays)
	}
	return nil
}

func loadTrashPolicy(path string) (TrashPolicy, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return defaultTrashPolicy(), nil
	}
	if err != nil {
		return TrashPolicy{}, fmt.Errorf("无法读取回收站自动清理设置：%s", readableError(err))
	}
	var policy TrashPolicy
	if err := json.Unmarshal(data, &policy); err != nil {
		return TrashPolicy{}, errors.New("回收站自动清理设置文件已损坏")
	}
	if err := validateTrashPolicy(policy); err != nil {
		return TrashPolicy{}, err
	}
	return policy, nil
}

func saveTrashPolicy(path string, policy TrashPolicy) error {
	data, err := json.MarshalIndent(policy, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), "trash-policy-*.tmp")
	if err != nil {
		return fmt.Errorf("无法保存回收站自动清理设置：%s", readableError(err))
	}
	temporaryPath := temporary.Name()
	success := false
	defer func() {
		_ = temporary.Close()
		if !success {
			_ = os.Remove(temporaryPath)
		}
	}()
	if err := temporary.Chmod(0o600); err == nil {
		_, err = temporary.Write(data)
	}
	if err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("无法保存回收站自动清理设置：%s", readableError(err))
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("无法保存回收站自动清理设置：%s", readableError(err))
	}
	success = true
	return nil
}

func (app *App) TrashPolicy() TrashPolicy {
	app.policyMu.RLock()
	defer app.policyMu.RUnlock()
	return app.trashPolicy
}

func (app *App) UpdateTrashPolicy(enabled bool, retentionDays int) (TrashPolicy, error) {
	policy := TrashPolicy{
		Enabled:       enabled,
		RetentionDays: retentionDays,
		UpdatedAt:     time.Now().UTC(),
	}
	if err := validateTrashPolicy(policy); err != nil {
		return TrashPolicy{}, err
	}
	app.policyMu.Lock()
	if err := saveTrashPolicy(app.policyPath, policy); err != nil {
		app.policyMu.Unlock()
		return TrashPolicy{}, err
	}
	app.trashPolicy = policy
	app.policyMu.Unlock()
	return policy, nil
}

// CleanupExpiredTrash 按当前策略清理超过保留天数的回收站条目。
func (app *App) CleanupExpiredTrash(now time.Time) (int, []string) {
	policy := app.TrashPolicy()
	if !policy.Enabled {
		return 0, nil
	}
	cutoff := now.UTC().Add(-time.Duration(policy.RetentionDays) * 24 * time.Hour)
	removed, failures := app.trash.CleanupOlderThan(cutoff)
	if removed > 0 {
		log.Printf("回收站自动清理：已永久删除 %d 个超过 %d 天的条目", removed, policy.RetentionDays)
	}
	if len(failures) > 0 {
		log.Printf("回收站自动清理：%d 个条目删除失败，首个错误：%s", len(failures), failures[0])
	}
	return removed, failures
}

func (app *App) trashCleanupLoop() {
	app.CleanupExpiredTrash(time.Now())
	ticker := time.NewTicker(trashCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-app.baseCtx.Done():
			return
		case <-ticker.C:
			app.CleanupExpiredTrash(time.Now())
		}
	}
}
