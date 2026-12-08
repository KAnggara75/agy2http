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

func TestHandleChatCompletions(t *testing.T) {
	t.Run("returns openai chat completion format", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo '{"conversation_id":"conv-openai-1","status":"SUCCESS","response":"42","duration_seconds":0.5,"num_turns":1,"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}'
`)
		srv := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		body := `{"model":"agy","messages":[{"role":"user","content":"pick a number"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var out OpenAIChatResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}
		if out.Object != "chat.completion" || out.Model != "agy" || len(out.Choices) != 1 || out.Choices[0].Message.Content != "42" {
			t.Fatalf("unexpected openai response: %+v", out)
		}
		if out.Usage.PromptTokens != 10 || out.Usage.CompletionTokens != 2 || out.Usage.TotalTokens != 12 {
			t.Fatalf("unexpected usage: %+v", out.Usage)
		}
	})

	t.Run("rejects empty messages", func(t *testing.T) {
		srv := New(Config{
			AgyBin:         "true",
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"agy","messages":[]}`))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})
}

func TestHandleModels(t *testing.T) {
	bin := createMockAgyBin(t, `
if [ "$1" = "models" ]; then
  echo "gemini-4-neon-high             Gemini 4 Neon (High)"
  echo "claude-sonnet-5-5-medium       Claude Sonnet 5.5 (Medium)"
fi
`)
	srv := New(Config{
		AgyBin:         bin,
		DefaultWorkDir: t.TempDir(),
		ExecTimeout:    5 * time.Second,
		MaxConcurrent:  1,
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var out OpenAIModelsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if out.Object != "list" || len(out.Data) != 2 {
		t.Fatalf("unexpected models response: %+v", out)
	}
	if out.Data[0].ID != "gemini-4-neon-high" || out.Data[0].Name != "Gemini 4 Neon (High)" {
		t.Fatalf("unexpected first model: %+v", out.Data[0])
	}
	if out.Data[1].ID != "claude-sonnet-5-5-medium" || out.Data[1].Name != "Claude Sonnet 5.5 (Medium)" {
		t.Fatalf("unexpected second model: %+v", out.Data[1])
	}
}
