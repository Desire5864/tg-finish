package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata"
)

// version 由发布流水线通过 -ldflags "-X main.version=x.y.z" 注入覆盖
var version = "1.1.0"

func itoa(n int) string     { return fmt.Sprintf("%d", n) }
func itoa64(n int64) string { return fmt.Sprintf("%d", n) }

func setupLogging() {
	log.SetFlags(log.Ldate | log.Ltime)
	log.SetOutput(os.Stdout)
}

func safeRun(name string, fn func()) {
	defer func() {
		if rec := recover(); rec != nil {
			log.Printf("WARN main | %s 异常: %v", name, rec)
		}
	}()
	fn()
}

func main() {
	setupLogging()
	cfg := loadConfig()
	if len(os.Args) > 1 && os.Args[1] == "health" {
		cl := &http.Client{Timeout: 3 * time.Second}
		resp, err := cl.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", cfg.App.Port))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			fmt.Fprintln(os.Stderr, resp.Status)
			os.Exit(1)
		}
		fmt.Print(string(body))
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "login" {
		if cfg.TG.APIID == 0 || cfg.TG.APIHash == "" {
			fmt.Fprintln(os.Stderr, "缺少 TG_API_ID / TG_API_HASH")
			os.Exit(1)
		}
		if err := runLogin(&cfg); err != nil {
			fmt.Fprintln(os.Stderr, "登录失败:", err)
			os.Exit(1)
		}
		return
	}
	if err := os.MkdirAll(cfg.App.DataDir, 0o755); err != nil {
		log.Fatalf("创建 data_dir 失败: %v", err)
	}
	store, err := OpenStore(filepath.Join(cfg.App.DataDir, "state.db"))
	if err != nil {
		log.Fatalf("打开数据库失败: %v", err)
	}
	tmdb := NewTMDB(cfg.TMDB)
	if !tmdb.Ready() {
		log.Printf("WARN main | TMDB_API_KEY 未配置，完结判定将全部失败")
	}
	// 分类筛选以页面保存的为准（DB 优先于 config.yaml）
	for _, key := range []string{"include_categories", "exclude_categories"} {
		if saved := asStr(store.GetKV(key, "")); saved != "" {
			var arr []string
			if err := json.Unmarshal([]byte(saved), &arr); err == nil {
				if key == "include_categories" {
					cfg.Finish.IncludeCategories = arr
				} else {
					cfg.Finish.ExcludeCategories = arr
				}
				log.Printf("INFO main | 已载入页面保存的分类设置 %s=%v", key, arr)
			}
		}
	}
	cleaner := NewCleaner(cfg.Cleanup, func(p string) bool {
		return parseDirName(filepath.Base(p)) != nil
	})
	adapter := buildTransfer(cfg.Transfer)
	log.Printf("INFO main | 转存适配器: %s (enabled=%v dry_run=%v)", adapter.Name(), cfg.Transfer.Enabled, cfg.Transfer.DryRun)

	pipe := NewPipeline(&cfg, store, tmdb, adapter, cleaner)
	svc := NewTGService(&cfg, store, pipe) // 构造时注册 LinkResolve/Notifier，避免并发写 pipeline 回调

	// 启动即扫一次本地库
	safeRun("启动扫描本地库", func() { pipe.RescanLibrary() })

	srv := ServeWeb(&cfg, pipe, store)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// 后台定时任务
	go func() {
		scanEvery := time.Duration(cfg.Library.ScanInterval) * time.Second
		if scanEvery <= 0 {
			scanEvery = time.Hour
		}
		checkEvery := time.Duration(cfg.Finish.RecheckHours) * time.Hour
		if checkEvery <= 0 {
			checkEvery = 6 * time.Hour
		}
		shareEvery := time.Duration(cfg.Transfer.ShareCheckMinutes) * time.Minute
		if shareEvery <= 0 {
			shareEvery = 30 * time.Minute
		}
		lastScan, lastCheck, lastShare := time.Now(), time.Now(), time.Now()
		// 各定时任务独立并发执行且各自防重入，避免分享巡检/扫描/换链把 30s 清理节拍一起拖住
		var scanRun, checkRun, shareRun, cleanRun atomic.Bool
		launch := func(name string, flag *atomic.Bool, fn func()) {
			if !flag.CompareAndSwap(false, true) {
				return
			}
			go func() {
				defer flag.Store(false)
				safeRun(name, fn)
			}()
		}
		tk := time.NewTicker(30 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tk.C:
				if now.Sub(lastShare) >= shareEvery {
					lastShare = now
					launch("分享巡检", &shareRun, func() { pipe.CheckShares(8) })
				}
				if now.Sub(lastScan) >= scanEvery {
					lastScan = now
					launch("定时扫描", &scanRun, func() { pipe.RescanLibrary() })
				}
				if now.Sub(lastCheck) >= checkEvery {
					lastCheck = now
					launch("完结巡检", &checkRun, func() { pipe.CheckHotItems(50) })
				}
				if cfg.Cleanup.Auto {
					launch("自动清理", &cleanRun, func() { pipe.AutoCleanup() })
				}
			}
		}
	}()

	// TG 监听 + 断线自动重连
	go func() {
		for {
			if ctx.Err() != nil {
				return
			}
			if cfg.TG.APIID == 0 || cfg.TG.APIHash == "" {
				log.Printf("WARN main | 未配置 TG_API_ID / TG_API_HASH，TG 监听跳过")
			} else {
				func() {
					defer func() {
						if rec := recover(); rec != nil {
							log.Printf("ERROR main | TG 监听异常退出: %v", rec)
						}
					}()
					if err := svc.Run(ctx); err != nil && ctx.Err() == nil {
						log.Printf("ERROR main | TG 监听异常退出: %v", err)
					}
				}()
			}
			if ctx.Err() != nil {
				return
			}
			log.Printf("WARN main | TG 监听已退出，300 秒后重连（状态页仍可用）")
			select {
			case <-ctx.Done():
				return
			case <-time.After(300 * time.Second):
			}
		}
	}()

	<-ctx.Done()
	log.Printf("INFO main | 收到退出信号，准备退出")
	shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
