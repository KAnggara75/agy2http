package dto

type OpenAIChatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type OpenAIChatRequest struct {
	Model          string              `json:"model"`
	Messages       []OpenAIChatMessage `json:"messages"`
	Stream         bool                `json:"stream,omitempty"`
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

type OpenAIChatChunkDelta struct {
	Role    string `json:"role,omitempty"`
	Content string `json:"content,omitempty"`
}

type OpenAIChatChunkChoice struct {
	Index        int                  `json:"index"`
	Delta        OpenAIChatChunkDelta `json:"delta"`
	FinishReason *string              `json:"finish_reason"`
}

type OpenAIChatChunkResponse struct {
	ID             string                  `json:"id"`
	Object         string                  `json:"object"`
	Created        int64                   `json:"created"`
	Model          string                  `json:"model"`
	Choices        []OpenAIChatChunkChoice `json:"choices"`
	ConversationID string                  `json:"conversation_id,omitempty"`
}
