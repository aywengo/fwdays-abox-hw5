package controller

import (
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/client-go/tools/cache"
)

// Summary is a flattened view of an events.k8s.io/v1 Event used for logging
// and tests. Count prefers Event.Series.Count and falls back to the
// deprecated core/v1 compatibility field.
type Summary struct {
	Op                  string
	Type                string
	Reason              string
	Message             string
	Action              string
	ReportingController string
	EventNamespace      string
	EventName           string
	EventUID            string
	InvolvedKind        string
	InvolvedNamespace   string
	InvolvedName        string
	Count               int32
}

// Summarize extracts log fields from an events.k8s.io/v1 Event.
func Summarize(op string, ev *eventsv1.Event) Summary {
	s := Summary{
		Op:                  op,
		Type:                ev.Type,
		Reason:              ev.Reason,
		Message:             ev.Note,
		Action:              ev.Action,
		ReportingController: ev.ReportingController,
		EventNamespace:      ev.Namespace,
		EventName:           ev.Name,
		EventUID:            string(ev.UID),
		InvolvedKind:        ev.Regarding.Kind,
		InvolvedNamespace:   ev.Regarding.Namespace,
		InvolvedName:        ev.Regarding.Name,
	}
	if ev.Series != nil {
		s.Count = ev.Series.Count
	} else {
		s.Count = ev.DeprecatedCount
	}
	return s
}

func eventFromObj(obj interface{}) (*eventsv1.Event, bool) {
	if ev, ok := obj.(*eventsv1.Event); ok {
		return ev, true
	}
	tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
	if !ok {
		return nil, false
	}
	ev, ok := tombstone.Obj.(*eventsv1.Event)
	return ev, ok
}
