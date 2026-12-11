package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"google.golang.org/genai"
)

func TestAPIKeyFromEnv(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "from-gemini")
	t.Setenv("GOOGLE_API_KEY", "from-google")
	got := APIKeyFromEnv()
	if got != "from-gemini" {
		t.Fatal("expected GEMINI_API_KEY only; GOOGLE_API_KEY must be ignored")
	}
	t.Setenv("GEMINI_API_KEY", "")
	if APIKeyFromEnv() != "" {
		t.Fatal("empty GEMINI_API_KEY should yield no key, even if GOOGLE_API_KEY is set")
	}
}

func TestResolveAutoPrefersAPIKey(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "test-key")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "should-not-use")
	res, err := Resolve(Config{Auth: AuthAuto})
	if err != nil {
		t.Fatal(err)
	}
	if res.Auth != AuthAPIKey {
		t.Fatalf("auth = %q, want apikey", res.Auth)
	}
	if res.Config.Backend != genai.BackendGeminiAPI {
		t.Fatalf("backend = %v, want BackendGeminiAPI", res.Config.Backend)
	}
	if res.Config.APIKey != "test-key" {
		t.Fatal("API key was not copied into ClientConfig")
	}
	if res.Config.HTTPOptions.APIVersion != "v1beta" {
		t.Fatalf("APIVersion = %q, want v1beta", res.Config.HTTPOptions.APIVersion)
	}
}

func TestResolveAPIKeyRequiresEnv(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	_, err := Resolve(Config{Auth: AuthAPIKey})
	if err == nil {
		t.Fatal("expected error when GEMINI_API_KEY is unset")
	}
}

func TestResolveADCUsesFlagProject(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "ignored-when-adc")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "from-env")
	old := lookupGcloudProject
	lookupGcloudProject = func() string { return "from-gcloud" }
	t.Cleanup(func() { lookupGcloudProject = old })

	res, err := Resolve(Config{Auth: AuthADC, Project: "from-flag"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Auth != AuthADC {
		t.Fatalf("auth = %q, want adc", res.Auth)
	}
	if res.Config.Backend != genai.BackendVertexAI {
		t.Fatalf("backend = %v, want BackendVertexAI", res.Config.Backend)
	}
	if res.Project != "from-flag" || res.Config.Project != "from-flag" {
		t.Fatalf("project = %q, want from-flag", res.Project)
	}
	if res.Location != "global" || res.Config.Location != "global" {
		t.Fatalf("location = %q, want global", res.Location)
	}
	if res.Config.APIKey != "" {
		t.Fatal("adc config should not set an API key")
	}
}

func TestResolveADCUsesEnvThenGcloud(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "from-env")
	old := lookupGcloudProject
	lookupGcloudProject = func() string { return "from-gcloud" }
	t.Cleanup(func() { lookupGcloudProject = old })

	res, err := Resolve(Config{Auth: AuthAuto})
	if err != nil {
		t.Fatal(err)
	}
	if res.Auth != AuthADC || res.Project != "from-env" {
		t.Fatalf("got auth=%s project=%s, want adc/from-env", res.Auth, res.Project)
	}

	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	res, err = Resolve(Config{Auth: AuthADC})
	if err != nil {
		t.Fatal(err)
	}
	if res.Project != "from-gcloud" {
		t.Fatalf("project = %q, want from-gcloud", res.Project)
	}
}

func TestResolveADCRequiresProject(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	old := lookupGcloudProject
	lookupGcloudProject = func() string { return "" }
	t.Cleanup(func() { lookupGcloudProject = old })
	_, err := Resolve(Config{Auth: AuthADC})
	if err == nil {
		t.Fatal("expected error when no project can be resolved")
	}
}

func TestResolveADCHonorsLocation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	res, err := Resolve(Config{Auth: AuthADC, Project: "p", Location: "us-central1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Location != "us-central1" {
		t.Fatalf("location = %q, want us-central1", res.Location)
	}
}

func TestResolveUnknownAuth(t *testing.T) {
	_, err := Resolve(Config{Auth: "oauth", APIKey: "x"})
	if err == nil {
		t.Fatal("expected unknown auth error")
	}
}

