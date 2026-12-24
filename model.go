package main

import "time"

// FileEntry 表示扫描结果中的一个文件。
type FileEntry struct {
	Path         string    `json:"path"`
	RelativePath string    `json:"relativePath"`
	Size         int64     `json:"size"`
	ModTime      time.Time `json:"modTime"`
	CreationTime time.Time `json:"creationTime"`
	Hash         string    `json:"hash,omitempty"`
	Original     bool      `json:"original"`
}

// Group 表示一组内容完全相同的文件。
type Group struct {
	Hash  string      `json:"hash"`
	Size  int64       `json:"size"`
	Files []FileEntry `json:"files"`
}

// ScanSummary 表示一次扫描的汇总信息。
type ScanSummary struct {
	Root             string    `json:"root"`
	TotalFiles       int       `json:"totalFiles"`
	TotalBytes       int64     `json:"totalBytes"`
	DuplicateFiles   int       `json:"duplicateFiles"`
	DuplicateGroups  int       `json:"duplicateGroups"`
	ReclaimableBytes int64     `json:"reclaimableBytes"`
	Skipped          int       `json:"skipped"`
	DurationMs       int64     `json:"durationMs"`
	CompletedAt      time.Time `json:"completedAt"`
}

// ScanResultData 是服务端保存的一次完整扫描结果。
type ScanResultData struct {
	Summary ScanSummary `json:"summary"`
	Groups  []Group     `json:"groups"`
	Errors  []string    `json:"errors"`
}

// ScanProgress 表示扫描过程中反馈给界面的进度。
type ScanProgress struct {
	Phase   string `json:"phase"`
	Percent int    `json:"percent"`
	Message string `json:"message"`
	Current int    `json:"current"`
	Total   int    `json:"total"`
}
