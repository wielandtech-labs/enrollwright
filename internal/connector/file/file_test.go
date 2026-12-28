// SPDX-License-Identifier: AGPL-3.0-or-later

package file

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/connector/contracttest"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const (
	sample = "../../../testdata/directory/google.csv"
	header = "target_id,student_number,username,email,enabled,placement,groups,privileged,password_hash"
	ivy    = "g-1,001012,29idunn,29idunn@students.example.org,true,/Students/300/Grade 10,students-300,false,"
)

func write(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "google.csv")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func open(t *testing.T, path string) *Directory {
	t.Helper()
	d, err := Open("google", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func get(t *testing.T, r core.Reader, id string) core.Account {
	t.Helper()
	acct, err := r.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return acct
}

func TestContract(t *testing.T) {
	contracttest.Run(t, func(t *testing.T) contracttest.Target {
		d := open(t, write(t, header+",read_only\r\n"+
			"a-1,,itadmin,itadmin@example.org,true,/Staff,,true,,\r\n"+
			"a-2,000001,synced,synced@example.org,true,/Students/A,,false,,true\r\n"))
		return contracttest.Target{
			Connector:       d,
			Prefix:          "ct",
			EmailDomain:     "students.example.org",
			Placements:      [2]string{"/Students/A", "/Students/B"},
			Groups:          [2]string{"group-a", "group-b"},
			Field:           "first_name",
			ManyAccounts:    50,
			CheckPassword:   d.CheckPassword,
			CheckMustChange: d.CheckMustChange,
			Protected:       []string{"a-1", "a-2"},
		}
	})
}

func TestSampleDirectory(t *testing.T) {
	r, err := OpenReader("google", sample)
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := r.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 3 {
		t.Fatalf("got %d accounts, want 3", len(accounts))
	}
	if a := accounts[0]; a.StudentNumber != "001012" || !a.Enabled || a.Placement != "/Students/300/Grade 10" ||
		!slices.Equal(a.Groups, []string{"students-300"}) || a.Privileged {
		t.Errorf("Ivy's account: got %+v", a)
	}
	if a := accounts[1]; a.StudentNumber != "" || len(a.Groups) != 0 {
		t.Errorf("José's account: got %+v", a)
	}
	if !accounts[2].Privileged {
		t.Error("itadmin is not marked privileged")
	}
	if r.Name() != "google (file)" {
		t.Errorf("got name %q", r.Name())
	}
}

func TestRewriteIsByteIdentical(t *testing.T) {
	sampleBytes, err := os.ReadFile(sample)
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"sample":            string(sampleBytes),
		"header only":       header,
		"no last line end":  header + "\r\n" + ivy,
		"Unix line ends":    header + "\n" + ivy + "\n",
		"mixed line ends":   header + "\r\n" + ivy + "\n",
		"byte order mark":   "\ufeff" + header + "\r\n" + ivy + "\r\n",
		"needless quotes":   header + "\n" + `"g-1","001012",29idunn,,TRUE,"/A ""B"", C","a; b",False,` + "\n",
		"line break inside": header + "\n" + "g-1,1,u,,true,\"/A\r\nB\",,false,\n",
		"blank lines":       header + "\r\n\r\n" + ivy + "\r\n\r\n\n",
		"lone return":       header + "\n" + ivy + "\r",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			path := write(t, content)
			d := open(t, path)
			table, err := d.load()
			if err != nil {
				t.Fatal(err)
			}
			if err := d.save(table); err != nil {
				t.Fatal(err)
			}
			if got := read(t, path); got != content {
				t.Errorf("got  %q\nwant %q", got, content)
			}
		})
	}
}

func createChange(number, username string) core.Change {
	return core.Change{
		ID: "c-" + number, Kind: core.ChangeCreate, StudentNumber: number,
		After: map[string]string{
			core.KeyStudentNumber: number, core.KeyUsername: username, core.KeyEnabled: "true",
			core.KeyEmail: username + "@students.example.org", core.KeyPlacement: "/Students/300",
		},
		Password: core.NewSecret("Quiet-Maple-Lantern-41"),
	}
}

