package lgpddsar_test

import (
	"context"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/schema"

	"github.com/jeffersongoncalves/laravel-go-lgpd"
	"github.com/jeffersongoncalves/laravel-go-lgpd-dsar"
	"github.com/jeffersongoncalves/laravel-go-privacy"
)

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func newApp(t *testing.T) (*laraveltest.Client, context.Context, *lgpddsar.Package) {
	t.Helper()
	client := laraveltest.New(t, laravel.Options{
		Drivers: []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{
			lgpd.New(func(cfg *privacy.Config) {
				cfg.Models = []privacy.Model{
					{Name: "User", Table: "users", Fields: []privacy.Field{{Column: "email", Anonymize: privacy.Mask}}},
					{Name: "Order", Table: "orders", Fields: []privacy.Field{{Column: "address"}}},
				}
			}),
			lgpddsar.New(func(cfg *lgpddsar.Config) {
				cfg.Related = []lgpddsar.Related{{Model: "Order", Column: "user_id"}}
			}),
		},
	}, laraveltest.Env(map[string]string{
		"APP_KEY":                 "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"DATABASE_URL":            "sqlite::memory:",
		"LGPD_DSAR_DEADLINE_DAYS": "0",
	}), laraveltest.RefreshDatabase, laraveltest.FakeDisk())
	ctx := client.Context()
	return client, ctx, lgpddsar.From(ctx)
}

func seed(t *testing.T, ctx context.Context) {
	t.Helper()
	for _, err := range []error{
		schema.Create(ctx, "users", func(t *schema.Blueprint) { t.ID(); t.String("email").Nullable() }),
		schema.Create(ctx, "orders", func(t *schema.Blueprint) {
			t.ID()
			t.BigInteger("user_id")
			t.String("address").Nullable()
		}),
		db.Table("users").Insert(ctx, db.Values{"email": "ana@example.com"}),
		db.Table("orders").Insert(ctx, db.Values{"user_id": 1, "address": "Rua A, 1"}),
		db.Table("orders").Insert(ctx, db.Values{"user_id": 1, "address": "Rua B, 2"}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestAccessExportsAndDeletionErases(t *testing.T) {
	client, ctx, dsar := newApp(t)
	seed(t, ctx)
	ana := privacy.NewSubject("User", 1)

	data := must(dsar.Export(ctx, ana))
	if data["User"][0]["email"] != "ana@example.com" || len(data["Order"]) != 2 {
		t.Fatalf("export = %v", data)
	}

	access := must(dsar.Open(ctx, lgpddsar.Access, nil, lgpddsar.Requester{}))
	if dsar.Fulfil(ctx, &access, "") == nil {
		t.Error("not verified yet")
	}
	if err := dsar.Verify(ctx, &access, &ana); err != nil {
		t.Fatal(err)
	}
	if err := dsar.Fulfil(ctx, &access, "Sent by email"); err != nil {
		t.Fatal(err)
	}
	if access.Status != lgpddsar.Completed || access.ExportPath == nil || *access.ExportPath != "lgpd/dsar/request-1.json" {
		t.Errorf("access = %+v", access)
	}
	file := must(client.Disk("local").Get(ctx, *access.ExportPath))
	if !strings.Contains(string(file), "Rua B, 2") {
		t.Errorf("file = %s", file)
	}
	if dsar.Fulfil(ctx, &access, "") == nil {
		t.Error("already closed")
	}

	deletion := must(dsar.Open(ctx, lgpddsar.Deletion, &ana, lgpddsar.Requester{}))
	if err := dsar.Verify(ctx, &deletion, nil); err != nil {
		t.Fatal(err)
	}
	if err := dsar.Fulfil(ctx, &deletion, ""); err != nil {
		t.Fatal(err)
	}
	data = must(dsar.Export(ctx, ana))
	if data["User"][0]["email"] != "a**************" || data["Order"][0]["address"] != nil {
		t.Errorf("erased = %v", data)
	}
}

func TestManualRequestsAndOverdue(t *testing.T) {
	client, ctx, dsar := newApp(t)
	sharing := must(dsar.Open(ctx, lgpddsar.SharingInformation, nil, lgpddsar.Requester{
		Name: "Ana", Email: "ana@example.com", Details: "Who did you share my data with?"}))
	if err := dsar.Verify(ctx, &sharing, &privacy.Subject{Kind: "User", ID: "1"}); err != nil {
		t.Fatal(err)
	}
	if dsar.Fulfil(ctx, &sharing, "") == nil {
		t.Error("answered by hand")
	}
	client.Travel(time.Minute)
	if n := len(must(lgpddsar.Overdue(ctx))); n != 1 {
		t.Errorf("overdue = %d: deadline of 0 days", n)
	}
	client.Command("lgpd:dsar-overdue").AssertSuccessful().AssertErrorOutputContains("1 overdue")
	if err := dsar.Complete(ctx, &sharing, "Only our payment processor."); err != nil {
		t.Fatal(err)
	}
	if n := len(must(lgpddsar.Overdue(ctx))); n != 0 {
		t.Errorf("overdue after complete = %d", n)
	}

	correction := must(dsar.Open(ctx, lgpddsar.Correction, nil, lgpddsar.Requester{}))
	if err := dsar.Reject(ctx, &correction, "Identity not confirmed"); err != nil {
		t.Fatal(err)
	}
	if correction.Status != lgpddsar.Rejected || dsar.Complete(ctx, &correction, "") == nil {
		t.Errorf("rejected = %+v", correction)
	}
}
