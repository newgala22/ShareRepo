package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"sharerepo/internal/db"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	database, err := db.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return New(database)
}

func seedRepo(t *testing.T, st *Store) (*User, *Repo) {
	t.Helper()
	ctx := context.Background()
	user, err := st.CreateUser(ctx, "gala", "gala@example.com", "Gala", "unused")
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	repo, err := st.CreateRepo(ctx, user.ID, "demo")
	if err != nil {
		t.Fatalf("create repo: %v", err)
	}
	return user, repo
}

func TestListSharesByRepoReturnsEveryShare(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	_, repo := seedRepo(t, st)

	if _, err := st.CreateShare(ctx, "older", repo.ID, "hash-1", "enc-1", nil); err != nil {
		t.Fatalf("create older share: %v", err)
	}
	expires := time.Now().Add(48 * time.Hour)
	if _, err := st.CreateShare(ctx, "newer", repo.ID, "hash-2", "enc-2", &expires); err != nil {
		t.Fatalf("create newer share: %v", err)
	}

	shares, err := st.ListSharesByRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("list shares by repo: %v", err)
	}
	if len(shares) != 2 {
		t.Fatalf("share count = %d, want 2", len(shares))
	}
	if shares[0].ID != "newer" {
		t.Fatalf("first share = %q, want newer", shares[0].ID)
	}
	if shares[0].OwnerName != "gala" || shares[0].RepoName != "demo" {
		t.Fatalf("share owner/repo = %q/%q", shares[0].OwnerName, shares[0].RepoName)
	}
	if shares[0].PasswordHash.String != "hash-2" || shares[0].PasswordEnc.String != "enc-2" {
		t.Fatalf("share password fields = %#v", shares[0])
	}
	if shares[0].ExpiresAt == nil || !shares[0].ExpiresAt.After(time.Now()) {
		t.Fatalf("expires = %v", shares[0].ExpiresAt)
	}
}

func TestListSharesByOwnerReturnsEveryShare(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	_, repo := seedRepo(t, st)

	if _, err := st.CreateShare(ctx, "older", repo.ID, "", "", nil); err != nil {
		t.Fatalf("create older share: %v", err)
	}
	if _, err := st.CreateShare(ctx, "newer", repo.ID, "", "", nil); err != nil {
		t.Fatalf("create newer share: %v", err)
	}

	user, err := st.UserByEmail(ctx, "gala@example.com")
	if err != nil {
		t.Fatalf("load user: %v", err)
	}
	shares, err := st.ListSharesByOwner(ctx, user.ID)
	if err != nil {
		t.Fatalf("list shares: %v", err)
	}
	if len(shares) != 2 {
		t.Fatalf("share count = %d, want 2", len(shares))
	}
	if shares[0].ID != "newer" || shares[1].ID != "older" {
		t.Fatalf("listed shares = %q, %q, want newer, older", shares[0].ID, shares[1].ID)
	}
}