func TestChangeKeepsOtherRowsAndAddsColumns(t *testing.T) {
	quoted := `g-9,"001099","29zed",,TRUE,/X,,false,`
	path := write(t, header+"\r\n"+quoted+"\r\n"+ivy) // no line end on the last row
	d := open(t, path)
	before := get(t, d, "g-9")

	c := createChange("001001", "30asmith")
	c.Password = core.Secret{}
	c.After["field.last_name"] = "Smith"
	c.After["field.first_name"] = "=Alex, \"A\""
	if _, err := d.Apply(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	want := header + ",field.first_name,field.last_name\r\n" + quoted + ",,\r\n" + ivy + ",,\r\n" +
		`file-001001,001001,30asmith,30asmith@students.example.org,true,/Students/300,,false,,"=Alex, ""A""",Smith` + "\r\n"
	if got := read(t, path); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if after := get(t, d, "g-9"); after.Version != before.Version {
		t.Error("a new column changed the version of an account that wasn't touched")
	}
	if got := get(t, d, "file-001001").Fields; got["first_name"] != "=Alex, \"A\"" || got["last_name"] != "Smith" {
		t.Errorf("got fields %v", got)
	}
}

// Every kind of change is written, its response is lost, and it is retried.
func TestTimeoutAfterWriteIsRecovered(t *testing.T) {
	ctx := t.Context()
	path := write(t, header+"\r\n"+ivy+"\r\n")
	d := open(t, path)

	changes := []core.Change{
		createChange("001001", "30asmith"),
		{Kind: core.ChangeUpdate, After: map[string]string{core.KeyEmail: "new@students.example.org", "field.first_name": "Alex"}},
		{Kind: core.ChangeMove, After: map[string]string{core.KeyPlacement: "/Students/200"}},
		{Kind: core.ChangeAddGroup, After: map[string]string{core.KeyGroup: "students-200"}},
		{Kind: core.ChangeRemoveGroup, Before: map[string]string{core.KeyGroup: "students-200"}},
		{Kind: core.ChangeDisable, After: map[string]string{core.KeyEnabled: "false"}},
		{Kind: core.ChangeEnable, After: map[string]string{core.KeyEnabled: "true"}},
		{Kind: core.ChangeSetPassword, Password: core.NewSecret("Brave-Copper-Kettle-87")},
	}
	var last core.Result
	for _, c := range changes {
		if c.Kind != core.ChangeCreate {
			c.StudentNumber, c.TargetID, c.BaseVersion = "001001", last.TargetID, last.Version
		}
		conn := contracttest.NewFaulty(d, contracttest.TimeoutAfterWrite())
		_, err := conn.Apply(ctx, c)
		if _, ok := errors.AsType[*core.RetryableError](err); !ok {
			t.Fatalf("%s: got error %v, want a retryable one", c.Kind, err)
		}
		written := read(t, path)
		if last, err = conn.Apply(ctx, c); err != nil {
			t.Fatalf("%s: retry: %v", c.Kind, err)
		}
		if read(t, path) != written {
			t.Errorf("%s: the retry changed the file", c.Kind)
		}
		if v := get(t, d, last.TargetID).Version; v != last.Version {
			t.Errorf("%s: the retry returned version %q, want %q", c.Kind, last.Version, v)
		}
	}
	accounts, err := d.List(ctx)
	if err != nil || len(accounts) != 2 {
		t.Fatalf("got %d accounts and error %v, want 2", len(accounts), err)
	}
}

func TestPasswordsAreSaltedHashes(t *testing.T) {
	path := write(t, header+"\r\n")
	d := open(t, path)
	for _, c := range []core.Change{createChange("1", "a"), createChange("2", "b")} {
		if _, err := d.Apply(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(read(t, path), "Quiet-Maple") {
		t.Error("the file holds a plain password")
	}
	table, err := d.load()
	if err != nil {
		t.Fatal(err)
	}
	if table.get(table.rows[0], colPasswordHash) == table.get(table.rows[1], colPasswordHash) {
		t.Error("two accounts with one password have the same hash")
	}
	for _, hash := range []string{"", "secret", "pbkdf2-sha256$0$AAAA$AAAA", "pbkdf2-sha256$1$!$!", "pbkdf2-sha256$1$AAAA$"} {
		if passwordMatches(hash, core.Secret{}) {
			t.Errorf("hash %q matches", hash)
		}
	}
}

func TestMustChangeColumnAppearsWhenNeeded(t *testing.T) {
	path := write(t, header+"\r\n")
	d := open(t, path)
	first := createChange("1", "a")
	res, err := d.Apply(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	set := core.Change{Kind: core.ChangeSetPassword, StudentNumber: "1", TargetID: res.TargetID, BaseVersion: res.Version, Password: core.NewSecret("Brave-Copper-Kettle-87")}
	if _, err := d.Apply(t.Context(), set); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(read(t, path), "must_change_password") {
		t.Error("the column was added for nothing")
	}
	second := createChange("2", "b")
	second.After[core.KeyMustChangePassword] = "true"
	for range 2 { // the second time as a retry
		if res, err = d.Apply(t.Context(), second); err != nil {
			t.Fatal(err)
		}
	}
	if on, err := d.CheckMustChange(t.Context(), res.TargetID); err != nil || !on {
		t.Errorf("must change: %v, %v", on, err)
	}
	if strings.Count(read(t, path), "must_change_password") != 1 {
		t.Error("the column is missing")
	}
}

func TestApplyRefuses(t *testing.T) {
	path := write(t, header+",aliases\r\n"+
		ivy+",ivy; ivy.dunn\r\n"+
		"g-2,,31jobriennune,31jobriennune@students.example.org,true,/Students/200/Grade 8,,false,,\r\n"+
		"g-3,7,twin1,,true,/X,,false,,\r\n"+
		"g-4,7,twin2,,true,/X,,false,,\r\n")
	d := open(t, path)
	original := read(t, path)
	edit := func(id, number string, kind core.ChangeKind, after map[string]string) core.Change {
		return core.Change{
			Kind: kind, TargetID: id, StudentNumber: number, After: after,
			BaseVersion: get(t, d, id).Version,
		}
	}
	create := func(edit func(*core.Change)) core.Change {
		c := createChange("001001", "30asmith")
		edit(&c)
		return c
	}
	type m = map[string]string
	extraPassword := edit("g-1", "001012", core.ChangeMove, m{"placement": "/X"})
	extraPassword.Password = core.NewSecret("x")

	tests := []struct {
		name   string
		change core.Change
		want   error // nil for any error
	}{
		{"an OU", core.Change{Kind: core.ChangeCreateOU, After: m{"placement": "/X"}}, nil},
		{"an unknown kind", core.Change{Kind: "delete", TargetID: "g-1", StudentNumber: "001012"}, nil},
		{"another student's account", edit("g-1", "001001", core.ChangeDisable, m{"enabled": "false"}), core.ErrRefused},
		{"an unlinked account", edit("g-2", "001003", core.ChangeDisable, m{"enabled": "false"}), core.ErrRefused},
		{"a new number for a linked account", edit("g-1", "9", core.ChangeUpdate, m{"student_number": "9"}), core.ErrRefused},
		{"two student numbers", edit("g-1", "001012", core.ChangeUpdate, m{"student_number": "9"}), nil},
		{"a rename", edit("g-1", "001012", core.ChangeUpdate, m{"username": "new"}), nil},
		{"a hidden move", edit("g-1", "001012", core.ChangeUpdate, m{"placement": "/X"}), nil},
		{"an empty update", edit("g-1", "001012", core.ChangeUpdate, nil), nil},
		{"an email in use", edit("g-1", "001012", core.ChangeUpdate, m{"email": "31JOBRIENNUNE@students.example.org"}), core.ErrStaleVersion},
		{"a disable that enables", edit("g-1", "001012", core.ChangeDisable, m{"enabled": "true"}), nil},
		{"a password on a move", extraPassword, nil},
		{"an empty password", edit("g-1", "001012", core.ChangeSetPassword, nil), nil},
		{"a password that need not be changed", create(func(c *core.Change) { c.After["must_change_password"] = "false" }), nil},
		{"a new password on a move", edit("g-1", "001012", core.ChangeMove, m{"placement": "/X", "must_change_password": "true"}), nil},
		{"a group with a separator", edit("g-1", "001012", core.ChangeAddGroup, m{"group": "a;b"}), nil},
		{"a group with a space at the end", edit("g-1", "001012", core.ChangeAddGroup, m{"group": "a "}), nil},
		{"a line break", edit("g-1", "001012", core.ChangeMove, m{"placement": "/A\r\n/B"}), nil},
		{"no student number", create(func(c *core.Change) { c.StudentNumber = "" }), nil},
		{"no username", create(func(c *core.Change) { delete(c.After, "username") }), nil},
		{"a username in use", create(func(c *core.Change) { c.After["username"] = "29IDUNN" }), core.ErrStaleVersion},
		{"an alias in use", create(func(c *core.Change) { c.After["username"] = "Ivy.Dunn" }), core.ErrStaleVersion},
		{"a taken email", create(func(c *core.Change) { c.After["email"] = "29idunn@students.example.org" }), core.ErrStaleVersion},
		{"a second account", createChange("001012", "other"), core.ErrStaleVersion},
		{"a student with two accounts", createChange("7", "twin1"), core.ErrStaleVersion},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := d.Apply(t.Context(), tt.change)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Errorf("got error %v, want %v", err, tt.want)
			}
			if read(t, path) != original {
				t.Fatal("the file changed")
			}
		})
	}

	link := edit("g-2", "001003", core.ChangeUpdate, m{"student_number": "001003"})
	if _, err := d.Apply(t.Context(), link); err != nil {
		t.Errorf("link an unlinked account: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.Apply(ctx, createChange("001001", "30asmith")); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: got error %v", err)
	}
}

func TestOpenRejectsBadFiles(t *testing.T) {
	tests := map[string]string{
		"empty":               "",
		"not UTF-8":           header + "\ng-1,1,Jos\xe9,,true,,,false,\n",
		"missing column":      strings.Replace(header, "email,", "", 1) + "\n",
		"unknown column":      header + ",first_name\n",
		"unnamed field":       header + ",field.\n",
		"column twice":        header + ",email\n",
		"short row":           header + "\ng-1,1,u\n",
		"no target ID":        header + "\n,1,u,,true,,,false,\n",
		"target ID twice":     header + "\ng-1,1,u,,true,,,false,\ng-1,2,v,,true,,,false,\n",
		"no username":         header + "\ng-1,1,,,true,,,false,\n",
		"username twice":      header + "\ng-1,1,u,,true,,,false,\ng-2,2,U,,true,,,false,\n",
		"enabled is not set":  header + "\ng-1,1,u,,,,,false,\n",
		"privileged is a yes": header + "\ng-1,1,u,,true,,,yes,\n",
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			if d, err := Open("google", write(t, content)); err == nil {
				_ = d.Close()
				t.Error("no error")
			}
		})
	}
	if _, err := Open("google", filepath.Join(t.TempDir(), "none.csv")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing file: got error %v", err)
	}
}

