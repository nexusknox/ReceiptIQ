// Package testutil provides in-memory stores and helpers for unit tests.
// It must only be imported from _test.go files.
package testutil

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/nexusknox/receiptiq/internal/models"
)

// DiscardLogger returns a logger that drops all output.
func DiscardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Clock is a controllable time source.
type Clock struct {
	mu sync.Mutex
	t  time.Time
}

func NewClock(t time.Time) *Clock { return &Clock{t: t} }

func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// MemoryStore implements the user, session and receipt stores in memory.
type MemoryStore struct {
	mu       sync.Mutex
	nextID   int64
	users    map[int64]*models.User
	sessions map[int64]*models.Session
	receipts map[int64]*models.Receipt
	texts    map[int64]*models.ReceiptText // by receipt ID
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		users:    map[int64]*models.User{},
		sessions: map[int64]*models.Session{},
		receipts: map[int64]*models.Receipt{},
		texts:    map[int64]*models.ReceiptText{},
	}
}

func (m *MemoryStore) id() int64 {
	m.nextID++
	return m.nextID
}

// Users returns the user store view.
func (m *MemoryStore) Users() *MemoryUsers { return &MemoryUsers{m: m} }

// Sessions returns the session store view.
func (m *MemoryStore) Sessions() *MemorySessions { return &MemorySessions{m: m} }

// --- users ---

type MemoryUsers struct{ m *MemoryStore }

func (s *MemoryUsers) Create(_ context.Context, u *models.User) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	for _, e := range s.m.users {
		if e.Email == u.Email {
			return models.ErrDuplicateEmail
		}
	}
	u.ID = s.m.id()
	u.CreatedAt = time.Now()
	u.UpdatedAt = u.CreatedAt
	u.PasswordChangedAt = u.CreatedAt
	cp := *u
	s.m.users[u.ID] = &cp
	return nil
}

func (s *MemoryUsers) find(match func(*models.User) bool) (*models.User, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	for _, u := range s.m.users {
		if match(u) {
			cp := *u
			return &cp, nil
		}
	}
	return nil, models.ErrNotFound
}

func (s *MemoryUsers) GetByID(_ context.Context, id int64) (*models.User, error) {
	return s.find(func(u *models.User) bool { return u.ID == id })
}

func (s *MemoryUsers) GetByEmail(_ context.Context, email string) (*models.User, error) {
	return s.find(func(u *models.User) bool { return u.Email == email })
}

func (s *MemoryUsers) update(id int64, fn func(*models.User)) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	u, ok := s.m.users[id]
	if !ok {
		return models.ErrNotFound
	}
	fn(u)
	u.UpdatedAt = time.Now()
	return nil
}

func (s *MemoryUsers) UpdateLastLogin(_ context.Context, id int64, at time.Time) error {
	return s.update(id, func(u *models.User) { u.LastLoginAt = &at })
}

func (s *MemoryUsers) UpdateProfile(_ context.Context, id int64, name, timezone string) error {
	return s.update(id, func(u *models.User) { u.DisplayName, u.Timezone = name, timezone })
}

func (s *MemoryUsers) UpdatePassword(_ context.Context, id int64, hash string, at time.Time) error {
	return s.update(id, func(u *models.User) { u.PasswordHash, u.PasswordChangedAt = hash, at })
}

// Delete removes a user and their sessions (test helper).
func (s *MemoryUsers) Delete(id int64) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	delete(s.m.users, id)
	for sid, sess := range s.m.sessions {
		if sess.UserID == id {
			delete(s.m.sessions, sid)
		}
	}
}

// --- sessions ---

type MemorySessions struct{ m *MemoryStore }

func (s *MemorySessions) Create(_ context.Context, sess *models.Session) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	sess.ID = s.m.id()
	sess.CreatedAt = time.Now()
	sess.UpdatedAt = sess.CreatedAt
	cp := *sess
	s.m.sessions[sess.ID] = &cp
	return nil
}

func (s *MemorySessions) GetByTokenHash(_ context.Context, hash []byte) (*models.Session, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	for _, sess := range s.m.sessions {
		if string(sess.TokenHash) == string(hash) {
			cp := *sess
			return &cp, nil
		}
	}
	return nil, models.ErrNotFound
}

func (s *MemorySessions) DeleteByTokenHash(_ context.Context, hash []byte) error {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	for id, sess := range s.m.sessions {
		if string(sess.TokenHash) == string(hash) {
			delete(s.m.sessions, id)
		}
	}
	return nil
}

func (s *MemorySessions) DeleteOthers(_ context.Context, userID, keepID int64) (int64, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	var n int64
	for id, sess := range s.m.sessions {
		if sess.UserID == userID && id != keepID {
			delete(s.m.sessions, id)
			n++
		}
	}
	return n, nil
}

func (s *MemorySessions) DeleteExpired(_ context.Context, now time.Time) (int64, error) {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	var n int64
	for id, sess := range s.m.sessions {
		if !sess.ExpiresAt.After(now) {
			delete(s.m.sessions, id)
			n++
		}
	}
	return n, nil
}

// Count returns the number of stored sessions.
func (s *MemorySessions) Count() int {
	s.m.mu.Lock()
	defer s.m.mu.Unlock()
	return len(s.m.sessions)
}
