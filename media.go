package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var errMediaNotInResult = errors.New("文件不属于当前扫描结果")

// OpenResultMedia 打开当前扫描结果中的普通文件，并防止检查后被符号链接替换。
func (app *App) OpenResultMedia(path string) (*os.File, os.FileInfo, error) {
	app.mu.RLock()
	_, known := app.resultFiles[path]
	app.mu.RUnlock()
	if !known {
		return nil, nil, errMediaNotInResult
	}
	before, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, errMediaNotInResult
		}
		return nil, nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, nil, errMediaNotInResult
	}
	handle, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	after, err := handle.Stat()
	if err != nil || !os.SameFile(before, after) || !after.Mode().IsRegular() {
		_ = handle.Close()
		return nil, nil, errMediaNotInResult
	}
	return handle, after, nil
}

func mediaContentType(path string) string {
	extension := strings.ToLower(filepath.Ext(path))
	contentTypes := map[string]string{
		".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".jpe": "image/jpeg", ".jfif": "image/jpeg",
		".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".bmp": "image/bmp",
		".tif": "image/tiff", ".tiff": "image/tiff", ".heic": "image/heic", ".heif": "image/heif",
		".mp4": "video/mp4", ".m4v": "video/mp4", ".mov": "video/quicktime",
		".mkv": "video/x-matroska", ".avi": "video/x-msvideo", ".wmv": "video/x-ms-wmv",
		".flv": "video/x-flv", ".webm": "video/webm", ".ts": "video/mp2t", ".m2ts": "video/mp2t",
		".3gp": "video/3gpp", ".mpg": "video/mpeg", ".mpeg": "video/mpeg",
		".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".flac": "audio/flac",
		".wav": "audio/wav", ".ogg": "audio/ogg", ".aac": "audio/aac",
	}
	if contentType, exists := contentTypes[extension]; exists {
		return contentType
	}
	return "application/octet-stream"
}
