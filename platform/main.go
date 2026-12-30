package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

// Version/Commit/Date 由构建注入（-ldflags），与 Core 制品保持同一标识约定。
var (
	version = "dev"
	commit  = "unknown"
	date    = "unknown"
)

func main() {
	showVersion := flag.Bool("version", false, "print version information and exit")
	cfg := Settings{Listen: env("PLATFORM_LISTEN", "127.0.0.1:8090"), DBPath: env("PLATFORM_DB", "platform-data/platform.db"), PublicURL: env("PLATFORM_PUBLIC_URL", "http://127.0.0.1:8090"), CoreURL: env("XROUTER_URL", "http://127.0.0.1:8080"), AdminURL: env("XROUTER_ADMIN_URL", "http://127.0.0.1:8081"), AdminKey: os.Getenv("XROUTER_PLATFORM_ADMIN_KEY"), DataKey: os.Getenv("XROUTER_PLATFORM_API_KEY"), SigningKey: os.Getenv("XROUTER_PLATFORM_SIGNING_KEY"), AdminUser: env("PLATFORM_ADMIN_USER", "admin"), AdminPassword: os.Getenv("PLATFORM_ADMIN_PASSWORD")}
	flag.StringVar(&cfg.Listen, "listen", cfg.Listen, "listen address")
	flag.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	flag.StringVar(&cfg.Timezone, "timezone", os.Getenv("PLATFORM_TIMEZONE"), "organization IANA timezone (new database defaults to Asia/Shanghai; existing database keeps its saved value)")
	flag.IntVar(&cfg.MaxInflight, "max-inflight", 200, "global Platform concurrency limit")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", 120*time.Second, "total inference deadline including body read and streaming")
	flag.Parse()
	if *showVersion {
		fmt.Printf("xrouter-platform %s (%s, %s)\n", version, commit, date)
		return
	}
	log.Printf("xrouter-platform version %s (%s, %s)", version, commit, date)
	s, err := NewServer(cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	go func() { defer close(done); s.collectLoop(ctx) }()
	h := &http.Server{Addr: cfg.Listen, Handler: s.Routes(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second}
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdown <- shutdownHTTPServer(h, 10*time.Second)
	}()
	log.Printf("xrouter-platform listening on %s", cfg.Listen)
	if err = h.ListenAndServe(); err != http.ErrServerClosed {
		log.Print(err)
		stop()
	}
	stop()
	<-done
	// ListenAndServe 在停止监听时便返回，不代表已有请求已完成。
	// 等排空或强制取消后，才能关闭 SQLite/客户端并退出进程。
	if err := <-shutdown; err != nil {
		log.Printf("shutdown: %v", err)
	}
}

func shutdownHTTPServer(server *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		// Shutdown 超时不会关闭活跃连接；显式关闭使取消继续传给 Core。
		_ = server.Close()
		return err
	}
	return nil
}
