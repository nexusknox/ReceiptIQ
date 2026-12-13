package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nexusknox/receiptiq/internal/jobs"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

// fakeProcessor hands out a fixed number of receipts, then reports idle.
type fakeProcessor struct {
	queued    atomic.Int32
	processed atomic.Int32
	calls     atomic.Int32
	failFirst atomic.Int32 // number of initial calls that error or panic
}

func (p *fakeProcessor) ProcessNext(ctx context.Context) (service.Outcome, error) {
	n := p.calls.Add(1)
	if n <= p.failFirst.Load() {
		if n%2 == 0 {
			panic("boom")
		}
		return service.OutcomeIdle, errors.New("database down")
	}
	if p.queued.Load() > 0 && p.queued.Add(-1) >= 0 {
		p.processed.Add(1)
		return service.OutcomeDone, nil
	}
	return service.OutcomeIdle, nil
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestWorkersDrainQueueAndWakeOnNotify(t *testing.T) {
	p := &fakeProcessor{}
	p.queued.Store(5)
	// A poll interval far longer than the test: only Notify can wake them.
	w := jobs.NewProcessingWorkers(p, 2, time.Hour, testutil.DiscardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	w.Start(ctx)

	waitFor(t, func() bool { return p.processed.Load() == 5 })

	p.queued.Store(3)
	w.Notify()
	waitFor(t, func() bool { return p.processed.Load() == 8 })

	cancel()
	done := make(chan struct{})
	go func() { w.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("workers did not stop")
	}
}

func TestWorkersSurviveErrorsAndPanics(t *testing.T) {
	p := &fakeProcessor{}
	p.failFirst.Store(4)
	p.queued.Store(1)
	w := jobs.NewProcessingWorkers(p, 1, 5*time.Millisecond, testutil.DiscardLogger())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	waitFor(t, func() bool { return p.processed.Load() == 1 })
	cancel()
	w.Wait()
}

func TestNotifyNeverBlocks(t *testing.T) {
	w := jobs.NewProcessingWorkers(&fakeProcessor{}, 2, time.Hour, testutil.DiscardLogger())
	for i := 0; i < 100; i++ {
		w.Notify() // no workers running: must not block
	}
}

type fakeRecoverer struct{ n int64 }

func (f fakeRecoverer) RecoverStale(context.Context) (int64, error) { return f.n, nil }

func TestStaleReceiptRecoveryTaskNotifies(t *testing.T) {
	var notified atomic.Int32
	task := jobs.StaleReceiptRecoveryTask(fakeRecoverer{n: 2}, time.Minute, func() { notified.Add(1) })
	if err := task.Run(context.Background()); err != nil || notified.Load() != 1 {
		t.Fatalf("err %v, notified %d", err, notified.Load())
	}
	task = jobs.StaleReceiptRecoveryTask(fakeRecoverer{n: 0}, time.Minute, func() { notified.Add(1) })
	task.Run(context.Background())
	if notified.Load() != 1 {
		t.Error("notified with nothing recovered")
	}
}
