// Package lgpddsar is LGPD data subject requests (art. 18) for Laravel for Go: open a request,
// verify the requester, fulfil access and portability (a JSON export on a disk) or anonymization
// and deletion (the privacy engine's erasure) on its own, answer the other rights by hand, track
// the 15-day deadline (art. 19, II) and list overdue requests (lgpd:dsar-overdue).
package lgpddsar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/console"
	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/schema"
	"go.laravel.com/storage"

	"github.com/jeffersongoncalves/laravel-go-privacy"
)

// RequestType is a data subject right (LGPD art. 18).
type RequestType string

const (
	Confirmation       RequestType = "confirmation"        // I: confirm processing exists
	Access             RequestType = "access"              // II: access the data
	Correction         RequestType = "correction"          // III: correct the data
	Anonymization      RequestType = "anonymization"       // IV: anonymize, block or delete
	Portability        RequestType = "portability"         // V: portability
	Deletion           RequestType = "deletion"            // VI: delete data processed with consent
	SharingInformation RequestType = "sharing_information" // VII: who the data was shared with
	ConsentInformation RequestType = "consent_information" // VIII: refusing consent
	ConsentRevocation  RequestType = "consent_revocation"  // IX: revoke consent
)

// IsAutomatic reports the types Fulfil handles on its own; the others are answered by hand, then
// Complete.
func (t RequestType) IsAutomatic() bool {
	return t == Access || t == Portability || t == Anonymization || t == Deletion
}

// Statuses.
const (
	Pending   = "pending"
	Completed = "completed"
	Rejected  = "rejected"
)

// Request is a data subject request.
type Request struct {
	ID             int64
	SubjectType    *string
	SubjectID      *string
	RequesterName  *string
	RequesterEmail *string
	Type           RequestType
	Status         string
	Details        *string
	Response       *string
	ExportPath     *string
	DueAt          time.Time
	VerifiedAt     *time.Time
	CompletedAt    *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (Request) TableName() string { return "lgpd_dsar_requests" }

func (r Request) IsOpen() bool     { return r.Status == Pending }
func (r Request) IsVerified() bool { return r.VerifiedAt != nil }
func (r Request) IsOverdue() bool  { return r.IsOpen() && r.DueAt.Before(time.Now()) }

// Subject is the data subject, once known.
func (r Request) Subject() (privacy.Subject, bool) {
	if r.SubjectType == nil || r.SubjectID == nil {
		return privacy.Subject{}, false
	}
	return privacy.Subject{Kind: *r.SubjectType, ID: *r.SubjectID}, true
}

// Requester is who asks, when not (yet) a known user.
type Requester struct{ Name, Email, Details string }

// Related says that rows of the privacy model Model whose Column holds the subject's id belong
// to the subject too. Key is the model's key column (default id).
type Related struct{ Model, Column, Key string }

// Config is from LGPD_DSAR_*.
type Config struct {
	// DeadlineDays: LGPD_DSAR_DEADLINE_DAYS, default 15 (art. 19, II).
	DeadlineDays int
	// Disk: LGPD_DSAR_DISK (the default disk when empty); Directory: LGPD_DSAR_DIRECTORY (lgpd/dsar).
	Disk, Directory string
	Related         []Related
}

// Package registers the lgpd_dsar_requests migration and lgpd:dsar-overdue.
type Package struct {
	configure []func(cfg *Config)
	config    Config
}

// New returns the package. configure runs after the env vars.
func New(configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, config: Config{DeadlineDays: 15, Directory: "lgpd/dsar"}}
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// Register reads LGPD_DSAR_*, adds the migration, the command and the service.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := Config{DeadlineDays: env.Int("LGPD_DSAR_DEADLINE_DAYS", 15), Disk: env.String("LGPD_DSAR_DISK", ""),
		Directory: env.String("LGPD_DSAR_DIRECTORY", "lgpd/dsar")}
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg
	app.Services(p)
	app.Migrations(Migrations...)
	app.Commands(OverdueCommand{})
	return nil
}

// From resolves the registered service.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

