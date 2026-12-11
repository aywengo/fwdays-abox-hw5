// Package controller watches Kubernetes Events via a shared informer.
//
// Only events.k8s.io/v1 Events are registered. That API is the current
// (non-deprecated) Event type; core/v1 Event is not watched.
package controller

import (
	"context"
	"fmt"
	"time"

	"github.com/rs/zerolog"
	eventsv1 "k8s.io/api/events/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/triageagent-dev/alwayson/internal/gemini"
	mcpclient "github.com/triageagent-dev/alwayson/internal/mcp/client"
	"github.com/triageagent-dev/alwayson/internal/observe"
)

// Options configure the Event informer and log filtering.
type Options struct {
	// Namespace restricts the watch. Empty means all namespaces.
	Namespace string
	// Resync is the informer resync period. Zero disables periodic resync.
	Resync time.Duration
	// SkipInfo drops events that would be logged at info (Normal adds).
	// Warning events and Normal update/delete (debug) are unaffected.
	SkipInfo bool
	// Dedup collapses repeated Events that share type, reason, involved
	// object, note, and reporting controller over DedupWindow.
	Dedup bool
	// DedupWindow is the aggregation window. Zero means 5 minutes.
	DedupWindow time.Duration
	// DedupMaxKeys bounds tracked keys. Zero means 10000.
	DedupMaxKeys int
	// Clock is used for dedup windows. Nil uses the real wall clock.
	Clock Clock
	// Gemini is the optional Gemini client. Nil when --gemini is off.
	// Event handlers do not call it yet.
	Gemini *gemini.Client
	// WarningHandler is invoked for Warning events that are first occurrences
	// of a dedup key, or dedup summaries, after they are logged. It must not
	// block; implementations enqueue work and return. Nil disables the pipeline.
	WarningHandler WarningHandler
	// MCP is the optional manager for upstream MCP servers. Nil when no
	// --mcp-server is configured (or none connected).
	MCP *mcpclient.Manager
	// Events is an optional buffer of Warning events for the get_events tool.
	Events *observe.EventBuffer
}

// WarningHandler receives Warning events after they are logged (first
// occurrence or a dedup summary, never suppressed repeats or deletes).
type WarningHandler interface {
	HandleWarning(s Summary)
}

// EventAnalyzer is kept as an alias of WarningHandler for older call sites.
type EventAnalyzer = WarningHandler

// Controller runs a SharedInformerFactory informer for events.k8s.io/v1
// Events and logs add/update/delete notifications. It is workqueue-free
// today; handlers are kept on the Controller so a queue can be added later.
type Controller struct {
	client   kubernetes.Interface
	factory  informers.SharedInformerFactory
	informer cache.SharedIndexInformer
	log      zerolog.Logger
	skipInfo bool
	deduper  *deduper
	gemini   *gemini.Client
	handler  WarningHandler
	mcp      *mcpclient.Manager
	events   *observe.EventBuffer
	clock    Clock
}

// New builds a controller that watches only events.k8s.io/v1 Events.
func New(client kubernetes.Interface, opts Options, log zerolog.Logger) *Controller {
	var factoryOpts []informers.SharedInformerOption
	if opts.Namespace != "" {
		factoryOpts = append(factoryOpts, informers.WithNamespace(opts.Namespace))
	}
	factory := informers.NewSharedInformerFactoryWithOptions(client, opts.Resync, factoryOpts...)

	c := &Controller{
		client:   client,
		factory:  factory,
		informer: factory.Events().V1().Events().Informer(),
		log:      log.With().Str("controller", "events").Logger(),
		skipInfo: opts.SkipInfo,
		gemini:   opts.Gemini,
		handler:  opts.WarningHandler,
		mcp:      opts.MCP,
		events:   opts.Events,
		clock:    opts.Clock,
	}
	if c.clock == nil {
		c.clock = realClock{}
	}
	if opts.Dedup {
		c.deduper = newDeduper(opts.Clock, opts.DedupWindow, opts.DedupMaxKeys)
	}
	_, _ = c.informer.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    c.onAdd,
		UpdateFunc: c.onUpdate,
		DeleteFunc: c.onDelete,
	})
	return c
}

// Start starts the informer factory and blocks until the Event cache has
// synced or ctx is cancelled. When dedup is enabled, a sweep goroutine
// runs until ctx is done.
func (c *Controller) Start(ctx context.Context) error {
	c.factory.Start(ctx.Done())
	if ok := cache.WaitForCacheSync(ctx.Done(), c.informer.HasSynced); !ok {
		return fmt.Errorf("timed out waiting for events.k8s.io/v1 informer cache to sync")
	}
	c.log.Info().Msg("event cache synced, watching events.k8s.io/v1")
	if c.deduper != nil {
		go c.sweepLoop(ctx)
	}
	return nil
}

// Run starts the informer, waits for cache sync, then blocks until ctx is
// cancelled (SIGINT/SIGTERM in main), flushes pending dedup summaries, and
// shuts the factory down.
func (c *Controller) Run(ctx context.Context) error {
	if err := c.Start(ctx); err != nil {
		return err
	}
	<-ctx.Done()
	c.log.Info().Msg("shutdown requested")
	c.flushDedup()
	c.factory.Shutdown()
	return nil
}

