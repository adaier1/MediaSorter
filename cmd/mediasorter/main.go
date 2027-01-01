// mediasorter 影视文件整理服务：
// 扫描本地/WebDAV/SMB 存储中的视频文件，用 AI（ONNX CPU）识别文件名，
// 按规则归档并把重名文件转移到指定文件夹，支持 cron 定时任务与现代 WebUI。
package main

import (
	"context"
	"flag"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mediasorter/mediasorter/internal/ai"
	"github.com/mediasorter/mediasorter/internal/api"
	"github.com/mediasorter/mediasorter/internal/config"
	"github.com/mediasorter/mediasorter/internal/store"
)

func main() {
	var (
		configPath = flag.String("config", envOr("MEDIASORTER_CONFIG", "config.json"), "配置文件路径")
		dataDir    = flag.String("data", envOr("MEDIASORTER_DATA", "data"), "数据目录（配置、日志、默认归档目标）")
		modelPath  = flag.String("model", envOr("MEDIASORTER_MODEL", ""), "AI 模型文件路径（.onnx），留空则使用配置中的 model_path")
		threads    = flag.Int("threads", 0, "AI 推理 CPU 线程数（0=自动）")
		authToken  = flag.String("token", envOr("MEDIASORTER_TOKEN", ""), "WebUI/API 访问令牌（空=不启用）")
		version    = flag.Bool("version", false, "打印版本并退出")
	)
	flag.Parse()

	if *version {
		log.Println("mediasorter v1.0.0 (go + onnxruntime cpu)")
		return
	}

	// 数据目录（统一转为绝对路径，避免模板中相对路径被解析进存储内部）
	absData, err := filepath.Abs(*dataDir)
	if err != nil {
		log.Fatalf("解析数据目录失败: %v", err)
	}
	if err := os.MkdirAll(absData, 0o755); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}
	if *configPath == "" {
		*configPath = filepath.Join(absData, "config.json")
	}

	// 加载配置
	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("加载配置失败: %v", err)
	}
	// data_dir 未配置或仍是容器默认值 /data 时，使用本机数据目录
	if dd := cfg.Get().DataDir; dd == "" || dd == "/data" {
		_ = cfg.Update(func(c *config.Config) { c.DataDir = absData })
	}
	// Docker 默认把宿主机媒体目录挂载到 /media；检测到该目录就自动注册本地媒体存储，无需在页面手动添加。
	autoMediaAdded := false
	probeCfg := cfg.Get()
	if config.EnsureAutoLocalMedia(&probeCfg, "/media") {
		if err := cfg.Update(func(c *config.Config) {
			autoMediaAdded = config.EnsureAutoLocalMedia(c, "/media")
		}); err != nil {
			log.Printf("[storage] 保存自动本地媒体存储失败: %v", err)
		}
	}
	if autoMediaAdded {
		log.Printf("[storage] 检测到本地媒体目录 /media，已自动添加存储「本地媒体」")
	}
	// 命令行模型路径优先
	if *modelPath != "" {
		_ = cfg.Update(func(c *config.Config) { c.AI.ModelPath = *modelPath })
	}

	// 初始化 AI（CPU）
	modelFile := cfg.Get().AI.ModelPath
	if !fileExists(modelFile) {
		log.Printf("[ai] 模型文件不存在: %s，将使用内置规则解析器（可在 WebUI 中配置模型后重启）", modelFile)
		modelFile = ""
	}
	// Windows：显式加载同目录的 onnxruntime.dll，避免 PATH 上旧版本冲突
	runtimeDLL := ""
	if exe, err := os.Executable(); err == nil {
		cand := filepath.Join(filepath.Dir(exe), "onnxruntime.dll")
		if fileExists(cand) {
			runtimeDLL = cand
		}
	}
	if err := ai.InitORT(modelFile, *threads, runtimeDLL); err != nil {
		log.Printf("[ai] 初始化失败，降级为规则解析: %v", err)
	} else if modelFile != "" {
		if err := ai.LoadModelAssets(modelFile, cfg.Get().AI.VocabPath); err != nil {
			log.Printf("[ai] 词表/标签加载失败，AI 降级为规则解析: %v", err)
		} else {
			in, out, _ := ai.ModelInfo()
			log.Printf("[ai] ONNX 模型已加载 (CPU): in=%v out=%v", in, out)
		}
	} else {
		log.Printf("[ai] 未加载模型，使用内置规则解析器")
	}

	// 存储管理
	mgr := store.NewManager()
	if err := mgr.SyncAll(cfg.Get().Storages); err != nil {
		log.Printf("[store] 部分存储初始化失败: %v", err)
	}

	// 调度器 + HTTP 服务
	sch := newScheduler()
	srv := api.NewServer(cfg, mgr, sch, *authToken)
	defer srv.Close()
	srv.OpenCache()
	if err := srv.StartScheduler(); err != nil {
		log.Printf("[scheduler] 启动失败: %v", err)
	}

	addr := cfg.Get().Listen
	if addr == "" {
		addr = ":8090"
	}
	httpSrv := &http.Server{
		Addr:         addr,
		Handler:      srv.Handler(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 0, // 大文件传输不限制
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("mediasorter 启动，监听 %s，WebUI: http://localhost%s", addr, addr)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("HTTP 服务失败: %v", err)
		}
	}()

	// 优雅退出
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	log.Println("收到退出信号，正在关闭...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(ctx)
	sch.Stop()
	log.Println("已退出")
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func fileExists(p string) bool {
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}
