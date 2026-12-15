package devseed

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestD1_SeedEmailsAreExampleCom(t *testing.T) {
	for _, u := range Plan().Users {
		if !strings.HasSuffix(u.Email, "@example.com") {
			t.Fatalf("seed email %q is not example.com", u.Email)
		}
	}
}

func TestD2_OneOwnerPerSpaceAndMembersExist(t *testing.T) {
	d := Plan()
	known := map[string]bool{}
	for _, u := range d.Users {
		known[u.Email] = true
	}
	for _, s := range d.Spaces {
		if !known[s.OwnerEmail] {
			t.Fatalf("space %s owner is not a seeded user", s.ID)
		}
		seen := map[string]bool{s.OwnerEmail: true}
		for _, m := range s.Members {
			if m.Role != "editor" && m.Role != "viewer" {
				t.Fatalf("space %s member role %q must not be owner", s.ID, m.Role)
			}
			if !known[m.Email] || seen[m.Email] {
				t.Fatalf("space %s has an unknown or duplicate member", s.ID)
			}
			seen[m.Email] = true
		}
	}
}

func TestD3_FixedIdsAreUUIDv4AndUnique(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range Plan().Spaces {
		id := s.ID
		if len(id) != 36 || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
			t.Fatalf("space id %q is not a UUID v4", id)
		}
		if seen[id] {
			t.Fatalf("duplicate space id %q", id)
		}
		seen[id] = true
	}
}

type noHash struct{}

func (noHash) Hash(context.Context, string) (string, error) { return "x", nil }

func TestD5_RefusesOutsideLocal(t *testing.T) {
	for _, env := range []string{"staging", "production", ""} {
		if _, err := Run(context.Background(), nil, noHash{}, env, "Demo-Pass-1234", time.Now()); !errors.Is(err, ErrNotLocal) {
			t.Fatalf("env %q: want ErrNotLocal, got %v", env, err)
		}
	}
}

func TestD6_RefusesShortPassword(t *testing.T) {
	if _, err := Run(context.Background(), nil, noHash{}, "local", "short", time.Now()); err == nil {
		t.Fatal("want an error for a short password")
	}
}

func TestD7_RefusesNonLocalDatabaseHost(t *testing.T) {
	for _, u := range []string{"postgres://a:b@db.prod.example.net:5432/z", "postgres://a:b@10.0.0.5/z", "://bad", ""} {
		if err := CheckTarget(u); !errors.Is(err, ErrNotLocalTarget) {
			t.Fatalf("%q: want ErrNotLocalTarget, got %v", u, err)
		}
	}
	for _, u := range []string{"postgres://a:b@postgres:5432/z", "postgres://a:b@localhost/z", "postgres://a:b@127.0.0.1:5432/z", "postgres://a:b@[::1]:5432/z"} {
		if err := CheckTarget(u); err != nil {
			t.Fatalf("%q: %v", u, err)
		}
	}
}

// L5: pgx lets host, hostaddr, service and passfile in the query override the authority, so any of them is refused.
func TestL5_RefusesConnectionOverridesInTheQuery(t *testing.T) {
	for _, key := range []string{"host", "hostaddr", "service", "passfile", "HOST", "Service"} {
		u := "postgres://a:b@localhost:5432/z?" + key + "=db.prod.example.net"
		if err := CheckTarget(u); !errors.Is(err, ErrNotLocalTarget) {
			t.Fatalf("%s: want ErrNotLocalTarget, got %v", key, err)
		}
		u = "postgres://a:b@localhost:5432/z?sslmode=disable&" + key + "=x"
		if err := CheckTarget(u); !errors.Is(err, ErrNotLocalTarget) {
			t.Fatalf("%s after another key: want ErrNotLocalTarget, got %v", key, err)
		}
	}
	// a harmless query stays fine
	if err := CheckTarget("postgres://a:b@localhost:5432/z?sslmode=disable"); err != nil {
		t.Fatal(err)
	}
	// key=value (DSN) form has no URL host at all, so it is refused too
	if err := CheckTarget("host=db.prod.example.net user=a dbname=z"); !errors.Is(err, ErrNotLocalTarget) {
		t.Fatalf("dsn form: %v", err)
	}
}
