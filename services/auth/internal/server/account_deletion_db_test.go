package server

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The schema check reads the table definitions of the repository; this test
// runs the statements for real. It is opt-in: set GGID_TEST_DATABASE_URL to a
// throwaway PostgreSQL built from deploy/migrations, after the backup_codes
// DDL of PgBackupCodeRepo.EnsureSchema has been applied too (the auth service
// creates that table itself at start-up, no migration script does).
//
// Every statement runs with exactly as many arguments as handleAccountDeletion
// passes it, counted from http.go. r261 shipped purgePasswordHistory with one
// placeholder and two arguments: the columns existed, the definitions agreed,
// and production logged "mismatched param and argument count" on every
// deletion until the statement was run against a database.
func TestAccountDeletionStatementsRunOnADatabase(t *testing.T) {
	url := os.Getenv("GGID_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("GGID_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	var backupCodes bool
	err = pool.QueryRow(ctx, `select count(*) > 0 from information_schema.tables
		where table_schema = 'public' and table_name = 'backup_codes'`).Scan(&backupCodes)
	if err != nil || !backupCodes {
		t.Skip("the database has no backup_codes table; apply PgBackupCodeRepo.EnsureSchema's DDL first")
	}

	calls := statementCalls(t)
	value := reflect.ValueOf(accountDeletionSQL)
	typ := value.Type()

	user, tenant := uuid.New(), uuid.New()
	other, otherTenant := uuid.New(), uuid.New()
	client, session, otherSession := uuid.New(), uuid.New(), uuid.New()
	name, otherName := "deletion-test-"+user.String()[:8], "deletion-test-"+other.String()[:8]

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seeding: %v", err)
		}
	}
	exec(`insert into users (id, tenant_id, username, email) values ($1, $2, $3, $4)`, user, tenant, name, name+"@example.invalid")
	exec(`insert into users (id, tenant_id, username, email) values ($1, $2, $3, $4)`, other, otherTenant, otherName, otherName+"@example.invalid")
	exec(`insert into sessions (id, tenant_id, user_id, token_hash, expires_at) values ($1, $2, $3, 'sh', now() + interval '1 day')`, session, tenant, user)
	exec(`insert into sessions (id, tenant_id, user_id, token_hash, expires_at) values ($1, $2, $3, 'sh', now() + interval '1 day')`, otherSession, otherTenant, other)
	exec(`insert into credentials (tenant_id, user_id, identifier, secret) values ($1, $2, $3, 'x')`, tenant, user, name)
	exec(`insert into credentials (tenant_id, user_id, identifier, secret) values ($1, $2, $3, 'x')`, otherTenant, other, otherName)
	exec(`insert into refresh_tokens (tenant_id, user_id, session_id, token_hash, expires_at) values ($1, $2, $3, 'r', now() + interval '1 day')`, tenant, user, session)
	exec(`insert into refresh_tokens (tenant_id, user_id, session_id, token_hash, expires_at) values ($1, $2, $3, 'r', now() + interval '1 day')`, otherTenant, other, otherSession)
	for _, h := range []string{"h1", "h2"} {
		exec(`insert into oidc_refresh_tokens (tenant_id, user_id, client_id, token_hash, expires_at)
			values ($1, $2, $3, $4, now() + interval '1 day')`, tenant, user, client, h)
	}
	exec(`insert into oidc_refresh_tokens (tenant_id, user_id, client_id, token_hash, expires_at)
		values ($1, $2, $3, 'h3', now() + interval '1 day')`, otherTenant, other, client)
	for _, h := range []string{"p1", "p2"} {
		exec(`insert into password_history (user_id, password_hash) values ($1, $2)`, user, h)
	}
	exec(`insert into password_history (user_id, password_hash) values ($1, 'p3')`, other)
	for _, x := range []string{"apple-1", "google-2"} {
		exec(`insert into user_external_identities (user_id, provider, external_id) values ($1, 'test', $2)`, user, x)
	}
	exec(`insert into user_external_identities (user_id, provider, external_id) values ($1, 'test', 'control')`, other)
	for _, h := range []string{"b1", "b2"} {
		exec(`insert into backup_codes (id, tenant_id, user_id, code_hash) values ($1, $2, $3, $4)`, uuid.New(), tenant, user, h)
	}
	exec(`insert into backup_codes (id, tenant_id, user_id, code_hash) values ($1, $2, $3, 'b3')`, uuid.New(), otherTenant, other)
	for _, s := range []string{"m1", "m2"} {
		exec(`insert into mfa_devices (tenant_id, user_id, secret) values ($1, $2, $3)`, tenant, user, s)
	}
	exec(`insert into mfa_devices (tenant_id, user_id, secret) values ($1, $2, 'm3')`, otherTenant, other)

	// The statements in the handler's order, each with its own argument count.
	// One row is seeded for the user on the first four tables and two on the
	// last five.
	want := []int64{1, 1, 1, 1, 2, 2, 2, 2, 2}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i).Name
		stmt := value.Field(i).String()
		args := make([]any, calls[field])
		for a := range args {
			args[a] = tenant.String()
		}
		if len(args) > 0 {
			args[0] = user.String()
		}
		tag, err := tx.Exec(ctx, stmt, args...)
		if err != nil {
			t.Errorf("%s (%d argument(s)): %v\n  statement: %s", field, len(args), err, stmt)
			continue
		}
		if i < len(want) && tag.RowsAffected() != want[i] {
			t.Errorf("%s: %d row(s) affected, want %d", field, tag.RowsAffected(), want[i])
		}
	}
	if t.Failed() {
		return
	}

	// Every count must be 0: the deleted account is dealt with on all nine
	// tables, the control account in the other tenant is untouched.
	var wrong [18]int
	err = tx.QueryRow(ctx, `select
		(select count(*) from users where id = $1 and (deleted_at is null or status <> 'deleted')),
		(select count(*) from users where id = $2 and (deleted_at is not null or status = 'deleted')),
		(select count(*) from sessions where user_id = $1 and revoked_at is null),
		(select count(*) from sessions where user_id = $2 and revoked_at is not null),
		(select count(*) from credentials where user_id = $1 and enabled),
		(select count(*) from credentials where user_id = $2 and not enabled),
		(select count(*) from refresh_tokens where user_id = $1 and revoked_at is null),
		(select count(*) from refresh_tokens where user_id = $2 and revoked_at is not null),
		(select count(*) from oidc_refresh_tokens where user_id = $1 and not revoked),
		(select count(*) from oidc_refresh_tokens where user_id = $2 and revoked),
		(select count(*) from password_history where user_id = $1),
		(select count(*) from password_history where user_id = $2) - 1,
		(select count(*) from user_external_identities where user_id = $1),
		(select count(*) from user_external_identities where user_id = $2) - 1,
		(select count(*) from backup_codes where user_id = $1),
		(select count(*) from backup_codes where user_id = $2) - 1,
		(select count(*) from mfa_devices where user_id = $1),
		(select count(*) from mfa_devices where user_id = $2) - 1`,
		user, other).Scan(&wrong[0], &wrong[1], &wrong[2], &wrong[3], &wrong[4], &wrong[5], &wrong[6], &wrong[7],
		&wrong[8], &wrong[9], &wrong[10], &wrong[11], &wrong[12], &wrong[13], &wrong[14], &wrong[15], &wrong[16], &wrong[17])
	if err != nil {
		t.Fatal(err)
	}
	labels := []string{"users deleted", "users control", "sessions revoked", "sessions control", "credentials disabled",
		"credentials control", "refresh_tokens revoked", "refresh_tokens control", "oidc_refresh_tokens revoked",
		"oidc_refresh_tokens control", "password_history purged", "password_history control", "user_external_identities purged",
		"user_external_identities control", "backup_codes purged",
		"backup_codes control", "mfa_devices purged", "mfa_devices control"}
	for i, n := range wrong {
		if n != 0 {
			t.Errorf("after the statements: %s: %d row(s) in the wrong state", labels[i], n)
		}
	}
	fmt.Printf("account deletion on a database: 9 statements ran with the handler's arguments, %d of 18 checks in the wrong state\n",
		len(wrong)-countZeros(wrong[:]))
}

func countZeros(xs []int) int {
	n := 0
	for _, x := range xs {
		if x == 0 {
			n++
		}
	}
	return n
}
