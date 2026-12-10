package handler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kanggara75/agy2http/internal/dto"
)

const (
	// Sesuaikan dengan flag resume pada output `agy --help` (misal: "--resume" atau "--session")
	resumeFlag = "--resume"
)

type Config struct {
	AgyBin            string
	DefaultWorkDir    string
	APIKey            string
	ExecTimeout       time.Duration
	MaxConcurrent     int
	PersistentWorkers bool
}

type Handler struct {
	agyBin            string
	agyVersion        string
	defaultWorkDir    string
	apiKey            string
	settingsPath      string
	execTimeout       time.Duration
	sem               chan struct{}
	convLocks         sync.Map // map[string]*sync.Mutex
	prefixToConv      sync.Map // map[string]string (sha256(prefix) -> conversation_id)
	modelsCacheMu     sync.RWMutex
	modelsCache       []dto.OpenAIModel
	modelsCacheExpiry time.Time
	modelsCacheTTL    time.Duration
	pool              *workerPool
}

func hashMessagesPrefix(msgs []dto.OpenAIChatMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		if strings.EqualFold(strings.TrimSpace(m.Role), "system") {
			continue
		}
		h.Write([]byte(strings.ToLower(strings.TrimSpace(m.Role))))
		h.Write([]byte{0})
		h.Write([]byte(strings.TrimSpace(m.Content)))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

const hardenedSettingsJSON = `{
  "toolPermission": "strict",
  "agentMode": "plan",
  "allowNonWorkspaceAccess": false,
  "permissions": {
    "allow": [],
    "deny": ["command(*)", "write_file(*)", "read_file(*)", "read_url(*)", "mcp(*)"]
  },
  "statusLine": false,
  "title": false
}`

func ensureHardenedSettingsFile() string {
	path := filepath.Join(os.TempDir(), "agy2http-hardened-settings.json")
	if err := os.WriteFile(path, []byte(hardenedSettingsJSON), 0o600); err != nil {
		slog.Warn("failed to write hardened settings file", "path", path, "error", err)
		return ""
	}
	return path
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

func New(cfg Config) *Handler {
	maxConcurrent := cfg.MaxConcurrent
	if maxConcurrent <= 0 {
		maxConcurrent = 3
	}
	agyVersion := detectAgyVersion(cfg.AgyBin)
	settingsPath := ensureHardenedSettingsFile()
	slog.Info("agy cli detected", "bin", cfg.AgyBin, "version", agyVersion, "persistent_workers", cfg.PersistentWorkers)
	var pool *workerPool
	if cfg.PersistentWorkers {
		pool = newWorkerPool(cfg.AgyBin, settingsPath, maxConcurrent)
	}
	return &Handler{
		agyBin:         cfg.AgyBin,
		agyVersion:     agyVersion,
		defaultWorkDir: cfg.DefaultWorkDir,
		apiKey:         cfg.APIKey,
		settingsPath:   settingsPath,
		execTimeout:    cfg.ExecTimeout,
		sem:            make(chan struct{}, maxConcurrent),
		modelsCacheTTL: 5 * time.Minute,
		pool:           pool,
	}
}

func (h *Handler) Close() {
	if h.pool != nil {
		h.pool.closeAll()
	}
}

func (h *Handler) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.Healthz)
	mux.HandleFunc("GET /v1/models", h.authMiddleware(h.Models))
	mux.HandleFunc("POST /v1/chat/completions", h.authMiddleware(h.ChatCompletions))
	return mux
}

func (h *Handler) getConvLock(convID string) *sync.Mutex {
	val, _ := h.convLocks.LoadOrStore(convID, &sync.Mutex{})
	return val.(*sync.Mutex)
}

func (h *Handler) authMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.apiKey == "" {
			next(w, r)
			return
		}
		auth := r.Header.Get("Authorization")
		expected := "Bearer " + h.apiKey
		if subtle.ConstantTimeCompare([]byte(auth), []byte(expected)) != 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		next(w, r)
	}
}

func (h *Handler) resolveWorkDir(reqWorkDir string) (string, int, string) {
	workDir := h.defaultWorkDir
	if reqWorkDir != "" {
		cleanDir := filepath.Clean(reqWorkDir)
		baseClean := filepath.Clean(h.defaultWorkDir)
		if cleanDir != baseClean && !strings.HasPrefix(cleanDir, baseClean+string(os.PathSeparator)) {
			return "", http.StatusBadRequest, "work_dir must be inside allowed base workspace"
		}
		workDir = cleanDir
	}

	if err := os.MkdirAll(workDir, 0o750); err != nil {
		slog.Error("failed to ensure workdir", "dir", workDir, "error", err)
		return "", http.StatusInternalServerError, "workspace initialization failed"
	}
	return workDir, 0, ""
}

type authDetectWriter struct {
	buf      *bytes.Buffer
	onDetect func()
	detected bool
	mu       sync.Mutex
}

