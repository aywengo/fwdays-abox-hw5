package usage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/triageagent-dev/alwayson/internal/xray"
)

const (
	usageType    = "usage"
	usageKeyPref = "usage:"
)

// Memory is the x-ray surface the tracker needs (*xray.Client).
type Memory interface {
	Remember(ctx context.Context, text, title, typ, about, ttl string, extra map[string]string) error
	SearchMemory(ctx context.Context, query, attr string, limit int) ([]xray.Note, error)
}

func memoryKey(model, date string) string {
	return usageKeyPref + model + ":" + date
}

// Load restores today's (and, if present, yesterday's hour-adjacent) usage
// buckets from x-ray memory. Minute windows are not loaded. A memory error
// is returned but leaves in-memory counters usable.
func (t *Tracker) Load(ctx context.Context) error {
	if t == nil || t.cfg.Memory == nil {
		return nil
	}
	now := t.now()
	today := dateString(now)
	yesterday := dateString(now.AddDate(0, 0, -1))
	notes, err := t.cfg.Memory.SearchMemory(ctx, "usage", "type="+usageType, 100)
	if err != nil {
		t.cfg.Log.Warn().Err(err).Str("component", "usage").Msg("usage load from x-ray failed; starting with in-memory counts only")
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	loaded := 0
	for _, n := range notes {
		if n.Attrs != nil {
			if ws := strings.TrimSpace(n.Attrs["workspace"]); ws != "" && ws != t.cfg.Workspace {
				continue
			}
		}
		b, ok := parseDayNote(n)
		if !ok {
			continue
		}
		if b.Date != today && b.Date != yesterday {
			continue
		}
		k := dayKey(b.Model, b.Date)
		t.days[k] = b
		// Totals: include today's restored counts so the UI isn't empty
		// after a restart. "since start" here means since process start
		// plus today's restored day.
		if b.Date == today {
			tot := t.totals[b.Model]
			tot.add(b.All)
			t.totals[b.Model] = tot
			for comp, c := range b.Components {
				ck := b.Model + "\x00" + comp
				ct := t.totals[ck]
				ct.add(c)
				t.totals[ck] = ct
			}
		}
		loaded++
	}
	t.cfg.Log.Info().Str("component", "usage").Int("buckets", loaded).Str("workspace", t.cfg.Workspace).Msg("loaded usage buckets from x-ray memory")
	return nil
}

// Flush writes dirty daily buckets to x-ray memory using Remember's
// lookup-before-save dedup (replace, then forget the old qn only after the
// new remember succeeds). A failure leaves dirty flags set so the next
// interval retries. In-memory counting continues either way.
func (t *Tracker) Flush(ctx context.Context) error {
	if t == nil || t.cfg.Memory == nil {
		return nil
	}
	t.mu.Lock()
	keys := make([]string, 0, len(t.dirty))
	for k, d := range t.dirty {
		if d {
			keys = append(keys, k)
		}
	}
	t.mu.Unlock()
	if len(keys) == 0 {
		return nil
	}
	var first error
	for _, k := range keys {
		t.mu.Lock()
		b := t.days[k]
		t.mu.Unlock()
		if b == nil {
			t.mu.Lock()
			delete(t.dirty, k)
			t.mu.Unlock()
			continue
		}
		if err := t.writeDay(ctx, b); err != nil {
			t.cfg.Log.Warn().Err(err).Str("component", "usage").Str("model", b.Model).Str("date", b.Date).Msg("usage flush failed; will retry")
			if first == nil {
				first = err
			}
			continue
		}
		t.mu.Lock()
		delete(t.dirty, k)
		t.mu.Unlock()
	}
	return first
}

// Start periodically flushes dirty buckets and flushes once more when ctx
// is cancelled (shutdown).
func (t *Tracker) Start(ctx context.Context) {
	if t == nil {
		return
	}
	every := t.cfg.FlushEvery
	if every <= 0 {
		every = defaultFlush
	}
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				fctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				if err := t.Flush(fctx); err != nil {
					t.cfg.Log.Warn().Err(err).Str("component", "usage").Msg("usage flush on shutdown failed")
				}
				cancel()
				return
			case <-tick.C:
				fctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_ = t.Flush(fctx)
				cancel()
			}
		}
	}()
}

func (t *Tracker) writeDay(ctx context.Context, b *dayBucket) error {
	body, hash, err := encodeDay(b)
	if err != nil {
		return err
	}
	title := "usage " + b.Model + " " + b.Date
	extra := map[string]string{
		"workspace":      t.cfg.Workspace,
		"memory_key":     memoryKey(b.Model, b.Date),
		"model":          b.Model,
		"date":           b.Date,
		"statement_hash": hash,
	}
	return t.cfg.Memory.Remember(ctx, body, title, usageType, b.Model, t.cfg.TTL, extra)
}

func encodeDay(b *dayBucket) (text, hash string, err error) {
	hours := map[string]Counts{}
	for h, c := range b.Hours {
		hours[fmt.Sprintf("%02d", h)] = c
	}
	payload := dayBucketJSON{Model: b.Model, Date: b.Date, All: b.All, Components: b.Components, Hours: hours}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", "", err
	}
	sum := sha256.Sum256(raw)
	return string(raw), hex.EncodeToString(sum[:]), nil
}

func parseDayNote(n xray.Note) (*dayBucket, bool) {
	text := strings.TrimSpace(n.Text)
	if text == "" {
		return nil, false
	}
	var p dayBucketJSON
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		return nil, false
	}
	if p.Model == "" || p.Date == "" {
		if n.Attrs != nil {
			if p.Model == "" {
				p.Model = n.Attrs["model"]
			}
			if p.Date == "" {
				p.Date = n.Attrs["date"]
			}
		}
	}
	if (p.Model == "" || p.Date == "") && n.Attrs != nil {
		k := n.Attrs["memory_key"]
		if rest, ok := strings.CutPrefix(k, usageKeyPref); ok {
			if i := strings.LastIndex(rest, ":"); i > 0 {
				if p.Model == "" {
					p.Model = rest[:i]
				}
				if p.Date == "" {
					p.Date = rest[i+1:]
				}
			}
		}
	}
	if p.Model == "" || p.Date == "" {
		return nil, false
	}
	hours := map[int]Counts{}
	for k, c := range p.Hours {
		h, err := strconv.Atoi(k)
		if err != nil || h < 0 || h > 23 {
			continue
		}
		hours[h] = c
	}
	comps := p.Components
	if comps == nil {
		comps = map[string]Counts{}
	}
	return &dayBucket{Model: p.Model, Date: p.Date, All: p.All, Components: comps, Hours: hours}, true
}
