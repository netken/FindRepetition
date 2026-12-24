package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	ffmpegTimeout        = 15 * time.Second
	synologyThumbMaxSize = 20 * 1024 * 1024
)

var synologyThumbnailNames = []string{
	"SYNOPHOTO_THUMB_XL.jpg",
	"SYNOPHOTO_THUMB_L.jpg",
	"SYNOPHOTO_THUMB_M.jpg",
	"SYNOPHOTO_THUMB_S.jpg",
	"SYNOVIDEO_THUMB.jpg",
	"SYNOVIDEO_THUMB_L.jpg",
	"SYNOVIDEO_THUMB_M.jpg",
	"SYNOFILE_THUMB_L.jpg",
	"SYNOFILE_THUMB_M.jpg",
}

func (app *App) generateThumbnail(ctx context.Context, path string, size int64) ([]byte, error) {
	extension := strings.ToLower(filepath.Ext(path))
	standardImage := isStandardImageExtension(extension)
	if !standardImage && !isMediaExtension(extension) {
		return nil, errThumbnailUnsupported
	}
	if standardImage && size <= thumbnailMaxBytes {
		if data, err := app.renderStillImageFile(ctx, path); err == nil {
			return data, nil
		}
	}

	// 标准图片解码失败、像素过高，或文件本身是视频/HEIC 等媒体时，
	// 只读复用 DSM 媒体索引在 @eaDir 中生成的缩略图。
	if data, err := renderSynologyThumbnail(path); err == nil {
		return data, nil
	}
	if app.ffmpegPath != "" {
		if data, err := app.renderFFmpegThumbnail(ctx, path, extension); err == nil {
			return data, nil
		}
	}
	return nil, errThumbnailUnsupported
}

func isStandardImageExtension(extension string) bool {
	switch extension {
	case ".jpg", ".jpeg", ".jpe", ".jfif", ".png", ".gif":
		return true
	default:
		return false
	}
}

func isMediaExtension(extension string) bool {
	switch extension {
	case ".webp", ".heic", ".heif", ".bmp", ".tif", ".tiff",
		".mp4", ".m4v", ".mov", ".mkv", ".avi", ".wmv", ".flv", ".webm",
		".ts", ".m2ts", ".3gp", ".mpg", ".mpeg",
		".mp3", ".m4a", ".flac", ".wav", ".ogg", ".aac":
		return true
	default:
		return false
	}
}

func isVideoExtension(extension string) bool {
	switch extension {
	case ".mp4", ".m4v", ".mov", ".mkv", ".avi", ".wmv", ".flv", ".webm",
		".ts", ".m2ts", ".3gp", ".mpg", ".mpeg":
		return true
	default:
		return false
	}
}

func (app *App) renderStillImageFile(ctx context.Context, path string) ([]byte, error) {
	release, err := app.acquireThumbnailSlot(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	input, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer input.Close()
	config, _, err := image.DecodeConfig(input)
	if err != nil || config.Width <= 0 || config.Height <= 0 {
		return nil, errThumbnailUnsupported
	}
	if int64(config.Width)*int64(config.Height) > thumbnailMaxPixels {
		return nil, errThumbnailUnsupported
	}
	if _, err := input.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	source, _, err := image.Decode(input)
	if err != nil {
		return nil, errThumbnailUnsupported
	}
	orientation := 1
	if isJPEGExtension(filepath.Ext(path)) {
		orientation = readJPEGOrientation(path)
	}
	return renderThumbnailJPEGWithOrientation(source, orientation)
}

func renderThumbnailJPEG(source image.Image) ([]byte, error) {
	return renderThumbnailJPEGWithOrientation(source, 1)
}

func renderThumbnailJPEGWithOrientation(source image.Image, orientation int) ([]byte, error) {
	displayWidth, displayHeight := orientedDimensions(source.Bounds().Dx(), source.Bounds().Dy(), orientation)
	targetWidth, targetHeight := fitThumbnail(displayWidth, displayHeight)
	resized := resizeBilinearOriented(source, targetWidth, targetHeight, orientation)
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, resized, &jpeg.Options{Quality: 84}); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func renderSynologyThumbnail(path string) ([]byte, error) {
	thumbnailDirectory := filepath.Join(filepath.Dir(path), "@eaDir", filepath.Base(path))
	for _, name := range synologyThumbnailNames {
		candidate := filepath.Join(thumbnailDirectory, name)
		info, err := os.Lstat(candidate)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() > synologyThumbMaxSize {
			continue
		}
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		source, _, err := image.Decode(bytes.NewReader(data))
		if err != nil {
			continue
		}
		if output, err := renderThumbnailJPEG(source); err == nil {
			return output, nil
		}
	}
	return nil, errThumbnailUnsupported
}

func (app *App) renderFFmpegThumbnail(ctx context.Context, path, extension string) ([]byte, error) {
	operationContext, cancel := context.WithTimeout(ctx, ffmpegTimeout)
	defer cancel()
	release, err := app.acquireThumbnailSlot(operationContext)
	if err != nil {
		return nil, err
	}
	defer release()

	seek := 0.0
	if isVideoExtension(extension) {
		seek = 1.0
	}
	frame, err := runFFmpegFrame(operationContext, app.ffmpegPath, path, seek)
	if (err != nil || len(frame) == 0) && seek > 0 {
		frame, err = runFFmpegFrame(operationContext, app.ffmpegPath, path, 0)
	}
	if err != nil || len(frame) == 0 {
		return nil, errThumbnailUnsupported
	}
	source, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return nil, errThumbnailUnsupported
	}
	return renderThumbnailJPEG(source)
}

func (app *App) acquireThumbnailSlot(ctx context.Context) (func(), error) {
	select {
	case app.thumbSem <- struct{}{}:
		return func() { <-app.thumbSem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func runFFmpegFrame(ctx context.Context, binary, input string, seek float64) ([]byte, error) {
	arguments := []string{"-hide_banner", "-loglevel", "error", "-nostdin"}
	if seek > 0 {
		arguments = append(arguments, "-ss", fmt.Sprintf("%.1f", seek))
	}
	arguments = append(arguments,
		"-i", input,
		"-map", "0:v:0",
		"-frames:v", "1",
		"-vf", fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease", thumbnailMaxWidth, thumbnailMaxHeight),
		"-f", "image2pipe",
		"-vcodec", "mjpeg",
		"-q:v", "3",
		"pipe:1",
	)
	command := exec.CommandContext(ctx, binary, arguments...)
	output, err := command.Output()
	if err != nil {
		return nil, err
	}
	return output, nil
}

func discoverFFmpeg() string {
	seen := make(map[string]struct{})
	candidates := []string{
		"/usr/bin/ffmpeg",
		"/usr/local/bin/ffmpeg",
		"/bin/ffmpeg",
		"/var/packages/VideoStation/target/bin/ffmpeg",
		"/var/packages/SynologyPhotos/target/usr/bin/ffmpeg",
	}
	if matches, err := filepath.Glob("/var/packages/ffmpeg*/target/bin/ffmpeg"); err == nil {
		sort.Strings(matches)
		candidates = append(candidates, matches...)
	}
	if found, err := exec.LookPath("ffmpeg"); err == nil {
		candidates = append([]string{found}, candidates...)
	}
	for _, candidate := range candidates {
		cleaned := filepath.Clean(candidate)
		if _, duplicate := seen[cleaned]; duplicate {
			continue
		}
		seen[cleaned] = struct{}{}
		if executableFile(cleaned) {
			return cleaned
		}
	}
	return ""
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	if runtime.GOOS == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}
