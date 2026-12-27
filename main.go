package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"fuckgpt-go/internal/api"
	"fuckgpt-go/internal/core"
	"fuckgpt-go/internal/platforms"
	_ "fuckgpt-go/internal/plugins"
	"fuckgpt-go/internal/providers"
	"fuckgpt-go/internal/solver"
)

func loadDotEnv(root string) {
	path := filepath.Join(root, ".env")
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		key := strings.TrimSpace(parts[0])
		value := strings.Trim(strings.TrimSpace(parts[1]), "\"'")
		if key != "" && value != "" {
			if _, exists := os.LookupEnv(key); !exists {
				_ = os.Setenv(key, value)
			}
		}
	}
}

func main() {
	host := flag.String("host", "0.0.0.0", "listen host")
	port := flag.Int("port", 8000, "listen port")
	solverMode := flag.Bool("solver", false, "run as local Turnstile solver server")
	solverAddr := flag.String("solver-addr", "127.0.0.1:8889", "solver listen address")
	flag.Parse()
	if *solverMode {
		if err := solver.RunStandalone(*solverAddr); err != nil {
			log.Fatalf("solver error: %v", err)
		}
		return
	}
	if v := os.Getenv("PORT"); v != "" {
		if n, err := fmt.Sscanf(v, "%d", port); err != nil || n != 1 {
			_ = n
		}
	}
	root := core.ProjectRoot()
	loadDotEnv(root)

	// Initialize database + provider definitions.
	_ = core.DB()
	if err := providers.EnsureSeeded(); err != nil {
		log.Printf("[WARN] provider seed failed: %v", err)
	}
	providers.ProcessMigrations()
	providers.LoadAll()
	fmt.Println("[OK] 数据库初始化完成")
	names := []string{}
	for _, p := range platforms.ListPlatforms() {
		names = append(names, p.Name)
	}
	fmt.Printf("[OK] 已加载平台: %v\n", names)
	if err := api.StartBackgroundServices(); err != nil {
		log.Printf("[WARN] background services: %v", err)
	}
	defer api.StopBackgroundServices()

	mux := http.NewServeMux()
	api.RegisterAll(mux)
	api.MountStatic(mux, filepath.Join(root, "web", "static"))

	handler := api.CORSMiddleware(api.AuthMiddleware(mux))
	addr := fmt.Sprintf("%s:%d", *host, *port)
	server := &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	fmt.Printf("FuckGPT Go server listening on http://%s\n", addr)
	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
