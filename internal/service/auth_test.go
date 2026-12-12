package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/nexusknox/receiptiq/internal/auth"
	"github.com/nexusknox/receiptiq/internal/service"
	"github.com/nexusknox/receiptiq/internal/testutil"
)

type fixture struct {
	auth     *service.AuthService
	account  *service.AccountService
	users    *testutil.MemoryUsers
	sessions *testutil.MemorySessions
	clock    *testutil.Clock
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	hasher, err := auth.NewPasswordHasher(bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	store := testutil.NewMemoryStore()
	clock := testutil.NewClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	logger := testutil.DiscardLogger()
	users, sessions := store.Users(), store.Sessions()
	return fixture{
		auth:     service.NewAuthService(users, sessions, hasher, time.Hour, logger, service.WithClock(clock.Now)),
		account:  service.NewAccountService(users, sessions, hasher, logger, service.WithClock(clock.Now)),
		users:    users,
		sessions: sessions,
		clock:    clock,
	}
}

func validInput() service.RegisterInput {
	return service.RegisterInput{
		DisplayName:     "Amina Student",
		Email:           "Amina@Example.com",
		Password:        "secret123",
		ConfirmPassword: "secret123",
	}
}

func fieldErrors(t *testing.T, err error) map[string]string {
	t.Helper()
	var ve *service.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("expected ValidationError, got %v", err)
	}
	return ve.Fields
}

