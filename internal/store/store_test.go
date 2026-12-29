// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gofrs/flock"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	helperMode = "ENROLLWRIGHT_TEST_HELPER"
	helperPath = "ENROLLWRIGHT_TEST_DATABASE"
)

// TestMain lets the test program act as a second Enrollwright process.
func TestMain(m *testing.M) {
	if mode := os.Getenv(helperMode); mode != "" {
		if err := runHelper(mode, os.Getenv(helperPath)); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runHelper gets to the point the test needs, says so, and waits to be killed.
func runHelper(mode, path string) error {
	ctx := context.Background()
	s, err := Open(ctx, path)
	if err != nil {
		return err
	}
	ready := func() error {
		fmt.Println("ready")
		_, err := io.Copy(io.Discard, os.Stdin) // ends if the test itself dies
		return err
	}
	switch mode {
	case "hold":
		return ready()
	case "import":
		return s.inTx(ctx, func(tx *sql.Tx) error {
			// With a small cache, SQLite writes to disk before the commit.
			if _, err := tx.ExecContext(ctx, "PRAGMA cache_size = 10"); err != nil {
				return err
			}
			if _, err := saveImport(ctx, tx, Import{Source: "second.csv", ImportedAt: testTime}, manyStudents(5000)); err != nil {
				return err
			}
			return ready()
		})
	}
	return fmt.Errorf("unknown helper mode %q", mode)
}

// startHelper returns once the second process is ready. The function it returns
// kills that process.
func startHelper(t *testing.T, mode, path string) (kill func()) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), helperMode+"="+mode, helperPath+"="+path)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	killed := false
	kill = func() {
		if !killed {
			killed = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait() // always an error, because it was killed
			_ = stdin.Close()
		}
	}
	t.Cleanup(kill)
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("the second process said %q (%v), want ready", line, err)
	}
	return kill
}

var testTime = time.Date(2027, 7, 1, 4, 30, 0, 0, time.UTC)

func mustGrade(s string) core.Grade {
	g, err := core.ParseGrade(s)
	if err != nil {
		panic(err)
	}
	return g
}

func student(number string) core.Student {
	return core.Student{
		StudentNumber: number, Status: core.StatusActive, First: "Alex", Last: "Smith",
		Grade: mustGrade("9"), School: "300",
	}
}

func manyStudents(n int) []core.Student {
	students := make([]core.Student, n)
	for i := range students {
		students[i] = student(fmt.Sprintf("%06d", i+1))
	}
	return students
}

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() }) // a second close is harmless
	return s
}

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "enrollwright.db")
	return open(t, path), path
}

// oldStore makes a database with the migrations that setMigrations left. The rest
// of the package expects the newest tables.
func oldStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "enrollwright.db")
	db, err := openForWriting(t.Context(), path, os.O_CREATE)
	if err != nil {
		t.Fatal(err)
	}
	return &Store{View: View{db}, lock: flock.New(path + ".lock")}, path
}

