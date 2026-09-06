package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/mail"
	"time"

	"github.com/ggid/ggid/services/identity/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ImportJob represents an async user import job.
type ImportJob struct {
	ID          string           `json:"id"`
	TenantID    uuid.UUID        `json:"tenant_id"`
	Format      string           `json:"format"` // json or csv
	Status      string           `json:"status"` // pending, processing, completed, failed
	Total       int              `json:"total"`
	Imported    int              `json:"imported"`
	Failed      int              `json:"failed"`
	Errors      []ImportRowError `json:"errors,omitempty"`
	StartedAt   *time.Time       `json:"started_at,omitempty"`
	CompletedAt *time.Time       `json:"completed_at,omitempty"`
	CreatedAt   time.Time        `json:"created_at"`
}

// ImportRowError records a failed row during import.
type ImportRowError struct {
	Row      int    `json:"row"`
	Username string `json:"username,omitempty"`
	Error    string `json:"error"`
}

// importJobRepo manages import_jobs in PostgreSQL.
type importJobRepo struct {
	pool *pgxpool.Pool
}

func newImportJobRepo(pool *pgxpool.Pool) *importJobRepo {
	return &importJobRepo{pool: pool}
}

func (r *importJobRepo) EnsureSchema(ctx context.Context) error {
	_, err := r.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS import_jobs (
			id           TEXT PRIMARY KEY,
			tenant_id    UUID NOT NULL,
			format       TEXT NOT NULL DEFAULT 'json',
			status       TEXT NOT NULL DEFAULT 'pending',
			total        INTEGER NOT NULL DEFAULT 0,
			imported     INTEGER NOT NULL DEFAULT 0,
			failed       INTEGER NOT NULL DEFAULT 0,
			errors       JSONB DEFAULT '[]'::jsonb,
			started_at   TIMESTAMPTZ,
			completed_at TIMESTAMPTZ,
			created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
		);
		CREATE INDEX IF NOT EXISTS idx_import_jobs_tenant ON import_jobs(tenant_id);
	`)
	return err
}

func (r *importJobRepo) Create(ctx context.Context, job *ImportJob) error {
	_, err := r.pool.Exec(ctx,
		`INSERT INTO import_jobs (id, tenant_id, format, status, total, imported, failed, errors, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`,
		job.ID, job.TenantID, job.Format, job.Status, job.Total, job.Imported, job.Failed,
		"[]", job.CreatedAt,
	)
	return err
}

func (r *importJobRepo) Get(ctx context.Context, id string) (*ImportJob, error) {
	row := r.pool.QueryRow(ctx,
		`SELECT id, tenant_id, format, status, total, imported, failed, errors, started_at, completed_at, created_at
		 FROM import_jobs WHERE id = $1`, id)

	job := &ImportJob{}
	var errorsJSON []byte
	var startedAt, completedAt *time.Time

	err := row.Scan(&job.ID, &job.TenantID, &job.Format, &job.Status, &job.Total,
		&job.Imported, &job.Failed, &errorsJSON, &startedAt, &completedAt, &job.CreatedAt)
	if err != nil {
		return nil, err
	}

	job.StartedAt = startedAt
	job.CompletedAt = completedAt
	if len(errorsJSON) > 0 && string(errorsJSON) != "[]" {
		_ = json.Unmarshal(errorsJSON, &job.Errors)
	}

	return job, nil
}

func (r *importJobRepo) List(ctx context.Context, tenantID uuid.UUID) ([]*ImportJob, error) {
	rows, err := r.pool.Query(ctx,
		`SELECT id, tenant_id, format, status, total, imported, failed, errors, started_at, completed_at, created_at
		 FROM import_jobs WHERE tenant_id = $1 ORDER BY created_at DESC LIMIT 50`, tenantID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var jobs []*ImportJob
	for rows.Next() {
		job := &ImportJob{}
		var errorsJSON []byte
		var startedAt, completedAt *time.Time

		if err := rows.Scan(&job.ID, &job.TenantID, &job.Format, &job.Status, &job.Total,
			&job.Imported, &job.Failed, &errorsJSON, &startedAt, &completedAt, &job.CreatedAt); err != nil {
			slog.Warn("import job scan error", "error", err)
			continue
		}
		job.StartedAt = startedAt
		job.CompletedAt = completedAt
		if len(errorsJSON) > 0 && string(errorsJSON) != "[]" {
			_ = json.Unmarshal(errorsJSON, &job.Errors)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil { // (#172 R71)
		return nil, err
	}
	return jobs, nil
}

func (r *importJobRepo) UpdateProgress(ctx context.Context, id string, imported, failed int, errors []ImportRowError) error {
	errorsJSON, _ := json.Marshal(errors)
	_, err := r.pool.Exec(ctx,
		`UPDATE import_jobs SET imported = $2, failed = $3, errors = $4 WHERE id = $1`,
		id, imported, failed, errorsJSON)
	return err
}

func (r *importJobRepo) StartProcessing(ctx context.Context, id string) error {
	now := time.Now().UTC()
	_, err := r.pool.Exec(ctx,
		`UPDATE import_jobs SET status = 'processing', started_at = $2 WHERE id = $1`,
		id, now)
	return err
}

func (r *importJobRepo) Complete(ctx context.Context, id string, imported, failed int, errors []ImportRowError) error {
	now := time.Now().UTC()
	errorsJSON, _ := json.Marshal(errors)
	_, err := r.pool.Exec(ctx,
		`UPDATE import_jobs SET status = 'completed', imported = $2, failed = $3, errors = $4, completed_at = $5 WHERE id = $1`,
		id, imported, failed, errorsJSON, now)
	return err
}

// ImportUserRecord represents a single user to import.
type ImportUserRecord struct {
	Username    string `json:"username"`
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
}

// ProcessImportRecords validates and creates users in batches.
// It updates the job progress after each batch.
func (h *HTTPHandler) ProcessImportRecords(ctx context.Context, jobID string, tenantID uuid.UUID, records []ImportUserRecord) {
	repo := h.importJobRepo
	if repo == nil {
		slog.Error("import job repo not configured")
		return
	}

	// (#358 R169) job-state writes use a FRESH short context DERIVED PER
	// WRITE, decoupled from the 30-min work ctx: when the work deadline
	// fires mid-loop the old code called repo.Complete on the EXPIRED ctx,
	// which failed (error only logged) and stranded the job at 'processing'
	// forever. (sa-62 catch: deriving ONE 30s wctx up front expires ~166
	// rows into every real job - the same stranding, sooner. Fresh per
	// write, explicit cancel; defer is unusable inside the row loop.)
	stateWriteCtx := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(context.Background(), 30*time.Second)
	}

	if wctx, wcancel := stateWriteCtx(); true {
		err := repo.StartProcessing(wctx, jobID)
		wcancel()
		if err != nil {
			slog.Error("failed to mark job as processing", "job_id", jobID, "error", err)
		}
	}

	var importErrors []ImportRowError
	imported := 0
	failed := 0

	// (#157 R64) bulk quota headroom check: imports used to bypass tenant
	// user limits entirely (enforcement was never wired). Fail the job
	// up-front with a visible row error when the batch exceeds remaining
	// headroom, rather than importing past the limit.
	if h.quotaRepo != nil {
		allowed, remaining, qerr := h.quotaRepo.CheckQuota(ctx, tenantID.String(), "user_count")
		if qerr != nil {
			importErrors = append(importErrors, ImportRowError{
				Row: 0, Error: "quota service unavailable; import aborted",
			})
			if wctx, wcancel := stateWriteCtx(); true {
				err := repo.Complete(wctx, jobID, 0, len(records), importErrors)
				wcancel()
				if err != nil {
					slog.Error("failed to complete (abort) import job", "job_id", jobID, "error", err)
				}
			}
			return
		}
		if !allowed || remaining < len(records) {
			importErrors = append(importErrors, ImportRowError{
				Row: 0, Error: fmt.Sprintf("import exceeds remaining user quota (%d rows, %d remaining)", len(records), remaining),
			})
			if wctx, wcancel := stateWriteCtx(); true {
				err := repo.Complete(wctx, jobID, 0, len(records), importErrors)
				wcancel()
				if err != nil {
					slog.Error("failed to complete (quota) import job", "job_id", jobID, "error", err)
				}
			}
			return
		}
	}

	for i, rec := range records {
		rowNum := i + 1

		// (#358 R169) work-deadline exhaustion previously ran the loop to
		// the end failing every remaining row AND stranded the job (see
		// wctx note above). Stop cleanly at the deadline with a visible
		// marker row; already-imported counts survive via the wctx write.
		if err := ctx.Err(); err != nil {
			importErrors = append(importErrors, ImportRowError{
				Row: rowNum, Username: rec.Username,
				Error: fmt.Sprintf("job aborted: work deadline exceeded (%v); remaining rows not processed", err),
			})
			failed += len(records) - i
			break
		}

		// Validate email format.
		if rec.Email == "" || !isValidEmail(rec.Email) {
			failed++
			importErrors = append(importErrors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "invalid or missing email",
			})
			continue
		}

		// Validate username.
		if rec.Username == "" {
			failed++
			importErrors = append(importErrors, ImportRowError{
				Row: rowNum, Error: "missing username",
			})
			continue
		}

		// Validate password strength (min 8 chars).
		if len(rec.Password) < 8 {
			failed++
			importErrors = append(importErrors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "password too short (min 8 chars)",
			})
			continue
		}

		// Try to create the user.
		_, err := h.svc.CreateUser(ctx, &domain.CreateUserInput{
			TenantID:    tenantID,
			Username:    rec.Username,
			Email:       rec.Email,
			Password:    rec.Password,
			DisplayName: rec.DisplayName,
		})
		if err != nil {
			failed++
			// Log the real error internally but expose only a generic
			// message to avoid leaking DB internals (constraint names,
			// connection details, etc.) via the job status API.
			slog.Warn("import create user failed",
				"job_id", jobID, "row", rowNum,
				"username", rec.Username, "error", err)
			importErrors = append(importErrors, ImportRowError{
				Row: rowNum, Username: rec.Username, Error: "user creation failed",
			})
			continue
		}

		imported++

		// Commit progress every 100 rows.
		if (i+1)%100 == 0 {
			if wctx, wcancel := stateWriteCtx(); true {
				_ = repo.UpdateProgress(wctx, jobID, imported, failed, importErrors)
				wcancel()
			}
		}
	}

	// (#270 R110) the post-import usage increment is GONE: each created
	// row now claims its user_count unit inside IdentityService.CreateUser
	// (the old check-then-act pattern here both raced and, with the service
	// claim in place, would have double-counted every imported user).

	// Mark job as complete (fresh per-write ctx: terminal write must
	// survive an expired work deadline - a single transient failure here
	// used to strand the job at 'processing' with the counts frozen at the
	// last tick).
	if wctx, wcancel := stateWriteCtx(); true {
		err := repo.Complete(wctx, jobID, imported, failed, importErrors)
		wcancel()
		if err != nil {
			slog.Error("failed to complete import job", "job_id", jobID, "error", err)
		}
	}

	slog.Info("import job completed",
		"job_id", jobID,
		"total", len(records),
		"imported", imported,
		"failed", failed)
}

// isValidEmail performs a basic email format check.
func isValidEmail(email string) bool {
	return isValidEmailFormat(email)
}

// isValidEmailFormat validates an email using net/mail.AddressParser.
func isValidEmailFormat(email string) bool {
	_, err := mail.ParseAddress(email)
	return err == nil
}
