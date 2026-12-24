package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const fixedTimestamp = int64(1735689600) // 2025-01-01T00:00:00Z，保证重复构建结果稳定。

var iconSizes = []int{16, 24, 32, 48, 64, 72, 128, 256}

func main() {
	binary := flag.String("binary", "", "linux/amd64 可执行文件")
	version := flag.String("version", "", "SPK 版本号，例如 1.0.0-1")
	output := flag.String("output", "", "输出 .spk 路径")
	packaging := flag.String("packaging", "packaging", "静态套件资源目录")
	flag.Parse()
	if *binary == "" || *version == "" || *output == "" {
		fatalf("必须指定 -binary、-version 和 -output")
	}
	if err := build(*packaging, *binary, *version, *output); err != nil {
		fatalf("打包失败：%v", err)
	}
}

func fatalf(format string, values ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", values...)
	os.Exit(1)
}

func build(packagingDir, binaryPath, version, outputPath string) error {
	binaryData, err := os.ReadFile(binaryPath)
	if err != nil {
		return fmt.Errorf("读取可执行文件：%w", err)
	}
	if len(binaryData) == 0 {
		return fmt.Errorf("可执行文件为空")
	}

	icons := make(map[int][]byte)
	for _, size := range iconSizes {
		encoded, err := encodeIcon(size)
		if err != nil {
			return err
		}
		icons[size] = encoded
	}

	packageTGZ, err := buildPackageTGZ(packagingDir, binaryData, icons)
	if err != nil {
		return err
	}
	sum := md5.Sum(packageTGZ)
	checksum := hex.EncodeToString(sum[:])

	infoTemplate, err := os.ReadFile(filepath.Join(packagingDir, "INFO.in"))
	if err != nil {
		return fmt.Errorf("读取 INFO 模板：%w", err)
	}
	info := strings.ReplaceAll(string(infoTemplate), "__SPK_VERSION__", version)
	info = strings.ReplaceAll(info, "__CHECKSUM__", checksum)
	info = strings.TrimRight(info, "\r\n") + "\n"

	if err := os.MkdirAll(filepath.Dir(outputPath), 0o755); err != nil {
		return err
	}
	output, err := os.Create(outputPath)
	if err != nil {
		return err
	}
	success := false
	defer func() {
		_ = output.Close()
		if !success {
			_ = os.Remove(outputPath)
		}
	}()

	outer := tar.NewWriter(output)
	if err := addTarFile(outer, "INFO", 0o644, []byte(info)); err != nil {
		return err
	}
	if err := addTarFile(outer, "package.tgz", 0o644, packageTGZ); err != nil {
		return err
	}
	if err := addTarDirectory(outer, "scripts/"); err != nil {
		return err
	}
	scriptEntries, err := readDirectoryFiles(filepath.Join(packagingDir, "scripts"))
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(scriptEntries) {
		if err := addTarFile(outer, "scripts/"+name, 0o755, scriptEntries[name]); err != nil {
			return err
		}
	}
	if err := addTarDirectory(outer, "conf/"); err != nil {
		return err
	}
	confEntries, err := readDirectoryFiles(filepath.Join(packagingDir, "conf"))
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(confEntries) {
		if err := addTarFile(outer, "conf/"+name, 0o644, confEntries[name]); err != nil {
			return err
		}
	}
	if err := addTarFile(outer, "PACKAGE_ICON.PNG", 0o644, icons[64]); err != nil {
		return err
	}
	if err := addTarFile(outer, "PACKAGE_ICON_256.PNG", 0o644, icons[256]); err != nil {
		return err
	}
	if err := outer.Close(); err != nil {
		return err
	}
	if err := output.Sync(); err != nil {
		return err
	}
	if err := output.Close(); err != nil {
		return err
	}
	success = true

	stat, _ := os.Stat(outputPath)
	fmt.Printf("已生成 %s\n", outputPath)
	fmt.Printf("SPK 版本：%s，架构：x86_64，package.tgz MD5：%s\n", version, checksum)
	if stat != nil {
		fmt.Printf("文件大小：%d 字节\n", stat.Size())
	}
	return nil
}

