package server

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	// Sesuaikan dengan flag resume pada output `agy --help` (misal: "--resume" atau "--session")
	resumeFlag = "--resume"
)

type ChatRequest struct {
	Prompt         string `json:"prompt"`
	ConversationID string `json:"conversation_id,omitempty"`
	WorkDir        string `json:"work_dir,omitempty"`
}

type AgyCLIOutput struct {
	ConversationID  string         `json:"conversation_id"`
	Status          string         `json:"status"`
	Response        string         `json:"response"`
	DurationSeconds float64        `json:"duration_seconds"`
	NumTurns        int            `json:"num_turns"`
	Usage           map[string]any `json:"usage"`
}

type Config struct {
	AgyBin         string
	DefaultWorkDir string
	APIKey         string
	ExecTimeout    time.Duration
	MaxConcurrent  int
}

type Server struct {
	agyBin         string
	defaultWorkDir string
	apiKey         string
	execTimeout    time.Duration
	sem            chan struct{}
	convLocks      sync.Map // map[string]*sync.Mutex
}

func New(cfg Config) *Server {
	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 3
	}
	return &Server{
		agyBin:         cfg.AgyBin,
		defaultWorkDir: cfg.DefaultWorkDir,
		apiKey:         cfg.APIKey,
		execTimeout:    cfg.ExecTimeout,
		sem:            make(chan struct{}, maxConcurrent),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("POST /v1/prompt", s.authMiddleware(s.handlePrompt))
	return mux
}

func (s *Server) getConvLock(convID string) *sync.Mutex {
	val, _ := s.convLocks.LoadOrStore(convID, &sync.Mutex{})
	return val.(*sync.Mutex)
}

func (s *Server) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.apiKey == "" {
			next(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		expected := "Bearer " + s.apiKey
		if subtle.ConstantTimeCompare([]byte(auth), []byte(expected)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next(w, r)
	}
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if _, err := exec.LookPath(s.agyBin); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"error","reason":"agy binary not found"}`))
		return
	}
	w.WriteHeader(http.StatusOK)
	w.Write([]byte(`{"status":"ok"}`))
}

func (s *Server) handlePrompt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var req ChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"invalid json payload"}`))
		return
	}

	req.Prompt = strings.TrimSpace(req.Prompt)
	if req.Prompt == "" {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"prompt is required"}`))
		return
	}

	// Validasi workDir agar tetap berada dalam batas direktori sandbox
	workDir := s.defaultWorkDir
	if req.WorkDir != "" {
		cleanDir := filepath.Clean(req.WorkDir)
		baseClean := filepath.Clean(s.defaultWorkDir)
		if cleanDir != baseClean && !strings.HasPrefix(cleanDir, baseClean+string(os.PathSeparator)) {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"work_dir must be inside allowed base workspace"}`))
			return
		}
		workDir = cleanDir
	}

	if err := os.MkdirAll(workDir, 0o750); err != nil {
		slog.Error("failed to ensure workdir", "dir", workDir, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":"workspace initialization failed"}`))
		return
	}

	// 1. Per-session lock mencegah korupsi state jika conversation_id yang sama dipanggil paralel
	if req.ConversationID != "" {
		mu := s.getConvLock(req.ConversationID)
		mu.Lock()
		defer mu.Unlock()
	}

	// 2. Global concurrency limit
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-time.After(5 * time.Second):
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":"server busy, max concurrent agy processes reached"}`))
		return
	}

	// 3. Susun argumen eksekusi CLI tanpa shell wrapper
	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
	}
	if req.ConversationID != "" {
		args = append(args, resumeFlag, req.ConversationID)
	}
	args = append(args, "-p", req.Prompt)

	ctx, cancel := context.WithTimeout(r.Context(), s.execTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.agyBin, args...)
	cmd.Dir = workDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		slog.Error("agy execution failed",
			"duration", elapsed,
			"conversation_id", req.ConversationID,
			"error", err,
			"stderr", errMsg,
		)

		lowerErr := strings.ToLower(errMsg + " " + stdout.String())
		if strings.Contains(lowerErr, "login") || strings.Contains(lowerErr, "oauth") || strings.Contains(lowerErr, "unauthenticated") {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{
				"error":  "oauth_session_expired",
				"detail": "agy requires interactive OAuth re-authentication on host",
			})
			return
		}

		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{
			"error":  "agy_execution_failed",
			"detail": errMsg,
		})
		return
	}

	rawOut := stdout.Bytes()
	jsonStart := bytes.IndexByte(rawOut, '{')
	if jsonStart == -1 {
		slog.Error("non-json output from agy", "stdout", string(rawOut))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"invalid output format from agy"}`))
		return
	}

	var parsed AgyCLIOutput
	if err := json.Unmarshal(rawOut[jsonStart:], &parsed); err != nil {
		slog.Error("failed to unmarshal agy json", "error", err, "raw", string(rawOut[jsonStart:]))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":"failed to parse agy response"}`))
		return
	}

	slog.Info("agy execution completed",
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
	)

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(parsed)
}
