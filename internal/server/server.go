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
	agyVersion     string
	defaultWorkDir string
	apiKey         string
	execTimeout    time.Duration
	sem            chan struct{}
	convLocks      sync.Map // map[string]*sync.Mutex
}

func detectAgyVersion(agyBin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, agyBin, "--version").CombinedOutput()
	if err != nil {
		return "unknown"
	}
	v := strings.TrimSpace(string(out))
	if v == "" {
		return "unknown"
	}
	return v
}

func New(cfg Config) *Server {
	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 3
	}
	agyVersion := detectAgyVersion(cfg.AgyBin)
	slog.Info("agy cli detected", "bin", cfg.AgyBin, "version", agyVersion)
	return &Server{
		agyBin:         cfg.AgyBin,
		agyVersion:     agyVersion,
		defaultWorkDir: cfg.DefaultWorkDir,
		apiKey:         cfg.APIKey,
		execTimeout:    cfg.ExecTimeout,
		sem:            make(chan struct{}, maxConcurrent),
	}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /v1/models", s.authMiddleware(s.handleModels))
	mux.HandleFunc("POST /v1/prompt", s.authMiddleware(s.handlePrompt))
	mux.HandleFunc("POST /v1/chat/completions", s.authMiddleware(s.handleChatCompletions))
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

type OpenAIModel struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	OwnedBy string `json:"owned_by"`
	Name    string `json:"name,omitempty"`
}

type OpenAIModelsResponse struct {
	Object string        `json:"object"`
	Data   []OpenAIModel `json:"data"`
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, s.agyBin, "models").Output()
	if err != nil {
		slog.Error("failed to list agy models", "error", err, "output", strings.TrimSpace(string(out)))
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"message": "failed to list models from agy",
				"type":    "server_error",
				"code":    "agy_models_failed",
			},
		})
		return
	}

	now := time.Now().Unix()
	var models []OpenAIModel
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Fetching") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		id := fields[0]
		name := strings.TrimSpace(strings.TrimPrefix(line, id))
		models = append(models, OpenAIModel{
			ID:      id,
			Object:  "model",
			Created: now,
			OwnedBy: "agy",
			Name:    name,
		})
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(OpenAIModelsResponse{
		Object: "list",
		Data:   models,
	})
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

type OpenAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type OpenAIChatRequest struct {
	Model          string              `json:"model"`
	Messages       []OpenAIChatMessage `json:"messages"`
	ConversationID string              `json:"conversation_id,omitempty"`
	WorkDir        string              `json:"work_dir,omitempty"`
}

type OpenAIChatChoice struct {
	Index        int               `json:"index"`
	Message      OpenAIChatMessage `json:"message"`
	FinishReason string            `json:"finish_reason"`
}

type OpenAIUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

type OpenAIChatResponse struct {
	ID             string             `json:"id"`
	Object         string             `json:"object"`
	Created        int64              `json:"created"`
	Model          string             `json:"model"`
	Choices        []OpenAIChatChoice `json:"choices"`
	Usage          OpenAIUsage        `json:"usage"`
	ConversationID string             `json:"conversation_id,omitempty"`
}

func usageInt(usage map[string]any, key string) int {
	if usage == nil {
		return 0
	}
	if v, ok := usage[key]; ok {
		if f, ok := v.(float64); ok {
			return int(f)
		}
	}
	return 0
}

