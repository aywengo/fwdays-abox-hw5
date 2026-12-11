package filter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultLimit = 50
	MaxLimit     = 1000
	StatusOpen   = "open"
	StatusClosed = "closed"
	StatusAny    = "any"
)

// Strings is a list of exact values. It unmarshals from a JSON string
// (optionally comma-separated) or a JSON array of strings.
type Strings []string

func (s *Strings) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*s = nil
		return nil
	}
	if b[0] == '[' {
		var arr []string
		if err := json.Unmarshal(b, &arr); err != nil {
			return err
		}
		*s = splitAll(arr)
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*s = splitCSV(one)
	return nil
}

func (s Strings) Values() []string { return []string(s) }

func splitCSV(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if !strings.Contains(s, ",") {
		return []string{s}
	}
	return splitAll(strings.Split(s, ","))
}

func splitAll(in []string) []string {
	var out []string
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Error is a user-facing validation error for tool arguments.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

func fail(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}

// SortKey is one "field:order" term.
type SortKey struct {
	Field string
	Desc  bool
}

// Query is the parsed, composable list filter (AND across fields, OR within a list).
type Query struct {
	Status        []string
	Service       []string
	Team          []string
	Domain        []string
	Severity      []string
	Namespace     []string
	Reason        []string
	Kind          []string
	Outcome       []string
	MinSeverity   string
	Tiers         []int
	MinTier       *int
	MaxTier       *int
	Since         time.Time
	Until         time.Time // inclusive when set from since/until; exclusive when set from date end (see UntilExclusive)
	UntilExcl     bool
	TimeField     string
	MinBlast      *float64
	MaxBlast      *float64
	HasOpenIssues *bool
	Sort          []SortKey
	Limit         int
	Offset        int
	Fields        []string
}

// HasStatusFilter reports whether status should be applied (not any / all).
func (q Query) HasStatusFilter() bool { return len(q.Status) > 0 }

// AcceptsStatus reports whether a record status matches. Empty record status is open.
func (q Query) AcceptsStatus(status string) bool {
	if !q.HasStatusFilter() {
		return true
	}
	got := NormalizeStatus(status)
	for _, want := range q.Status {
		if got == want {
			return true
		}
	}
	return false
}

// NormalizeStatus maps empty to open.
func NormalizeStatus(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == StatusOpen {
		return StatusOpen
	}
	return s
}

// ParseStatus parses open|closed|any (list = OR). defaultOpen uses open when omitted.
func ParseStatus(raw Strings, defaultOpen bool) ([]string, error) {
	vals := raw.Values()
	if len(vals) == 0 {
		if defaultOpen {
			return []string{StatusOpen}, nil
		}
		return nil, nil
	}
	var out []string
	seenAny := false
	for _, v := range vals {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case StatusAny:
			seenAny = true
		case StatusOpen:
			out = append(out, StatusOpen)
		case StatusClosed:
			out = append(out, StatusClosed)
		default:
			return nil, fail("invalid status %q (want open, closed, or any)", v)
		}
	}
	if seenAny {
		return nil, nil
	}
	return unique(out), nil
}

// ParseSeverities lowercases and checks each value. min is optional.
func ParseSeverities(list Strings, min string) (sev []string, minSev string, err error) {
	for _, v := range list.Values() {
		n, ok := normSeverity(v)
		if !ok {
			return nil, "", fail("invalid severity %q (want info, warning, or critical)", v)
		}
		sev = append(sev, n)
	}
	min = strings.TrimSpace(min)
	if min != "" {
		n, ok := normSeverity(min)
		if !ok {
			return nil, "", fail("invalid min_severity %q (want info, warning, or critical)", min)
		}
		minSev = n
	}
	return unique(sev), minSev, nil
}

func normSeverity(s string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "info":
		return "info", true
	case "warning", "warn":
		return "warning", true
	case "critical", "crit":
		return "critical", true
	default:
		return "", false
	}
}

// SeverityRank is info=0, warning=1, critical=2.
func SeverityRank(s string) int {
	n, _ := normSeverity(s)
	switch n {
	case "warning":
		return 1
	case "critical":
		return 2
	default:
		return 0
	}
}

