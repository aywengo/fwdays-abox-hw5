package issue

// ChangeKind is a status or severity mutation that should start a reflection pass.
type ChangeKind string

const (
	ChangeOpened   ChangeKind = "open"
	ChangeClosed   ChangeKind = "close"
	ChangeMerged   ChangeKind = "merge"
	ChangeSeverity ChangeKind = "severity"
)

// ChangeEvent is emitted by the store after a status or severity change.
type ChangeEvent struct {
	Workspace string
	IssueIDs  []string
	Kind      ChangeKind
	Severity  Severity // new or current severity
	From, To  Severity // set for ChangeSeverity
}

// ChangeFunc is called after the store lock is released.
type ChangeFunc func(ChangeEvent)

// BypassesGap reports whether this change should skip the early-pass gap:
// a newly opened warning/critical issue, or a severity rise to warning/critical.
func (e ChangeEvent) BypassesGap() bool {
	switch e.Kind {
	case ChangeOpened:
		return IsHigh(e.Severity)
	case ChangeSeverity:
		return IsHigh(e.To) && Rank(e.To) > Rank(e.From)
	default:
		return false
	}
}
