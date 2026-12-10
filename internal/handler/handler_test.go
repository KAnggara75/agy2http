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

	t.Run("resumes conversation automatically via history prefix hash", func(t *testing.T) {
		bin := createMockAgyBin(t, `
if echo "$*" | grep -q -- "--resume conv-hash-1"; then
  echo '{"conversation_id":"conv-hash-1","status":"SUCCESS","response":"52","duration_seconds":0.2,"num_turns":1,"usage":{"total_tokens":10}}'
else
  echo '{"conversation_id":"conv-hash-1","status":"SUCCESS","response":"42","duration_seconds":0.2,"num_turns":1,"usage":{"total_tokens":10}}'
fi
`)
		h := New(Config{
			AgyBin:         bin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		// Turn 1
		body1 := `{"model":"gemini-4-carbon-low","messages":[{"role":"system","content":"ts=1"},{"role":"user","content":"pick a number"}]}`
		req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body1))
		rec1 := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec1, req1)
		if rec1.Code != http.StatusOK {
			t.Fatalf("turn 1 expected 200, got %d: %s", rec1.Code, rec1.Body.String())
		}

		// Turn 2 with different system prompt (timestamp changed) should still match prefix hash
		body2 := `{"model":"gemini-4-carbon-low","messages":[{"role":"system","content":"ts=2"},{"role":"user","content":"pick a number"},{"role":"assistant","content":"42"},{"role":"user","content":"add 10"}]}`
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body2))
		rec2 := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec2, req2)
		if rec2.Code != http.StatusOK {
			t.Fatalf("turn 2 expected 200, got %d: %s", rec2.Code, rec2.Body.String())
		}

		var out2 dto.OpenAIChatResponse
		if err := json.Unmarshal(rec2.Body.Bytes(), &out2); err != nil {
			t.Fatalf("failed to decode turn 2: %v", err)
		}
		if out2.Choices[0].Message.Content != "52" {
			t.Fatalf("expected resumed response 52, got %q", out2.Choices[0].Message.Content)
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

	t.Run("serves cached models on subsequent requests", func(t *testing.T) {
		counterFile := filepath.Join(t.TempDir(), "count")
		cachedBin := createMockAgyBin(t, `
if [ "$1" = "models" ]; then
  echo x >> "`+counterFile+`"
  echo "gemini-4-neon-high             Gemini 4 Neon (High)"
fi
`)
		cachedHandler := New(Config{
			AgyBin:         cachedBin,
			DefaultWorkDir: t.TempDir(),
			ExecTimeout:    5 * time.Second,
			MaxConcurrent:  1,
		})

		for i := 0; i < 2; i++ {
			req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
			rec := httptest.NewRecorder()
			cachedHandler.Routes().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("call %d expected 200, got %d", i+1, rec.Code)
			}
		}

		data, err := os.ReadFile(counterFile)
		if err != nil {
			t.Fatalf("failed to read counter file: %v", err)
		}
		if len(bytes.Split(bytes.TrimSpace(data), []byte("\n"))) != 1 {
			t.Fatalf("expected agy models to be invoked once, got %q", string(data))
		}
	})
}

func TestPersistentWorkerPool(t *testing.T) {
	counterFile := filepath.Join(t.TempDir(), "starts")
	bin := createMockAgyBin(t, `
if [ "$1" = "--version" ]; then
  echo "1.5.27"
  exit 0
fi
echo start >> "`+counterFile+`"
echo '{"event":"init","conversation_id":"conv-persist-1"}'
while IFS= read -r line; do
  if echo "$line" | grep -q "turn2"; then
    echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"ACTIVE","text_delta":"part1 "}}'
    echo '{"event":"step_update","step_update":{"step_type":"agent_response","state":"DONE","text_delta":"part2"}}'
    echo '{"event":"result","result":{"conversation_id":"conv-persist-1","status":"SUCCESS","response":"part1 part2","duration_seconds":0.1,"num_turns":2,"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}'
  else
    echo '{"event":"result","result":{"conversation_id":"conv-persist-1","status":"SUCCESS","response":"turn1-ok","duration_seconds":0.1,"num_turns":1,"usage":{"input_tokens":5,"output_tokens":2,"total_tokens":7}}}'
  fi
done
`)
	h := New(Config{
		AgyBin:            bin,
		DefaultWorkDir:    t.TempDir(),
		ExecTimeout:       5 * time.Second,
		MaxConcurrent:     1,
		PersistentWorkers: true,
	})
	defer h.Close()

	// Turn 1 (non-streaming)
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-4-hydrogen-low","messages":[{"role":"user","content":"turn1"}]}`))
	rec1 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("turn 1 expected 200, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Turn 2 (streaming with conversation_id reuse)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"gemini-4-hydrogen-low","conversation_id":"conv-persist-1","stream":true,"messages":[{"role":"user","content":"turn2"}]}`))
	rec2 := httptest.NewRecorder()
	h.Routes().ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("turn 2 expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if !bytes.Contains(rec2.Body.Bytes(), []byte("part1 ")) || !bytes.Contains(rec2.Body.Bytes(), []byte("part2")) || !bytes.Contains(rec2.Body.Bytes(), []byte("data: [DONE]")) {
		t.Fatalf("unexpected streaming output: %s", rec2.Body.String())
	}

	// Verify only 1 worker process was started for both turns
	data, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("failed to read counter file: %v", err)
	}
	if len(bytes.Split(bytes.TrimSpace(data), []byte("\n"))) != 1 {
		t.Fatalf("expected 1 persistent worker start, got %q", string(data))
	}
}
