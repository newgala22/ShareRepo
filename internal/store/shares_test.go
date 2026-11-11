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

func TestShareByRepoReturnsLatestAndUpdateReusesIt(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	_, repo := seedRepo(t, st)

	first, err := st.CreateShare(ctx, "first", repo.ID, "", "", nil)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}

	got, err := st.ShareByRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("share by repo: %v", err)
	}
	if got.ID != first.ID {
		t.Fatalf("share id = %q, want %q", got.ID, first.ID)
	}
	if got.OwnerName != "gala" || got.RepoName != "demo" {
		t.Fatalf("share owner/repo = %q/%q", got.OwnerName, got.RepoName)
	}

	expires := time.Now().Add(48 * time.Hour)
	if err := st.UpdateShare(ctx, first.ID, "hash-2", "enc-2", &expires); err != nil {
		t.Fatalf("update share: %v", err)
	}
	got, err = st.ShareByRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("share by repo: %v", err)
	}
	if got.ID != first.ID || got.PasswordHash.String != "hash-2" || got.PasswordEnc.String != "enc-2" {
		t.Fatalf("updated share = %#v", got)
	}
	if got.ExpiresAt == nil || !got.ExpiresAt.After(time.Now()) {
		t.Fatalf("expires = %v", got.ExpiresAt)
	}
}

func TestUpdateShareClearsRevocation(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	user, repo := seedRepo(t, st)

	share, err := st.CreateShare(ctx, "legacy", repo.ID, "", "", nil)
	if err != nil {
		t.Fatalf("create share: %v", err)
	}
	if _, err := st.RevokeShare(ctx, user.ID, share.ID); err != nil {
		t.Fatalf("revoke share: %v", err)
	}
	if got, err := st.ShareByRepo(ctx, repo.ID); err != nil {
		t.Fatalf("share by repo: %v", err)
	} else if got.RevokedAt == nil {
		t.Fatal("share should be revoked")
	}

	if err := st.UpdateShare(ctx, share.ID, "", "", nil); err != nil {
		t.Fatalf("update share: %v", err)
	}
	got, err := st.ShareByRepo(ctx, repo.ID)
	if err != nil {
		t.Fatalf("share by repo after update: %v", err)
	}
	if got.RevokedAt != nil || got.ViewCount != 0 {
		t.Fatalf("revived share = %#v", got)
	}
}

func TestListSharesByOwnerKeepsOneLinkPerRepo(t *testing.T) {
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
	if len(shares) != 1 {
		t.Fatalf("share count = %d, want 1", len(shares))
	}
	if shares[0].ID != "newer" {
		t.Fatalf("listed share = %q, want newer", shares[0].ID)
	}
}