// Open opens a request due in DeadlineDays. subject may be nil.
func (p *Package) Open(ctx context.Context, kind RequestType, subject *privacy.Subject, requester Requester) (Request, error) {
	r := Request{Type: kind, Status: Pending, DueAt: date.Now(ctx).AddDate(0, 0, p.config.DeadlineDays),
		RequesterName: opt(requester.Name), RequesterEmail: opt(requester.Email), Details: opt(requester.Details)}
	if subject != nil {
		r.SubjectType, r.SubjectID = &subject.Kind, &subject.ID
	}
	err := model.Create(ctx, &r)
	return r, err
}

// Verify marks the requester's identity as checked, attaching subject when not nil.
func (p *Package) Verify(ctx context.Context, r *Request, subject *privacy.Subject) error {
	values := db.Values{"verified_at": date.Now(ctx)}
	if subject != nil {
		values["subject_type"], values["subject_id"] = subject.Kind, subject.ID
	}
	return model.Update(ctx, r, values)
}

func closed(r *Request) error {
	if r.IsOpen() {
		return nil
	}
	return fmt.Errorf("lgpddsar: request [%d] is already closed", r.ID)
}

// Fulfil handles an automatic request (access and portability: export to a file; anonymization
// and deletion: erase), then completes it. It fails for a closed, unverified or by-hand request,
// or one without a subject.
func (p *Package) Fulfil(ctx context.Context, r *Request, response string) error {
	if err := closed(r); err != nil {
		return err
	}
	if !r.IsVerified() {
		return fmt.Errorf("lgpddsar: verify the requester's identity before fulfilling request [%d]", r.ID)
	}
	if !r.Type.IsAutomatic() {
		return fmt.Errorf("lgpddsar: requests of type [%s] are answered by hand: call Complete when done", r.Type)
	}
	subject, ok := r.Subject()
	if !ok {
		return fmt.Errorf("lgpddsar: request [%d] has no data subject: pass one to Verify", r.ID)
	}
	if r.Type == Access || r.Type == Portability {
		path, err := p.ExportToFile(ctx, subject, fmt.Sprintf("request-%d.json", r.ID))
		if err != nil {
			return err
		}
		if err := model.Update(ctx, r, db.Values{"export_path": path}); err != nil {
			return err
		}
	} else if _, err := p.Erase(ctx, subject); err != nil {
		return err
	}
	return closeAs(ctx, r, Completed, response)
}

// Complete closes a request answered by hand.
func (p *Package) Complete(ctx context.Context, r *Request, response string) error {
	if err := closed(r); err != nil {
		return err
	}
	return closeAs(ctx, r, Completed, response)
}

// Reject refuses a request, with the reason (art. 18, § 4).
func (p *Package) Reject(ctx context.Context, r *Request, reason string) error {
	if err := closed(r); err != nil {
		return err
	}
	return closeAs(ctx, r, Rejected, reason)
}

func closeAs(ctx context.Context, r *Request, status, response string) error {
	return model.Update(ctx, r, db.Values{"status": status, "response": opt(response), "completed_at": date.Now(ctx)})
}

// Record is one record of a subject: a privacy model name and its key.
type Record struct {
	Model string
	ID    any
}

// key is the id as the column most likely holds it: an integer when it parses as one.
func key(id string) any {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		return n
	}
	return id
}

// Records lists every record of the subject: its own row when its kind is a privacy model, plus
// the Related models' rows pointing at it.
func (p *Package) Records(ctx context.Context, subject privacy.Subject) ([]Record, error) {
	engine := privacy.From(ctx)
	var found []Record
	if _, err := engine.Export(ctx, subject.Kind, key(subject.ID)); err == nil {
		found = append(found, Record{subject.Kind, key(subject.ID)})
	} else if !errors.Is(err, privacy.ErrUnknownModel) && !db.IsNotFound(err) {
		return nil, err
	}
	tables := map[string]string{}
	for _, row := range engine.Inventory() {
		tables[row["model"]] = row["table"]
	}
	for _, rel := range p.config.Related {
		table, ok := tables[rel.Model]
		if !ok {
			return nil, fmt.Errorf("%w %q: declare it in privacy.Config.Models", privacy.ErrUnknownModel, rel.Model)
		}
		column := rel.Key
		if column == "" {
			column = "id"
		}
		ids, err := db.Table(table).Where(rel.Column, "=", key(subject.ID)).OrderBy(column).Pluck[any](ctx, column)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			found = append(found, Record{rel.Model, id})
		}
	}
	return found, nil
}