// ParseTiers parses a list of exact tiers plus optional min/max bounds.
func ParseTiers(list Strings, min, max *int) ([]int, *int, *int, error) {
	var tiers []int
	for _, v := range list.Values() {
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return nil, nil, nil, fail("invalid tier %q (want an integer)", v)
		}
		tiers = append(tiers, n)
	}
	if min != nil && max != nil && *min > *max {
		return nil, nil, nil, fail("invalid min_tier %d > max_tier %d", *min, *max)
	}
	return tiers, min, max, nil
}

// ParseBlast checks an optional inclusive range.
func ParseBlast(min, max *float64) (*float64, *float64, error) {
	if min != nil && max != nil && *min > *max {
		return nil, nil, fail("invalid min_blast_radius %v > max_blast_radius %v", *min, *max)
	}
	return min, max, nil
}

// ParseTimeWindow parses since/until (RFC3339 or relative duration), date
// (YYYY-MM-DD in tz), and time_field. Relative since/until are now-duration
// (for example since=15m means the last 15 minutes). date means that whole
// local day; it is intersected with since/until when both are set. tz defaults
// to loc (the controller's local zone when loc is nil).
func ParseTimeWindow(since, until, date, tz, timeField string, now time.Time, loc *time.Location, allowed []string, defField string) (q Query, err error) {
	loc, err = LoadTZ(tz, loc)
	if err != nil {
		return Query{}, err
	}
	if now.IsZero() {
		now = time.Now().In(loc)
	} else {
		now = now.In(loc)
	}
	field, err := ParseTimeField(timeField, allowed, defField)
	if err != nil {
		return Query{}, err
	}
	q.TimeField = field

	var dateStart, dateEnd, sinceT, untilT time.Time
	hasDate, hasSince, hasUntil := false, false, false
	if d := strings.TrimSpace(date); d != "" {
		day, perr := time.ParseInLocation("2006-01-02", d, loc)
		if perr != nil {
			return Query{}, fail("invalid date %q (want YYYY-MM-DD)", date)
		}
		dateStart, dateEnd, hasDate = day, day.Add(24*time.Hour), true
	}
	if s := strings.TrimSpace(since); s != "" {
		t, perr := ParseTimePoint(s, now, loc)
		if perr != nil {
			return Query{}, fail("invalid since %q (want RFC3339 or a duration like 15m, 24h, or 7d)", since)
		}
		sinceT, hasSince = t, true
	}
	if u := strings.TrimSpace(until); u != "" {
		t, perr := ParseTimePoint(u, now, loc)
		if perr != nil {
			return Query{}, fail("invalid until %q (want RFC3339 or a duration like 15m, 24h, or 7d)", until)
		}
		untilT, hasUntil = t, true
	}
	start, end := time.Time{}, time.Time{}
	endExcl := false
	if hasDate {
		start, end, endExcl = dateStart, dateEnd, true
	}
	if hasSince && (start.IsZero() || sinceT.After(start)) {
		start = sinceT
	}
	if hasUntil {
		if end.IsZero() {
			end, endExcl = untilT, false
		} else if untilT.Before(end) {
			end, endExcl = untilT, false
		}
	}
	if !start.IsZero() && !end.IsZero() {
		if endExcl && !start.Before(end) {
			return Query{}, fail("invalid time range: since %s is not before until %s", start.Format(time.RFC3339), end.Format(time.RFC3339))
		}
		if !endExcl && start.After(end) {
			return Query{}, fail("invalid time range: since %s is after until %s", start.Format(time.RFC3339), end.Format(time.RFC3339))
		}
	}
	q.Since, q.Until, q.UntilExcl = start, end, endExcl
	return q, nil
}

// LoadTZ loads an IANA name, or loc / time.Local when tz is empty.
func LoadTZ(tz string, loc *time.Location) (*time.Location, error) {
	tz = strings.TrimSpace(tz)
	if tz == "" {
		if loc != nil {
			return loc, nil
		}
		return time.Local, nil
	}
	l, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fail("invalid tz %q (want an IANA name like Europe/London or UTC)", tz)
	}
	return l, nil
}

