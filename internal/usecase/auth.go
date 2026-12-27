package usecase

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"boardarchives-backend/internal/domain"
)

type Auth struct {
	Moderators ModeratorRepository
	Sessions   SessionRepository
	Passwords  PasswordHasher
	Guard      Guard
	SessionTTL time.Duration
}

const (
	minPasswordLength = 12
	maxPasswordLength = 256
)

// A valid argon2id hash that matches no password. Verifying against it makes a
// login with an unknown email take as long as one with a wrong password.
const dummyHash = "$argon2id$v=19$m=19456,t=2,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func validEmail(e string) bool {
	a, err := mail.ParseAddress(e)
	return err == nil && a.Address == e && len(e) <= 254
}

// Login returns the moderator and the session token to put in the cookie.
func (a *Auth) Login(ctx context.Context, email, password, ip string) (domain.Moderator, string, error) {
	var none domain.Moderator
	email = normalizeEmail(email)
	e := &domain.ValidationError{}
	if !validEmail(email) {
		e.Add("email", "must be an email address")
	}
	if password == "" || len(password) > maxPasswordLength {
		e.Add("password", "must be 1 to 256 characters")
	}
	if err := e.OrNil(); err != nil {
		return none, "", err
	}
	if err := a.Guard.hit(ctx, "login-ip", ipBucket(ip), LimitLoginsPerIP); err != nil {
		return none, "", err
	}
	if err := a.Guard.hit(ctx, "login-email", email, LimitLoginsPerEmail); err != nil {
		return none, "", err
	}

	m, err := a.Moderators.GetByEmail(ctx, email)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return none, "", err
	}
	hash := m.PasswordHash
	if err != nil {
		hash = dummyHash
	}
	if !a.Passwords.Verify(password, hash) || err != nil || m.DisabledAt != nil {
		return none, "", domain.ErrBadCredentials
	}

	token, tokenHash := newToken()
	if err := a.Sessions.Create(ctx, tokenHash, m.ID, a.SessionTTL); err != nil {
		return none, "", err
	}
	if err := a.Guard.reset(ctx, "login-email", email); err != nil {
		return none, "", err
	}
	return m, token, nil
}

func (a *Auth) Authenticate(ctx context.Context, token string) (domain.Moderator, error) {
	if token == "" {
		return domain.Moderator{}, domain.ErrUnauthorized
	}
	m, err := a.Sessions.GetModerator(ctx, hashToken(token))
	if errors.Is(err, domain.ErrNotFound) {
		err = domain.ErrUnauthorized
	}
	return m, err
}

func (a *Auth) Logout(ctx context.Context, token string) error {
	return a.Sessions.Delete(ctx, hashToken(token))
}

// ---- Account administration, used by the admin command ----------------------

func (a *Auth) CreateModerator(ctx context.Context, email, name, password string) (domain.Moderator, error) {
	email, name = normalizeEmail(email), strings.TrimSpace(name)
	e := &domain.ValidationError{}
	if !validEmail(email) {
		e.Add("email", "must be an email address")
	}
	if name == "" {
		e.Add("name", "is required")
	}
	checkNewPassword(e, password)
	if err := e.OrNil(); err != nil {
		return domain.Moderator{}, err
	}
	hash, err := a.Passwords.Hash(password)
	if err != nil {
		return domain.Moderator{}, err
	}
	m := domain.Moderator{ID: newID(), Email: email, DisplayName: name, PasswordHash: hash}
	return m, a.Moderators.Create(ctx, m)
}

func (a *Auth) ResetPassword(ctx context.Context, email, password string) error {
	e := &domain.ValidationError{}
	checkNewPassword(e, password)
	if err := e.OrNil(); err != nil {
		return err
	}
	hash, err := a.Passwords.Hash(password)
	if err != nil {
		return err
	}
	return a.Moderators.SetPassword(ctx, normalizeEmail(email), hash)
}

func (a *Auth) SetDisabled(ctx context.Context, email string, disabled bool) error {
	return a.Moderators.SetDisabled(ctx, normalizeEmail(email), disabled)
}

func checkNewPassword(e *domain.ValidationError, p string) {
	if utf8.RuneCountInString(p) < minPasswordLength || len(p) > maxPasswordLength {
		e.Add("password", "must be 12 to 256 characters")
	}
}
