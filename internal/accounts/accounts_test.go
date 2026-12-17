package accounts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
)

// Simulate two API instances sharing one backing store. The HTTPS smoke test
// exercises the same contract with the real MySQL implementation.
func TestCredentialsAndSessionLifecycle(t *testing.T) {
	ctx := context.Background()
	store := &testStore{users: make(map[string]testUser), sessions: make(map[[32]byte]Account)}
	first, second := New(store), New(store)
	const pass = "rehearsal-only passphrase"
	if err := first.Register(ctx, RoleUser, "  Some_USER  ", pass, ""); err != nil {
		t.Fatal(err)
	}
	if err := first.Register(ctx, RoleMerchant, "some_shop", pass, "  演练店铺  "); err != nil {
		t.Fatal(err)
	}
	if err := first.Register(ctx, RoleMerchant, "SOME_user", pass, "另一店铺"); !errors.Is(err, ErrTaken) {
		t.Fatalf("case-insensitive duplicate: %v", err)
	}
	buyer := store.users["some_user"]
	merchant := store.users["some_shop"]
	if merchant.account.StoreName != "演练店铺" || buyer.account.Role != RoleUser || merchant.account.Role != RoleMerchant {
		t.Fatal("account fields not normalized")
	}
	if len(buyer.hash) != saltSize+digestSize || len(merchant.hash) != saltSize+digestSize ||
		bytes.Equal(buyer.hash[:saltSize], merchant.hash[:saltSize]) || bytes.Contains(buyer.hash, []byte(pass)) {
		t.Fatal("passwords must use distinct salts, never plaintext")
	}
	for _, name := range []string{"some_user", "no_user"} {
		if _, _, err := first.Login(ctx, name, "an incorrect passphrase", ""); !errors.Is(err, ErrLogin) {
			t.Fatalf("unexpected login error: %v", err)
		}
	}
	a, token, err := first.Login(ctx, "SOME_USER", pass, "")
	if err != nil || a != buyer.account {
		t.Fatalf("login failed: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 || store.sessions[sha256.Sum256(raw)] != a {
		t.Fatal("store should only receive the digest of each 32-byte token")
	}
	if got, err := second.Current(ctx, token); err != nil || got != a {
		t.Fatalf("second instance could not resolve first session: %v", err)
	}
	_, rotated, err := second.Login(ctx, "some_user", pass, token)
	if err != nil || rotated == token {
		t.Fatalf("could not rotate session: %v", err)
	}
	if _, err := first.Current(ctx, token); !errors.Is(err, ErrSession) {
		t.Fatalf("rotated token still accepted: %v", err)
	}
	if err := first.Logout(ctx, rotated); err != nil {
		t.Fatal(err)
	}
	if _, err := second.Current(ctx, rotated); !errors.Is(err, ErrSession) {
		t.Fatalf("logged out token still accepted: %v", err)
	}
}

type testUser struct {
	account Account
	hash    []byte
}

type testStore struct {
	users    map[string]testUser
	sessions map[[32]byte]Account
}

func (s *testStore) Create(_ context.Context, a Account, hash []byte) error {
	if _, ok := s.users[a.Username]; ok {
		return ErrTaken
	}
	a.ID = uint64(len(s.users) + 1)
	s.users[a.Username] = testUser{a, bytes.Clone(hash)}
	return nil
}

func (s *testStore) ByName(_ context.Context, name string) (Account, []byte, error) {
	u, ok := s.users[name]
	if !ok {
		return Account{}, nil, ErrLogin
	}
	return u.account, u.hash, nil
}

func (s *testStore) SaveSession(_ context.Context, id uint64, token [32]byte, old *[32]byte) error {
	if old != nil {
		delete(s.sessions, *old)
	}
	for _, u := range s.users {
		if u.account.ID == id {
			s.sessions[token] = u.account
			return nil
		}
	}
	return ErrLogin
}

func (s *testStore) BySession(_ context.Context, token [32]byte) (Account, error) {
	a, ok := s.sessions[token]
	if !ok {
		return Account{}, ErrSession
	}
	return a, nil
}

func (s *testStore) DeleteSession(_ context.Context, token [32]byte) error {
	delete(s.sessions, token)
	return nil
}
