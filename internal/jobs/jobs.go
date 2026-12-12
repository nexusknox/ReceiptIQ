// Package jobs runs periodic background work outside the HTTP request path.
package jobs

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Task is one unit of periodic work.
type Task struct {
	Name     string
	Interval time.Duration
	// Timeout bounds a single run; zero means Interval.
	Timeout time.Duration
	Run     func(ctx context.Context) error
}

// Scheduler runs tasks on fixed intervals until its context is cancelled.
type Scheduler struct {
	logger *slog.Logger
	tasks  []Task
	wg     sync.WaitGroup
}

func NewScheduler(logger *slog.Logger) *Scheduler {
	return &Scheduler{logger: logger}
}

// Add registers a task. It must be called before Start.
func (s *Scheduler) Add(t Task) {
	s.tasks = append(s.tasks, t)
}

// Start launches every task in its own goroutine. Each task runs once
// immediately and then every Interval.
func (s *Scheduler) Start(ctx context.Context) {
	for _, t := range s.tasks {
		s.wg.Add(1)
		go s.loop(ctx, t)
	}
}

// Wait blocks until all task goroutines have exited.
func (s *Scheduler) Wait() { s.wg.Wait() }

func (s *Scheduler) loop(ctx context.Context, t Task) {
	defer s.wg.Done()
	ticker := time.NewTicker(t.Interval)
	defer ticker.Stop()

	for {
		s.runOnce(ctx, t)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) runOnce(ctx context.Context, t Task) {
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = t.Interval
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	defer func() {
		if v := recover(); v != nil {
			s.logger.Error("background task panicked", "task", t.Name, "panic", v)
		}
	}()

	start := time.Now()
	if err := t.Run(runCtx); err != nil {
		if ctx.Err() != nil {
			return // shutting down
		}
		s.logger.Error("background task failed", "task", t.Name, "err", err)
		return
	}
	s.logger.Debug("background task finished", "task", t.Name, "duration_ms", time.Since(start).Milliseconds())
}

// SessionCleaner deletes expired sessions.
type SessionCleaner interface {
	CleanupExpiredSessions(ctx context.Context) (int64, error)
}

// SessionCleanupTask returns a task that purges expired sessions.
func SessionCleanupTask(c SessionCleaner, interval time.Duration, logger *slog.Logger) Task {
	return Task{
		Name:     "session-cleanup",
		Interval: interval,
		Timeout:  time.Minute,
		Run: func(ctx context.Context) error {
			n, err := c.CleanupExpiredSessions(ctx)
			if err != nil {
				return err
			}
			if n > 0 {
				logger.Info("expired sessions removed", "count", n)
			}
			return nil
		},
	}
}
