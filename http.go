package main

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed web/index.html web/logo.svg
var webFiles embed.FS

const sessionCookieName = "findrepetition_session"

type httpServer struct {
	app *App
}

type rootView struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type directoryView struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

func newHTTPHandler(app *App) http.Handler {
	server := &httpServer{app: app}
	mux := http.NewServeMux()
	mux.HandleFunc("/", server.handleIndex)
	mux.HandleFunc("/assets/logo.svg", server.handleLogo)
	mux.HandleFunc("/api/state", server.handleState)
	mux.HandleFunc("/api/setup", server.handleSetup)
	mux.HandleFunc("/api/login", server.handleLogin)
	mux.HandleFunc("/api/logout", server.handleLogout)
	mux.HandleFunc("/api/browse", server.protected(server.handleBrowse))
	mux.HandleFunc("/api/scan", server.protected(server.handleScan))
	mux.HandleFunc("/api/job", server.protected(server.handleJob))
	mux.HandleFunc("/api/cancel", server.protected(server.handleCancel))
	mux.HandleFunc("/api/result", server.protected(server.handleResult))
	mux.HandleFunc("/api/thumbnail", server.protected(server.handleThumbnail))
	mux.HandleFunc("/api/media", server.protected(server.handleMedia))
	mux.HandleFunc("/api/move", server.protected(server.handleMove))
	mux.HandleFunc("/api/delete", server.protected(server.handleDelete))
	mux.HandleFunc("/api/trash", server.protected(server.handleTrash))
	mux.HandleFunc("/api/trash/policy", server.protected(server.handleTrashPolicy))
	mux.HandleFunc("/api/trash/restore", server.protected(server.handleRestore))
	mux.HandleFunc("/api/trash/empty", server.protected(server.handleEmptyTrash))
	return server.securityHeaders(mux)
}

func (server *httpServer) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("X-Content-Type-Options", "nosniff")
		writer.Header().Set("X-Frame-Options", "DENY")
		writer.Header().Set("Referrer-Policy", "no-referrer")
		writer.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(request.URL.Path, "/api/") {
			writer.Header().Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(writer, request)
	})
}

func (server *httpServer) handleIndex(writer http.ResponseWriter, request *http.Request) {
	if request.URL.Path != "/" {
		http.NotFound(writer, request)
		return
	}
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	content, err := webFiles.ReadFile("web/index.html")
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "界面资源缺失")
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-cache")
	_, _ = writer.Write(content)
}

func (server *httpServer) handleLogo(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	content, err := webFiles.ReadFile("web/logo.svg")
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "图标资源缺失")
		return
	}
	writer.Header().Set("Content-Type", "image/svg+xml; charset=utf-8")
	writer.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = writer.Write(content)
}

func (server *httpServer) authenticated(request *http.Request) bool {
	cookie, err := request.Cookie(sessionCookieName)
	if err != nil {
		return false
	}
	return server.app.auth.ValidSession(cookie.Value, time.Now())
}

func (server *httpServer) protected(next http.HandlerFunc) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		if !server.authenticated(request) {
			writeError(writer, http.StatusUnauthorized, "请先登录")
			return
		}
		next(writer, request)
	}
}

func (server *httpServer) roots() []rootView {
	roots := make([]rootView, 0, len(server.app.roots))
	for _, root := range server.app.roots {
		name := filepath.Base(root)
		if name == string(filepath.Separator) || name == "." {
			name = root
		}
		roots = append(roots, rootView{Name: name, Path: root})
	}
	return roots
}

func (server *httpServer) handleState(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	setupRequired := server.app.auth.SetupRequired()
	authenticated := !setupRequired && server.authenticated(request)
	response := map[string]any{
		"version":       server.app.version,
		"setupRequired": setupRequired,
		"authenticated": authenticated,
	}
	if authenticated {
		response["roots"] = server.roots()
	}
	writeJSON(writer, http.StatusOK, response)
}

type passwordRequest struct {
	Password string `json:"password"`
}

