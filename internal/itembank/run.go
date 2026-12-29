package itembank

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// stepTracker records which step a browser workflow is on, so a run that is cut
// off by its time limit can say where it stopped. It travels in the context so
// helpers deep in a workflow (login, recovery, polls) can name their step
// without every signature carrying it.
type stepTracker struct {
	mu   sync.Mutex
	step string
}

type stepTrackerKey struct{}

// withStepTracker returns ctx carrying a new tracker, and the tracker.
func withStepTracker(ctx context.Context) (context.Context, *stepTracker) {
	tracker := &stepTracker{}
	return context.WithValue(ctx, stepTrackerKey{}, tracker), tracker
}

// setStep names the step the workflow is starting. It does nothing when ctx has
// no tracker (a helper called outside a workflow).
func setStep(ctx context.Context, step string) {
	tracker, ok := ctx.Value(stepTrackerKey{}).(*stepTracker)
	if !ok {
		return
	}
	tracker.mu.Lock()
	tracker.step = step
	tracker.mu.Unlock()
}

// stepOf returns the step ctx's workflow is on ("" when it has no tracker).
func stepOf(ctx context.Context) string {
	tracker, ok := ctx.Value(stepTrackerKey{}).(*stepTracker)
	if !ok {
		return ""
	}
	return tracker.current()
}

func (s *stepTracker) current() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.step == "" {
		return "starting the browser"
	}
	return s.step
}

// ValidateTimeout rejects a negative run time limit. Zero means "no explicit
// limit": each workflow keeps its own automatic budget.
func ValidateTimeout(timeout time.Duration) error {
	if timeout < 0 {
		return fmt.Errorf("timeout must not be negative: %s", timeout)
	}
	return nil
}

// withRunTimeout bounds ctx (and so every browser context, poll and recovery
// derived from it) by timeout; zero leaves ctx unbounded.
func withRunTimeout(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, timeout)
}

// TimeoutError reports a run cut off by its explicit time limit. It names the
// step that was in progress and what the caller must check before retrying.
type TimeoutError struct {
	Timeout time.Duration
	Step    string
	// Advice says what state Canvas may be left in and what to do about it.
	Advice string
	Err    error
}

// Error implements error.
func (e *TimeoutError) Error() string {
	return fmt.Sprintf("timed out after %s (--timeout) while %s: %s (last error: %v)", e.Timeout, e.Step, e.Advice, e.Err)
}

// Unwrap returns the error the run ended with.
func (e *TimeoutError) Unwrap() error { return e.Err }

const (
	// importTimeoutAdvice is for a run that creates or fills a bank.
	importTimeoutAdvice = "the Item Bank may exist already, empty or only partly filled; check it with verify-bank before retrying (a retry can add duplicates or fail because the bank exists)"
	// quizTimeoutAdvice is for a run that builds a quiz.
	quizTimeoutAdvice = "the quiz may exist already with only some of its groups; open it in Canvas and check it before retrying; nothing was deleted"
	// readOnlyTimeoutAdvice is for a run that changes nothing in Canvas.
	readOnlyTimeoutAdvice = "nothing was changed in Canvas"
)

// finishRun turns an error of a run whose explicit time limit expired into a
// TimeoutError naming the step in progress. Any other outcome is returned
// unchanged.
func finishRun(ctx context.Context, tracker *stepTracker, timeout time.Duration, advice string, err error) error {
	if err == nil || timeout <= 0 || !deadlinePassed(ctx) {
		return err
	}
	return &TimeoutError{Timeout: timeout, Step: tracker.current(), Advice: advice, Err: err}
}

// deadlinePassed reports whether ctx's deadline has been reached. A working
// context with the same budget as the run can fail a moment before the run's own
// context records its expiry, so the clock is checked as well as ctx.Err.
func deadlinePassed(ctx context.Context) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && !time.Now().Before(deadline)
}
