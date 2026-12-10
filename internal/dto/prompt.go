package dto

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
	DeniedActions   []any          `json:"denied_actions,omitempty"`
}
