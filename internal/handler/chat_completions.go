package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/kanggara75/agy2http/internal/dto"
)

func writeInvalidModelError(w http.ResponseWriter, model string) {
	msg := "/chat/completions: Invalid model name passed in model=" + model + ". Call `/v1/models` to view available models for your key."
	w.WriteHeader(http.StatusBadRequest)
	json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    "invalid_request_error",
			"param":   nil,
			"code":    "400",
			"provider_specific_fields": map[string]string{
				"error": msg,
			},
		},
	})
}

func (h *Handler) ChatCompletions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	var req dto.OpenAIChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":{"message":"invalid json payload","type":"invalid_request_error"}}`))
		return
	}

	model := strings.TrimSpace(req.Model)
	if model == "" {
		writeInvalidModelError(w, model)
		return
	}

	var nonSystem []dto.OpenAIChatMessage
	var promptParts []string
	for _, m := range req.Messages {
		content := strings.TrimSpace(m.Content)
		if content == "" {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(m.Role), "system") {
			nonSystem = append(nonSystem, dto.OpenAIChatMessage{Role: m.Role, Content: content})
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

	convID := strings.TrimSpace(req.ConversationID)
	if convID == "" && len(nonSystem) > 1 {
		prefixHash := hashMessagesPrefix(nonSystem[:len(nonSystem)-1])
		if cachedID, ok := h.prefixToConv.Load(prefixHash); ok {
			convID = cachedID.(string)
			prompt = nonSystem[len(nonSystem)-1].Content
		}
	}

	workDir, statusCode, errMsg := h.resolveWorkDir(req.WorkDir)
	if statusCode != 0 {
		errType := "invalid_request_error"
		if statusCode >= 500 {
			errType = "server_error"
		}
		w.WriteHeader(statusCode)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"message": errMsg,
				"type":    errType,
			},
		})
		return
	}

	var onDelta func(string)
	var streamStarted bool
	if req.Stream && h.pool != nil {
		onDelta = func(delta string) {
			if !streamStarted {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("Cache-Control", "no-cache")
				w.Header().Set("Connection", "keep-alive")
				w.WriteHeader(http.StatusOK)
				streamStarted = true
			}
			chunk := dto.OpenAIChatChunkResponse{
				ID:      "chatcmpl-" + convID,
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   model,
				Choices: []dto.OpenAIChatChunkChoice{
					{
						Index: 0,
						Delta: dto.OpenAIChatChunkDelta{
							Role:    "assistant",
							Content: delta,
						},
						FinishReason: nil,
					},
				},
				ConversationID: convID,
			}
			if b, err := json.Marshal(chunk); err == nil {
				fmt.Fprintf(w, "data: %s\n\n", b)
				if flusher, ok := w.(http.Flusher); ok {
					flusher.Flush()
				}
			}
		}
	}

	parsed, statusCode, errCode, detail := h.executeAgyStream(r, prompt, convID, workDir, req.Model, onDelta)
	if statusCode != 0 {
		if streamStarted {
			return
		}
		if errCode == "invalid_model" {
			writeInvalidModelError(w, model)
			return
		}
		errType := "server_error"
		switch statusCode {
		case http.StatusUnauthorized:
			errType = "authentication_error"
		case http.StatusTooManyRequests:
			errType = "rate_limit_error"
		}
		msg := errCode
		if detail != "" {
			msg = detail
		}
		w.WriteHeader(statusCode)
		json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{
				"message": msg,
				"type":    errType,
				"code":    errCode,
			},
		})
		return
	}

	if parsed.ConversationID != "" && len(nonSystem) > 0 {
		nextHistory := append(append([]dto.OpenAIChatMessage(nil), nonSystem...), dto.OpenAIChatMessage{
			Role:    "assistant",
			Content: parsed.Response,
		})
		h.prefixToConv.Store(hashMessagesPrefix(nextHistory), parsed.ConversationID)
	}

	if req.Stream {
		if streamStarted {
			stopReason := "stop"
			doneChunk := dto.OpenAIChatChunkResponse{
				ID:      "chatcmpl-" + parsed.ConversationID,
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   model,
				Choices: []dto.OpenAIChatChunkChoice{
					{
						Index:        0,
						Delta:        dto.OpenAIChatChunkDelta{},
						FinishReason: &stopReason,
					},
				},
				ConversationID: parsed.ConversationID,
			}
			if b, err := json.Marshal(doneChunk); err == nil {
				fmt.Fprintf(w, "data: %s\n\n", b)
			}
			fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		writeChatCompletionStream(w, model, parsed)
		return
	}

	promptTokens := usageInt(parsed.Usage, "input_tokens")
	completionTokens := usageInt(parsed.Usage, "output_tokens")
	totalTokens := usageInt(parsed.Usage, "total_tokens")
	if totalTokens == 0 {
		totalTokens = promptTokens + completionTokens
	}

	resp := dto.OpenAIChatResponse{
		ID:      "chatcmpl-" + parsed.ConversationID,
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   model,
		Choices: []dto.OpenAIChatChoice{
			{
				Index: 0,
				Message: dto.OpenAIChatMessage{
					Role:    "assistant",
					Content: parsed.Response,
				},
				FinishReason: "stop",
			},
		},
		Usage: dto.OpenAIUsage{
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			TotalTokens:      totalTokens,
		},
		ConversationID: parsed.ConversationID,
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(resp)
}

func writeChatCompletionStream(w http.ResponseWriter, model string, parsed *dto.AgyCLIOutput) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	created := time.Now().Unix()
	id := "chatcmpl-" + parsed.ConversationID

	writeChunk := func(chunk dto.OpenAIChatChunkResponse) {
		b, err := json.Marshal(chunk)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "data: %s\n\n", b)
	}

	writeChunk(dto.OpenAIChatChunkResponse{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []dto.OpenAIChatChunkChoice{
			{
				Index: 0,
				Delta: dto.OpenAIChatChunkDelta{
					Role:    "assistant",
					Content: parsed.Response,
				},
				FinishReason: nil,
			},
		},
		ConversationID: parsed.ConversationID,
	})

	stopReason := "stop"
	writeChunk(dto.OpenAIChatChunkResponse{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []dto.OpenAIChatChunkChoice{
			{
				Index:        0,
				Delta:        dto.OpenAIChatChunkDelta{},
				FinishReason: &stopReason,
			},
		},
		ConversationID: parsed.ConversationID,
	})

	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}