func buildPackageTGZ(packagingDir string, binaryData []byte, icons map[int][]byte) ([]byte, error) {
	var compressed bytes.Buffer
	gzipWriter, err := gzip.NewWriterLevel(&compressed, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	gzipWriter.Header.ModTime = time.Unix(fixedTimestamp, 0).UTC()
	gzipWriter.Header.OS = 3
	archive := tar.NewWriter(gzipWriter)

	for _, directory := range []string{"bin/", "app/", "app/images/"} {
		if err := addTarDirectory(archive, directory); err != nil {
			return nil, err
		}
	}
	appConfig, err := os.ReadFile(filepath.Join(packagingDir, "app", "config"))
	if err != nil {
		return nil, fmt.Errorf("读取 app/config：%w", err)
	}
	protocolFile, err := os.ReadFile(filepath.Join(packagingDir, "app", "findrepetition.sc"))
	if err != nil {
		return nil, fmt.Errorf("读取 app/findrepetition.sc：%w", err)
	}
	if err := addTarFile(archive, "app/config", 0o644, appConfig); err != nil {
		return nil, err
	}
	if err := addTarFile(archive, "app/findrepetition.sc", 0o644, protocolFile); err != nil {
		return nil, err
	}
	for _, size := range iconSizes {
		name := fmt.Sprintf("app/images/findrepetition-%d.png", size)
		if err := addTarFile(archive, name, 0o644, icons[size]); err != nil {
			return nil, err
		}
	}
	if err := addTarFile(archive, "bin/findrepetition", 0o755, binaryData); err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	if err := gzipWriter.Close(); err != nil {
		return nil, err
	}
	return compressed.Bytes(), nil
}

func readDirectoryFiles(directory string) (map[string][]byte, error) {
	items, err := os.ReadDir(directory)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	for _, item := range items {
		if item.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(directory, item.Name()))
		if err != nil {
			return nil, err
		}
		files[item.Name()] = data
	}
	return files, nil
}

func sortedKeys(files map[string][]byte) []string {
	keys := make([]string, 0, len(files))
	for key := range files {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func addTarDirectory(writer *tar.Writer, name string) error {
	header := &tar.Header{
		Name:     name,
		Mode:     0o755,
		Uid:      0,
		Gid:      0,
		Uname:    "root",
		Gname:    "root",
		Typeflag: tar.TypeDir,
		ModTime:  time.Unix(fixedTimestamp, 0).UTC(),
	}
	return writer.WriteHeader(header)
}

func addTarFile(writer *tar.Writer, name string, mode int64, data []byte) error {
	header := &tar.Header{
		Name:     name,
		Mode:     mode,
		Uid:      0,
		Gid:      0,
		Uname:    "root",
		Gname:    "root",
		Size:     int64(len(data)),
		Typeflag: tar.TypeReg,
		ModTime:  time.Unix(fixedTimestamp, 0).UTC(),
	}
	if err := writer.WriteHeader(header); err != nil {
		return err
	}
	_, err := writer.Write(data)
	return err
}

func encodeIcon(size int) ([]byte, error) {
	canvas := renderIcon(size)
	var encoded bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	if err := encoder.Encode(&encoded, canvas); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

// renderIcon 绘制深蓝科技底、青蓝扫描镜片和电路节点，不依赖外部图片或字体。
func renderIcon(size int) *image.NRGBA {
	const samples = 4
	canvas := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var red, green, blue, alpha float64
			for sampleY := 0; sampleY < samples; sampleY++ {
				for sampleX := 0; sampleX < samples; sampleX++ {
					nx := (float64(x)+(float64(sampleX)+0.5)/samples)/float64(size)*2 - 1
					ny := (float64(y)+(float64(sampleY)+0.5)/samples)/float64(size)*2 - 1
					r, g, b, a := iconSample(nx, ny)
					red += r * a
					green += g * a
					blue += b * a
					alpha += a
				}
			}
			denominator := float64(samples * samples)
			averageAlpha := alpha / denominator
			if averageAlpha <= 0 {
				continue
			}
			canvas.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(red / alpha)),
				G: uint8(math.Round(green / alpha)),
				B: uint8(math.Round(blue / alpha)),
				A: uint8(math.Round(averageAlpha * 255)),
			})
		}
	}
	return canvas
}

