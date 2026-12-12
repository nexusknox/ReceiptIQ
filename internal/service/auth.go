package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/models"
	"github.com/nexusknox/receiptiq/internal/validation"
)

// AuthService implements registration, login, logout and session checks.
type AuthService struct {
	users      UserStore
	sessions   SessionStore
	hasher     *auth.PasswordHasher
	sessionTTL time.Duration
	now        func() time.Time
	logger     *slog.Logger
}

// NewAuthService builds an AuthService.
func NewAuthService(users UserStore, sessions SessionStore, hasher *auth.PasswordHasher,
	sessionTTL time.Duration, logger *slog.Logger, opts ...Option) *AuthService {
	o := applyOptions(opts)
	return &AuthService{
		users:      users,
		sessions:   sessions,
		hasher:     hasher,
		sessionTTL: sessionTTL,
		now:        o.now,
		logger:     logger,
	}
}

// RegisterInput is the data submitted on the registration form.
type RegisterInput struct {
	DisplayName     string
	Email           string
	Password        string
	ConfirmPassword string
	// Timezone is detected by the browser. It is optional: an empty or
	// unknown value falls back to UTC and can be changed in settings.
	Timezone string
}

// Register validates input and creates a new account.
func (s *AuthService) Register(ctx context.Context, in RegisterInput) (*models.User, error) {
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.Email = validation.NormalizeEmail(in.Email)

	v := validation.New()
	v.Check(validation.LengthBetween(in.DisplayName, 1, 100), "display_name", "Enter your name (up to 100 characters).")
	v.Check(validation.IsEmail(in.Email), "email", "Enter a valid email address.")
	if p := validation.PasswordProblem(in.Password); p != "" {
		v.Add("password", p)
	}
	v.Check(in.Password == in.ConfirmPassword, "confirm_password", "Passwords do not match.")
	if !v.Valid() {
		return nil, &ValidationError{Fields: v.Errors}
	}

	hash, err := s.hasher.Hash(in.Password)
	if err != nil {
		return nil, err
	}
	tz := strings.TrimSpace(in.Timezone)
	if !validation.IsTimezone(tz) {
		tz = models.DefaultTimezone
	}
	u := &models.User{Email: in.Email, DisplayName: in.DisplayName, PasswordHash: hash, Timezone: tz}
	if err := s.users.Create(ctx, u); err != nil {
		if errors.Is(err, models.ErrDuplicateEmail) {
			return nil, fieldError("email", "An account with this email already exists.")
		}
		return nil, err
	}
	s.logger.InfoContext(ctx, "user registered", "user_id", u.ID)
	return u, nil
}

// ClientInfo describes the client creating a session.
type ClientInfo struct {
	IPAddress string
	UserAgent string
}

// LoginResult is returned on successful login. Token goes into the cookie.
type LoginResult struct {
	User      *models.User
	Session   *models.Session
	Token     string
	ExpiresAt time.Time
}

// Login verifies credentials and creates a new session.
func (s *AuthService) Login(ctx context.Context, email, password string, client ClientInfo) (*LoginResult, error) {
	u, err := s.users.GetByEmail(ctx, validation.NormalizeEmail(email))
	if errors.Is(err, models.ErrNotFound) {
		// Spend the same time as a real check so response timing does not
		// reveal which emails are registered.
		s.hasher.SimulateVerify(password)
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	if !s.hasher.Verify(u.PasswordHash, password) {
		s.logger.InfoContext(ctx, "failed login", "user_id", u.ID)
		return nil, ErrInvalidCredentials
	}

	token, hash, err := auth.NewToken()
	if err != nil {
		return nil, fmt.Errorf("generate session token: %w", err)
	}
	now := s.now()
	sess := &models.Session{
		TokenHash: hash,
		UserID:    u.ID,
		IPAddress: truncate(client.IPAddress, 64),
		UserAgent: truncate(client.UserAgent, 512),
		ExpiresAt: now.Add(s.sessionTTL),
	}
	if err := s.sessions.Create(ctx, sess); err != nil {
		return nil, err
	}
	if err := s.users.UpdateLastLogin(ctx, u.ID, now); err != nil {
		s.logger.WarnContext(ctx, "could not record last login", "user_id", u.ID, "err", err)
	}
	s.logger.InfoContext(ctx, "user logged in", "user_id", u.ID)
	return &LoginResult{User: u, Session: sess, Token: token, ExpiresAt: sess.ExpiresAt}, nil
}

// Authenticate resolves a session token to its user. Expired sessions are
// deleted and rejected.
func (s *AuthService) Authenticate(ctx context.Context, token string) (*models.User, *models.Session, error) {
	hash, err := auth.ParseToken(token)
	if err != nil {
		return nil, nil, ErrSessionInvalid
	}
	sess, err := s.sessions.GetByTokenHash(ctx, hash)
	if errors.Is(err, models.ErrNotFound) {
		return nil, nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	if !s.now().Before(sess.ExpiresAt) {
		s.deleteSession(ctx, hash)
		return nil, nil, ErrSessionExpired
	}
	u, err := s.users.GetByID(ctx, sess.UserID)
	if errors.Is(err, models.ErrNotFound) {
		s.deleteSession(ctx, hash)
		return nil, nil, ErrSessionInvalid
	}
	if err != nil {
		return nil, nil, err
	}
	return u, sess, nil
}

// Logout deletes the session for token. Unknown or malformed tokens are ignored.
func (s *AuthService) Logout(ctx context.Context, token string) error {
	hash, err := auth.ParseToken(token)
	if err != nil {
		return nil
	}
	return s.sessions.DeleteByTokenHash(ctx, hash)
}

// CleanupExpiredSessions removes all expired sessions.
func (s *AuthService) CleanupExpiredSessions(ctx context.Context) (int64, error) {
	return s.sessions.DeleteExpired(ctx, s.now())
}

func (s *AuthService) deleteSession(ctx context.Context, hash []byte) {
	if err := s.sessions.DeleteByTokenHash(ctx, hash); err != nil {
		s.logger.WarnContext(ctx, "could not delete session", "err", err)
	}
}
