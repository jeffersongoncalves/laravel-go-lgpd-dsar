![Laravel Go LGPD DSAR](banners/laravel-go-lgpd-dsar.png)

# Laravel Go LGPD DSAR

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-lgpd-dsar?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-lgpd-dsar/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-lgpd-dsar/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-lgpd-dsar/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-lgpd-dsar?style=flat-square)](LICENSE.md)

LGPD data subject requests (art. 18) for [Laravel for Go](https://go.laravel.com): open a request, verify the requester, fulfil access and portability (a JSON export on a disk) or anonymization and deletion (the erasure of [laravel-go-privacy](https://github.com/jeffersongoncalves/laravel-go-privacy)) on its own, answer the other rights by hand, track the 15-day deadline (art. 19, II) and list overdue requests (`lgpd:dsar-overdue`).

Go port of [jeffersongoncalves/laravel-lgpd-dsar](https://github.com/jeffersongoncalves/laravel-lgpd-dsar).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-lgpd-dsar
```

```go
import (
	"github.com/jeffersongoncalves/laravel-go-lgpd"
	"github.com/jeffersongoncalves/laravel-go-lgpd-dsar"
	"github.com/jeffersongoncalves/laravel-go-privacy"
)

laravel.Options{
	Packages: []laravel.Package{
		lgpd.New(func(cfg *privacy.Config) {
			cfg.Models = []privacy.Model{
				{Name: "User", Table: "users", Fields: []privacy.Field{{Column: "email", Anonymize: privacy.Mask}}},
				{Name: "Order", Table: "orders", Fields: []privacy.Field{{Column: "address"}}},
			}
		}),
		lgpddsar.New(func(cfg *lgpddsar.Config) {
			// orders.user_id points at the subject: their orders are theirs too
			cfg.Related = []lgpddsar.Related{{Model: "Order", Column: "user_id"}}
		}),
	},
}
```

| Env | Default | |
|---|---|---|
| `LGPD_DSAR_DEADLINE_DAYS` | `15` | Days to answer (art. 19, II) |
| `LGPD_DSAR_DISK` | default disk | Disk of the exports |
| `LGPD_DSAR_DIRECTORY` | `lgpd/dsar` | Directory of the exports |

The `lgpd_dsar_requests` migration is registered by the package.

## Usage

```go
dsar := lgpddsar.From(r)
ana := privacy.NewSubject("User", user.ID)

req, err := dsar.Open(r, lgpddsar.Access, nil, lgpddsar.Requester{Email: "ana@example.com"})
dsar.Verify(r, &req, &ana)                 // identity checked, subject attached
dsar.Fulfil(r, &req, "Sent by email")      // export to lgpd/dsar/request-1.json, completed

dsar.Fulfil(r, &deletion, "")              // anonymization / deletion: erase every record
dsar.Complete(r, &sharing, "Only our payment processor.") // rights answered by hand
dsar.Reject(r, &correction, "Identity not confirmed")     // art. 18, § 4

dsar.Export(r, ana)                        // {"User": [{..}], "Order": [{..}, {..}]}
lgpddsar.Overdue(r)                        // open requests past their deadline
```

```bash
your-app lgpd:dsar-overdue
```

Every function returns an `error` (closed, unverified or by-hand request, no subject, unknown model, query and disk errors). Differences from the PHP package: no notifications or events (check `Overdue` from your own schedule), and a subject's records are its own privacy model plus `Related` ones.

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