func iconSample(x, y float64) (float64, float64, float64, float64) {
	if !roundedRectContains(x, y, 0.93, 0.25) {
		return 0, 0, 0, 0
	}

	// 深蓝到深青的纵向渐变底。
	ratio := (y + 1) / 2
	red := 5 + 6*ratio
	green := 20 + 24*ratio
	blue := 39 + 35*ratio
	mix := func(targetR, targetG, targetB, alpha float64) {
		red = red*(1-alpha) + targetR*alpha
		green = green*(1-alpha) + targetG*alpha
		blue = blue*(1-alpha) + targetB*alpha
	}

	// 左上方的冷色辉光，让底部有层次但不抢主体。
	glow := math.Max(0, 1-math.Hypot(x+0.18, y+0.20)/0.92)
	mix(28, 158, 226, glow*glow*0.28)

	// 内边框微光。
	if !roundedRectContains(x, y, 0.885, 0.225) {
		mix(84, 219, 255, 0.16)
	}

	// 背景电路走线，位于文件页和扫描镜之后。
	if distanceToSegment(x, y, -0.75, 0.57, -0.53, 0.57) <= 0.016 ||
		distanceToSegment(x, y, -0.53, 0.57, -0.42, 0.46) <= 0.016 ||
		distanceToSegment(x, y, 0.36, -0.60, 0.67, -0.60) <= 0.016 ||
		distanceToSegment(x, y, 0.67, -0.60, 0.67, -0.36) <= 0.016 {
		mix(47, 222, 255, 0.48)
	}
	leftNode := math.Hypot(x+0.75, y-0.57)
	if leftNode <= 0.085 {
		mix(124, 102, 255, 0.25)
	}
	if leftNode <= 0.05 {
		mix(160, 137, 255, 0.96)
	}
	rightNode := math.Hypot(x-0.67, y+0.36)
	if rightNode <= 0.085 {
		mix(47, 222, 255, 0.22)
	}
	if rightNode <= 0.05 {
		mix(80, 230, 255, 0.96)
	}

	// 后方文件页：青蓝描边，略向左上错位，表示另一份内容相同的文件。
	backPage := roundedBoxContains(x, y, -0.34, -0.23, 0.24, 0.33, 0.045)
	backInner := roundedBoxContains(x, y, -0.34, -0.23, 0.19, 0.28, 0.03)
	if backPage {
		mix(8, 39, 66, 0.88)
	}
	if backPage && !backInner {
		mix(48, 167, 241, 0.78)
	}
	if math.Abs(y+0.24) <= 0.017 && x >= -0.50 && x <= -0.20 {
		mix(48, 167, 241, 0.46)
	}

	// 前方文件页：亮白青色描边和三条数据线，与后页叠放形成“重复文件”。
	frontPage := roundedBoxContains(x, y, -0.22, -0.10, 0.24, 0.33, 0.045)
	frontInner := roundedBoxContains(x, y, -0.22, -0.10, 0.19, 0.28, 0.03)
	if frontPage {
		mix(10, 45, 74, 0.98)
	}
	if frontPage && !frontInner {
		mix(184, 244, 255, 0.94)
	}
	pageX, pageY := x+0.22, y+0.10
	if math.Abs(pageY+0.14) <= 0.020 && pageX >= -0.13 && pageX <= 0.10 {
		mix(72, 222, 255, 0.90)
	}
	if math.Abs(pageY-0.03) <= 0.017 && pageX >= -0.13 && pageX <= 0.06 {
		mix(98, 207, 241, 0.72)
	}
	if math.Abs(pageY-0.10) <= 0.017 && pageX >= -0.13 && pageX <= 0.09 {
		mix(98, 207, 241, 0.72)
	}

	// 扫描镜覆盖在文件页上：发光圆环、玻璃底色和“＝”等号。
	lensX, lensY := x-0.14, y-0.16
	lensDistance := math.Hypot(lensX, lensY)
	if lensDistance >= 0.225 && lensDistance <= 0.325 {
		edge := 1 - math.Min(1, math.Abs(lensDistance-0.265)/0.060)
		mix(37, 190, 255, 0.25*edge)
	}
	if lensDistance < 0.222 {
		mix(25, 150, 222, 0.20)
	}
	if lensDistance >= 0.205 && lensDistance <= 0.282 {
		light := 0.5 + 0.5*math.Sin((lensX-lensY)*5)
		mix(68+42*light, 224+20*light, 255, 0.98)
	}
	if math.Abs(lensX) <= 0.086 && (math.Abs(lensY+0.043) <= 0.019 || math.Abs(lensY-0.043) <= 0.019) {
		mix(236, 253, 255, 0.98)
	}

	// 放大镜手柄、末端节点与柔光。
	handleDistance := distanceToSegment(x, y, 0.32, 0.34, 0.68, 0.70)
	if handleDistance <= 0.112 {
		mix(37, 186, 255, 0.20)
	}
	if handleDistance <= 0.076 {
		mix(226, 250, 255, 0.98)
	}
	endNode := math.Hypot(x-0.69, y-0.71)
	if endNode <= 0.122 {
		mix(39, 194, 255, 0.23)
	}
	if endNode <= 0.083 {
		mix(62, 222, 255, 0.98)
	}
	if endNode <= 0.042 {
		mix(238, 253, 255, 0.98)
	}
	return red, green, blue, 1
}

func roundedBoxContains(x, y, centerX, centerY, halfWidth, halfHeight, radius float64) bool {
	dx := math.Abs(x-centerX) - (halfWidth - radius)
	dy := math.Abs(y-centerY) - (halfHeight - radius)
	if dx <= 0 || dy <= 0 {
		return math.Abs(x-centerX) <= halfWidth && math.Abs(y-centerY) <= halfHeight
	}
	return dx*dx+dy*dy <= radius*radius &&
		math.Abs(x-centerX) <= halfWidth && math.Abs(y-centerY) <= halfHeight
}

func roundedRectContains(x, y, half, radius float64) bool {
	absX, absY := math.Abs(x), math.Abs(y)
	if absX > half || absY > half {
		return false
	}
	cornerX := absX - (half - radius)
	cornerY := absY - (half - radius)
	if cornerX <= 0 || cornerY <= 0 {
		return true
	}
	return cornerX*cornerX+cornerY*cornerY <= radius*radius
}

func distanceToSegment(x, y, startX, startY, endX, endY float64) float64 {
	dx, dy := endX-startX, endY-startY
	lengthSquared := dx*dx + dy*dy
	if lengthSquared == 0 {
		return math.Hypot(x-startX, y-startY)
	}
	t := ((x-startX)*dx + (y-startY)*dy) / lengthSquared
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return math.Hypot(x-(startX+t*dx), y-(startY+t*dy))
}