func (f fixture) register(t *testing.T) int64 {
	t.Helper()
	u, err := f.auth.Register(context.Background(), validInput())
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func (f fixture) login(t *testing.T) *service.LoginResult {
	t.Helper()
	res, err := f.auth.Login(context.Background(), "amina@example.com", "secret123", service.ClientInfo{})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRegisterCreatesUserWithHashedPassword(t *testing.T) {
	f := newFixture(t)
	u, err := f.auth.Register(context.Background(), validInput())
	if err != nil {
		t.Fatal(err)
	}
	if u.ID == 0 || u.Email != "amina@example.com" || u.DisplayName != "Amina Student" {
		t.Errorf("unexpected user: %+v", u)
	}
	if u.PasswordHash == "secret123" || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("secret123")) != nil {
		t.Errorf("password not hashed correctly: %q", u.PasswordHash)
	}
}

func TestRegisterTimezone(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	in := validInput()
	in.Timezone = "Africa/Nairobi"
	u, err := f.auth.Register(ctx, in)
	if err != nil || u.Timezone != "Africa/Nairobi" {
		t.Fatalf("detected zone not kept: %v %v", u, err)
	}
	in = validInput()
	in.Email, in.Timezone = "other@example.com", "Not/AZone"
	u, err = f.auth.Register(ctx, in)
	if err != nil || u.Timezone != "UTC" {
		t.Fatalf("invalid zone should fall back to UTC: %v %v", u, err)
	}
}

func TestRegisterDuplicateEmailIsCaseInsensitive(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	in := validInput()
	in.Email = "  AMINA@example.COM "
	_, err := f.auth.Register(context.Background(), in)
	if fieldErrors(t, err)["email"] == "" {
		t.Error("expected email error for duplicate")
	}
}

func TestRegisterValidation(t *testing.T) {
	f := newFixture(t)
	cases := map[string]func(*service.RegisterInput){
		"display_name":     func(in *service.RegisterInput) { in.DisplayName = "  " },
		"email":            func(in *service.RegisterInput) { in.Email = "not-an-email" },
		"password":         func(in *service.RegisterInput) { in.Password, in.ConfirmPassword = "short", "short" },
		"confirm_password": func(in *service.RegisterInput) { in.ConfirmPassword = "different1" },
	}
	for field, mutate := range cases {
		t.Run(field, func(t *testing.T) {
			in := validInput()
			mutate(&in)
			_, err := f.auth.Register(context.Background(), in)
			if fieldErrors(t, err)[field] == "" {
				t.Errorf("expected error on %s", field)
			}
		})
	}
}

func TestLoginWithCorrectCredentials(t *testing.T) {
	f := newFixture(t)
	id := f.register(t)
	res, err := f.auth.Login(context.Background(), " AMINA@example.com", "secret123", service.ClientInfo{IPAddress: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if res.User.ID != id || res.Token == "" || !res.ExpiresAt.Equal(f.clock.Now().Add(time.Hour)) {
		t.Errorf("unexpected result: %+v", res)
	}
	got, _, err := f.auth.Authenticate(context.Background(), res.Token)
	if err != nil || got.ID != id {
		t.Fatalf("Authenticate: %v %v", got, err)
	}
}

func TestLoginWithIncorrectCredentials(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	for _, c := range []struct{ email, pw string }{
		{"amina@example.com", "wrongpass1"},
		{"nobody@example.com", "secret123"},
		{"", ""},
	} {
		if _, err := f.auth.Login(context.Background(), c.email, c.pw, service.ClientInfo{}); !errors.Is(err, service.ErrInvalidCredentials) {
			t.Errorf("Login(%q) = %v", c.email, err)
		}
	}
	if f.sessions.Count() != 0 {
		t.Error("no session should be created on failed login")
	}
}

func TestLogoutInvalidatesSession(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	ctx := context.Background()
	res := f.login(t)
	if err := f.auth.Logout(ctx, res.Token); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.auth.Authenticate(ctx, res.Token); !errors.Is(err, service.ErrSessionInvalid) {
		t.Errorf("expected invalid session after logout, got %v", err)
	}
	if err := f.auth.Logout(ctx, "garbage"); err != nil {
		t.Errorf("logout with malformed token should be a no-op, got %v", err)
	}
}

func TestSessionExpiration(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	ctx := context.Background()
	res := f.login(t)

	f.clock.Advance(59 * time.Minute)
	if _, _, err := f.auth.Authenticate(ctx, res.Token); err != nil {
		t.Fatalf("session should still be valid: %v", err)
	}
	f.clock.Advance(time.Minute)
	if _, _, err := f.auth.Authenticate(ctx, res.Token); !errors.Is(err, service.ErrSessionExpired) {
		t.Fatalf("expected ErrSessionExpired, got %v", err)
	}
	if f.sessions.Count() != 0 {
		t.Error("expired session should be deleted")
	}
}

func TestAuthenticateRejectsBadTokens(t *testing.T) {
	f := newFixture(t)
	unknown, _, _ := auth.NewToken()
	for _, tok := range []string{"", "not-a-token", unknown} {
		if _, _, err := f.auth.Authenticate(context.Background(), tok); !errors.Is(err, service.ErrSessionInvalid) {
			t.Errorf("Authenticate(%q) = %v", tok, err)
		}
	}
}

func TestAuthenticateRejectsDeletedUser(t *testing.T) {
	f := newFixture(t)
	id := f.register(t)
	res := f.login(t)
	f.users.Delete(id)
	if _, _, err := f.auth.Authenticate(context.Background(), res.Token); !errors.Is(err, service.ErrSessionInvalid) {
		t.Errorf("got %v", err)
	}
}

func TestCleanupExpiredSessions(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	f.login(t)
	f.clock.Advance(30 * time.Minute)
	f.login(t)
	f.clock.Advance(31 * time.Minute)

	n, err := f.auth.CleanupExpiredSessions(context.Background())
	if err != nil || n != 1 || f.sessions.Count() != 1 {
		t.Fatalf("cleanup removed %d (err %v), remaining %d", n, err, f.sessions.Count())
	}
}

func TestLoginStoresSanitizedClientInfo(t *testing.T) {
	f := newFixture(t)
	f.register(t)
	ua := strings.Repeat("é", 400) + "\xff"
	res, err := f.auth.Login(context.Background(), "amina@example.com", "secret123", service.ClientInfo{UserAgent: ua})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Session.UserAgent; len(got) > 512 || !strings.HasPrefix(got, "é") || strings.ContainsRune(got, '�') {
		t.Errorf("user agent not sanitized: len=%d", len(got))
	}
}
