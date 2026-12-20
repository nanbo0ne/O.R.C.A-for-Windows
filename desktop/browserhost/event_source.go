package browserhost

import "context"

type taskIDKey struct{}

type taskBinding struct {
	id   string
	done <-chan struct{}
}

// WithTaskID binds native operations to the service's task, not a page or
// model-supplied action. Wrap the cancellable task root BEFORE deriving
// per-operation timeouts. Only its Done channel survives native dispatch.
func WithTaskID(ctx context.Context, taskID string) context.Context {
	return context.WithValue(ctx, taskIDKey{}, taskBinding{id: taskID, done: ctx.Done()})
}

// TaskIDFromContext returns the task lease, or "" for ordinary UI commands.
func TaskIDFromContext(ctx context.Context) string {
	task, _ := ctx.Value(taskIDKey{}).(taskBinding)
	return task.id
}

// NavigationEventGuard is the source-aware alternative to SetNavigationGuard.
// A stale request must not cancel, or inherit approval from, a newer task.
type NavigationEventGuard interface {
	SetNavigationEventGuard(func(Event) bool)
}