func TestLock(t *testing.T) {
	path := write(t, header+"\r\n"+ivy+"\r\n")
	d := open(t, path)
	if _, err := Open("google", path); !errors.Is(err, ErrLocked) {
		t.Errorf("second run: got error %v, want ErrLocked", err)
	}
	r, err := OpenReader("google", path)
	if err != nil {
		t.Fatalf("a reader must not need the lock: %v", err)
	}
	if _, err := r.List(t.Context()); err != nil {
		t.Error(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	if _, err := d.Apply(t.Context(), createChange("1", "a")); err == nil {
		t.Error("a closed directory accepted a change")
	}
	open(t, path) // the lock is free again
}

// A program that is just starting has a copy of every open file for a moment.
func TestLockIsReleasedWhileAProgramStarts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "google.csv")
	if err := os.WriteFile(path, []byte(header+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for ctx.Err() == nil {
			_ = exec.CommandContext(ctx, os.Args[0], "-test.run=^$").Run()
		}
	}()
	defer func() { cancel(); <-stopped }()
	for range 5000 {
		dir, err := Open("google", path)
		if err != nil {
			t.Fatal(err)
		}
		if err := dir.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A run that is killed must not leave the file locked.
func TestLockIsReleasedWhenTheProcessDies(t *testing.T) {
	const env = "ENROLLWRIGHT_LOCK_FILE"
	if path := os.Getenv(env); path != "" {
		if _, err := Open("google", path); err != nil {
			t.Fatal(err)
		}
		_, _ = os.Stdout.WriteString("locked\n")
		select {}
	}
	path := write(t, header+"\r\n")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockIsReleasedWhenTheProcessDies$")
	cmd.Env = append(os.Environ(), env+"="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, len("locked\n"))
	_, readErr := stdout.Read(buf)
	_, lockErr := Open("google", path)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if readErr != nil || !bytes.HasPrefix(buf, []byte("locked")) {
		t.Fatalf("the other process did not start: %q, %v", buf, readErr)
	}
	if !errors.Is(lockErr, ErrLocked) {
		t.Errorf("while the other process runs: got error %v, want ErrLocked", lockErr)
	}
	open(t, path)
}

func TestFailedSaveKeepsTheOldFile(t *testing.T) {
	path := write(t, header+"\r\n"+ivy+"\r\n")
	d := open(t, path)
	table, err := d.load()
	if err != nil {
		t.Fatal(err)
	}
	// Renaming over a folder that isn't empty fails on every system.
	folder := filepath.Join(filepath.Dir(path), "folder")
	if err := os.MkdirAll(filepath.Join(folder, "full"), 0o700); err != nil {
		t.Fatal(err)
	}
	broken := &Reader{target: "google", path: folder}
	err = broken.save(table)
	if _, ok := errors.AsType[*core.RetryableError](err); !ok {
		t.Errorf("got error %v, want a retryable one", err)
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp"))
	if err != nil || len(left) != 0 {
		t.Errorf("temporary files left behind: %v, %v", left, err)
	}
}
