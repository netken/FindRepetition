package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/png"
	"io/fs"
	"math"
	"os"
	"path/filepath"
)

const (
	thumbnailMaxWidth  = 320
	thumbnailMaxHeight = 240
	thumbnailMaxBytes  = 100 * 1024 * 1024
	thumbnailMaxPixels = 80_000_000
)

var (
	errThumbnailNotInResult = errors.New("文件不属于当前扫描结果")
	errThumbnailUnsupported = errors.New("此文件不支持生成缩略图")
)

// Thumbnail 为当前扫描结果中的图片或媒体文件生成受限尺寸的预览图。
func (app *App) Thumbnail(ctx context.Context, path string) ([]byte, error) {
	app.mu.RLock()
	_, known := app.resultFiles[path]
	sourcePath := app.thumbnailSources[path]
	app.mu.RUnlock()
	if !known {
		return nil, errThumbnailNotInResult
	}
	if sourcePath == "" {
		sourcePath = path
	}
	info, err := os.Lstat(sourcePath)
	if err != nil && sourcePath != path {
		// 原始文件若在扫描后被外部移除，退回请求的文件本身，避免整个重复组都无法预览。
		sourcePath = path
		info, err = os.Lstat(sourcePath)
	}
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errThumbnailNotInResult
		}
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errThumbnailNotInResult
	}
	keySource := fmt.Sprintf("thumbnail-v4|%s|%d|%d", filepath.Clean(sourcePath), info.ModTime().UnixNano(), info.Size())
	key := sha256.Sum256([]byte(keySource))
	cachePath := filepath.Join(app.thumbDir, fmt.Sprintf("%x.jpg", key[:]))
	if cached, err := os.ReadFile(cachePath); err == nil && len(cached) > 0 {
		return cached, nil
	}

	data, err := app.generateThumbnail(ctx, sourcePath, info.Size())
	if err != nil {
		return nil, err
	}
	app.cacheThumbnail(cachePath, data)
	return data, nil
}

func fitThumbnail(width, height int) (int, int) {
	scale := math.Min(float64(thumbnailMaxWidth)/float64(width), float64(thumbnailMaxHeight)/float64(height))
	if scale > 1 {
		scale = 1
	}
	targetWidth := int(math.Round(float64(width) * scale))
	targetHeight := int(math.Round(float64(height) * scale))
	if targetWidth < 1 {
		targetWidth = 1
	}
	if targetHeight < 1 {
		targetHeight = 1
	}
	return targetWidth, targetHeight
}

func (app *App) cacheThumbnail(cachePath string, data []byte) {
	if err := os.MkdirAll(app.thumbDir, 0o700); err != nil {
		return
	}
	temporary, err := os.CreateTemp(app.thumbDir, "thumb-*.tmp")
	if err != nil {
		return
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err == nil {
		_, err = temporary.Write(data)
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return
	}
	if err := os.Rename(temporaryPath, cachePath); err != nil {
		// 并发请求可能已先生成缓存，目标存在时直接忽略即可。
		if _, statErr := os.Stat(cachePath); statErr != nil {
			return
		}
	}
}

func orientedDimensions(width, height, orientation int) (int, int) {
	if orientation >= 5 && orientation <= 8 {
		return height, width
	}
	return width, height
}

// orientedToSource 将已按 EXIF 方向摆正后的连续坐标映射回原始像素坐标。
func orientedToSource(displayX, displayY float64, sourceWidth, sourceHeight, orientation int) (float64, float64) {
	lastX := float64(sourceWidth - 1)
	lastY := float64(sourceHeight - 1)
	switch orientation {
	case 2:
		return lastX - displayX, displayY
	case 3:
		return lastX - displayX, lastY - displayY
	case 4:
		return displayX, lastY - displayY
	case 5:
		return displayY, displayX
	case 6:
		return displayY, lastY - displayX
	case 7:
		return lastX - displayY, lastY - displayX
	case 8:
		return lastX - displayY, displayX
	default:
		return displayX, displayY
	}
}

func bilinearAxis(value float64, maximum int) (int, int, float64) {
	if value <= 0 {
		return 0, 0, 0
	}
	last := maximum - 1
	if value >= float64(last) {
		return last, last, 0
	}
	lower := int(math.Floor(value))
	return lower, lower + 1, value - float64(lower)
}

// resizeBilinearOriented 按 EXIF 方向采样并缩小图片，同时把透明区域合成到白色背景。
func resizeBilinearOriented(source image.Image, width, height, orientation int) *image.RGBA {
	bounds := source.Bounds()
	sourceWidth := bounds.Dx()
	sourceHeight := bounds.Dy()
	target := image.NewRGBA(image.Rect(0, 0, width, height))
	if sourceWidth <= 0 || sourceHeight <= 0 {
		return target
	}
	displayWidth, displayHeight := orientedDimensions(sourceWidth, sourceHeight, orientation)

	for y := 0; y < height; y++ {
		displayY := (float64(y)+0.5)*float64(displayHeight)/float64(height) - 0.5
		for x := 0; x < width; x++ {
			displayX := (float64(x)+0.5)*float64(displayWidth)/float64(width) - 0.5
			sourceX, sourceY := orientedToSource(displayX, displayY, sourceWidth, sourceHeight, orientation)
			x0, x1, fractionX := bilinearAxis(sourceX, sourceWidth)
			y0, y1, fractionY := bilinearAxis(sourceY, sourceHeight)

			topLeft := color.RGBAModel.Convert(source.At(bounds.Min.X+x0, bounds.Min.Y+y0)).(color.RGBA)
			topRight := color.RGBAModel.Convert(source.At(bounds.Min.X+x1, bounds.Min.Y+y0)).(color.RGBA)
			bottomLeft := color.RGBAModel.Convert(source.At(bounds.Min.X+x0, bounds.Min.Y+y1)).(color.RGBA)
			bottomRight := color.RGBAModel.Convert(source.At(bounds.Min.X+x1, bounds.Min.Y+y1)).(color.RGBA)

			red := interpolateChannel(
				float64(topLeft.R), float64(topRight.R), float64(bottomLeft.R), float64(bottomRight.R), fractionX, fractionY)
			green := interpolateChannel(
				float64(topLeft.G), float64(topRight.G), float64(bottomLeft.G), float64(bottomRight.G), fractionX, fractionY)
			blue := interpolateChannel(
				float64(topLeft.B), float64(topRight.B), float64(bottomLeft.B), float64(bottomRight.B), fractionX, fractionY)
			alpha := interpolateChannel(
				float64(topLeft.A), float64(topRight.A), float64(bottomLeft.A), float64(bottomRight.A), fractionX, fractionY) / 255

			// RGBA 颜色为预乘 Alpha，合成到白底后再转为不透明 RGB，供 JPEG 编码。
			background := 255 * (1 - alpha)
			target.SetRGBA(x, y, color.RGBA{
				R: clampByte(red + background),
				G: clampByte(green + background),
				B: clampByte(blue + background),
				A: 255,
			})
		}
	}
	return target
}

func interpolateChannel(topLeft, topRight, bottomLeft, bottomRight, fractionX, fractionY float64) float64 {
	top := topLeft + (topRight-topLeft)*fractionX
	bottom := bottomLeft + (bottomRight-bottomLeft)*fractionX
	return top + (bottom-top)*fractionY
}

func clampByte(value float64) uint8 {
	if value < 0 {
		return 0
	}
	if value > 255 {
		return 255
	}
	return uint8(math.Round(value))
}