func (server *httpServer) handleSetup(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	if !server.app.auth.SetupRequired() {
		writeError(writer, http.StatusConflict, "管理员密码已经设置")
		return
	}
	var payload passwordRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	if err := server.app.auth.SetInitialPassword(payload.Password); err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	if err := server.issueSession(writer); err != nil {
		writeError(writer, http.StatusInternalServerError, "登录状态创建失败")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (server *httpServer) handleLogin(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	if server.app.auth.SetupRequired() {
		writeError(writer, http.StatusConflict, "请先设置管理员密码")
		return
	}
	client := clientAddress(request)
	now := time.Now()
	if !server.app.auth.LoginAllowed(client, now) {
		writeError(writer, http.StatusTooManyRequests, "尝试次数过多，请一分钟后再试")
		return
	}
	var payload passwordRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	if !server.app.auth.VerifyPassword(payload.Password) {
		server.app.auth.RecordLogin(client, false, now)
		writeError(writer, http.StatusUnauthorized, "密码错误")
		return
	}
	server.app.auth.RecordLogin(client, true, now)
	if err := server.issueSession(writer); err != nil {
		writeError(writer, http.StatusInternalServerError, "登录状态创建失败")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (server *httpServer) issueSession(writer http.ResponseWriter) error {
	token, err := server.app.auth.CreateSession(time.Now())
	if err != nil {
		return err
	}
	http.SetCookie(writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   int(sessionLifetime.Seconds()),
	})
	return nil
}

func (server *httpServer) handleLogout(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	if cookie, err := request.Cookie(sessionCookieName); err == nil {
		server.app.auth.DeleteSession(cookie.Value)
	}
	http.SetCookie(writer, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
	})
	writeJSON(writer, http.StatusOK, map[string]any{"ok": true})
}

func (server *httpServer) handleBrowse(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	rawPath := request.URL.Query().Get("path")
	if rawPath == "" {
		writeJSON(writer, http.StatusOK, map[string]any{
			"roots":  server.roots(),
			"path":   "",
			"parent": "",
			"dirs":   []directoryView{},
		})
		return
	}
	resolved, err := canonicalAllowedPath(rawPath, server.app.roots)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	for _, root := range server.app.roots {
		if isSameOrChildPath(resolved, root) && containsExcludedDirectory(resolved, root) {
			writeError(writer, http.StatusBadRequest, "群晖系统目录已隐藏，不能浏览")
			return
		}
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		writeError(writer, http.StatusBadRequest, "路径不是可访问的目录")
		return
	}
	entries, err := os.ReadDir(resolved)
	if err != nil {
		message := "无法读取目录：" + readableError(err)
		if permissionHint, isPermission := directoryPermissionMessage(err); isPermission {
			message = "无法读取目录：" + permissionHint
		}
		writeError(writer, http.StatusForbidden, message)
		return
	}
	directories := make([]directoryView, 0)
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		if entry.IsDir() && isExcludedDirectory(entry.Name()) {
			continue
		}
		isDirectory := entry.IsDir()
		if !isDirectory && entry.Type() == 0 {
			if childInfo, childErr := entry.Info(); childErr == nil {
				isDirectory = childInfo.IsDir()
			}
		}
		if isDirectory {
			directories = append(directories, directoryView{
				Name: entry.Name(),
				Path: filepath.Join(resolved, entry.Name()),
			})
		}
	}
	sort.Slice(directories, func(i, j int) bool {
		return strings.ToLower(directories[i].Name) < strings.ToLower(directories[j].Name)
	})
	parent := filepath.Dir(resolved)
	parentAllowed := false
	for _, root := range server.app.roots {
		if parent != resolved && isSameOrChildPath(parent, root) {
			parentAllowed = true
			break
		}
	}
	if !parentAllowed {
		parent = ""
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"roots":  server.roots(),
		"path":   resolved,
		"parent": parent,
		"dirs":   directories,
	})
}

type scanRequest struct {
	Root string `json:"root"`
}

func (server *httpServer) handleScan(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	var payload scanRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	if err := server.app.StartScan(payload.Root); err != nil {
		writeOperationStartError(writer, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, server.app.Job())
}

func (server *httpServer) handleJob(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	writeJSON(writer, http.StatusOK, server.app.Job())
}

func (server *httpServer) handleCancel(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"canceled": server.app.CancelJob()})
}