func (s *Server) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var req OpenAIChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"invalid json payload","type":"invalid_request_error"}}`))
		return
	}

	var promptParts []string
	for _, m := range req.Messages {
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if len(req.Messages) == 1 {
			promptParts = append(promptParts, content)
		} else {
			promptParts = append(promptParts, m.Role+": "+content)
		}
	}
	prompt := strings.TrimSpace(strings.Join(promptParts, "\n"))
	if prompt == "" {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"messages must contain at least one non-empty content","type":"invalid_request_error"}}`))
		return
	}

	// Validasi workDir agar tetap berada dalam batas direktori sandbox
	workDir := s.defaultWorkDir
	if req.WorkDir != "" {
		cleanDir := filepath.Clean(req.WorkDir)
		baseClean := filepath.Clean(s.defaultWorkDir)
		if cleanDir != baseClean && !strings.HasPrefix(cleanDir, baseClean+string(os.PathSeparator)) {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":{"message":"work_dir must be inside allowed base workspace","type":"invalid_request_error"}}`))
			return
		}
		workDir = cleanDir
	}

	if err := os.MkdirAll(workDir, 0o750); err != nil {
		slog.Error("failed to ensure workdir", "dir", workDir, "error", err)
		w.WriteHeader(http.StatusInternalServerError)
		w.Write([]byte(`{"error":{"message":"workspace initialization failed","type":"server_error"}}`))
		return
	}

	if req.ConversationID != "" {
		mu := s.getConvLock(req.ConversationID)
		mu.Lock()
		defer mu.Unlock()
	}

	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	case <-time.After(5 * time.Second):
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"error":{"message":"server busy, max concurrent agy processes reached","type":"rate_limit_error"}}`))
		return
	}

	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
	}
	if req.ConversationID != "" {
		args = append(args, resumeFlag, req.ConversationID)
	}
	args = append(args, "-p", prompt)

	ctx, cancel := context.WithTimeout(r.Context(), s.execTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.agyBin, args...)
	cmd.Dir = workDir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	slog.Info("agy execution started",
		"agy_version", s.agyVersion,
		"cmd_bin", s.agyBin,
		"cmd_args", args,
		"conversation_id", req.ConversationID,
		"work_dir", workDir,
		"in_prompt", prompt,
	)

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
			json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]string{
					"message": "agy requires interactive OAuth re-authentication on host",
					"type":    "authentication_error",
					"code":    "oauth_session_expired",
				},
			})
			return
		}

		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"message": errMsg,
				"type":    "server_error",
				"code":    "agy_execution_failed",
			},
		})
		return
	}

	rawOut := stdout.Bytes()
	jsonStart := bytes.IndexByte(rawOut, '{')
	if jsonStart == -1 {
		slog.Error("non-json output from agy", "stdout", string(rawOut))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":{"message":"invalid output format from agy","type":"server_error"}}`))
		return
	}

	var parsed AgyCLIOutput
	if err := json.Unmarshal(rawOut[jsonStart:], &parsed); err != nil {
		slog.Error("failed to unmarshal agy json", "error", err, "raw", string(rawOut[jsonStart:]))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte(`{"error":{"message":"failed to parse agy response","type":"server_error"}}`))
		return
	}

	slog.Info("agy execution completed",
		"agy_version", s.agyVersion,
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
		"out_status", parsed.Status,
		"out_response", parsed.Response,
	)

	model := req.Model
	if model == "" {
		model = "agy"
	}

	promptTokens := usageInt(parsed.Usage, "input_tokens")
	completionTokens := usageInt(parsed.Usage, "output_tokens")
	totalTokens := usageInt(parsed.Usage, "total_tokens")
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}

	resp := OpenAIChatResponse{
		ID:      "chatcmpl-" + parsed.ConversationID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []OpenAIChatChoice{
			{
				Index: 0,
				Message: OpenAIChatMessage{
					Role:    "assistant",
					Content: parsed.Response,
				},
				FinishReason: "stop",
			},
		},
		Usage: OpenAIUsage{
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      totalTokens,
		},
		ConversationID: parsed.ConversationID,
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(resp)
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

	slog.Info("agy execution started",
		"agy_version", s.agyVersion,
		"cmd_bin", s.agyBin,
		"cmd_args", args,
		"conversation_id", req.ConversationID,
		"work_dir", workDir,
	)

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
		"agy_version", s.agyVersion,
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
	)

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(parsed)
}
