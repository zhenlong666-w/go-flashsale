package accounts

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

const (
	RoleUser     = "user"
	RoleMerchant = "merchant"
	Lifetime     = 7 * 24 * time.Hour
	buyerPrefix  = uint64(1 << 62)
	saltSize     = 16
	digestSize   = 32
)

var (
	ErrInvalid = errors.New("invalid account details")
	ErrTaken   = errors.New("username unavailable")
	ErrLogin   = errors.New("invalid credentials")
	ErrSession = errors.New("invalid or expired account session")
	ErrBusy    = errors.New("password verification busy")
)

type Account struct {
	ID        uint64 `json:"-"`
	Username  string `json:"username"`
	Role      string `json:"role"`
	StoreName string `json:"store_name,omitempty"`
}

// Keep legacy demo buyer IDs, registered users, and guest IDs disjoint.
func (a Account) BuyerID() uint64 { return buyerPrefix | a.ID }

type Store interface {
	Create(context.Context, Account, []byte) error
	ByName(context.Context, string) (Account, []byte, error)
	SaveSession(context.Context, uint64, [32]byte, *[32]byte) error
	BySession(context.Context, [32]byte) (Account, error)
	DeleteSession(context.Context, [32]byte) error
}

type Service struct {
	store Store
	gate  chan struct{}
}

func New(store Store) *Service { return &Service{store: store, gate: make(chan struct{}, 2)} }

func Username(raw string) (string, bool) {
	// Validate before lowercasing so non-ASCII aliases are not accepted.
	raw = strings.TrimSpace(raw)
	if len(raw) < 3 || len(raw) > 32 {
		return "", false
	}
	for i := range len(raw) {
		b := raw[i]
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_') {
			return "", false
		}
	}
	return strings.ToLower(raw), true
}

func validPassword(value string) bool {
	if len(value) > 512 || !utf8.ValidString(value) {
		return false
	}
	n := utf8.RuneCountInString(value)
	return n >= 15 && n <= 128 && strings.TrimSpace(value) != ""
}

func validStoreName(value string) bool {
	if len(value) > 160 || !utf8.ValidString(value) {
		return false
	}
	n := utf8.RuneCountInString(value)
	return n >= 2 && n <= 40 && strings.IndexFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

func passwordDigest(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 19*1024, 1, digestSize)
}

func (s *Service) derive(ctx context.Context, password string, salt []byte) ([]byte, error) {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	default:
		return nil, ErrBusy
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return passwordDigest(password, salt), nil
}

func (s *Service) Register(ctx context.Context, role, rawName, password, storeName string) error {
	name, ok := Username(rawName)
	storeName = strings.TrimSpace(storeName)
	if !ok || !validPassword(password) ||
		(role != RoleUser && role != RoleMerchant) ||
		(role == RoleUser && storeName != "") || (role == RoleMerchant && !validStoreName(storeName)) {
		return ErrInvalid
	}
	var encoded [saltSize + digestSize]byte
	if _, err := rand.Read(encoded[:saltSize]); err != nil {
		return err
	}
	digest, err := s.derive(ctx, password, encoded[:saltSize])
	if err != nil {
		return err
	}
	copy(encoded[saltSize:], digest)
	return s.store.Create(ctx, Account{Username: name, Role: role, StoreName: storeName}, encoded[:])
}

func (s *Service) Login(ctx context.Context, rawName, password, previous string) (Account, string, error) {
	name, ok := Username(rawName)
	if !ok || !validPassword(password) {
		return Account{}, "", ErrLogin
	}
	a, hash, err := s.store.ByName(ctx, name)
	if err != nil && !errors.Is(err, ErrLogin) {
		return Account{}, "", err
	}
	// Do the same expensive verification for a missing account.
	validRecord := len(hash) == saltSize+digestSize && validAccount(a)
	if !validRecord {
		hash = make([]byte, saltSize+digestSize)
	}
	got, deriveErr := s.derive(ctx, password, hash[:saltSize])
	if deriveErr != nil {
		return Account{}, "", deriveErr
	}
	if subtle.ConstantTimeCompare(got, hash[saltSize:]) != 1 || err != nil || !validRecord {
		return Account{}, "", ErrLogin
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Account{}, "", err
	}
	var old *[32]byte
	if digest, ok := tokenDigest(previous); ok {
		old = &digest
	}
	if err := s.store.SaveSession(ctx, a.ID, sha256.Sum256(raw[:]), old); err != nil {
		return Account{}, "", err
	}
	return a, base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func tokenDigest(token string) ([32]byte, bool) {
	if len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return [32]byte{}, false
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(value) != 32 {
		return [32]byte{}, false
	}
	return sha256.Sum256(value), true
}

func validAccount(a Account) bool {
	return a.ID != 0 && a.ID < buyerPrefix && (a.Role == RoleUser || a.Role == RoleMerchant)
}

func (s *Service) Current(ctx context.Context, token string) (Account, error) {
	digest, ok := tokenDigest(token)
	if !ok {
		return Account{}, ErrSession
	}
	a, err := s.store.BySession(ctx, digest)
	if err == nil && !validAccount(a) {
		return Account{}, ErrSession
	}
	return a, err
}

func (s *Service) Logout(ctx context.Context, token string) error {
	digest, ok := tokenDigest(token)
	if !ok {
		return nil
	}
	return s.store.DeleteSession(ctx, digest)
}
