package testutil

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
)

// Receipts returns the receipt store view.
func (m *MemoryStore) Receipts() *MemoryReceipts { return &MemoryReceipts{m: m} }

// MemoryReceipts implements service.ReceiptStore in memory.
type MemoryReceipts struct {
	m *MemoryStore
	// FailCreate makes Create return this error.
	FailCreate error
}

func (s *MemoryReceipts) Create(_ context.Context, r *models.Receipt) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if s.FailCreate != nil {
		return s.FailCreate
	}
	r.ID = s.m.id()
	r.Status = models.ReceiptPending
	r.StatusMessage = ""
	r.CreatedAt = time.Now()
	r.UpdatedAt = r.CreatedAt
	cp := *r
	s.m.receipts[r.ID] = &cp
	return nil
}

func (s *MemoryReceipts) GetForUser(_ context.Context, userID, id int64) (*models.Receipt, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	r, ok := s.m.receipts[id]
	if !ok || r.UserID != userID {
		return nil, models.ErrNotFound
	}
	cp := *r
	return &cp, nil
}

func (s *MemoryReceipts) ListForUser(_ context.Context, userID int64, f models.ReceiptFilter) ([]models.Receipt, int, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	var out []models.Receipt
	q := strings.ToLower(f.Query)
	for _, r := range s.m.receipts {
		if r.UserID != userID || (f.Status != "" && r.Status != f.Status) ||
			(q != "" && !strings.Contains(strings.ToLower(r.OriginalFilename), q)) {
			continue
		}
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	total := len(out)
	if f.Offset > 0 {
		out = out[min(f.Offset, total):]
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	if len(out) == 0 {
		out = nil
	}
	return out, total, nil
}

func (s *MemoryReceipts) CountByStatus(_ context.Context, userID int64) (map[models.ReceiptStatus]int, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	out := map[models.ReceiptStatus]int{}
	for _, r := range s.m.receipts {
		if r.UserID == userID {
			out[r.Status]++
		}
	}
	return out, nil
}

func (s *MemoryReceipts) DeleteForUser(_ context.Context, userID, id int64) (*models.Receipt, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	r, ok := s.m.receipts[id]
	if !ok || r.UserID != userID {
		return nil, models.ErrNotFound
	}
	delete(s.m.receipts, id)
	delete(s.m.texts, id)
	return r, nil
}

// SetStatus changes a receipt's status (test helper).
func (s *MemoryReceipts) SetStatus(id int64, status models.ReceiptStatus, message string) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if r, ok := s.m.receipts[id]; ok {
		r.Status, r.StatusMessage = status, message
	}
}

// SetChecksum changes a receipt's recorded checksum (test helper).
func (s *MemoryReceipts) SetChecksum(id int64, sum string) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	if r, ok := s.m.receipts[id]; ok {
		r.ChecksumSHA256 = sum
	}
}

// Count returns the number of stored receipts.
func (s *MemoryReceipts) Count() int {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	return len(s.m.receipts)
}
