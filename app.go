package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

var errJobRunning = errors.New("已有任务正在运行，请等待完成或先停止")

// JobView 是返回给界面的任务状态。
type JobView struct {
	Kind       string       `json:"kind"`
	Status     string       `json:"status"`
	Percent    int          `json:"percent"`
	Message    string       `json:"message"`
	Current    int          `json:"current"`
	Total      int          `json:"total"`
	StartedAt  *time.Time   `json:"startedAt,omitempty"`
	FinishedAt *time.Time   `json:"finishedAt,omitempty"`
	Succeeded  int          `json:"succeeded"`
	Failed     int          `json:"failed"`
	Failures   []string     `json:"failures"`
	Summary    *ScanSummary `json:"summary,omitempty"`
}

type selectionRequest struct {
	SelectAll     bool     `json:"selectAll"`
	ExcludedPaths []string `json:"excludedPaths"`
	Paths         []string `json:"paths"`
}

type operationOutcome struct {
	Succeeded int
	Failed    int
	Failures  []string
}

// App 持有服务状态、当前扫描结果和唯一正在运行的任务。
type App struct {
	version    string
	roots      []string
	auth       *authManager
	trash      *TrashManager
	thumbDir   string
	thumbSem   chan struct{}
	ffmpegPath string

	policyMu    sync.RWMutex
	trashPolicy TrashPolicy
	policyPath  string

	mu               sync.RWMutex
	job              JobView
	cancel           context.CancelFunc
	baseCtx          context.Context
	baseCancel       context.CancelFunc
	result           *ScanResultData
	duplicates       map[string]struct{}
	resultFiles      map[string]struct{}
	thumbnailSources map[string]string
}

