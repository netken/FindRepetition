package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestFitThumbnail(t *testing.T) {
	width, height := fitThumbnail(4000, 3000)
	if width != 320 || height != 240 {
		t.Fatalf("横图缩略尺寸错误：%dx%d", width, height)
	}
	width, height = fitThumbnail(1000, 2000)
	if width != 120 || height != 240 {
		t.Fatalf("竖图缩略尺寸错误：%dx%d", width, height)
	}
	width, height = fitThumbnail(80, 60)
	if width != 80 || height != 60 {
		t.Fatalf("小图不应放大：%dx%d", width, height)
	}
}

func TestStandardJPGThumbnailFallsBackToSynologyIndex(t *testing.T) {
	workspace := t.TempDir()
	share := filepath.Join(workspace, "volume1")
	photo := filepath.Join(share, "photos", "mmexport-test.jpg")
	// 模拟扩展名为 JPG 但标准解码器无法处理的图片，应回退到 DSM 缩略图。
	writeFixture(t, photo, []byte("non-standard-jpeg-content"))
	writePNGFixture(t, filepath.Join(share, "photos", "@eaDir", "mmexport-test.jpg", "SYNOPHOTO_THUMB_M.jpg"),
		160, 120, color.RGBA{R: 40, G: 130, B: 200, A: 255})
	app, err := newApp("test", []string{share}, filepath.Join(workspace, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown()
	app.mu.Lock()
	app.resultFiles[photo] = struct{}{}
	app.mu.Unlock()

	data, err := app.Thumbnail(context.Background(), photo)
	if err != nil {
		t.Fatal(err)
	}
	thumbnail, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if thumbnail.Bounds().Dx() != 160 || thumbnail.Bounds().Dy() != 120 {
		t.Fatalf("JPG 回退缩略图尺寸错误：%v", thumbnail.Bounds())
	}
}

func TestJPEGThumbnailHonorsEXIFOrientation(t *testing.T) {
	workspace := t.TempDir()
	photo := filepath.Join(workspace, "photo.jpg")
	canvas := image.NewRGBA(image.Rect(0, 0, 400, 200))
	for y := 0; y < 200; y++ {
		for x := 0; x < 400; x++ {
			if y < 100 {
				canvas.SetRGBA(x, y, color.RGBA{R: 235, G: 30, B: 30, A: 255})
			} else {
				canvas.SetRGBA(x, y, color.RGBA{R: 30, G: 40, B: 235, A: 255})
			}
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, canvas, &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(photo, withExifOrientation(encoded.Bytes(), 6), 0o644); err != nil {
		t.Fatal(err)
	}
	if orientation := readJPEGOrientation(photo); orientation != 6 {
		t.Fatalf("未正确读取 EXIF 方向：%d", orientation)
	}
	app, err := newApp("test", []string{workspace}, filepath.Join(workspace, "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown()
	thumbnailData, err := app.renderStillImageFile(context.Background(), photo)
	if err != nil {
		t.Fatal(err)
	}
	thumbnail, err := jpeg.Decode(bytes.NewReader(thumbnailData))
	if err != nil {
		t.Fatal(err)
	}
	if thumbnail.Bounds().Dx() != 120 || thumbnail.Bounds().Dy() != 240 {
		t.Fatalf("EXIF 方向 6 应旋转为竖向缩略图，实际 %v", thumbnail.Bounds())
	}
	left := color.RGBAModel.Convert(thumbnail.At(8, 120)).(color.RGBA)
	right := color.RGBAModel.Convert(thumbnail.At(112, 120)).(color.RGBA)
	if left.B < left.R+80 || right.R < right.B+80 {
		t.Fatalf("EXIF 旋转方向错误：left=%+v right=%+v", left, right)
	}
}

func withExifOrientation(jpegData []byte, orientation uint16) []byte {
	tiff := make([]byte, 26)
	copy(tiff[:2], "II")
	binary.LittleEndian.PutUint16(tiff[2:4], 42)
	binary.LittleEndian.PutUint32(tiff[4:8], 8)
	binary.LittleEndian.PutUint16(tiff[8:10], 1)
	binary.LittleEndian.PutUint16(tiff[10:12], 0x0112)
	binary.LittleEndian.PutUint16(tiff[12:14], 3)
	binary.LittleEndian.PutUint32(tiff[14:18], 1)
	binary.LittleEndian.PutUint16(tiff[18:20], orientation)
	payload := append([]byte{'E', 'x', 'i', 'f', 0, 0}, tiff...)
	result := make([]byte, 0, len(jpegData)+len(payload)+4)
	result = append(result, 0xFF, 0xD8, 0xFF, 0xE1)
	length := make([]byte, 2)
	binary.BigEndian.PutUint16(length, uint16(len(payload)+2))
	result = append(result, length...)
	result = append(result, payload...)
	result = append(result, jpegData[2:]...)
	return result
}

func writePNGFixture(t *testing.T, path string, width, height int, fill color.RGBA) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			canvas.SetRGBA(x, y, color.RGBA{
				R: uint8((int(fill.R) + x*20/width) % 256),
				G: uint8((int(fill.G) + y*20/height) % 256),
				B: fill.B,
				A: fill.A,
			})
		}
	}
	output, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(output, canvas); err != nil {
		_ = output.Close()
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
}