func (c *Controller) sweepLoop(ctx context.Context) {
	interval := c.deduper.window / 2
	if interval < time.Second {
		interval = time.Second
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.emitAll(c.deduper.sweep())
		}
	}
}

func (c *Controller) flushDedup() {
	if c.deduper == nil {
		return
	}
	c.emitAll(c.deduper.flush())
}

func (c *Controller) onAdd(obj interface{}) {
	ev, ok := eventFromObj(obj)
	if !ok {
		c.log.Debug().Str("type", fmt.Sprintf("%T", obj)).Msg("ignoring unexpected add object")
		return
	}
	c.logEvent("add", ev)
}

func (c *Controller) onUpdate(_, newObj interface{}) {
	ev, ok := eventFromObj(newObj)
	if !ok {
		c.log.Debug().Str("type", fmt.Sprintf("%T", newObj)).Msg("ignoring unexpected update object")
		return
	}
	c.logEvent("update", ev)
}

func (c *Controller) onDelete(obj interface{}) {
	ev, ok := eventFromObj(obj)
	if !ok {
		c.log.Debug().Str("type", fmt.Sprintf("%T", obj)).Msg("ignoring unexpected delete object")
		return
	}
	c.logEvent("delete", ev)
}

func (c *Controller) logEvent(op string, ev *eventsv1.Event) {
	s := Summarize(op, ev)
	if !shouldLog(s, c.skipInfo) {
		return
	}
	if c.deduper == nil {
		c.emit(logRecord{kind: recordEvent, summary: s})
		return
	}
	if s.Op == "delete" {
		c.emitAll(c.deduper.flushKey(s))
		c.emit(logRecord{kind: recordEvent, summary: s})
		return
	}
	c.emitAll(c.deduper.observe(s))
}

func (c *Controller) emitAll(recs []logRecord) {
	for _, rec := range recs {
		c.emit(rec)
	}
}

func (c *Controller) emit(rec logRecord) {
	s := rec.summary
	event := c.log.WithLevel(levelFor(s)).
		Str("op", s.Op).
		Str("type", s.Type).
		Str("reason", s.Reason).
		Str("action", s.Action).
		Str("reportingController", s.ReportingController).
		Str("event.namespace", s.EventNamespace).
		Str("event.name", s.EventName).
		Str("involved.kind", s.InvolvedKind).
		Str("involved.namespace", s.InvolvedNamespace).
		Str("involved.name", s.InvolvedName).
		Int32("count", s.Count).
		Str("note", s.Message)
	if rec.kind == recordSummary {
		event.
			Int("repeats", rec.repeats).
			Time("first_seen", rec.firstSeen).
			Time("last_seen", rec.lastSeen).
			Msg("event repeats")
		c.recordEvent(rec)
		c.notifyWarning(s, rec.kind)
		return
	}
	event.Msg(msgOrDefault(s.Message))
	c.recordEvent(rec)
	c.notifyWarning(s, rec.kind)
}

func (c *Controller) notifyWarning(s Summary, kind string) {
	if c.handler == nil {
		return
	}
	if s.Type != "Warning" || s.Op == "delete" {
		return
	}
	if kind != recordEvent && kind != recordSummary {
		return
	}
	c.handler.HandleWarning(s)
}

func (c *Controller) recordEvent(rec logRecord) {
	if c == nil || c.events == nil {
		return
	}
	s := rec.summary
	if s.Type != "Warning" || s.Op == "delete" {
		return
	}
	now := c.clock.Now()
	first, last := rec.firstSeen, rec.lastSeen
	if first.IsZero() {
		first = now
	}
	if last.IsZero() {
		last = now
	}
	c.events.Record(observe.EventRecord{
		EventName:           s.EventName,
		EventUID:            s.EventUID,
		EventNamespace:      s.EventNamespace,
		Type:                s.Type,
		Reason:              s.Reason,
		Message:             s.Message,
		InvolvedKind:        s.InvolvedKind,
		InvolvedNamespace:   s.InvolvedNamespace,
		InvolvedName:        s.InvolvedName,
		ReportingController: s.ReportingController,
		Count:               s.Count,
		FirstSeen:           first,
		LastSeen:            last,
	})
}

// shouldLog reports whether an event should be written. skipInfo drops only
// events whose decided level is info (Normal adds). Warning events and
// Normal update/delete (debug) are unaffected and still follow --log-level.
// Skipped events are not tracked by the deduper.
func shouldLog(s Summary, skipInfo bool) bool {
	if skipInfo && levelFor(s) == zerolog.InfoLevel {
		return false
	}
	return true
}

// levelFor maps Kubernetes Event types onto zerolog levels:
// Warning -> warn, Normal add -> info, Normal update/delete -> debug.
func levelFor(s Summary) zerolog.Level {
	if s.Type == "Warning" {
		return zerolog.WarnLevel
	}
	if s.Op == "add" {
		return zerolog.InfoLevel
	}
	return zerolog.DebugLevel
}

func msgOrDefault(note string) string {
	if note != "" {
		return note
	}
	return "event"
}