// ParseTimeField checks time_field against allowed values.
func ParseTimeField(field string, allowed []string, def string) (string, error) {
	field = strings.ToLower(strings.TrimSpace(field))
	if field == "" {
		return def, nil
	}
	for _, a := range allowed {
		if field == a {
			return field, nil
		}
	}
	return "", fail("invalid time_field %q (want %s)", field, strings.Join(allowed, ", "))
}

// ParseTimePoint accepts RFC3339 / RFC3339Nano or a relative duration from now.
func ParseTimePoint(s string, now time.Time, loc *time.Location) (time.Time, error) {
	s = strings.TrimSpace(s)
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, nil
	}
	d, ok := ParseDuration(s)
	if !ok {
		return time.Time{}, fmt.Errorf("not a time")
	}
	return now.Add(-d), nil
}

// ParseDuration accepts Go durations plus day (d) and week (w) units.
func ParseDuration(s string) (time.Duration, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	var total time.Duration
	rest := s
	for rest != "" {
		i := 0
		if rest[0] == '-' || rest[0] == '+' {
			i = 1
		}
		for i < len(rest) && (rest[i] == '.' || (rest[i] >= '0' && rest[i] <= '9')) {
			i++
		}
		if i == 0 || i == len(rest) {
			return 0, false
		}
		num, unit := rest[:i], ""
		j := i
		for j < len(rest) && rest[j] >= 'a' && rest[j] <= 'z' {
			j++
		}
		unit = rest[i:j]
		rest = rest[j:]
		n, err := strconv.ParseFloat(strings.TrimPrefix(strings.TrimPrefix(num, "+"), ""), 64)
		if err != nil {
			return 0, false
		}
		if strings.HasPrefix(num, "-") {
			n = -n
		}
		var d time.Duration
		switch unit {
		case "d":
			d = time.Duration(n * float64(24*time.Hour))
		case "w":
			d = time.Duration(n * float64(7*24*time.Hour))
		default:
			part, err := time.ParseDuration(num + unit)
			if err != nil {
				return 0, false
			}
			d = part
		}
		total += d
	}
	return total, true
}

// InList reports an exact string match against want (empty want = pass).
func InList(have string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for _, w := range want {
		if have == w {
			return true
		}
	}
	return false
}

// InListFold is InList with case-insensitive comparison.
func InListFold(have string, want []string) bool {
	if len(want) == 0 {
		return true
	}
	h := strings.ToLower(have)
	for _, w := range want {
		if h == strings.ToLower(w) {
			return true
		}
	}
	return false
}

// AcceptsSeverity applies the severity list (OR) and min_severity (AND).
func (q Query) AcceptsSeverity(sev string) bool {
	if len(q.Severity) > 0 && !InListFold(sev, q.Severity) {
		return false
	}
	if q.MinSeverity != "" && SeverityRank(sev) < SeverityRank(q.MinSeverity) {
		return false
	}
	return true
}

