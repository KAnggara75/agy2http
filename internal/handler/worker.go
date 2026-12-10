package handler

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kanggara75/agy2http/internal/dto"
)

type streamInitEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
}

type streamLine struct {
	Event      string          `json:"event"`
	StepUpdate *streamStepData `json:"step_update,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
}

type streamStepData struct {
	StepType  string `json:"step_type"`
	State     string `json:"state"`
	TextDelta string `json:"text_delta"`
}

type agyWorker struct {
	key          string
	model        string
	workDir      string
	convID       string
	cmd          *exec.Cmd
	stdin        io.WriteCloser
	scanner      *bufio.Scanner
	stderrBuf    bytes.Buffer
	authDetected bool
	mu           sync.Mutex
	lastUsed     time.Time
	closed       bool
}

func startAgyWorker(agyBin, settingsPath, model, workDir, convID string) (*agyWorker, error) {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--disable-slash-commands",
		"--sandbox",
		"--model", model,
	}
	if settingsPath != "" {
		args = append(args, "--settings", settingsPath)
	}
	if convID != "" {
		args = append(args, resumeFlag, convID)
	}

	cmd := exec.Command(agyBin, args...)
	cmd.Dir = workDir
	cmd.Env = append(os.Environ(), "BROWSER=true")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}

	w := &agyWorker{
		model:    model,
		workDir:  workDir,
		convID:   convID,
		cmd:      cmd,
		stdin:    stdin,
		lastUsed: time.Now(),
	}

	cmd.Stderr = &authDetectWriter{
		buf: &w.stderrBuf,
		onDetect: func() {
			w.authDetected = true
			w.close()
		},
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start worker: %w", err)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	w.scanner = scanner

	// Wait for the initial {"event":"init", ...} line.
	initCh := make(chan error, 1)
	go func() {
		for w.scanner.Scan() {
			line := strings.TrimSpace(w.scanner.Text())
			if line == "" {
				continue
			}
			lower := strings.ToLower(line)
			if strings.Contains(lower, "authentication required") || strings.Contains(lower, "please visit the url to log in") {
				w.authDetected = true
				initCh <- errors.New("authentication required")
				return
			}
			if !strings.HasPrefix(line, "{") {
				continue
			}
			var initEvt streamInitEvent
			if err := json.Unmarshal([]byte(line), &initEvt); err == nil && initEvt.Event == "init" {
				if initEvt.ConversationID != "" {
					w.convID = initEvt.ConversationID
				}
				initCh <- nil
				return
			}
		}
		if err := w.scanner.Err(); err != nil {
			initCh <- err
			return
		}
		initCh <- errors.New("worker exited before init")
	}()

	select {
	case err := <-initCh:
		if err != nil {
			w.close()
			return nil, err
		}
	case <-time.After(15 * time.Second):
		w.close()
		return nil, errors.New("worker init timeout")
	}

	slog.Info("persistent agy worker started", "model", model, "conversation_id", w.convID, "work_dir", workDir)
	return w, nil
}

func (w *agyWorker) sendTurn(ctx context.Context, prompt string, onDelta func(string)) (*dto.AgyCLIOutput, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil, errors.New("worker closed")
	}
	w.lastUsed = time.Now()

	payload, err := json.Marshal(map[string]any{
		"event": "user",
		"message": map[string]string{
			"role":    "user",
			"content": prompt,
		},
	})
	if err != nil {
		return nil, err
	}
	if _, err := w.stdin.Write(append(payload, '\n')); err != nil {
		w.close()
		return nil, fmt.Errorf("write turn: %w", err)
	}

	type turnRes struct {
		out *dto.AgyCLIOutput
		err error
	}
	resCh := make(chan turnRes, 1)

	go func() {
		for w.scanner.Scan() {
			line := strings.TrimSpace(w.scanner.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			var evt streamLine
			if err := json.Unmarshal([]byte(line), &evt); err != nil {
				continue
			}
			switch evt.Event {
			case "step_update":
				if evt.StepUpdate != nil && evt.StepUpdate.StepType == "agent_response" && evt.StepUpdate.TextDelta != "" && onDelta != nil {
					onDelta(evt.StepUpdate.TextDelta)
				}
			case "result":
				var out dto.AgyCLIOutput
				if err := json.Unmarshal(evt.Result, &out); err != nil {
					resCh <- turnRes{err: fmt.Errorf("unmarshal result: %w", err)}
					return
				}
				resCh <- turnRes{out: &out}
				return
			}
		}
		if err := w.scanner.Err(); err != nil {
			resCh <- turnRes{err: err}
			return
		}
		resCh <- turnRes{err: errors.New("worker stdout closed")}
	}()

	select {
	case res := <-resCh:
		w.lastUsed = time.Now()
		if res.err != nil {
			w.close()
			return nil, res.err
		}
		return res.out, nil
	case <-ctx.Done():
		w.close()
		return nil, ctx.Err()
	}
}

func (w *agyWorker) close() {
	if w.closed {
		return
	}
	w.closed = true
	if w.stdin != nil {
		_ = w.stdin.Close()
	}
	if w.cmd != nil && w.cmd.Process != nil {
		_ = syscall.Kill(-w.cmd.Process.Pid, syscall.SIGKILL)
		_ = w.cmd.Wait()
	}
}

type workerPool struct {
	mu           sync.Mutex
	workers      map[string]*agyWorker
	maxWorkers   int
	agyBin       string
	settingsPath string
}

func newWorkerPool(agyBin, settingsPath string, maxWorkers int) *workerPool {
	if maxWorkers <= 0 {
		maxWorkers = 3
	}
	return &workerPool{
		workers:      make(map[string]*agyWorker),
		maxWorkers:   maxWorkers,
		agyBin:       agyBin,
		settingsPath: settingsPath,
	}
}

func workerKey(model, workDir, convID string) string {
	return model + "|" + workDir + "|" + convID
}

func (p *workerPool) acquire(model, workDir, convID string) (*agyWorker, bool, error) {
	p.mu.Lock()
	if convID != "" {
		if w, ok := p.workers[workerKey(model, workDir, convID)]; ok && !w.closed {
			w.lastUsed = time.Now()
			p.mu.Unlock()
			return w, true, nil
		}
	}

	if len(p.workers) >= p.maxWorkers {
		var oldestKey string
		var oldestTime time.Time
		for k, w := range p.workers {
			if oldestKey == "" || w.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = w.lastUsed
			}
		}
		if oldestKey != "" {
			old := p.workers[oldestKey]
			delete(p.workers, oldestKey)
			go old.close()
		}
	}
	p.mu.Unlock()

	w, err := startAgyWorker(p.agyBin, p.settingsPath, model, workDir, convID)
	if err != nil {
		return nil, false, err
	}

	key := workerKey(model, workDir, w.convID)
	w.key = key
	p.mu.Lock()
	p.workers[key] = w
	p.mu.Unlock()

	return w, false, nil
}

func (p *workerPool) releaseFailed(w *agyWorker) {
	if w == nil {
		return
	}
	p.mu.Lock()
	if cur, ok := p.workers[w.key]; ok && cur == w {
		delete(p.workers, w.key)
	}
	p.mu.Unlock()
	w.close()
}

func (p *workerPool) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for k, w := range p.workers {
		w.close()
		delete(p.workers, k)
	}
}

func (h *Handler) executeAgyPersistent(r *http.Request, prompt, conversationID, workDir, model string, onDelta func(string)) (*dto.AgyCLIOutput, int, string, string) {
	model = strings.TrimSpace(model)
	if model == "" {
		return nil, http.StatusBadRequest, "invalid_request_error", "model is required"
	}

	if conversationID != "" {
		mu := h.getConvLock(conversationID)
		mu.Lock()
		defer mu.Unlock()
	}

	select {
	case h.sem <- struct{}{}:
		defer func() { <-h.sem }()
	case <-time.After(5 * time.Second):
		return nil, http.StatusTooManyRequests, "server busy, max concurrent agy processes reached", ""
	}

	w, reused, err := h.pool.acquire(model, workDir, conversationID)
	if err != nil {
		lowerErr := strings.ToLower(err.Error())
		if strings.Contains(lowerErr, "authentication") || strings.Contains(lowerErr, "login") || strings.Contains(lowerErr, "oauth") {
			return nil, http.StatusUnauthorized, "oauth_session_expired", "agy requires interactive OAuth re-authentication on host"
		}
		return nil, http.StatusBadGateway, "agy_execution_failed", err.Error()
	}

	slog.Info("agy persistent turn started",
		"agy_version", h.agyVersion,
		"model", model,
		"reused_worker", reused,
		"conversation_id", w.convID,
		"work_dir", workDir,
	)

	ctx, cancel := context.WithTimeout(r.Context(), h.execTimeout)
	defer cancel()

	parsed, err := w.sendTurn(ctx, prompt, onDelta)
	if err != nil {
		errMsg := strings.TrimSpace(w.stderrBuf.String())
		authDetected := w.authDetected
		h.pool.releaseFailed(w)

		lowerErr := strings.ToLower(errMsg + " " + err.Error())
		if strings.Contains(lowerErr, "invalid model selection") || strings.Contains(lowerErr, "is not recognized as a known model") {
			return nil, http.StatusBadRequest, "invalid_model", ""
		}
		if authDetected || strings.Contains(lowerErr, "authentication") || strings.Contains(lowerErr, "login") || strings.Contains(lowerErr, "oauth") {
			return nil, http.StatusUnauthorized, "oauth_session_expired", "agy requires interactive OAuth re-authentication on host"
		}
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, http.StatusBadGateway, "agy_execution_failed", errMsg
	}

	if parsed.Status == "ERROR" {
		lowerErr := strings.ToLower(parsed.Response + " " + w.stderrBuf.String())
		if strings.Contains(lowerErr, "invalid model selection") || strings.Contains(lowerErr, "is not recognized as a known model") {
			h.pool.releaseFailed(w)
			return nil, http.StatusBadRequest, "invalid_model", ""
		}
	}

	if parsed.Status == "SUCCESS" && strings.TrimSpace(parsed.Response) == "" && len(parsed.DeniedActions) > 0 {
		parsed.Response = fmt.Sprintf("Action denied by strict sandbox policy (%d denied action(s)).", len(parsed.DeniedActions))
	}

	slog.Info("agy persistent turn completed",
		"agy_version", h.agyVersion,
		"conversation_id", parsed.ConversationID,
		"duration_s", parsed.DurationSeconds,
		"turns", parsed.NumTurns,
		"out_status", parsed.Status,
	)

	return parsed, 0, "", ""
}
