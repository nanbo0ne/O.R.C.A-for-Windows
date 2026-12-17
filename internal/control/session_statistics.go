package control

import (
	"context"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/agent"
	"github.com/nanbo0ne/O.R.C.A-for-Windows/internal/event"
)

type sessionUsageRecorder struct {
	controller *Controller
	next       event.Sink
}

func (s *sessionUsageRecorder) Emit(e event.Event) {
	s.controller.RecordUsageEvent(e)
	if s.next != nil {
		s.next.Emit(e)
	}
}
func (s *sessionUsageRecorder) BindUsage(ctx context.Context) event.Sink {
	owner := agent.UsageSession(ctx)
	if owner == nil && s.controller.executor != nil {
		owner = s.controller.executor.Session()
	}
	return event.FuncSink(func(e event.Event) {
		if owner != nil {
			owner.RecordUsageEvent(e)
		}
		if s.next != nil {
			s.next.Emit(e)
		}
	})
}

// Clone built-in classifiers: controller rebuilds must not mutate a classifier
// still owned by the previous controller or accumulate chained recording sinks.
func (c *Controller) bindSessionUsage() {
	wrap := func(next event.Sink) event.Sink {
		return &sessionUsageRecorder{controller: c, next: next}
	}
	if classifier, ok := c.classifier.(*ProviderAutoPlanClassifier); ok && classifier != nil {
		copy := *classifier
		copy.usageSink = wrap(classifier.usageSink)
		c.classifier = &copy
	}
	if classifier, ok := c.riskClassifier.(*ProviderRiskClassifier); ok && classifier != nil {
		copy := *classifier
		copy.usageSink = wrap(classifier.usageSink)
		c.riskClassifier = &copy
	}
}
