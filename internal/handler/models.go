package handler

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"time"

	"github.com/kanggara75/agy2http/internal/dto"
)

func (h *Handler) Models(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, h.agyBin, "models").Output()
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
	var models []dto.OpenAIModel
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
		models = append(models, dto.OpenAIModel{
			ID:      id,
			Object:  "model",
			Created: now,
			OwnedBy: "agy",
			Name:    name,
		})
	}

	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(dto.OpenAIModelsResponse{
		Object: "list",
		Data:   models,
	})
}
