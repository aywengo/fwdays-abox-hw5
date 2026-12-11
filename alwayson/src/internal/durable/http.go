package durable

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// Handler serves the on-demand side under /api/durable/:
//
//	POST /api/durable/rca       {"Subject":"...","Namespace":"..."}  start, answer with the first hypothesis
//	GET  /api/durable/rca/{id}  where the investigation is
//	POST /api/durable/watch/{id} {"Stop":true} or {"Every":60000000000}
//	POST /api/durable/reason    run the routine pass now
func (l *Leader) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/durable/rca", func(w http.ResponseWriter, r *http.Request) {
		var req RCARequest
		// A JSON body only: a web page cannot send one cross-origin without a preflight.
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		id, err := l.StartRCA(r.Context(), req)
		if err != nil {
			reply(w, statusFor(err), nil, err)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
		defer cancel()
		out := map[string]string{"id": id}
		if h, err := l.Hypothesis(ctx, id); err != nil {
			out["pending"] = err.Error()
		} else {
			out["hypothesis"] = h
		}
		reply(w, http.StatusAccepted, out, nil)
	})
	mux.HandleFunc("GET /api/durable/rca/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := l.Status(r.Context(), r.PathValue("id"))
		reply(w, statusFor(err), st, err)
	})
	mux.HandleFunc("POST /api/durable/watch/{id}", func(w http.ResponseWriter, r *http.Request) {
		var m WatchControl
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&m); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		err := l.ControlWatch(r.Context(), r.PathValue("id"), m)
		reply(w, statusFor(err), map[string]string{"state": "sent"}, err)
	})
	mux.HandleFunc("POST /api/durable/reason", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		err := l.Reason(r.Context())
		reply(w, statusFor(err), map[string]string{"state": "triggered"}, err)
	})
	// StatusInWorkflow ("status in 5 minutes" — Updatable Timer + Update + Query + Signal)
	mux.HandleFunc("POST /api/durable/status-in", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		var req struct {
			Delay     string `json:"delay"`
			Reason    string `json:"reason"`
			Namespace string `json:"namespace"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		id, st, err := l.StartStatusIn(r.Context(), StatusInRequest{
			DelayText: req.Delay,
			Reason:    req.Reason,
			Namespace: req.Namespace,
		})
		if err != nil {
			reply(w, statusFor(err), nil, err)
			return
		}
		reply(w, http.StatusAccepted, map[string]any{"id": id, "status": st}, nil)
	})
	mux.HandleFunc("GET /api/durable/status-in/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := l.QueryStatusIn(r.Context(), r.PathValue("id"))
		reply(w, statusFor(err), st, err)
	})
	mux.HandleFunc("POST /api/durable/status-in/{id}/reschedule", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		var body struct {
			Delay string `json:"delay"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&body); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		st, err := l.RescheduleStatusIn(r.Context(), r.PathValue("id"), RescheduleRequest{DelayText: body.Delay})
		reply(w, statusFor(err), st, err)
	})
	mux.HandleFunc("POST /api/durable/status-in/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		err := l.CancelStatusIn(r.Context(), r.PathValue("id"))
		reply(w, statusFor(err), map[string]string{"state": "cancelled"}, err)
	})

	// KafkaSRERemediationWorkflow (Parallel + Non-Retryable Gate + HITL Approval + Saga + Polling)
	mux.HandleFunc("POST /api/durable/kafka-sre", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		var raw struct {
			Subject         string            `json:"subject"`
			Namespace       string            `json:"namespace"`
			Object          string            `json:"object"`
			Application     string            `json:"application"`
			Container       string            `json:"container"`
			TargetImage     string            `json:"target_image"`
			ActionClass     string            `json:"action_class"`
			AuthorityLevel  string            `json:"authority_level"`
			KafkaConfig     map[string]string `json:"kafka_config"`
			ApprovalTimeout string            `json:"approval_timeout"`
			PollInterval    string            `json:"poll_interval"`
			PollAttempts    int               `json:"poll_attempts"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&raw); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		req := KafkaSRERequest{
			Subject:        raw.Subject,
			Namespace:      raw.Namespace,
			Object:         raw.Object,
			Application:    raw.Application,
			Container:      raw.Container,
			TargetImage:    raw.TargetImage,
			ActionClass:    raw.ActionClass,
			AuthorityLevel: raw.AuthorityLevel,
			KafkaConfig:    raw.KafkaConfig,
			PollAttempts:   raw.PollAttempts,
		}
		if raw.ApprovalTimeout != "" {
			d, err := time.ParseDuration(raw.ApprovalTimeout)
			if err != nil {
				reply(w, http.StatusBadRequest, nil, err)
				return
			}
			req.ApprovalTimeout = d
		}
		if raw.PollInterval != "" {
			d, err := time.ParseDuration(raw.PollInterval)
			if err != nil {
				reply(w, http.StatusBadRequest, nil, err)
				return
			}
			req.PollInterval = d
		}
		id, err := l.StartKafkaSRE(r.Context(), req)
		if err != nil {
			reply(w, statusFor(err), nil, err)
			return
		}
		reply(w, http.StatusAccepted, map[string]string{"id": id}, nil)
	})
	mux.HandleFunc("GET /api/durable/kafka-sre/{id}", func(w http.ResponseWriter, r *http.Request) {
		st, err := l.QueryKafkaSRE(r.Context(), r.PathValue("id"))
		reply(w, statusFor(err), st, err)
	})
	mux.HandleFunc("POST /api/durable/kafka-sre/{id}/decide", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			reply(w, http.StatusUnsupportedMediaType, nil, errors.New("Content-Type must be application/json"))
			return
		}
		var d KafkaSREDecision
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&d); err != nil {
			reply(w, http.StatusBadRequest, nil, err)
			return
		}
		st, err := l.DecideKafkaSRE(r.Context(), r.PathValue("id"), d)
		reply(w, statusFor(err), st, err)
	})
	return mux
}

func statusFor(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, ErrNotReady):
		return http.StatusServiceUnavailable
	default:
		return http.StatusBadRequest
	}
}

func reply(w http.ResponseWriter, code int, v any, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err != nil {
		v = map[string]string{"error": err.Error()}
	}
	_ = json.NewEncoder(w).Encode(v)
}
