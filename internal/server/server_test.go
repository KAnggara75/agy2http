package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func createMockAgyBin(t *testing.T, script string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("failed to write mock agy binary: %v", err)
	}
	return binPath
}

func TestHandleHealthz(t *testing.T) {
	t.Run("ok when binary exists", func(t *testing.T) {
		bin := createMockAgyBin(t, `echo '{}'`)
		srv := New(Config{AgyBin: bin})
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()

		srv.handleHealthz(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("503 when binary missing", func(t *testing.T) {
		srv := New(Config{AgyBin: "/nonexistent/agy-binary-xyz"})
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()

		srv.handleHealthz(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestAuthMiddleware(t *testing.T) {
	okHandler := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}

	t.Run("rejects missing or wrong token", func(t *testing.T) {
		srv := New(Config{APIKey: "secret-token"})
		h := srv.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		rec := httptest.NewRecorder()
		h(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("allows valid token", func(t *testing.T) {
		srv := New(Config{APIKey: "secret-token"})
		h := srv.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		req.Header.Set("Authorization", "Bearer secret-token")
		rec := httptest.NewRecorder()
		h(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("bypasses auth when apiKey empty", func(t *testing.T) {
		srv := New(Config{APIKey: ""})
		h := srv.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		rec := httptest.NewRecorder()
		h(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})
}

func TestHandlePromptValidation(t *testing.T) {
	baseDir := t.TempDir()
	srv := New(Config{
		AgyBin:         "true",
		DefaultWorkDir: baseDir,
		ExecTimeout:    5 * time.Second,
		MaxConcurrent:  1,
	})

	t.Run("invalid json", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", bytes.NewBufferString("{bad"))
		rec := httptest.NewRecorder()
		srv.handlePrompt(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("empty prompt", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", bytes.NewBufferString(`{"prompt":"   "}`))
		rec := httptest.NewRecorder()
		srv.handlePrompt(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})

	t.Run("path traversal rejected", func(t *testing.T) {
		body, _ := json.Marshal(ChatRequest{
			Prompt:  "hello",
			WorkDir: filepath.Join(baseDir, "..", "outside"),
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		srv.handlePrompt(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}

func TestHandlePromptExecution(t *testing.T) {
	t.Run("parses json with leading warning output", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo "WARNING: some diagnostic line"
echo '{"conversation_id":"conv-123","status":"SUCCESS","response":"hi","duration_seconds":1.2,"num_turns":1,"usage":{"total_tokens":10}}'
`)
		srv := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  2,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", bytes.NewBufferString(`{"prompt":"hello"}`))
		rec := httptest.NewRecorder()
		srv.handlePrompt(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var out AgyCLIOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}
		if out.ConversationID != "conv-123" || out.Status != "SUCCESS" || out.Response != "hi" {
			t.Fatalf("unexpected output: %+v", out)
		}
	})

	t.Run("detects oauth session expired", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo "Error: OAuth token expired, please login" >&2
exit 1
`)
		srv := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", bytes.NewBufferString(`{"prompt":"hello"}`))
		rec := httptest.NewRecorder()
		srv.handlePrompt(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d: %s", rec.Code, rec.Body.String())
		}
	})
}
