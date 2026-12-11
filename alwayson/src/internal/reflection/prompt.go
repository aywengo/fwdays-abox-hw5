package reflection

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/triageagent-dev/alwayson/internal/prompt"
)

// The prompt loader is shared with the UI chat (internal/prompt).
type PromptLoader = prompt.Loader

// ErrPromptMissing means the reflection system prompt is not in x-ray memory.
// A pass fails without calling the model.
var ErrPromptMissing = prompt.ErrMissing

const (
	// PromptType is the memory note type of a system prompt.
	PromptType = prompt.Type
	// PromptWorkspace is the workspace attr of a shared prompt note.
	PromptWorkspace = prompt.Workspace
)

// PromptMemoryKey is the memory_key attr for a prompt name.
func PromptMemoryKey(key string) string { return prompt.MemoryKey(key) }

// SeedPrompt saves the reflection system prompt once (see prompt.Seed).
var SeedPrompt = prompt.Seed

func shortHash(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