func (server *httpServer) handleResult(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	offset, _ := strconv.Atoi(request.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(request.URL.Query().Get("limit"))
	if limit == 0 {
		limit = 40
	}
	summary, groups, total, available := server.app.ResultPage(offset, limit)
	if !available {
		writeError(writer, http.StatusNotFound, "当前没有可显示的扫描结果")
		return
	}
	if offset < 0 {
		offset = 0
	}
	writeJSON(writer, http.StatusOK, map[string]any{
		"summary":     summary,
		"groups":      groups,
		"totalGroups": total,
		"offset":      offset,
		"limit":       limit,
		"errors":      server.app.ResultErrors(),
	})
}

func (server *httpServer) handleThumbnail(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	path := request.URL.Query().Get("path")
	data, err := server.app.Thumbnail(request.Context(), path)
	if err != nil {
		switch {
		case errors.Is(err, errThumbnailNotInResult):
			writeError(writer, http.StatusNotFound, "当前扫描结果中不存在该文件")
		case errors.Is(err, errThumbnailUnsupported):
			writeError(writer, http.StatusUnsupportedMediaType, "此文件不支持生成缩略图")
		default:
			writeError(writer, http.StatusInternalServerError, "缩略图生成失败")
		}
		return
	}
	writer.Header().Set("Content-Type", "image/jpeg")
	writer.Header().Set("Content-Length", strconv.Itoa(len(data)))
	writer.Header().Set("Cache-Control", "private, max-age=3600")
	writer.WriteHeader(http.StatusOK)
	_, _ = writer.Write(data)
}

func (server *httpServer) handleMedia(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	path := request.URL.Query().Get("path")
	handle, info, err := server.app.OpenResultMedia(path)
	if err != nil {
		if errors.Is(err, errMediaNotInResult) {
			writeError(writer, http.StatusNotFound, "当前扫描结果中不存在该文件")
		} else {
			writeError(writer, http.StatusInternalServerError, "无法读取媒体文件")
		}
		return
	}
	defer handle.Close()

	// 视频和音频播放可能持续很久，仅对本次流媒体请求清除服务器的固定写超时。
	_ = http.NewResponseController(writer).SetWriteDeadline(time.Time{})
	writer.Header().Set("Content-Type", mediaContentType(path))
	writer.Header().Set("Cache-Control", "private, max-age=3600")
	writer.Header().Set("Content-Disposition", "inline")
	http.ServeContent(writer, request, filepath.Base(path), info.ModTime(), handle)
}

type moveRequest struct {
	Destination string   `json:"destination"`
	SelectAll   bool     `json:"selectAll"`
	Excluded    []string `json:"excludedPaths"`
	Paths       []string `json:"paths"`
}

func (server *httpServer) handleMove(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	var payload moveRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	selection := selectionRequest{
		SelectAll:     payload.SelectAll,
		ExcludedPaths: payload.Excluded,
		Paths:         payload.Paths,
	}
	if err := server.app.StartMove(payload.Destination, selection); err != nil {
		writeOperationStartError(writer, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, server.app.Job())
}

type deleteRequest struct {
	Mode      string   `json:"mode"`
	SelectAll bool     `json:"selectAll"`
	Excluded  []string `json:"excludedPaths"`
	Paths     []string `json:"paths"`
}

func (server *httpServer) handleDelete(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	var payload deleteRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	selection := selectionRequest{
		SelectAll:     payload.SelectAll,
		ExcludedPaths: payload.Excluded,
		Paths:         payload.Paths,
	}
	if err := server.app.StartDelete(payload.Mode, selection); err != nil {
		writeOperationStartError(writer, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, server.app.Job())
}

func (server *httpServer) handleTrash(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	entries, err := server.app.ListTrash()
	if err != nil {
		writeError(writer, http.StatusInternalServerError, "无法读取回收站："+readableError(err))
		return
	}
	writeJSON(writer, http.StatusOK, map[string]any{"entries": entries})
}

type trashPolicyRequest struct {
	Enabled       bool `json:"enabled"`
	RetentionDays int  `json:"retentionDays"`
}

func (server *httpServer) handleTrashPolicy(writer http.ResponseWriter, request *http.Request) {
	if request.Method == http.MethodGet {
		writeJSON(writer, http.StatusOK, server.app.TrashPolicy())
		return
	}
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	var payload trashPolicyRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	policy, err := server.app.UpdateTrashPolicy(payload.Enabled, payload.RetentionDays)
	if err != nil {
		writeError(writer, http.StatusBadRequest, err.Error())
		return
	}
	removed, failures := server.app.CleanupExpiredTrash(time.Now())
	writeJSON(writer, http.StatusOK, map[string]any{
		"policy":  policy,
		"removed": removed,
		"failed":  len(failures),
	})
}

type restoreRequest struct {
	ID string `json:"id"`
}

func (server *httpServer) handleRestore(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	var payload restoreRequest
	if err := decodeJSON(writer, request, &payload, false); err != nil {
		writeError(writer, http.StatusBadRequest, "请求格式无效")
		return
	}
	if err := server.app.StartRestore(payload.ID); err != nil {
		writeOperationStartError(writer, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, server.app.Job())
}

func (server *httpServer) handleEmptyTrash(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodPost {
		writeError(writer, http.StatusMethodNotAllowed, "不支持的请求方法")
		return
	}
	if err := server.app.StartEmptyTrash(); err != nil {
		writeOperationStartError(writer, err)
		return
	}
	writeJSON(writer, http.StatusAccepted, server.app.Job())
}

func writeOperationStartError(writer http.ResponseWriter, err error) {
	if errors.Is(err, errJobRunning) {
		writeError(writer, http.StatusConflict, err.Error())
		return
	}
	writeError(writer, http.StatusBadRequest, err.Error())
}

func decodeJSON(writer http.ResponseWriter, request *http.Request, target any, allowEmpty bool) error {
	contentType := request.Header.Get("Content-Type")
	if contentType != "" && !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		return errors.New("需要 application/json")
	}
	request.Body = http.MaxBytesReader(writer, request.Body, 2*1024*1024)
	decoder := json.NewDecoder(request.Body)
	if err := decoder.Decode(target); err != nil {
		if allowEmpty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if decoder.More() {
		return errors.New("请求包含多余内容")
	}
	return nil
}

func writeJSON(writer http.ResponseWriter, status int, value any) {
	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.WriteHeader(status)
	if err := json.NewEncoder(writer).Encode(value); err != nil {
		log.Printf("写入响应失败：%v", err)
	}
}

func writeError(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, map[string]any{"error": message})
}

func clientAddress(request *http.Request) string {
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	if err == nil {
		return host
	}
	return request.RemoteAddr
}
