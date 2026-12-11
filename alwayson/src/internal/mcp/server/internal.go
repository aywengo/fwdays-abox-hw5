package server

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/rs/zerolog"
)

// ToolSpec describes one in-process tool: name, description and the JSON
// schema of its arguments (the same schema the MCP tool advertises).
type ToolSpec struct {
	Name        string
	Description string
	InputSchema *jsonschema.Schema
}

// Internal runs the MCP tool handlers in-process, with the same filters,
// validation and output shape as get_issues, get_events, get_services,
// get_health, get_dependencies and get_usage, but without HTTP. The reflection loop calls it.
type Internal struct {
	s *Server
}

// NewInternal builds an in-process tool runner over src.
func NewInternal(src Sources, log zerolog.Logger) *Internal {
	return &Internal{s: &Server{src: src, log: log.With().Str("component", "internal-tools").Logger()}}
}

// Internal returns an in-process runner sharing this server's sources.
func (s *Server) Internal() *Internal { return &Internal{s: s} }

// Specs lists the read-only tools available in-process.
func (t *Internal) Specs() []ToolSpec {
	return []ToolSpec{
		{Name: "get_issues", Description: descGetIssues, InputSchema: inputSchema[getIssuesArgs]()},
		{Name: "get_events", Description: descGetEvents, InputSchema: inputSchema[getEventsArgs]()},
		{Name: "get_services", Description: descGetServices, InputSchema: inputSchema[getServicesArgs]()},
		{Name: "get_health", Description: descGetHealth, InputSchema: inputSchema[getHealthArgs]()},
		{Name: "get_dependencies", Description: descGetDependencies, InputSchema: inputSchema[getDependenciesArgs]()},
		{Name: "get_usage", Description: descGetUsage, InputSchema: inputSchema[getUsageArgs]()},
	}
}

// Call runs one tool by name with JSON-like args and returns the tool's
// structured output as a map (issues/events/services/health, total, ...).
func (t *Internal) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	if t == nil || t.s == nil {
		return nil, fmt.Errorf("internal tools are not configured")
	}
	switch name {
	case "get_issues":
		var in getIssuesArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getIssues(ctx, nil, in)
		return outMap(out, err)
	case "get_events":
		var in getEventsArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getEvents(ctx, nil, in)
		return outMap(out, err)
	case "get_services":
		var in getServicesArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getServices(ctx, nil, in)
		return outMap(out, err)
	case "get_health":
		var in getHealthArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getHealth(ctx, nil, in)
		return outMap(out, err)
	case "get_dependencies":
		var in getDependenciesArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getDependencies(ctx, nil, in)
		return outMap(out, err)
	case "get_usage":
		var in getUsageArgs
		if err := decodeArgs(args, &in); err != nil {
			return nil, err
		}
		_, out, err := t.s.getUsage(ctx, nil, in)
		return outMap(out, err)
	default:
		return nil, fmt.Errorf("unknown internal tool %q", name)
	}
}

func inputSchema[T any]() *jsonschema.Schema {
	sch, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	return sch
}

func decodeArgs(args map[string]any, into any) error {
	if len(args) == 0 {
		return nil
	}
	b, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("encode args: %w", err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		return fmt.Errorf("invalid args: %w", err)
	}
	return nil
}

func outMap(out any, err error) (map[string]any, error) {
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func healthWorkspace(m map[string]any) string {
	s, _ := m["workspace"].(string)
	return s
}

func healthAt(m map[string]any) string {
	s, _ := m["at"].(string)
	return s
}

// sortHealth orders records newest first (RFC3339 strings sort lexically).
func sortHealth(items []map[string]any) {
	sort.SliceStable(items, func(i, j int) bool { return healthAt(items[i]) > healthAt(items[j]) })
}

func wantWorkspace(want []string, ws string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if strings.TrimSpace(w) == ws {
			return true
		}
	}
	return false
}