func newApp(version string, roots []string, dataDir string) (*App, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("无法创建数据目录：%s", readableError(err))
	}
	normalizedRoots := make([]string, 0, len(roots))
	seen := make(map[string]struct{})
	for _, root := range roots {
		resolved, err := canonicalAllowedPath(root, []string{root})
		if err != nil {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.IsDir() {
			continue
		}
		if _, exists := seen[resolved]; !exists {
			seen[resolved] = struct{}{}
			normalizedRoots = append(normalizedRoots, resolved)
		}
	}
	if len(normalizedRoots) == 0 {
		return nil, errors.New("没有发现可访问的共享目录根路径")
	}
	sort.Strings(normalizedRoots)

	auth, err := newAuthManager(dataDir)
	if err != nil {
		return nil, err
	}
	trash, err := newTrashManager(dataDir)
	if err != nil {
		return nil, err
	}
	policyPath := filepath.Join(dataDir, "trash-policy.json")
	policy, err := loadTrashPolicy(policyPath)
	if err != nil {
		return nil, err
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	application := &App{
		version:          version,
		roots:            normalizedRoots,
		auth:             auth,
		trash:            trash,
		thumbDir:         filepath.Join(dataDir, "cache", "thumbnails"),
		thumbSem:         make(chan struct{}, 2),
		ffmpegPath:       discoverFFmpeg(),
		baseCtx:          baseCtx,
		baseCancel:       baseCancel,
		trashPolicy:      policy,
		policyPath:       policyPath,
		duplicates:       make(map[string]struct{}),
		resultFiles:      make(map[string]struct{}),
		thumbnailSources: make(map[string]string),
		job: JobView{
			Status:   "idle",
			Failures: make([]string, 0),
		},
	}
	go application.trashCleanupLoop()
	return application, nil
}

func (app *App) Shutdown() {
	app.mu.Lock()
	if app.cancel != nil {
		app.cancel()
	}
	app.mu.Unlock()
	app.baseCancel()
}

func (app *App) Job() JobView {
	app.mu.RLock()
	defer app.mu.RUnlock()
	return cloneJob(app.job)
}

func cloneJob(job JobView) JobView {
	clone := job
	clone.Failures = append([]string(nil), job.Failures...)
	if job.Summary != nil {
		summary := *job.Summary
		clone.Summary = &summary
	}
	return clone
}

func (app *App) ResultPage(offset, limit int) (ScanSummary, []Group, int, bool) {
	app.mu.RLock()
	defer app.mu.RUnlock()
	if app.result == nil {
		return ScanSummary{}, nil, 0, false
	}
	if offset < 0 {
		offset = 0
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	groups := app.result.Groups
	if offset >= len(groups) {
		return app.result.Summary, []Group{}, len(groups), true
	}
	end := offset + limit
	if end > len(groups) {
		end = len(groups)
	}
	page := append([]Group(nil), groups[offset:end]...)
	return app.result.Summary, page, len(groups), true
}

func (app *App) ResultErrors() []string {
	app.mu.RLock()
	defer app.mu.RUnlock()
	if app.result == nil {
		return []string{}
	}
	return append([]string(nil), app.result.Errors...)
}

func (app *App) beginJobLocked(kind, initialMessage string) (context.Context, error) {
	if app.job.Status == "running" {
		return nil, errJobRunning
	}
	ctx, cancel := context.WithCancel(app.baseCtx)
	now := time.Now().UTC()
	app.cancel = cancel
	app.job = JobView{
		Kind:      kind,
		Status:    "running",
		Message:   initialMessage,
		StartedAt: &now,
		Failures:  make([]string, 0),
	}
	return ctx, nil
}

func (app *App) updateJob(percent int, message string) {
	if percent < 0 {
		percent = 0
	}
	if percent > 100 {
		percent = 100
	}
	app.mu.Lock()
	if app.job.Status == "running" {
		app.job.Percent = percent
		app.job.Message = message
	}
	app.mu.Unlock()
}

func (app *App) finishLocked(ctx context.Context, outcome operationOutcome, message string, summary *ScanSummary) {
	now := time.Now().UTC()
	status := "completed"
	if ctx.Err() != nil {
		status = "canceled"
	} else if outcome.Failed > 0 && outcome.Succeeded == 0 {
		status = "failed"
	}
	failures := outcome.Failures
	if failures == nil {
		failures = make([]string, 0)
	}
	app.job.Status = status
	app.job.FinishedAt = &now
	app.job.Succeeded = outcome.Succeeded
	app.job.Failed = outcome.Failed
	app.job.Failures = failures
	app.job.Message = message
	app.job.Summary = summary
	if status == "completed" {
		app.job.Percent = 100
	}
	if app.cancel != nil {
		app.cancel()
		app.cancel = nil
	}
}

func (app *App) clearResultLocked() {
	app.result = nil
	app.duplicates = make(map[string]struct{})
	app.resultFiles = make(map[string]struct{})
	app.thumbnailSources = make(map[string]string)
}

func (app *App) rebuildDuplicateIndexLocked() {
	index := make(map[string]struct{})
	files := make(map[string]struct{})
	thumbnailSources := make(map[string]string)
	if app.result != nil {
		for _, group := range app.result.Groups {
			for _, file := range group.Files {
				files[file.Path] = struct{}{}
				if !file.Original {
					index[file.Path] = struct{}{}
				}
			}
			if len(group.Files) > 0 {
				canonicalSource := group.Files[0].Path
				for _, file := range group.Files {
					thumbnailSources[file.Path] = canonicalSource
				}
			}
		}
	}
	app.duplicates = index
	app.resultFiles = files
	app.thumbnailSources = thumbnailSources
}

func (app *App) StartScan(rawRoot string) error {
	root, err := canonicalAllowedPath(rawRoot, app.roots)
	if err != nil {
		return err
	}
	for _, allowedRoot := range app.roots {
		if isSameOrChildPath(root, allowedRoot) && containsExcludedDirectory(root, allowedRoot) {
			return errors.New("不能扫描群晖系统目录，请选择普通共享文件夹")
		}
	}
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return errors.New("扫描路径不是可访问的目录")
	}

	app.mu.Lock()
	ctx, err := app.beginJobLocked("scan", "正在准备扫描...")
	if err != nil {
		app.mu.Unlock()
		return err
	}
	app.clearResultLocked()
	app.mu.Unlock()

	go app.runScan(ctx, root)
	return nil
}

func (app *App) runScan(ctx context.Context, root string) {
	result, err := scanRoot(ctx, root, func(progress ScanProgress) {
		app.updateJob(progress.Percent, progress.Message)
	})

	app.mu.Lock()
	defer app.mu.Unlock()
	if err != nil {
		if ctx.Err() != nil {
			app.finishLocked(ctx, operationOutcome{}, "已停止扫描。", nil)
		} else {
			now := time.Now().UTC()
			app.job.Status = "failed"
			app.job.FinishedAt = &now
			app.job.Message = err.Error()
			app.job.Percent = 0
			if app.cancel != nil {
				app.cancel()
				app.cancel = nil
			}
		}
		return
	}

	app.result = result
	app.rebuildDuplicateIndexLocked()
	summary := result.Summary
	message := fmt.Sprintf("扫描完成：共 %d 个文件，找到 %d 组重复内容（%d 个可清理副本）。",
		summary.TotalFiles, summary.DuplicateGroups, summary.DuplicateFiles)
	if summary.Skipped > 0 {
		message += fmt.Sprintf(" 另有 %d 个项目被跳过或读取失败。", summary.Skipped)
	}
	app.finishLocked(ctx, operationOutcome{}, message, &summary)
}

func (app *App) CancelJob() bool {
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.job.Status != "running" || app.cancel == nil {
		return false
	}
	app.job.Message = "正在停止..."
	app.cancel()
	return true
}

func (app *App) resolveSelectionLocked(selection selectionRequest) ([]string, error) {
	if app.result == nil {
		return nil, errors.New("当前没有可操作的扫描结果，请先扫描")
	}
	selected := make([]string, 0)
	if selection.SelectAll {
		excluded := make(map[string]struct{}, len(selection.ExcludedPaths))
		for _, path := range selection.ExcludedPaths {
			excluded[path] = struct{}{}
		}
		for path := range app.duplicates {
			if _, skip := excluded[path]; !skip {
				selected = append(selected, path)
			}
		}
	} else {
		seen := make(map[string]struct{})
		for _, path := range selection.Paths {
			if _, allowed := app.duplicates[path]; !allowed {
				return nil, errors.New("选择中包含原始文件、过期结果或未扫描的文件，操作已拒绝")
			}
			if _, exists := seen[path]; !exists {
				seen[path] = struct{}{}
				selected = append(selected, path)
			}
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("请先勾选要处理的重复文件；每组原始文件会自动保留")
	}
	sort.Strings(selected)
	return selected, nil
}

func (app *App) StartMove(rawDestination string, selection selectionRequest) error {
	destination, err := canonicalAllowedPath(rawDestination, app.roots)
	if err != nil {
		return fmt.Errorf("目标目录无效：%s", err)
	}
	info, err := os.Stat(destination)
	if err != nil || !info.IsDir() {
		return errors.New("目标路径不是可访问的目录")
	}

	app.mu.Lock()
	ctx, err := app.beginJobLocked("move", "正在准备移动文件...")
	if err != nil {
		app.mu.Unlock()
		return err
	}
	selected, err := app.resolveSelectionLocked(selection)
	if err != nil {
		app.job.Status = "idle"
		app.job.Kind = ""
		app.job.StartedAt = nil
		app.cancel()
		app.cancel = nil
		app.mu.Unlock()
		return err
	}
	sourceRoot := app.result.Summary.Root
	total := len(selected)
	app.mu.Unlock()

	go app.runMove(ctx, selected, sourceRoot, destination, total)
	return nil
}

func (app *App) runMove(ctx context.Context, selected []string, sourceRoot, destination string, total int) {
	outcome := operationOutcome{Failures: make([]string, 0)}
	for index, file := range selected {
		if ctx.Err() != nil {
			break
		}
		app.updateJob(index*100/total, "正在移动："+file)
		if err := moveFilePreservingRelative(file, sourceRoot, destination); err != nil {
			outcome.Failed++
			outcome.Failures = append(outcome.Failures, fmt.Sprintf("%s：%s", file, err.Error()))
		} else {
			outcome.Succeeded++
		}
	}
	message := buildOperationMessage("移动", outcome, ctx.Err() != nil)

	app.mu.Lock()
	defer app.mu.Unlock()
	if outcome.Succeeded > 0 {
		app.clearResultLocked()
	}
	app.finishLocked(ctx, outcome, message, nil)
}

func (app *App) StartDelete(mode string, selection selectionRequest) error {
	if mode != "trash" && mode != "permanent" {
		return errors.New("无效的删除方式")
	}
	app.mu.Lock()
	initial := "正在准备永久删除..."
	if mode == "trash" {
		initial = "正在准备移入回收站..."
	}
	ctx, err := app.beginJobLocked("delete", initial)
	if err != nil {
		app.mu.Unlock()
		return err
	}
	selected, err := app.resolveSelectionLocked(selection)
	if err != nil {
		app.job.Status = "idle"
		app.job.Kind = ""
		app.job.StartedAt = nil
		app.cancel()
		app.cancel = nil
		app.mu.Unlock()
		return err
	}
	app.mu.Unlock()

	go app.runDelete(ctx, selected, mode)
	return nil
}

func (app *App) runDelete(ctx context.Context, selected []string, mode string) {
	outcome := operationOutcome{Failures: make([]string, 0)}
	total := len(selected)
	action := "永久删除"
	if mode == "trash" {
		action = "移入回收站"
	}
	for index, file := range selected {
		if ctx.Err() != nil {
			break
		}
		app.updateJob(index*100/total, "正在处理："+file)
		var err error
		if mode == "trash" {
			_, err = app.trash.Add(file)
		} else {
			err = removeRegularFile(file)
		}
		if err != nil {
			outcome.Failed++
			outcome.Failures = append(outcome.Failures, fmt.Sprintf("%s：%s", file, err.Error()))
		} else {
			outcome.Succeeded++
		}
	}
	message := buildOperationMessage(action, outcome, ctx.Err() != nil)

	app.mu.Lock()
	defer app.mu.Unlock()
	if outcome.Succeeded > 0 {
		app.clearResultLocked()
	}
	app.finishLocked(ctx, outcome, message, nil)
}

func buildOperationMessage(action string, outcome operationOutcome, canceled bool) string {
	prefix := ""
	if canceled {
		prefix = "操作已停止，"
	}
	message := fmt.Sprintf("%s%s已处理 %d 个文件。", prefix, action, outcome.Succeeded)
	if outcome.Failed > 0 {
		message += fmt.Sprintf(" %d 个文件处理失败。首个错误：%s", outcome.Failed, outcome.Failures[0])
	}
	return message
}

func (app *App) ListTrash() ([]TrashEntry, error) {
	entries, err := app.trash.List()
	if entries == nil {
		entries = []TrashEntry{}
	}
	return entries, err
}

func (app *App) StartRestore(id string) error {
	if id == "" || filepath.Base(id) != id {
		return errors.New("无效的回收站条目")
	}
	app.mu.Lock()
	ctx, err := app.beginJobLocked("restore", "正在恢复文件...")
	if err != nil {
		app.mu.Unlock()
		return err
	}
	app.mu.Unlock()

	go func() {
		app.updateJob(20, "正在恢复文件...")
		outcome := operationOutcome{Failures: make([]string, 0)}
		entry, err := app.trash.Restore(id, app.roots)
		message := ""
		if err != nil {
			outcome.Failed = 1
			outcome.Failures = append(outcome.Failures, err.Error())
			message = "恢复失败：" + err.Error()
		} else {
			outcome.Succeeded = 1
			message = "已恢复到：" + entry.OriginalPath
		}
		app.mu.Lock()
		defer app.mu.Unlock()
		if outcome.Succeeded > 0 {
			app.clearResultLocked()
		}
		app.finishLocked(ctx, outcome, message, nil)
	}()
	return nil
}

func (app *App) StartEmptyTrash() error {
	app.mu.Lock()
	ctx, err := app.beginJobLocked("empty_trash", "正在清空回收站...")
	if err != nil {
		app.mu.Unlock()
		return err
	}
	app.mu.Unlock()

	go func() {
		app.updateJob(20, "正在永久清空回收站...")
		removed, failures := app.trash.Empty()
		outcome := operationOutcome{Succeeded: removed, Failed: len(failures), Failures: failures}
		message := fmt.Sprintf("已永久清除回收站中的 %d 个文件。", removed)
		if len(failures) > 0 {
			message += fmt.Sprintf(" %d 个条目清除失败。", len(failures))
		}
		app.mu.Lock()
		defer app.mu.Unlock()
		if removed > 0 {
			app.clearResultLocked()
		}
		app.finishLocked(ctx, outcome, message, nil)
	}()
	return nil
}

func directoryExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}
