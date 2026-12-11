package reflection

import (
	"context"
	"strconv"
	"strings"
	"time"
)

// MemoryPredictions reads predictions that other flows wrote to x-ray memory
// as notes with type=prediction (attrs: workspace, service, likelihood,
// horizon, prediction_id). It is read-only.
type MemoryPredictions struct {
	Mem   Memory
	Limit int
}

// Predictions implements PredictionSource.
func (m MemoryPredictions) Predictions(ctx context.Context, workspace string) ([]Prediction, error) {
	if m.Mem == nil {
		return nil, nil
	}
	limit := m.Limit
	if limit <= 0 {
		limit = 20
	}
	notes, err := m.Mem.SearchMemory(ctx, "prediction "+workspace, "type=prediction", limit)
	if err != nil {
		return nil, err
	}
	var out []Prediction
	for _, n := range notes {
		if !strings.EqualFold(n.Attrs["type"], "prediction") {
			continue
		}
		if ws := n.Attrs["workspace"]; ws != "" && ws != workspace {
			continue
		}
		p := Prediction{
			ID:        firstNonEmpty(n.Attrs["prediction_id"], n.QN),
			Workspace: workspace,
			Service:   firstNonEmpty(n.Attrs["service"], n.Attrs["about"]),
			Problem:   firstNonEmpty(n.Text, n.Title),
			Horizon:   n.Attrs["horizon"],
			Source:    "xray",
		}
		if f, err := strconv.ParseFloat(n.Attrs["likelihood"], 64); err == nil {
			p.Likelihood = f
		}
		if t, err := time.Parse(time.RFC3339, n.At); err == nil {
			p.At = t
		}
		if p.Problem != "" {
			out = append(out, p)
		}
	}
	return out, nil
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}
