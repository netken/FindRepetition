package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

var version = "1.4.9-synology.1"

type pathList []string

func (paths *pathList) String() string {
	return strings.Join(*paths, ",")
}

func (paths *pathList) Set(value string) error {
	*paths = append(*paths, value)
	return nil
}

func main() {
	log.SetFlags(log.Ldate | log.Ltime | log.Lmsgprefix)
	log.SetPrefix("[FindRepetition] ")

	var roots pathList
	flag.Var(&roots, "root", "允许访问的共享目录根路径，可重复指定；默认自动发现 /volumeN")
	listen := flag.String("listen", "0.0.0.0:18080", "HTTP 监听地址")
	dataDir := flag.String("data", "./data", "保存登录配置和回收站的数据目录")
	showVersion := flag.Bool("version", false, "显示版本")
	flag.Parse()

	if *showVersion {
		fmt.Println(version)
		return
	}
	if len(roots) == 0 {
		roots = discoverRoots()
	}
	if len(roots) == 0 {
		log.Fatal("没有发现可访问的共享目录，请检查 /volume1 权限")
	}
	absoluteData, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Fatalf("数据目录无效：%v", err)
	}
	app, err := newApp(version, roots, absoluteData)
	if err != nil {
		log.Fatalf("启动失败：%v", err)
	}

	server := &http.Server{
		Addr:              *listen,
		Handler:           newHTTPHandler(app),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      90 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}

	stopping := make(chan os.Signal, 1)
	signal.Notify(stopping, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stopping
		log.Println("收到停止信号，正在关闭服务...")
		app.Shutdown()
		shutdownContext, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownContext)
	}()

	log.Printf("版本 %s 已启动，访问地址 http://%s", version, *listen)
	log.Printf("允许访问的根目录：%s", strings.Join(app.roots, "，"))
	if app.ffmpegPath != "" {
		log.Printf("媒体缩略图：优先复用 DSM 索引缩略图，备用 ffmpeg=%s", app.ffmpegPath)
	} else {
		log.Println("媒体缩略图：未检测到 ffmpeg，将复用 DSM 已生成的缩略图")
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		app.Shutdown()
		log.Fatalf("HTTP 服务异常：%v", err)
	}
	log.Println("服务已停止。")
}

func discoverRoots() []string {
	found := make([]string, 0)
	for index := 1; index <= 99; index++ {
		candidate := fmt.Sprintf("/volume%d", index)
		if directoryExists(candidate) {
			found = append(found, candidate)
		}
	}
	usbMatches, _ := filepath.Glob("/volumeUSB*")
	for _, candidate := range usbMatches {
		if directoryExists(candidate) {
			found = append(found, candidate)
		}
	}
	sort.Strings(found)
	return found
}
