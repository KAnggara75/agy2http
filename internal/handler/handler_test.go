package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kanggara75/agy2http/internal/dto"
)

func createMockAgyBin(t *testing.T, script string) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "agy")
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("failed to write mock agy binary: %v", err)
	}
	return binPath
}

func TestHealthz(t *testing.T) {
	t.Run("ok when binary exists", func(t *testing.T) {
		bin := createMockAgyBin(t, `echo '{}'`)
		h := New(Config{AgyBin: bin})
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()

		h.Healthz(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("503 when binary missing", func(t *testing.T) {
		h := New(Config{AgyBin: "/nonexistent/agy-binary-xyz"})
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()

		h.Healthz(rec, req)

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
		h := New(Config{APIKey: "secret-token"})
		wrapped := h.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		req.Header.Set("Authorization", "Bearer wrong-token")
		rec := httptest.NewRecorder()
		wrapped(rec, req)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d", rec.Code)
		}
	})

	t.Run("allows valid token", func(t *testing.T) {
		h := New(Config{APIKey: "secret-token"})
		wrapped := h.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		req.Header.Set("Authorization", "Bearer secret-token")
		rec := httptest.NewRecorder()
		wrapped(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})

	t.Run("bypasses auth when apiKey empty", func(t *testing.T) {
		h := New(Config{APIKey: ""})
		wrapped := h.authMiddleware(okHandler)

		req := httptest.NewRequest(http.MethodPost, "/v1/prompt", nil)
		rec := httptest.NewRecorder()
		wrapped(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", rec.Code)
		}
	})
}

func TestChatCompletions(t *testing.T) {
	t.Run("returns openai chat completion format", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo '{"conversation_id":"conv-openai-1","status":"SUCCESS","response":"42","duration_seconds":0.5,"num_turns":1,"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}'
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		body := `{"model":"agy","messages":[{"role":"user","content":"pick a number"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}

		var out dto.OpenAIChatResponse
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

	t.Run("passes --model flag when model specified", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo "$*" | grep -q -- "--model gemini-4-carbon-low" || { echo "missing --model flag: $*" >&2; exit 1; }
echo '{"conversation_id":"conv-openai-2","status":"SUCCESS","response":"ok","duration_seconds":0.2,"num_turns":1,"usage":{"input_tokens":5,"output_tokens":1,"total_tokens":6}}'
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		body := `{"model":"gemini-4-carbon-low","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects empty model", func(t *testing.T) {
		h := New(Config{
			AgyBin:         "true",
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"messages":[{"role":"user","content":"hi"}]}`))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("rejects invalid model from agy", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo 'error: invalid model selection (--model "bad-model" --effort ""): model bad-model is not recognized as a known model' >&2
exit 1
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"bad-model","messages":[{"role":"user","content":"hi"}]}`))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("Invalid model name passed in model=bad-model")) {
			t.Fatalf("unexpected error body: %s", rec.Body.String())
		}
	})

	t.Run("cancels immediately and returns 401 on authentication required", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo "Authentication required. Please visit the URL to log in:"
sleep 10
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    15 * time.Second,
			MaxConcurrent:  1,
		})

		start := time.Now()
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-4-carbon-low","messages":[{"role":"user","content":"hi"}]}`))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)
		elapsed := time.Since(start)

		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("expected 401, got %d: %s", rec.Code, rec.Body.String())
		}
		if elapsed > 3*time.Second {
			t.Fatalf("expected immediate cancellation, took %s", elapsed)
		}
	})

	t.Run("streams SSE chunks when stream is true", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo '{"conversation_id":"conv-stream-1","status":"SUCCESS","response":"hello stream","duration_seconds":0.2,"num_turns":1,"usage":{"total_tokens":5}}'
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		body := `{"model":"gemini-4-carbon-low","stream":true,"messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("expected text/event-stream, got %q", ct)
		}
		out := rec.Body.String()
		if !bytes.Contains([]byte(out), []byte("chat.completion.chunk")) || !bytes.Contains([]byte(out), []byte("hello stream")) || !bytes.Contains([]byte(out), []byte("data: [DONE]")) {
			t.Fatalf("unexpected SSE body: %s", out)
		}
	})

	t.Run("passes --sandbox, --settings, and handles denied_actions fallback", func(t *testing.T) {
		bin := createMockAgyBin(t, `
echo "$*" | grep -q -- "--sandbox" || { echo "missing --sandbox: $*" >&2; exit 1; }
echo "$*" | grep -q -- "--settings" || { echo "missing --settings: $*" >&2; exit 1; }
echo '{"conversation_id":"conv-denied-1","status":"SUCCESS","response":"","denied_actions":[{"tool":"command"}],"duration_seconds":0.2,"num_turns":1,"usage":{"total_tokens":5}}'
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-4-carbon-low","messages":[{"role":"user","content":"run ls"}]}`))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
		}
		var out dto.OpenAIChatResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("failed to decode response: %v", err)
		}
		if out.Choices[0].Message.Content == "" {
			t.Fatalf("expected fallback message for denied_actions, got empty content")
		}
	})

	t.Run("rejects empty messages", func(t *testing.T) {
		h := New(Config{
			AgyBin:         "true",
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"agy","messages":[]}`))
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400, got %d", rec.Code)
		}
	})
}

func TestModels(t *testing.T) {
	bin := createMockAgyBin(t, `
if [ "$1" = "models" ]; then
  echo "Fetching available models..."
  echo "gemini-4-neon-high             Gemini 4 Neon (High)"
  echo "claude-sonnet-5-5-medium       Claude Sonnet 5.5 (Medium)"
fi
`)
	h := New(Config{
		AgyBin:         bin,
		DefaultWorkDir: t.TempDir(),
		ExecTimeout:    5 * time.Second,
		MaxConcurrent:  1,
	})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var out dto.OpenAIModelsResponse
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
