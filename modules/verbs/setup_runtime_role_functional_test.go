package verbs

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/pgbin"
	"github.com/mas-bandwidth/nova-sprint/v2/modules/store"
)

func TestFunctionalSprintRoleSCRAM(t *testing.T) { // unitlint: serial, it sets the process environment (t.Setenv)
	if os.Getenv("NOVA_FUNCTIONAL") != "1" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	srv := pgbin.Start(t, roleServer)
	dir, port := srv.Dir, srv.Port
	socket := srv.Socket
	super, err := pgx.Connect(ctx, socket)
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close(ctx)
	if _, err = super.Exec(ctx, "CREATE ROLE nova_admin CREATEDB CREATEROLE LOGIN PASSWORD 'fixture-admin'; ALTER DATABASE postgres OWNER TO nova_admin"); err != nil {
		t.Fatal(err)
	}
	dsn := fmt.Sprintf("postgres://nova_admin@127.0.0.1:%d/postgres?sslmode=disable", port)
	if err = provisionSprintRole(ctx, dsn, "fixture-admin", "fixture-sprint", true); err != nil {
		t.Fatal(err)
	}
	var canSet bool
	if err = super.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_auth_members WHERE roleid='nova_sprint'::regrole AND member='nova_admin'::regrole AND set_option)`).Scan(&canSet); err != nil || canSet {
		t.Fatal("temporary role grant persisted", err)
	}
	var hash1, hash2 string
	if err = super.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname='nova_sprint'").Scan(&hash1); err != nil {
		t.Fatal(err)
	}
	if err = ProvisionSprintRole(ctx, dsn, "fixture-admin", "fixture-sprint"); err != nil {
		t.Fatal(err)
	}
	if err = super.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname='nova_sprint'").Scan(&hash2); err != nil || hash1 != hash2 {
		t.Fatal("repeated setup changed credential", err)
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User = "nova_sprint"
	cfg.Password = "fixture-sprint"
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("SCRAM login failed")
	}
	_ = conn.Close(ctx)
	t.Setenv("NOVA_PG_DSN", dsn)
	t.Setenv(sprintPasswordName, "fixture-sprint")
	t.Setenv("NOVA_SPRINT_BACKUP_DIR", filepath.Join(dir, "backups"))
	t.Setenv("PGPASSWORD", "wrong-ambient-fixture")
	ready, err := SprintStoreChild(ctx, false, "v2.0.0")
	if err != nil || ready {
		t.Fatal("unmigrated store appeared ready", err)
	}
	ready, err = SprintStoreChild(ctx, true, "v2.0.0")
	if err != nil || !ready {
		t.Fatal("store setup failed", err)
	}
	ready, err = SprintStoreChild(ctx, false, "v2.0.0")
	if err != nil || !ready {
		t.Fatal("store repeat failed", err)
	}
	sprintURL, err := sprintDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := store.Open(ctx, sprintURL, "fixture-sprint")
	if err != nil {
		t.Fatal("open failed")
	}
	defer pg.Close()
	rec, err := pg.Apply(ctx, store.Op{ID: "test-store", Epoch: 1, Actor: "test", Kind: "test", At: time.Unix(1000, 0), Writes: []store.Write{store.PutStream{Name: "s", Repo: "o/r", Base: "main", Pos: 1}}})
	if err != nil || !rec.Accepted {
		t.Fatal("test write failed", err)
	}
	ready, err = SprintStoreChild(ctx, false, "v2.0.0")
	if err != nil || !ready {
		t.Fatal("later event invalidated backup", err)
	}
	files, err := filepath.Glob(filepath.Join(dir, "backups", "attempt-*", "sprint-e*-s*.sql"))
	if err != nil || len(files) != 1 {
		t.Fatal("initial backup missing", err)
	}
	if err = os.WriteFile(files[0], []byte("corrupt fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	ready, err = SprintStoreChild(ctx, true, "v2.0.0")
	if err != nil || !ready {
		t.Fatal("backup recovery failed", err)
	}
	files, err = filepath.Glob(filepath.Join(dir, "backups", "attempt-*", "sprint-e*-s*.sql"))
	if err != nil || len(files) != 2 {
		t.Fatal("old backup evidence not preserved", err)
	}
}

// TestFunctionalReadyStoreOwesTheFriendCopy: a store already set up and
// ready is not ready while config.friends still has width and tiers for a
// friend the store holds no friend:<name> record for, so up's store step
// installs, which copies them; then it is ready again, and stays so.
func TestFunctionalReadyStoreOwesTheFriendCopy(t *testing.T) { // unitlint: serial, it sets the process environment (t.Setenv)
	if os.Getenv("NOVA_FUNCTIONAL") != "1" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	srv := pgbin.Start(t, roleServer)
	super, err := pgx.Connect(ctx, srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close(context.Background())
	exec := func(sql string) {
		t.Helper()
		if _, err := super.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec("CREATE ROLE nova_admin CREATEDB CREATEROLE LOGIN PASSWORD 'fixture-admin'; ALTER DATABASE postgres OWNER TO nova_admin")
	dsn := fmt.Sprintf("postgres://nova_admin@127.0.0.1:%d/postgres?sslmode=disable", srv.Port)
	if err = provisionSprintRole(ctx, dsn, "fixture-admin", "fixture-sprint", true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NOVA_PG_DSN", dsn)
	t.Setenv(sprintPasswordName, "fixture-sprint")
	t.Setenv("NOVA_SPRINT_BACKUP_DIR", filepath.Join(srv.Dir, "backups"))
	probe := func(want bool, why string) {
		t.Helper()
		if ready, err := SprintStoreChild(ctx, false, "v2.0.0"); err != nil || ready != want {
			t.Fatalf("%s: ready %t, %v", why, ready, err)
		}
	}
	if ready, err := SprintStoreChild(ctx, true, "v2.0.0"); err != nil || !ready {
		t.Fatal("store setup failed", err)
	}
	probe(true, "a set-up store with no config.friends")
	exec(`CREATE SCHEMA config; CREATE TABLE config.friends (name text PRIMARY KEY, width integer NOT NULL DEFAULT 1, tiers text NOT NULL DEFAULT '')`)
	exec(`INSERT INTO config.friends (name, width, tiers) VALUES ('rowan', 32, 'flash,frontier,heavy,pro'), ('alex', 2, 'heavy,pro'), ('none', 1, '')`)
	exec(`GRANT USAGE ON SCHEMA config TO nova_sprint; GRANT SELECT ON config.friends TO nova_sprint`)
	probe(false, "a ready store owing the friend copy")
	ready, done, err := SprintStoreSetup(ctx, "v2.0.0")
	if err != nil || !ready || len(done.Friends) != 3 {
		t.Fatalf("setup: ready %t, friends %q, %v", ready, done.Friends, err)
	}
	probe(true, "after the copy (none's settings serve no tier, so it is never owed)")
	sprintURL, err := sprintDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := store.Open(ctx, sprintURL, "fixture-sprint")
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	vs, err := pg.NewestData(ctx, "friend:")
	if err != nil || len(vs) != 2 || vs[0].Name != "friend:alex" || vs[0].Body != `{"width":2,"tiers":["pro","heavy"]}` || vs[1].Body != `{"width":32,"tiers":["flash","pro","heavy","frontier"]}` {
		t.Fatalf("stored %+v %v", vs, err)
	}
}

// roleServer is the role tests' PostgreSQL: SCRAM over TCP, so the
// password checks are real; the local socket is trusted, for the
// superuser's fixture setup.
var roleServer = pgbin.Options{Socket: true, Stop: "immediate", HBA: "local all all trust\nhost all all 127.0.0.1/32 scram-sha-256\n"}

func roleAdoptionFixture(t *testing.T) (context.Context, *pgx.Conn, string) {
	t.Helper()
	if os.Getenv("NOVA_FUNCTIONAL") != "1" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	srv := pgbin.Start(t, roleServer)
	port := srv.Port
	super, err := pgx.Connect(ctx, srv.Socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = super.Close(context.Background()) })
	if _, err = super.Exec(ctx, "CREATE ROLE nova_admin CREATEDB CREATEROLE LOGIN PASSWORD 'fixture-admin'; ALTER DATABASE postgres OWNER TO nova_admin"); err != nil {
		t.Fatal(err)
	}
	dsn := fmt.Sprintf("postgres://nova_admin@127.0.0.1:%d/postgres?sslmode=disable", port)
	if err = provisionSprintRole(ctx, dsn, "fixture-admin", "initial-password", true); err != nil {
		t.Fatal(err)
	}
	sprintURL, err := sprintDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := store.Open(ctx, sprintURL, "initial-password")
	if err != nil {
		t.Fatal(err)
	}
	if err = pg.Migrate(ctx); err != nil {
		pg.Close()
		t.Fatal(err)
	}
	pg.Close()
	return ctx, super, dsn
}

func roleAdoptionExec(t *testing.T, ctx context.Context, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func TestFunctionalSprintRoleOwnedPasswordPolicy(t *testing.T) {
	t.Parallel()
	ctx, super, dsn := roleAdoptionFixture(t)
	// Password checks use host SCRAM; the local trusted socket is superuser-only fixture setup.
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err == nil {
		t.Fatal("schema unreadable by admin was accepted")
	}
	roleAdoptionExec(t, ctx, super, "GRANT USAGE ON SCHEMA sprint TO nova_admin; GRANT SELECT ON sprint.meta TO nova_admin")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err != nil {
		t.Fatal("fresh adoption failed", err)
	}
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", false); err != nil {
		t.Fatal("repeat failed", err)
	}
	var before, after string
	if err := super.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname='nova_sprint'").Scan(&before); err != nil {
		t.Fatal(err)
	}
	// The seat's value is the one every service reads (defect 37): a role
	// whose password is not it is set to it, and a SCRAM login proves it.
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "seat-password", false); err != nil {
		t.Fatalf("seat secret not set on the role: %v", err)
	}
	if err := super.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname='nova_sprint'").Scan(&after); err != nil || before == after {
		t.Fatal("the role kept the password that is not the seat's", err)
	}
	if same, why := scramMatches(after, "seat-password"); !same {
		t.Fatal("the role's verifier is not the seat's password:", why)
	}
}

// Defect 37: on a host whose pg_hba trusts nova_sprint's connection, a
// login proves nothing; a role with no password is set from the seat's
// value all the same, and the stored verifier is the seat's.
func TestFunctionalSprintRolePasswordOnATrustHost(t *testing.T) {
	t.Parallel()
	ctx, super, dsn := roleAdoptionFixture(t)
	var hba string
	if err := super.QueryRow(ctx, "SELECT setting FROM pg_settings WHERE name='hba_file'").Scan(&hba); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hba, []byte("local all all trust\nhost all nova_sprint 127.0.0.1/32 trust\nhost all all 127.0.0.1/32 scram-sha-256\n"), 0600); err != nil {
		t.Fatal(err)
	}
	roleAdoptionExec(t, ctx, super, "SELECT pg_reload_conf(); ALTER ROLE nova_sprint PASSWORD NULL")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "initial-password", false); err != nil {
		t.Fatalf("trust host: %v", err)
	}
	var verifier *string
	if err := super.QueryRow(ctx, "SELECT rolpassword FROM pg_authid WHERE rolname='nova_sprint'").Scan(&verifier); err != nil || verifier == nil {
		t.Fatal("a trust host hid a missing password", err)
	}
	if same, why := scramMatches(*verifier, "initial-password"); !same {
		t.Fatal("the role's verifier is not the seat's password:", why)
	}
}

func TestFunctionalSprintRoleRejectsForeignSchema(t *testing.T) {
	t.Parallel()
	ctx, super, dsn := roleAdoptionFixture(t)
	roleAdoptionExec(t, ctx, super, "GRANT USAGE ON SCHEMA sprint TO nova_admin; GRANT SELECT ON sprint.meta TO nova_admin")
	var originalHash string
	if err := super.QueryRow(ctx, "SELECT hash FROM sprint.meta WHERE id=1").Scan(&originalHash); err != nil {
		t.Fatal(err)
	}
	roleAdoptionExec(t, ctx, super, "UPDATE sprint.meta SET hash='foreign'")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err == nil {
		t.Fatal("mismatched schema accepted")
	}
	if _, err := super.Exec(ctx, "UPDATE sprint.meta SET hash=$1", originalHash); err != nil {
		t.Fatal(err)
	}
	roleAdoptionExec(t, ctx, super, "ALTER SCHEMA sprint OWNER TO nova_admin")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err == nil {
		t.Fatal("foreign owner accepted")
	}
	roleAdoptionExec(t, ctx, super, "ALTER SCHEMA sprint OWNER TO nova_sprint; GRANT USAGE ON SCHEMA sprint TO nova_admin")
	roleAdoptionExec(t, ctx, super, "ALTER TABLE sprint.meta RENAME TO foreign_meta")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err == nil {
		t.Fatal("foreign schema accepted")
	}
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "initial-password", false); err != nil {
		t.Fatal("prior password changed", err)
	}
}

func TestFunctionalSprintRoleSetsUnsetPassword(t *testing.T) {
	t.Parallel()
	ctx, super, dsn := roleAdoptionFixture(t)
	roleAdoptionExec(t, ctx, super, "GRANT USAGE ON SCHEMA sprint TO nova_admin; GRANT SELECT ON sprint.meta TO nova_admin; ALTER ROLE nova_sprint PASSWORD NULL")
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", true); err != nil {
		t.Fatal("fresh unset role failed", err)
	}
	if err := provisionSprintRole(ctx, dsn, "fixture-admin", "new-password", false); err != nil {
		t.Fatal("set password did not authenticate", err)
	}
}
