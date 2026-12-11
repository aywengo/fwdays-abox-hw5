package usage

import (
	"fmt"
	"strconv"
	"strings"
)

// Limit is a set of caps for one model. Zero means unlimited.
type Limit struct {
	RPM            int     // requests per minute
	RPH            int     // requests per hour
	RPD            int     // requests per day
	TPM            int64   // tokens per minute (input+output+thinking, or total)
	TPH            int64   // tokens per hour
	TPD            int64   // tokens per day
	VoiceMinPerDay float64 // voice minutes per day
	CostPerDay     float64 // estimated USD per day; 0 = no per-model cost cap
}

// DefaultLimit is a conservative cap applied to every model unless
// overridden by --model-limit. 0 on a field after a parse means unlimited.
func DefaultLimit() Limit {
	return Limit{
		RPM:            20,
		RPH:            200,
		RPD:            500,
		TPM:            200_000,
		TPH:            1_000_000,
		TPD:            2_000_000,
		VoiceMinPerDay: 30,
	}
}

// Price is an estimated USD rate for a model (per 1M tokens, and per
// minute of voice audio). These are estimates, not billed amounts.
type Price struct {
	InputPer1M  float64
	OutputPer1M float64
	ThinkPer1M  float64
	AudioPerMin float64
}

// DefaultPrices is a small built-in estimate table. Unknown models use
// DefaultPrice. Override with --model-price.
func DefaultPrices() map[string]Price {
	flash := Price{InputPer1M: 0.15, OutputPer1M: 0.60, ThinkPer1M: 0.60, AudioPerMin: 0.01}
	lite := Price{InputPer1M: 0.05, OutputPer1M: 0.20, ThinkPer1M: 0.20}
	out := map[string]Price{}
	for _, name := range []string{
		"gemini-3-flash-preview", "gemini-3-flash", "gemini-3.8-flash",
		"gemini-2.5-flash", "gemini-decision-1", "gemini-3.8-live",
		"gemini-2.5-flash-live",
	} {
		out[name] = flash
	}
	out["gemini-3.5-flash-lite"] = lite
	out["gemini-2.5-flash-lite"] = lite
	return out
}

// DefaultPrice is the estimate used for a model not in the table.
func DefaultPrice() Price {
	return Price{InputPer1M: 0.15, OutputPer1M: 0.60, ThinkPer1M: 0.60, AudioPerMin: 0.01}
}

// ParseLimits parses repeatable --model-limit values of the form
// `name=rpm:10,tpm:200000,tpd:2000000,rpd:500,vpd:30,cpd:2`. The name
// "default" or "*" replaces the default applied to models without their
// own entry. Later flags for the same name override individual fields.
func ParseLimits(specs []string) (defaults Limit, perModel map[string]Limit, err error) {
	defaults = DefaultLimit()
	perModel = map[string]Limit{}
	for _, spec := range specs {
		name, fields, err := splitSpec(spec)
		if err != nil {
			return Limit{}, nil, fmt.Errorf("--model-limit: %w", err)
		}
		cur := defaults
		if name != "default" && name != "*" {
			if existing, ok := perModel[name]; ok {
				cur = existing
			}
		} else {
			cur = defaults
		}
		for k, v := range fields {
			if err := applyLimitField(&cur, k, v); err != nil {
				return Limit{}, nil, fmt.Errorf("--model-limit %s: %w", name, err)
			}
		}
		if name == "default" || name == "*" {
			defaults = cur
		} else {
			perModel[name] = cur
		}
	}
	return defaults, perModel, nil
}

// ParsePrices parses repeatable --model-price values of the form
// `name=in:0.15,out:0.60,think:0.60,audio_min:0.01` (USD per 1M tokens /
// per voice minute). Starts from DefaultPrices.
func ParsePrices(specs []string) (map[string]Price, error) {
	out := DefaultPrices()
	for _, spec := range specs {
		name, fields, err := splitSpec(spec)
		if err != nil {
			return nil, fmt.Errorf("--model-price: %w", err)
		}
		cur := DefaultPrice()
		if existing, ok := out[name]; ok {
			cur = existing
		}
		for k, v := range fields {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("--model-price %s: invalid %s=%s", name, k, v)
			}
			switch k {
			case "in", "input":
				cur.InputPer1M = n
			case "out", "output":
				cur.OutputPer1M = n
			case "think", "thinking":
				cur.ThinkPer1M = n
			case "audio_min", "audio", "voice_min", "vpm":
				cur.AudioPerMin = n
			default:
				return nil, fmt.Errorf("--model-price %s: unknown field %q (want in, out, think, audio_min)", name, k)
			}
		}
		out[name] = cur
	}
	return out, nil
}

func applyLimitField(lim *Limit, k, v string) error {
	switch k {
	case "rpm", "rph", "rpd":
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid %s=%s (must be an integer >= 0)", k, v)
		}
		switch k {
		case "rpm":
			lim.RPM = n
		case "rph":
			lim.RPH = n
		case "rpd":
			lim.RPD = n
		}
	case "tpm", "tph", "tpd":
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid %s=%s (must be an integer >= 0)", k, v)
		}
		switch k {
		case "tpm":
			lim.TPM = n
		case "tph":
			lim.TPH = n
		case "tpd":
			lim.TPD = n
		}
	case "vpd", "voice", "voice_min":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid %s=%s (must be >= 0)", k, v)
		}
		lim.VoiceMinPerDay = n
	case "cpd", "cost":
		n, err := strconv.ParseFloat(v, 64)
		if err != nil || n < 0 {
			return fmt.Errorf("invalid %s=%s (must be >= 0)", k, v)
		}
		lim.CostPerDay = n
	default:
		return fmt.Errorf("unknown field %q (want rpm, rph, rpd, tpm, tph, tpd, vpd, cpd)", k)
	}
	return nil
}

func splitSpec(spec string) (name string, fields map[string]string, err error) {
	spec = strings.TrimSpace(spec)
	name, rest, ok := strings.Cut(spec, "=")
	name = strings.TrimSpace(name)
	if !ok || name == "" || strings.TrimSpace(rest) == "" {
		return "", nil, fmt.Errorf("want name=key:value,... got %q", spec)
	}
	fields = map[string]string{}
	for _, part := range strings.Split(rest, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, ":")
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if !ok || k == "" || v == "" {
			return "", nil, fmt.Errorf("want key:value in %q", spec)
		}
		fields[k] = v
	}
	if len(fields) == 0 {
		return "", nil, fmt.Errorf("no fields in %q", spec)
	}
	return name, fields, nil
}

// ResolveLimit returns the cap for model, starting from defaults and
// overlaying a per-model entry when present.
func ResolveLimit(model string, defaults Limit, perModel map[string]Limit) Limit {
	if perModel != nil {
		if l, ok := perModel[model]; ok {
			return l
		}
	}
	return defaults
}

// ResolvePrice returns the estimate price for model.
func ResolvePrice(model string, prices map[string]Price) Price {
	if prices != nil {
		if p, ok := prices[model]; ok {
			return p
		}
	}
	return DefaultPrice()
}

// EstimateUSD estimates USD for a usage slice. Clearly an estimate.
func EstimateUSD(in, out, think int64, voiceMin float64, p Price) float64 {
	usd := float64(in)/1e6*p.InputPer1M + float64(out)/1e6*p.OutputPer1M
	if p.ThinkPer1M > 0 {
		usd += float64(think) / 1e6 * p.ThinkPer1M
	} else {
		usd += float64(think) / 1e6 * p.OutputPer1M
	}
	usd += voiceMin * p.AudioPerMin
	return usd
}
