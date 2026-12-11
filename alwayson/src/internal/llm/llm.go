// Package llm is the small model-call surface shared by the reflection loop
// and the UI chat: a turn-based request with function declarations, and a
// Gemini implementation on Models.GenerateContent.
package llm

import "context"

// LLM is the model surface. Gemini implements it; tests use a scripted fake.
type LLM interface {
	Generate(ctx context.Context, req Request) (Response, error)
}

// Request is one model turn.
type Request struct {
	Model  string
	System string
	Turns  []Turn
	Tools  []ToolDecl
	// ForceTool, if set, requires the model to call this tool (mode ANY).
	ForceTool string
}

// ToolDecl is a function the model may call. Schema is a JSON schema.
type ToolDecl struct {
	Name        string
	Description string
	Schema      any
}

// Turn is one conversation entry. Role is user, model or tool.
type Turn struct {
	Role    string
	Text    string
	Calls   []ToolCall
	Results []ToolResult
	// Raw is the provider's own content for a model turn (kept so thought
	// signatures round-trip on Gemini 3).
	Raw any
}

// ToolCall is a function call from the model.
type ToolCall struct {
	ID   string
	Name string
	Args map[string]any
}

// ToolResult answers one ToolCall.
type ToolResult struct {
	ID       string
	Name     string
	Response map[string]any
}

// Response is the model's reply.
type Response struct {
	Text  string
	Calls []ToolCall
	Raw   any
	Model string
}
