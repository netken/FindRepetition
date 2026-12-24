package main

import (
	"bytes"
	"encoding/json"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHTTPAuthenticationAndCleanupFlow(t *testing.T) {
	workspace := t.TempDir()
	share := filepath.Join(workspace, "volume1")
	dataDir := filepath.Join(workspace, "data")
	content := []byte("duplicate content")
	oldest := writeFixture(t, filepath.Join(share, "photos", "original.txt"), content)
	duplicate := writeFixture(t, filepath.Join(share, "photos", "copy.txt"), content)
	writeFixture(t, filepath.Join(share, "photos", "unique.txt"), []byte("unique"))
	writeFixture(t, filepath.Join(share, "photos", "@eaDir", "thumbnail.jpg"), content)
	imageOriginal := filepath.Join(share, "photos", "landscape.png")
	imageCopy := filepath.Join(share, "photos", "landscape-copy.png")
	writePNGFixture(t, imageOriginal, 640, 480, color.RGBA{R: 30, G: 120, B: 190, A: 255})
	writePNGFixture(t, imageCopy, 640, 480, color.RGBA{R: 30, G: 120, B: 190, A: 255})
	videoOriginal := writeFixture(t, filepath.Join(share, "photos", "clip.mp4"), []byte("fake-video-container"))
	videoCopy := writeFixture(t, filepath.Join(share, "photos", "clip-copy.mp4"), []byte("fake-video-container"))
	writePNGFixture(t, filepath.Join(share, "photos", "@eaDir", "clip.mp4", "SYNOVIDEO_THUMB.jpg"),
		200, 100, color.RGBA{R: 180, G: 70, B: 30, A: 255})
	writePNGFixture(t, filepath.Join(share, "photos", "@eaDir", "clip-copy.mp4", "SYNOVIDEO_THUMB.jpg"),
		300, 100, color.RGBA{R: 20, G: 70, B: 210, A: 255})
	setFixtureTime(t, oldest, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, duplicate, time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, imageOriginal, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, imageCopy, time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, videoOriginal, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	setFixtureTime(t, videoCopy, time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC))

	app, err := newApp("test", []string{share}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Shutdown()
	server := httptest.NewServer(newHTTPHandler(app))
	defer server.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 5 * time.Second}

	logoResponse, err := client.Get(server.URL + "/assets/logo.svg")
	if err != nil {
		t.Fatal(err)
	}
	logoData, readErr := io.ReadAll(logoResponse.Body)
	_ = logoResponse.Body.Close()
	if readErr != nil || logoResponse.StatusCode != http.StatusOK ||
		logoResponse.Header.Get("Content-Type") != "image/svg+xml; charset=utf-8" ||
		!bytes.Contains(logoData, []byte("<svg")) {
		t.Fatalf("网站图标资源不可用：%v 状态 %d 类型 %s", readErr, logoResponse.StatusCode, logoResponse.Header.Get("Content-Type"))
	}

	if status, body := callJSON(t, client, http.MethodGet, server.URL+"/api/job", nil); status != http.StatusUnauthorized {
		t.Fatalf("未登录访问应返回 401，实际 %d %v", status, body)
	}
	state := map[string]any{}
	callInto(t, client, http.MethodGet, server.URL+"/api/state", nil, &state)
	if state["setupRequired"] != true {
		t.Fatalf("首次启动应要求设置密码：%v", state)
	}
	if status, body := callJSON(t, client, http.MethodPost, server.URL+"/api/setup", map[string]any{"password": "initial-pass-123"}); status != http.StatusOK {
		t.Fatalf("设置密码失败：%d %v", status, body)
	}
	state = map[string]any{}
	callInto(t, client, http.MethodGet, server.URL+"/api/state", nil, &state)
	if state["authenticated"] != true {
		t.Fatalf("设置密码后应自动登录：%v", state)
	}
	var trashPolicy TrashPolicy
	if status, body := callInto(t, client, http.MethodGet, server.URL+"/api/trash/policy", nil, &trashPolicy); status != http.StatusOK {
		t.Fatalf("读取自动清理设置失败：%d %v", status, body)
	}
	if !trashPolicy.Enabled || trashPolicy.RetentionDays != 30 {
		t.Fatalf("接口默认清理策略错误：%+v", trashPolicy)
	}
	if status, _ := callJSON(t, client, http.MethodPost, server.URL+"/api/trash/policy", map[string]any{
		"enabled": true, "retentionDays": 0,
	}); status != http.StatusBadRequest {
		t.Fatalf("0 天设置应被拒绝，实际状态 %d", status)
	}
	if status, _ := callJSON(t, client, http.MethodPost, server.URL+"/api/trash/policy", map[string]any{
		"enabled": true, "retentionDays": 366,
	}); status != http.StatusBadRequest {
		t.Fatalf("366 天设置应被拒绝，实际状态 %d", status)
	}
	if status, body := callJSON(t, client, http.MethodPost, server.URL+"/api/trash/policy", map[string]any{
		"enabled": true, "retentionDays": 365,
	}); status != http.StatusOK {
		t.Fatalf("保存 365 天设置失败：%d %v", status, body)
	}
	var browse struct {
		Dirs []directoryView `json:"dirs"`
	}
	browseURL := server.URL + "/api/browse?path=" + url.QueryEscape(filepath.Join(share, "photos"))
	if status, body := callInto(t, client, http.MethodGet, browseURL, nil, &browse); status != http.StatusOK {
		t.Fatalf("浏览共享目录失败：%d %v", status, body)
	}
	for _, directory := range browse.Dirs {
		if isExcludedDirectory(directory.Name) {
			t.Fatalf("系统目录不应出现在浏览列表：%s", directory.Name)
		}
	}
	if status, _ := callJSON(t, client, http.MethodPost, server.URL+"/api/scan", map[string]any{
		"root": filepath.Join(share, "photos", "@eaDir"),
	}); status != http.StatusBadRequest {
		t.Fatalf("直接扫描系统目录应被拒绝，实际状态 %d", status)
	}
	if status, body := callJSON(t, client, http.MethodPost, server.URL+"/api/scan", map[string]any{"root": share}); status != http.StatusAccepted {
		t.Fatalf("启动扫描失败：%d %v", status, body)
	}
	waitJob(t, client, server.URL, "scan")

	var result struct {
		Summary ScanSummary `json:"summary"`
		Groups  []Group     `json:"groups"`
	}
	if status, body := callInto(t, client, http.MethodGet, server.URL+"/api/result?offset=0&limit=20", nil, &result); status != http.StatusOK {
		t.Fatalf("读取扫描结果失败：%d %v", status, body)
	}
	if len(result.Groups) != 3 || result.Summary.DuplicateFiles != 3 {
		t.Fatalf("扫描结果错误或包含系统目录：%+v", result)
	}

	thumbnailResponse, err := client.Get(server.URL + "/api/thumbnail?path=" + url.QueryEscape(imageOriginal))
	if err != nil {
		t.Fatal(err)
	}
	thumbnailData, readErr := io.ReadAll(thumbnailResponse.Body)
	_ = thumbnailResponse.Body.Close()
	if readErr != nil || thumbnailResponse.StatusCode != http.StatusOK {
		t.Fatalf("读取缩略图失败：%v 状态 %d", readErr, thumbnailResponse.StatusCode)
	}
	if thumbnailResponse.Header.Get("Content-Type") != "image/jpeg" {
		t.Fatalf("缩略图类型错误：%s", thumbnailResponse.Header.Get("Content-Type"))
	}
	thumbnail, err := jpeg.Decode(bytes.NewReader(thumbnailData))
	if err != nil {
		t.Fatalf("缩略图不是有效 JPEG：%v", err)
	}
	if thumbnail.Bounds().Dx() != 320 || thumbnail.Bounds().Dy() != 240 {
		t.Fatalf("缩略图尺寸错误：%v", thumbnail.Bounds())
	}
	videoThumbnailResponse, err := client.Get(server.URL + "/api/thumbnail?path=" + url.QueryEscape(videoOriginal))
	if err != nil {
		t.Fatal(err)
	}
	videoThumbnailData, readErr := io.ReadAll(videoThumbnailResponse.Body)
	_ = videoThumbnailResponse.Body.Close()
	if readErr != nil || videoThumbnailResponse.StatusCode != http.StatusOK {
		t.Fatalf("读取视频缩略图失败：%v 状态 %d", readErr, videoThumbnailResponse.StatusCode)
	}
	videoThumbnail, err := jpeg.Decode(bytes.NewReader(videoThumbnailData))
	if err != nil || videoThumbnail.Bounds().Dx() != 200 || videoThumbnail.Bounds().Dy() != 100 {
		t.Fatalf("视频缩略图尺寸或格式错误：%v %v", err, videoThumbnail)
	}
	videoCopyThumbnailResponse, err := client.Get(server.URL + "/api/thumbnail?path=" + url.QueryEscape(videoCopy))
	if err != nil {
		t.Fatal(err)
	}
	videoCopyThumbnailData, readErr := io.ReadAll(videoCopyThumbnailResponse.Body)
	_ = videoCopyThumbnailResponse.Body.Close()
	if readErr != nil || videoCopyThumbnailResponse.StatusCode != http.StatusOK {
		t.Fatalf("读取副本媒体缩略图失败：%v 状态 %d", readErr, videoCopyThumbnailResponse.StatusCode)
	}
	if !bytes.Equal(videoThumbnailData, videoCopyThumbnailData) {
		t.Fatal("同一重复组的副本必须共用原始文件缩略图，不能显示不同的 @eaDir 图片")
	}
	unscannedImage := filepath.Join(share, "photos", "not-in-result.png")
	writePNGFixture(t, unscannedImage, 20, 20, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	unscannedResponse, err := client.Get(server.URL + "/api/thumbnail?path=" + url.QueryEscape(unscannedImage))
	if err != nil {
		t.Fatal(err)
	}
	_ = unscannedResponse.Body.Close()
	if unscannedResponse.StatusCode != http.StatusNotFound {
		t.Fatalf("非当前结果文件不应生成缩略图，实际状态 %d", unscannedResponse.StatusCode)
	}

	mediaRequest, err := http.NewRequest(http.MethodGet, server.URL+"/api/media?path="+url.QueryEscape(imageOriginal), nil)
	if err != nil {
		t.Fatal(err)
	}
	mediaRequest.Header.Set("Range", "bytes=0-15")
	mediaResponse, err := client.Do(mediaRequest)
	if err != nil {
		t.Fatal(err)
	}
	mediaData, readErr := io.ReadAll(mediaResponse.Body)
	_ = mediaResponse.Body.Close()
	if readErr != nil || mediaResponse.StatusCode != http.StatusPartialContent || len(mediaData) != 16 {
		t.Fatalf("图片流式访问失败：%v 状态 %d 长度 %d", readErr, mediaResponse.StatusCode, len(mediaData))
	}
	if mediaResponse.Header.Get("Content-Type") != "image/png" || mediaResponse.Header.Get("Content-Range") == "" {
		t.Fatalf("图片流响应头错误：%v", mediaResponse.Header)
	}
	videoMediaRequest, err := http.NewRequest(http.MethodGet, server.URL+"/api/media?path="+url.QueryEscape(videoOriginal), nil)
	if err != nil {
		t.Fatal(err)
	}
	videoMediaRequest.Header.Set("Range", "bytes=0-9")
	videoMediaResponse, err := client.Do(videoMediaRequest)
	if err != nil {
		t.Fatal(err)
	}
	videoMediaData, readErr := io.ReadAll(videoMediaResponse.Body)
	_ = videoMediaResponse.Body.Close()
	if readErr != nil || videoMediaResponse.StatusCode != http.StatusPartialContent || len(videoMediaData) != 10 {
		t.Fatalf("视频流式访问失败：%v 状态 %d 长度 %d", readErr, videoMediaResponse.StatusCode, len(videoMediaData))
	}
	if videoMediaResponse.Header.Get("Content-Type") != "video/mp4" {
		t.Fatalf("视频流 Content-Type 错误：%s", videoMediaResponse.Header.Get("Content-Type"))
	}

	// 直接伪造请求选择原始文件，服务端必须拒绝。
	if status, _ := callJSON(t, client, http.MethodPost, server.URL+"/api/delete", map[string]any{
		"mode": "permanent", "selectAll": false, "paths": []string{oldest},
	}); status != http.StatusBadRequest {
		t.Fatalf("删除原始文件应被拒绝，实际状态 %d", status)
	}
	if _, err := os.Stat(oldest); err != nil {
		t.Fatal("原始文件不应被删除")
	}

	if status, body := callJSON(t, client, http.MethodPost, server.URL+"/api/delete", map[string]any{
		"mode": "permanent", "selectAll": true, "excludedPaths": []string{},
	}); status != http.StatusAccepted {
		t.Fatalf("删除副本失败：%d %v", status, body)
	}
	waitJob(t, client, server.URL, "delete")
	if _, err := os.Stat(duplicate); !os.IsNotExist(err) {
		t.Fatalf("副本应被永久删除：%v", err)
	}
	if _, err := os.Stat(oldest); err != nil {
		t.Fatal("清理后原始文件应保留")
	}
}

func callJSON(t *testing.T, client *http.Client, method, url string, payload any) (int, map[string]any) {
	t.Helper()
	status, _, decoded := callRaw(t, client, method, url, payload)
	return status, decoded
}

func callInto(t *testing.T, client *http.Client, method, url string, payload any, output any) (int, map[string]any) {
	t.Helper()
	status, data, decoded := callRaw(t, client, method, url, payload)
	if output != nil && len(data) > 0 {
		if err := json.Unmarshal(data, output); err != nil {
			t.Fatalf("无法解析响应：%v %s", err, data)
		}
	}
	return status, decoded
}

func callRaw(t *testing.T, client *http.Client, method, url string, payload any) (int, []byte, map[string]any) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if payload != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	decoded := map[string]any{}
	data, _ := io.ReadAll(response.Body)
	if len(data) > 0 {
		_ = json.Unmarshal(data, &decoded)
	}
	return response.StatusCode, data, decoded
}

func waitJob(t *testing.T, client *http.Client, baseURL, kind string) JobView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var job JobView
		status, body := callInto(t, client, http.MethodGet, baseURL+"/api/job", nil, &job)
		if status != http.StatusOK {
			t.Fatalf("读取任务失败：%d %v", status, body)
		}
		if job.Kind == kind && job.Status != "running" {
			if job.Status != "completed" {
				t.Fatalf("任务未成功完成：%+v", job)
			}
			return job
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("等待任务 %s 超时", kind)
	return JobView{}
}
