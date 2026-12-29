// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"

	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/winservice"
)

// serviceState returns the state of the installed service, or false if there is none.
func serviceState(t *testing.T) (svc.State, bool) {
	t.Helper()
	m, err := mgr.Connect()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = m.Disconnect() }()
	s, err := m.OpenService(winservice.Name)
	if errors.Is(err, windows.ERROR_SERVICE_DOES_NOT_EXIST) || errors.Is(err, windows.ERROR_SERVICE_MARKED_FOR_DELETE) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	status, err := s.Query()
	if err != nil {
		t.Fatal(err)
	}
	return status.State, true
}

// TestWindowsService installs the real service, lets it run, and removes it. It
// changes the computer, so it has to be asked for.
func TestWindowsService(t *testing.T) {
	if os.Getenv("ENROLLWRIGHT_TEST_SERVICE") == "" {
		t.Skip("set ENROLLWRIGHT_TEST_SERVICE=1 on a throwaway Windows computer, as an administrator")
	}
	if _, installed := serviceState(t); installed {
		t.Fatal("the service is installed already, so this test leaves it alone")
	}
	// The service's account can't read the temporary folder of this user.
	root, err := os.MkdirTemp(os.Getenv("SystemDrive")+`\`, "enrollwright-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error(err)
		}
	})
	program := filepath.Join(root, "bin", "enrollwright.exe")
	if text, err := exec.CommandContext(t.Context(), "go", "build", "-o", program, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, text)
	}

	d := &scheduled{district: newDistrict(t, "empty.csv"), log: &syncBuffer{}}
	d.scanned([]string{"--create-db"})
	d.schedule("{on_new_export: true, auto_apply: true}")
	d.move(filepath.Join(root, "data"))
	// The real date can be in summer, when the graduation year is not certain.
	text := readFile(t, d.settings)
	start, end := strings.Index(text, "  templates:"), strings.Index(text, "email:")
	write(t, d.settings, text[:start]+"  templates: ['s{{ .StudentNumber }}']\n"+text[end:])
	d.receive("01-spring.csv")
	d.target(0, "enable", "google")

	run := func(args ...string) string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), program, append([]string{"service"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("service %s: %v\n%s\n%s", args[0], err, out, events(t))
		}
		return string(out)
	}
	t.Cleanup(func() {
		if _, installed := serviceState(t); installed {
			if err := winservice.Remove(); err != nil {
				t.Error(err)
			}
		}
	})
	out := run("install", "--config", d.settings, "--db", d.db, "--secrets", filepath.Join(d.folder, "secrets"))
	if !strings.Contains(out, winservice.OwnAccount) {
		t.Errorf("install: %s", out)
	}
	if again, err := exec.CommandContext(t.Context(), program, "service", "install", "--config", d.settings, "--db", d.db,
		"--secrets", filepath.Join(d.folder, "secrets")).CombinedOutput(); err == nil || !strings.Contains(string(again), "installed already") {
		t.Errorf("a second install: %v, %s", err, again)
	}
	run("start")
	run("start") // it runs already
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(time.Second) {
		if runs := d.runs(); len(runs) > 0 && runs[0].Outcome != "" {
			if len(runs) != 1 || runs[0].Outcome != store.RunApplied || runs[0].Reason != store.RunNewExport {
				t.Fatalf("the runs are %+v\n%s", runs, events(t))
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no run\n%s", events(t))
		}
	}
	if n := d.accounts(); n != 10 {
		t.Errorf("%d accounts", n)
	}
	run("stop")
	run("stop") // it is stopped already
	if state, _ := serviceState(t); state != svc.Stopped {
		t.Errorf("the state is %d after stopping", state)
	}
	d.plan(0, "show", "1") // others can use what the service wrote
	d.wantOutput("Plan 1: applied", `enrollwright service (NT SERVICE\Enrollwright)`)
	log := events(t)
	if !strings.Contains(log, "Run for a new export: applied") || strings.Contains(log, "Smith") || strings.Contains(log, "001001") {
		t.Errorf("the event log:\n%s", log)
	}
	run("start")
	run("remove")
	if _, installed := serviceState(t); installed {
		t.Error("the service is still there")
	}
	if len(d.runs()) != 1 {
		t.Error("removing the service changed the data")
	}
}

func events(t *testing.T) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "wevtutil", "qe", "Application", "/f:text",
		"/q:*[System[Provider[@Name='"+winservice.Name+"']]]").CombinedOutput()
	if err != nil {
		return err.Error() + string(out)
	}
	return string(out)
}
