package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/kanggara75/agy2http/internal/handler"
)

func envOrDefault(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envIntOrDefault(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}

func main() {
	apiKey := os.Getenv("AGY2HTTP_API_KEY")
	agyBin := envOrDefault("AGY2HTTP_BIN", "agy")
	timeoutSec := envIntOrDefault("AGY2HTTP_TIMEOUT_SEC", 180)
	listenAddr := envOrDefault("AGY2HTTP_ADDR", "127.0.0.1:8085")
	maxConcurrent := envIntOrDefault("AGY2HTTP_MAX_CONCURRENT", 3)
	baseWorkDir := envOrDefault("AGY2HTTP_WORKDIR", "/var/lib/agy2http/workspaces")
	persistentWorkers := strings.ToLower(envOrDefault("AGY2HTTP_PERSISTENT_WORKERS", "true")) != "false"

	execTimeout := time.Duration(timeoutSec) * time.Second

	h := handler.New(handler.Config{
		AgyBin:            agyBin,
		DefaultWorkDir:    baseWorkDir,
		APIKey:            apiKey,
		ExecTimeout:       execTimeout,
		MaxConcurrent:     maxConcurrent,
		PersistentWorkers: persistentWorkers,
	})
	defer h.Close()

	httpServer := &http.Server{
		Addr:         listenAddr,
		Handler:      h.Routes(),
		ReadTimeout:  10 * time.Second,
		WriteTimeout: execTimeout + 10*time.Second,
		IdleTimeout:  60 * time.Second,
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		slog.Info("starting agy2http",
			"addr", listenAddr,
			"workdir", baseWorkDir,
			"max_concurrent", maxConcurrent,
			"timeout_sec", timeoutSec,
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("http server error", "error", err)
			os.Exit(1)
		}
	}()

	<-stop
	slog.Info("shutting down agy2http gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpServer.Shutdown(ctx)
}