func (w *authDetectWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.buf.Write(p)
	if !w.detected {
		lower := strings.ToLower(w.buf.String())
		if strings.Contains(lower, "authentication required") || strings.Contains(lower, "please visit the url to log in") {
			w.detected = true
			if w.onDetect != nil {
				w.onDetect()
			}
		}
	}
	return n, err
}

func (h *Handler) executeAgy(r *http.Request, prompt, conversationID, workDir, model string) (*dto.AgyCLIOutput, int, string, string) {
	return h.executeAgyStream(r, prompt, conversationID, workDir, model, nil)
}

func (h *Handler) executeAgyStream(r *http.Request, prompt, conversationID, workDir, model string, onDelta func(string)) (*dto.AgyCLIOutput, int, string, string) {
	if h.pool != nil {
		return h.executeAgyPersistent(r, prompt, conversationID, workDir, model, onDelta)
	}
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, http.StatusBadRequest, "invalid_request_error", "model is required"
	}

	// 1. Per-session lock mencegah korupsi state jika conversation_id yang sama dipanggil paralel
	if conversationID != "" {
		mu := h.getConvLock(conversationID)
		mu.Lock()
		defer mu.Unlock()
	}

	// 2. Global concurrency limit
	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-time.After(5 * time.Second):
		return nil, http.StatusTooManyRequests, "server busy, max concurrent agy processes reached", ""
	}

	// 3. Susun argumen eksekusi CLI tanpa shell wrapper
	args := []string{
		"--output-format", "json",
		"--disable-slash-commands",
		"--sandbox",
		"--model", model,
	}
	if h.settingsPath != "" {
		args = append(args, "--settings", h.settingsPath)
	}
	if conversationID != "" {
		args = append(args, resumeFlag, conversationID)
	}
	args = append(args, "-p", prompt)

	ctx, cancel := context.WithTimeout(r.Context(), h.execTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, h.agyBin, args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "BROWSER=true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	var stdout, stderr bytes.Buffer
	authDetected := false
	onAuth := func() {
		authDetected = true
		cancel()
	}
	cmd.Stdout = io.Writer(&authDetectWriter{buf: &stdout, onDetect: onAuth})
	cmd.Stderr = io.Writer(&authDetectWriter{buf: &stderr, onDetect: onAuth})

	logArgs := append([]string(nil), args...)
	if len(logArgs) > 0 {
		logArgs[len(logArgs)-1] = "<redacted>"
	}

	slog.Info("agy execution started",
		"agy_version", h.agyVersion,
		"cmd_bin", h.agyBin,
		"cmd_args", logArgs,
		"conversation_id", conversationID,
		"work_dir", workDir,
	)

	start := time.Now()
	err := cmd.Run()
	elapsed := time.Since(start)

	if err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		slog.Error("agy execution failed",
			"duration", elapsed,
			"conversation_id", conversationID,
			"error", err,
			"stderr", errMsg,
		)

		lowerErr := strings.ToLower(errMsg + " " + stdout.String())
		if strings.Contains(lowerErr, "invalid model selection") || strings.Contains(lowerErr, "is not recognized as a known model") {
			return nil, http.StatusBadRequest, "invalid_model", ""
		}
		if authDetected ||
			strings.Contains(lowerErr, "authentication required") ||
			strings.Contains(lowerErr, "authentication failed") ||
			strings.Contains(lowerErr, "login") ||
			strings.Contains(lowerErr, "oauth") ||
			strings.Contains(lowerErr, "unauthenticated") {
			return nil, http.StatusUnauthorized, "oauth_session_expired", "agy requires interactive OAuth re-authentication on host"
		}

		return nil, http.StatusBadGateway, "agy_execution_failed", errMsg
	}

	rawOut := stdout.Bytes()
	jsonStart := bytes.IndexByte(rawOut, '{')
	if jsonStart == -1 {
		slog.Error("non-json output from agy", "stdout", string(rawOut))
		return nil, http.StatusBadGateway, "invalid output format from agy", ""
	}

	var parsed dto.AgyCLIOutput
	if err := json.Unmarshal(rawOut[jsonStart:], &parsed); err != nil {
		slog.Error("failed to unmarshal agy json", "error", err, "raw", string(rawOut[jsonStart:]))
		return nil, http.StatusBadGateway, "failed to parse agy response", ""
	}

	if parsed.Status == "SUCCESS" && strings.TrimSpace(parsed.Response) == "" && len(parsed.DeniedActions) > 0 {
		parsed.Response = fmt.Sprintf("Action denied by strict sandbox policy (%d denied action(s)).", len(parsed.DeniedActions))
	}

	slog.Info("agy execution completed",
		"agy_version", h.agyVersion,
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
		"out_status", parsed.Status,
	)

	return &parsed, 0, "", ""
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