func TestNilClientMethods(t *testing.T) {
	var c *Client
	ctx := context.Background()
	if _, err := c.Decide(ctx, "", "prompt", nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Decide: %v", err)
	}
	if _, err := c.Summarize(ctx, "text"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Summarize: %v", err)
	}
	if _, err := c.Classify(ctx, "text"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Classify: %v", err)
	}
	if _, err := c.ConnectLive(ctx, nil); !errors.Is(err, ErrDisabled) {
		t.Fatalf("ConnectLive: %v", err)
	}
	if c.SDK() != nil || c.Auth() != "" {
		t.Fatal("SDK/Auth on nil client should be empty")
	}
	var s *LiveSession
	if err := s.SendText("hi"); !errors.Is(err, ErrDisabled) {
		t.Fatalf("SendText: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestDefaultModels(t *testing.T) {
	cfg := (Config{}).withDefaults()
	if cfg.DecisionModel != "gemini-decision-1" || cfg.FastModel != "gemini-3.5-flash-lite" || cfg.LiveModel != "gemini-3.8-live" {
		t.Fatalf("defaults: %+v", cfg)
	}
	if cfg.Timeout != 30*time.Second || cfg.Location != "global" || cfg.Auth != AuthAuto {
		t.Fatalf("defaults: %+v", cfg)
	}
}

func TestSmokeFlashLite(t *testing.T) {
	if APIKeyFromEnv() == "" {
		t.Skip("GEMINI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	c, err := New(ctx, Config{Auth: AuthAPIKey, FastModel: "gemini-3.5-flash-lite", Timeout: 30 * time.Second}, zerolog.Nop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	res, err := c.Summarize(ctx, "Say ok.")
	if err != nil {
		t.Fatalf("Summarize: %v", err)
	}
	if strings.TrimSpace(res.Text) == "" {
		t.Fatal("empty model response")
	}
}

func TestDecideHitsDecisionsEndpointNotGenerateContent(t *testing.T) {
	var hits []string
	var body map[string]any
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits = append(hits, r.Method+" "+r.URL.Path)
		if strings.Contains(r.URL.Path, "generateContent") {
			t.Errorf("decision call hit generateContent: %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"error":{"message":"generateContent should not be used"}}`, http.StatusNotFound)
			return
		}
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/decisions") {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("json body: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"answers": {
				"severity": {
					"type": "choice",
					"choice": "warning",
					"confidence": 0.81,
					"probabilities": {"info": 0.05, "warning": 0.81, "critical": 0.14}
				}
			},
			"usage": {"total_tokens": 12, "total_input_tokens": 10, "total_output_tokens": 0}
		}`))
	}))
	t.Cleanup(hs.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := New(ctx, Config{
		Auth:          AuthAPIKey,
		APIKey:        "test-key",
		DecisionModel: "gemini-decision-1",
		Timeout:       10 * time.Second,
		HTTPClient:    hs.Client(),
		BaseURL:       hs.URL,
	}, zerolog.Nop())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.DecisionsAvailable(); err != nil {
		t.Fatalf("DecisionsAvailable: %v", err)
	}

	res, err := c.Decide(ctx, "Score issues as info, warning, or critical.", "Score this issue about postgres.", nil)
	if err != nil {
		t.Fatalf("Decide: %v\nhits=%v", err, hits)
	}
	if len(hits) != 1 || hits[0] != "POST /v1beta/decisions" {
		t.Fatalf("hits = %v, want a single POST /v1beta/decisions", hits)
	}
	if body["model"] != "models/gemini-decision-1" {
		t.Fatalf("request model = %v", body["model"])
	}
	qs, _ := body["questions"].(map[string]any)
	if qs == nil {
		t.Fatalf("missing questions in %v", body)
	}
	sev, _ := qs["severity"].(map[string]any)
	if sev["type"] != "choice" {
		t.Fatalf("question type = %v, want choice", sev["type"])
	}
	if res == nil || string(res.JSON) == "" {
		t.Fatal("empty result")
	}
	var parsed struct {
		Severity    string  `json:"severity"`
		Reason      string  `json:"reason"`
		Probability float64 `json:"probability"`
	}
	if err := json.Unmarshal(res.JSON, &parsed); err != nil {
		t.Fatalf("result json %s: %v", res.JSON, err)
	}
	if parsed.Severity != "warning" || parsed.Probability != 0.81 {
		t.Fatalf("parsed = %+v", parsed)
	}
	if res.Model != "models/gemini-decision-1" {
		t.Fatalf("result model = %q", res.Model)
	}
}

func TestDecisionsUnavailableOnVertex(t *testing.T) {
	c := &Client{auth: AuthADC, sdk: &genai.Client{}, decisionsErr: fmt.Errorf("decisions API is not available on Vertex AI; gemini-decision-1 requires the Gemini Developer API (v1beta)")}
	if c.BackendName() != "Vertex AI" {
		t.Fatalf("backend = %q", c.BackendName())
	}
	if err := c.DecisionsAvailable(); err == nil || !strings.Contains(err.Error(), "Vertex AI") {
		t.Fatalf("DecisionsAvailable: %v", err)
	}
	if _, err := c.Decide(context.Background(), "sys", "prompt", nil); err == nil || !strings.Contains(err.Error(), "Vertex AI") {
		t.Fatalf("Decide should refuse Vertex without generateContent: %v", err)
	}
}

func TestDecisionModelName(t *testing.T) {
	if got := decisionModelName("gemini-decision-1"); got != "models/gemini-decision-1" {
		t.Fatalf("got %q", got)
	}
	if got := decisionModelName("models/gemini-decision-1"); got != "models/gemini-decision-1" {
		t.Fatalf("got %q", got)
	}
}