// Export returns the subject's declared personal data, grouped by privacy model:
// {"User": [{..}], "Order": [..]}.
func (p *Package) Export(ctx context.Context, subject privacy.Subject) (map[string][]map[string]any, error) {
	records, err := p.Records(ctx, subject)
	if err != nil {
		return nil, err
	}
	data := map[string][]map[string]any{}
	for _, r := range records {
		row, err := privacy.From(ctx).Export(ctx, r.Model, r.ID)
		if err != nil {
			return nil, err
		}
		data[r.Model] = append(data[r.Model], row)
	}
	return data, nil
}

// ExportToFile writes Export as indented JSON at <Directory>/<filename> on the configured disk
// and returns the path.
func (p *Package) ExportToFile(ctx context.Context, subject privacy.Subject, filename string) (string, error) {
	data, err := p.Export(ctx, subject)
	if err != nil {
		return "", err
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return "", err
	}
	path := strings.Trim(p.config.Directory, "/") + "/" + filename
	disk := storage.From(ctx)
	if p.config.Disk != "" {
		disk = disk.Disk(p.config.Disk)
	}
	return path, disk.Put(ctx, path, b)
}

// Erase anonymizes every record of the subject (each field's strategy; tombstoned and audited by
// the engine) and returns how many records.
func (p *Package) Erase(ctx context.Context, subject privacy.Subject) (int, error) {
	records, err := p.Records(ctx, subject)
	if err != nil {
		return 0, err
	}
	for _, r := range records {
		if _, err := privacy.From(ctx).Anonymize(ctx, r.Model, r.ID); err != nil {
			return 0, err
		}
	}
	return len(records), nil
}

// Overdue returns the open requests past their deadline, oldest first.
func Overdue(ctx context.Context) ([]Request, error) {
	return model.Query[Request]().WhereEq("status", Pending).Where("due_at", "<", date.Now(ctx)).OrderBy("due_at").Get(ctx)
}

// OverdueCommand is lgpd:dsar-overdue.
type OverdueCommand struct{}

func (OverdueCommand) Name() string        { return "lgpd:dsar-overdue" }
func (OverdueCommand) Description() string { return "List overdue LGPD data subject requests" }
func (OverdueCommand) Run(ctx context.Context, out *console.Console) error {
	requests, err := Overdue(ctx)
	if err != nil {
		return err
	}
	if len(requests) == 0 {
		out.Info("No overdue data subject requests.")
		return nil
	}
	for _, r := range requests {
		out.Line(fmt.Sprintf("#%d %s due %s", r.ID, r.Type, r.DueAt.Format(time.DateTime)))
	}
	out.Warnf("%d overdue data subject request(s).", len(requests))
	return nil
}

// Migrations creates lgpd_dsar_requests; Register adds it.
var Migrations = []db.Migration{{Name: "2026_12_07_000000_create_lgpd_dsar_requests_table", Run: func(ctx context.Context) error {
	return schema.Create(ctx, "lgpd_dsar_requests", func(t *schema.Blueprint) {
		t.ID()
		// String keys: subjects may use int, UUID or ULID keys. Null until the requester is identified.
		t.String("subject_type").Nullable()
		t.String("subject_id").Nullable()
		t.String("requester_name").Nullable()
		t.String("requester_email").Nullable()
		t.String("type").Length(30)
		t.String("status").Length(20).Index()
		t.Text("details").Nullable()
		t.Text("response").Nullable()
		t.String("export_path").Nullable()
		t.Timestamp("due_at").Index()
		t.Timestamp("verified_at").Nullable()
		t.Timestamp("completed_at").Nullable()
		t.Timestamps()
		t.Index("subject_type", "subject_id")
	})
}}}

func opt(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