func closeStore(t *testing.T, s *Store) {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

func saveTestImport(t *testing.T, s *Store, students ...core.Student) Import {
	t.Helper()
	imp, err := s.SaveImport(t.Context(), Import{Source: "first.csv", FileHash: "abc", ImportedAt: testTime}, students)
	if err != nil {
		t.Fatal(err)
	}
	return imp
}

func mustExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func count(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// schema returns the database's version and the SQL of everything in it.
func schema(t *testing.T, db *sql.DB) []string {
	t.Helper()
	version, err := schemaVersion(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	result := []string{fmt.Sprint("version ", version)}
	rows, err := db.QueryContext(t.Context(), "SELECT type || ' ' || name || ' ' || coalesce(sql, '') FROM sqlite_schema ORDER BY 1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatal(err)
		}
		result = append(result, text)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestMigrateFromEmptyAndAgain(t *testing.T) {
	s, path := newStore(t)
	for _, table := range []string{
		"students", "imports", "accounts", "reserved_usernames", "username_names", "plans", "plan_changes",
		"pending_actions", "holds", "audit_events", "one_time_secrets",
	} {
		if n := count(t, s.db, table); n != 0 {
			t.Errorf("%s has %d rows, want 0", table, n)
		}
	}
	saveTestImport(t, s, student("1"))
	before := schema(t, s.db)

	if err := migrate(t.Context(), s.db); err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
	s = open(t, path)
	if after := schema(t, s.db); !reflect.DeepEqual(before, after) {
		t.Errorf("schema changed:\nbefore %q\nafter  %q", before, after)
	}
	if n := count(t, s.db, "students"); n != 1 {
		t.Errorf("students = %d, want 1", n)
	}
}

func setMigrations(t *testing.T, list []string) {
	t.Helper()
	old := migrations
	t.Cleanup(func() { migrations = old })
	migrations = list
}

func TestOldUsernamesGetTheCurrentName(t *testing.T) {
	released := migrations
	setMigrations(t, released[:1])
	s, path := oldStore(t)
	// SaveImport can only write to the newest version of the tables.
	mustExec(t, s.db, `INSERT INTO imports (source, file_hash, imported_at, student_count, active_count)
		VALUES ('a.csv', 'abc', ?, 1, 1)`, formatTime(testTime))
	mustExec(t, s.db, `INSERT INTO students (student_number, status, first_name, middle_name, last_name, preferred_name,
			grade, school_code, grad_year, exit_reason, extra, last_import_id)
		VALUES ('1', 'active', 'Alex', '', 'Smith', '', '9', '300', 0, '', '{}', 1)`)
	mustExec(t, s.db, `INSERT INTO reserved_usernames (username, username_key, student_number, reserved_at) VALUES
		('a', 'A', '1', ?), ('b', 'B', '1', ?), ('c', 'C', '2', ?)`,
		formatTime(testTime), formatTime(testTime), formatTime(testTime))
	closeStore(t, s)

	migrations = released
	got, err := open(t, path).ReservedUsernames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := []Reservation{reservation("a", "1"), reservation("b", "1"), {Username: "c", StudentNumber: "2", ReservedAt: testTime}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestFailedMigrationIsUndone(t *testing.T) {
	s, path := newStore(t)
	before := schema(t, s.db)
	closeStore(t, s)

	released := migrations
	setMigrations(t, append(released[:len(released):len(released)], "CREATE TABLE extra (id INTEGER); SELECT * FROM missing;"))
	if _, err := Open(t.Context(), path); err == nil {
		t.Fatal("Open succeeded with a broken migration")
	}
	migrations = released
	// This also shows that the failed Open released its lock.
	if after := schema(t, open(t, path).db); !reflect.DeepEqual(before, after) {
		t.Errorf("schema changed:\nbefore %q\nafter  %q", before, after)
	}
}

func TestOlderAndNewerDatabases(t *testing.T) {
	s, path := newStore(t)
	closeStore(t, s)
	released := migrations
	backup := func(name string) error {
		return Backup(t.Context(), path, filepath.Join(t.TempDir(), name))
	}

	setMigrations(t, append(released[:len(released):len(released)], "CREATE TABLE later (id INTEGER);"))
	if _, err := OpenReadOnly(t.Context(), path); err == nil || !strings.Contains(err.Error(), "older version") {
		t.Errorf("OpenReadOnly of an older database: %v", err)
	}
	if err := backup("before-update.db"); err != nil {
		t.Errorf("backup of an older database: %v", err)
	}
	closeStore(t, open(t, path)) // updates it

	migrations = released
	_, err := Open(t.Context(), path)
	for name, err := range map[string]error{"Open": err, "Backup": backup("newer.db")} {
		if err == nil || !strings.Contains(err.Error(), "newer version") {
			t.Errorf("%s of a newer database: %v", name, err)
		}
	}
}

func TestRefusesFilesThatAreNotOurs(t *testing.T) {
	other := filepath.Join(t.TempDir(), "other.db")
	db, err := sql.Open("sqlite", other)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "CREATE TABLE theirs (id INTEGER); PRAGMA user_version = 1;")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(text, []byte(strings.Repeat("not a database\n", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{other, text} {
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if s, err := Open(t.Context(), path); err == nil {
			_ = s.Close()
			t.Errorf("Open(%s) succeeded", filepath.Base(path))
		}
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(before) != string(after) {
			t.Errorf("Open changed %s", filepath.Base(path))
		}
	}
}

func TestMigrationNumbersMustNotSkip(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a gap in the migration numbers was accepted")
		}
	}()
	mustLoadMigrations(fstest.MapFS{"migrations/0001_a.sql": {}, "migrations/0003_b.sql": {}})
}

func TestSecondProcessIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "enrollwright.db")
	kill := startHelper(t, "hold", path)

	_, err := Open(t.Context(), path)
	if !errors.Is(err, ErrAlreadyRunning) || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("Open = %v, want ErrAlreadyRunning", err)
	}
	view, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatalf("OpenReadOnly while another process holds the lock: %v", err)
	}
	if err := view.Close(); err != nil {
		t.Error(err)
	}

	kill()
	open(t, path) // the lock died with its process
}

func TestLockCoversLinkedPaths(t *testing.T) {
	_, path := newStore(t)
	link := filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(path, link); err != nil {
		t.Skipf("can't make a symbolic link here: %v", err)
	}
	if _, err := Open(t.Context(), link); !errors.Is(err, ErrAlreadyRunning) {
		t.Errorf("Open through a link = %v, want ErrAlreadyRunning", err)
	}
}

func TestReadOnlyCannotWrite(t *testing.T) {
	_, path := newStore(t)
	view, err := OpenReadOnly(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = view.Close() }()
	if _, err := view.db.ExecContext(t.Context(), "INSERT INTO plans (created_at, state) VALUES ('', '')"); err == nil {
		t.Error("a write through a read-only database succeeded")
	}
}

func TestOpenReadOnlyDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	if _, err := OpenReadOnly(t.Context(), path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("OpenReadOnly = %v, want ErrNotExist", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file was created: %v", err)
	}
}

func TestPathsWithOddCharacters(t *testing.T) {
	name := "a b%20c#d&e=ü"
	if runtime.GOOS != "windows" {
		name += "?mode=memory"
	}
	folder := filepath.Join(t.TempDir(), name)
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, name+".db")
	s := open(t, path)
	saveTestImport(t, s, student("1"))
	closeStore(t, s)
	if n := count(t, open(t, path).db, "students"); n != 1 {
		t.Errorf("students = %d, want 1", n)
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Errorf("the database is not at the path given: %v", err)
	}
}

func TestFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses the folder's permissions")
	}
	s, path := newStore(t)
	saveTestImport(t, s, student("1"))
	backup := filepath.Join(filepath.Dir(path), "backup.db")
	if err := Backup(t.Context(), path, backup); err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(path), "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 4 { // the database, its log, its lock and the backup
		t.Errorf("found only %q", files)
	}
	for _, file := range files {
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v, want it private", filepath.Base(file), info.Mode())
		}
	}
}

func TestOpenExisting(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "typo.db")
	if _, err := OpenExisting(t.Context(), path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("OpenExisting = %v, want os.ErrNotExist", err)
	}
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) != 0 {
		t.Errorf("it left %v behind (%v)", entries, err)
	}

	closeStore(t, open(t, path))
	s, err := OpenExisting(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	closeStore(t, s)
}

func TestMappingHashMigrationKeepsImports(t *testing.T) {
	all := migrations
	setMigrations(t, all[:2])
	old, path := oldStore(t)
	mustExec(t, old.db, `INSERT INTO imports (source, file_hash, imported_at, student_count, active_count)
		VALUES ('a.csv', 'abc', '2027-07-01T04:30:00.000Z', 1, 1)`)
	closeStore(t, old)

	migrations = all
	got, found, err := open(t, path).LatestImport(t.Context())
	if err != nil || !found || got.FileHash != "abc" || got.MappingHash != "" {
		t.Errorf("LatestImport = %+v, %v, %v", got, found, err)
	}
}