// AcceptsTier applies exact tier list and/or min/max bounds. Unknown tier fails if any tier filter is set.
func (q Query) AcceptsTier(tier int, known bool) bool {
	if len(q.Tiers) == 0 && q.MinTier == nil && q.MaxTier == nil {
		return true
	}
	if !known {
		return false
	}
	if len(q.Tiers) > 0 {
		ok := false
		for _, t := range q.Tiers {
			if t == tier {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if q.MinTier != nil && tier < *q.MinTier {
		return false
	}
	if q.MaxTier != nil && tier > *q.MaxTier {
		return false
	}
	return true
}

// AcceptsBlast applies an inclusive blast range. Unknown blast fails if a range is set.
func (q Query) AcceptsBlast(blast float64, known bool) bool {
	if q.MinBlast == nil && q.MaxBlast == nil {
		return true
	}
	if !known {
		return false
	}
	if q.MinBlast != nil && blast < *q.MinBlast {
		return false
	}
	if q.MaxBlast != nil && blast > *q.MaxBlast {
		return false
	}
	return true
}

// AcceptsTime applies the parsed window to ts. A zero ts fails if a window is set.
func (q Query) AcceptsTime(ts time.Time) bool {
	if q.Since.IsZero() && q.Until.IsZero() {
		return true
	}
	if ts.IsZero() {
		return false
	}
	if !q.Since.IsZero() && ts.Before(q.Since) {
		return false
	}
	if !q.Until.IsZero() {
		if q.UntilExcl {
			if !ts.Before(q.Until) {
				return false
			}
		} else if ts.After(q.Until) {
			return false
		}
	}
	return true
}

// ParseSort parses "field:desc,other:asc". Default order is desc for the
// known descending fields, otherwise asc. allowed is the set of field names.
func ParseSort(raw string, allowed []string, def []SortKey) ([]SortKey, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return def, nil
	}
	allow := map[string]bool{}
	for _, a := range allowed {
		allow[a] = true
	}
	var keys []SortKey
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		field, order, ok := strings.Cut(part, ":")
		field = strings.ToLower(strings.TrimSpace(field))
		if !allow[field] {
			return nil, fail("invalid sort field %q (want %s)", field, strings.Join(allowed, ", "))
		}
		k := SortKey{Field: field, Desc: defaultDesc(field)}
		if ok {
			switch strings.ToLower(strings.TrimSpace(order)) {
			case "desc", "descending":
				k.Desc = true
			case "asc", "ascending":
				k.Desc = false
			default:
				return nil, fail("invalid sort order %q on %s (want asc or desc)", order, field)
			}
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return def, nil
	}
	return keys, nil
}

func defaultDesc(field string) bool {
	switch field {
	case "last_seen", "first_seen", "opened", "closed", "severity", "blast_radius", "count", "tier", "dependents", "open_issue_count", "last_looked_up":
		return true
	default:
		return false
	}
}

// ParseFields checks a projection list.
func ParseFields(raw Strings, allowed []string) ([]string, error) {
	vals := raw.Values()
	if len(vals) == 0 {
		return nil, nil
	}
	allow := map[string]bool{}
	for _, a := range allowed {
		allow[a] = true
	}
	var out []string
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if !allow[v] {
			return nil, fail("invalid fields item %q (want %s)", v, strings.Join(allowed, ", "))
		}
		out = append(out, v)
	}
	return out, nil
}

// ClampPage applies default/max limit and a non-negative offset.
func ClampPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultLimit
	}
	if limit > MaxLimit {
		limit = MaxLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

// Page slices in[offset:offset+limit] and returns total and next_offset (0 if none).
func Page[T any](in []T, limit, offset int) (out []T, total, next int) {
	limit, offset = ClampPage(limit, offset)
	total = len(in)
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	out = in[offset:end]
	if end < total {
		next = end
	}
	return out, total, next
}

// Project keeps only the named fields of a JSON-struct value.
func Project(v any, fields []string) (map[string]any, error) {
	if len(fields) == 0 {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var all map[string]any
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, f := range fields {
		if val, ok := all[f]; ok {
			out[f] = val
		} else {
			out[f] = nil
		}
	}
	return out, nil
}

// ProjectAll maps a slice through Project. If fields is empty, raw is returned as any.
func ProjectAll[T any](raw []T, fields []string) (any, error) {
	if len(fields) == 0 {
		if raw == nil {
			return []T{}, nil
		}
		return raw, nil
	}
	out := make([]map[string]any, 0, len(raw))
	for i := range raw {
		m, err := Project(raw[i], fields)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func unique(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// Less reports whether a should sort before b for the given keys.
// cmp(field) should return -1, 0, 1 like strings.Compare.
func Less(keys []SortKey, cmp func(field string) int) bool {
	for _, k := range keys {
		c := cmp(k.Field)
		if c == 0 {
			continue
		}
		if k.Desc {
			return c > 0
		}
		return c < 0
	}
	return false
}

// CmpString, CmpTime, CmpInt, CmpInt32 and CmpFloat are helpers for Less.
func CmpString(a, b string) int { return strings.Compare(a, b) }

func CmpTime(a, b time.Time) int {
	if a.Equal(b) {
		return 0
	}
	if a.Before(b) {
		return -1
	}
	return 1
}

func CmpInt(a, b int) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}

func CmpInt32(a, b int32) int { return CmpInt(int(a), int(b)) }

func CmpFloat(a, b float64) int {
	if a < b {
		return -1
	}
	if a > b {
		return 1
	}
	return 0
}
