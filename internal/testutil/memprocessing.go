package testutil

import (
	"context"
	"sort"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
)

// RetryForUser mirrors repository.ReceiptRepository.RetryForUser.
func (s *MemoryReceipts) RetryForUser(_ context.Context, userID, id int64) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	r, ok := s.m.receipts[id]
	if !ok || r.UserID != userID {
		return models.ErrNotFound
	}
	switch r.Status {
	case models.ReceiptPending:
		return nil
	case models.ReceiptFailed:
		r.Status, r.StatusMessage, r.ProcessingAttempts = models.ReceiptPending, "", 0
		r.ProcessingStartedAt, r.NextAttemptAt, r.ProcessingError = nil, nil, ""
		return nil
	}
	return models.ErrInvalidState
}

// Get returns a copy of any receipt by ID (test inspection), or nil.
func (s *MemoryReceipts) Get(id int64) *models.Receipt {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	r, ok := s.m.receipts[id]
	if !ok {
		return nil
	}
	cp := *r
	return &cp
}

// Processing returns the processing queue view.
func (m *MemoryStore) Processing() *MemoryProcessing { return &MemoryProcessing{m: m} }

// Texts returns the receipt text view.
func (m *MemoryStore) Texts() *MemoryTexts { return &MemoryTexts{m: m} }

// MemoryProcessing implements the processing queue in memory with the same
// state rules as repository.ProcessingRepository.
type MemoryProcessing struct {
	m *MemoryStore
	// FailClaim and FailComplete make the corresponding calls fail.
	FailClaim    error
	FailComplete error
}

func (q *MemoryProcessing) ClaimNext(_ context.Context, now time.Time) (*models.Receipt, error) {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	if q.FailClaim != nil {
		return nil, q.FailClaim
	}
	var ready []*models.Receipt
	for _, r := range q.m.receipts {
		if r.Status == models.ReceiptPending && (r.NextAttemptAt == nil || !r.NextAttemptAt.After(now)) {
			ready = append(ready, r)
		}
	}
	if len(ready) == 0 {
		return nil, models.ErrNotFound
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i].ID < ready[j].ID })
	r := ready[0]
	r.Status = models.ReceiptProcessing
	r.ProcessingAttempts++
	started := now
	r.ProcessingStartedAt, r.NextAttemptAt = &started, nil
	cp := *r
	return &cp, nil
}

// claimed returns the stored receipt if it is still in the claimed run.
func (q *MemoryProcessing) claimed(r *models.Receipt) (*models.Receipt, bool) {
	cur, ok := q.m.receipts[r.ID]
	if !ok || cur.Status != models.ReceiptProcessing || cur.ProcessingAttempts != r.ProcessingAttempts {
		return nil, false
	}
	return cur, true
}

func (q *MemoryProcessing) Complete(_ context.Context, r *models.Receipt, text *models.ReceiptText) error {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	if q.FailComplete != nil {
		return q.FailComplete
	}
	cur, ok := q.claimed(r)
	if !ok {
		return models.ErrNotFound
	}
	cp := *text
	cp.ReceiptID, cp.UserID, cp.CreatedAt = cur.ID, cur.UserID, time.Now()
	q.m.texts[cur.ID] = &cp
	cur.Status, cur.StatusMessage, cur.ProcessingError = models.ReceiptTextExtracted, "", ""
	cur.ProcessingStartedAt, cur.NextAttemptAt = nil, nil
	return nil
}

func (q *MemoryProcessing) Fail(_ context.Context, r *models.Receipt, message, internalErr string) error {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	cur, ok := q.claimed(r)
	if !ok {
		return models.ErrNotFound
	}
	cur.Status, cur.StatusMessage, cur.ProcessingError = models.ReceiptFailed, message, internalErr
	cur.ProcessingStartedAt, cur.NextAttemptAt = nil, nil
	return nil
}

func (q *MemoryProcessing) Requeue(_ context.Context, r *models.Receipt, message, internalErr string, notBefore time.Time) error {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	cur, ok := q.claimed(r)
	if !ok {
		return models.ErrNotFound
	}
	next := notBefore
	cur.Status, cur.StatusMessage, cur.ProcessingError = models.ReceiptPending, message, internalErr
	cur.ProcessingStartedAt, cur.NextAttemptAt = nil, &next
	return nil
}

func (q *MemoryProcessing) RecoverStale(_ context.Context, startedBefore time.Time, maxAttempts int, failMessage string) (int64, error) {
	q.m.mu.Lock()
	defer q.m.mu.Unlock()
	var n int64
	for _, r := range q.m.receipts {
		if r.Status != models.ReceiptProcessing ||
			(r.ProcessingStartedAt != nil && !r.ProcessingStartedAt.Before(startedBefore)) {
			continue
		}
		if r.ProcessingAttempts >= maxAttempts {
			r.Status, r.StatusMessage = models.ReceiptFailed, failMessage
		} else {
			r.Status, r.StatusMessage = models.ReceiptPending, ""
		}
		r.ProcessingStartedAt, r.NextAttemptAt = nil, nil
		n++
	}
	return n, nil
}

// MemoryTexts implements receipt text reads in memory.
type MemoryTexts struct{ m *MemoryStore }

func (s *MemoryTexts) GetForUser(_ context.Context, userID, receiptID int64) (*models.ReceiptText, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	t, ok := s.m.texts[receiptID]
	if !ok || t.UserID != userID {
		return nil, models.ErrNotFound
	}
	cp := *t
	return &cp, nil
}
