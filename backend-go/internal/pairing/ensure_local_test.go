package pairing

import (
	"context"
	"testing"

	"github.com/winterfx/batonboard/backend-go/internal/auth"
)

// localUserID provisions the desktop's single local user and returns its ID.
func localUserID(t *testing.T, f *fixture) string {
	t.Helper()
	u, err := auth.New(f.cfg, f.db).EnsureUser(
		context.Background(), "dev:local@test", "local@test", "dev (local)",
	)
	if err != nil {
		t.Fatalf("EnsureUser: %v", err)
	}
	return u.ID
}

func TestEnsureLocalRuntime(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	userID := localUserID(t, f)

	tok1, rid1, err := EnsureLocalRuntime(ctx, f.db, userID, "macbook", "This Mac")
	if err != nil {
		t.Fatalf("EnsureLocalRuntime #1: %v", err)
	}
	if !IsValidTokenFormat(tok1) {
		t.Fatalf("minted token has bad format: %q", tok1)
	}

	// The freshly minted token must authenticate to the same runtime + user.
	gotRID, gotUID, ok, err := LookupRuntimeByToken(ctx, f.db, tok1)
	if err != nil || !ok {
		t.Fatalf("LookupRuntimeByToken(tok1): ok=%v err=%v", ok, err)
	}
	if gotRID != rid1 || gotUID != userID {
		t.Fatalf("token resolves to runtime=%s user=%s, want runtime=%s user=%s",
			gotRID, gotUID, rid1, userID)
	}

	// Re-run for the same hostname: reuse the runtime row, rotate the token.
	tok2, rid2, err := EnsureLocalRuntime(ctx, f.db, userID, "macbook", "This Mac")
	if err != nil {
		t.Fatalf("EnsureLocalRuntime #2: %v", err)
	}
	if rid2 != rid1 {
		t.Fatalf("runtime not reused: got %s, want %s", rid2, rid1)
	}
	if tok2 == tok1 {
		t.Fatal("expected a freshly rotated token, got the same one")
	}

	// The old token must now be revoked, the new one valid.
	if _, _, ok, _ := LookupRuntimeByToken(ctx, f.db, tok1); ok {
		t.Fatal("old token still valid after rotation; should be revoked")
	}
	if _, _, ok, _ := LookupRuntimeByToken(ctx, f.db, tok2); !ok {
		t.Fatal("rotated token should be valid")
	}

	// A different hostname gets its own runtime row.
	_, rid3, err := EnsureLocalRuntime(ctx, f.db, userID, "imac", "This Mac")
	if err != nil {
		t.Fatalf("EnsureLocalRuntime #3: %v", err)
	}
	if rid3 == rid1 {
		t.Fatal("different hostname should get a distinct runtime")
	}
}
