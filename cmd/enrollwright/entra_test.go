// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra/graphtest"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

// newEntraDistrict points the sample district at a fake tenant. Every student of
// the spring export has the right account there, by student number.
//
// Its tests can't use a synctest bubble, because the fake is a real server.
func newEntraDistrict(t *testing.T) (d *district, tenant *graphtest.Server, students, groups map[string]string) {
	t.Helper()
	d = newDistrict(t, "empty.csv")
	tenant = graphtest.New(t)
	entraHTTP = tenant.Client()
	t.Cleanup(func() { entraHTTP = nil })

	text := strings.ReplaceAll(readFile(t, d.settings), "\r\n", "\n")
	start, end := strings.Index(text, "file_targets:"), strings.Index(text, "email:")
	if start < 0 || end < start {
		t.Fatal("docs/quickstart.yaml has another order")
	}
	text = strings.Replace(text[:start], "targets: [google]", "targets: [entra]", 1) + `entra:
  tenant: ` + graphtest.Tenant + `
  client_id: ` + graphtest.ClientID + `
  administrative_unit: ` + graphtest.Unit + `
  placement_groups:
    '/Students/200': place-200
    '/Students/300': place-300
username:
  templates: ['s{{ .StudentNumber }}']
` + text[end:]
	write(t, d.settings, text)
	keys, err := secrets.Open(filepath.Join(d.folder, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.Set(entra.SecretName, core.NewSecret(tenant.Secret())); err != nil {
		t.Fatal(err)
	}

	groups, students = map[string]string{}, map[string]string{}
	for _, name := range []string{"students-100", "students-200", "students-300", "place-200", "place-300"} {
		groups[name] = tenant.AddGroup(name, true, nil)
	}
	rows, err := csv.NewReader(strings.NewReader(readFile(t, filepath.Join(sampleData, "expected", "google-1-spring.csv")))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows[1:] {
		value := func(column string) string { return row[slices.Index(rows[0], column)] }
		number := value("student_number")
		id := tenant.AddUser(true, map[string]any{
			"employeeId": number, "mailNickname": "s" + number, "userPrincipalName": "s" + number + "@students.example.org",
			"accountEnabled": value("enabled") == "true", "displayName": value("field.display_name"),
			"givenName": value("field.first_name"), "surname": value("field.last_name"),
		})
		students[number] = id
		tenant.AddMember(groups[value("groups")], id)
		if place := groups[strings.Replace(value("groups"), "students-", "place-", 1)]; place != "" {
			tenant.AddMember(place, id)
		}
	}

	d.receive("01-spring.csv")
	earlier := time.Now().Add(-time.Hour) // the export has settled
	if err := os.Chtimes(d.export, earlier, earlier); err != nil {
		t.Fatal(err)
	}
	settings, err := config.Load(d.settings)
	if err != nil {
		t.Fatal(err)
	}
	year, _ := rules.SchoolYearEnd(time.Now(), settings)
	d.schoolYear = strconv.Itoa(year)
	return d, tenant, students, groups
}

// wrote returns the requests that change something.
func wrote(tenant *graphtest.Server) []string {
	return slices.DeleteFunc(slices.Clone(tenant.Requests), func(r string) bool {
		return strings.HasPrefix(r, "GET ") || strings.HasSuffix(r, "/$batch") || strings.HasSuffix(r, "/token")
	})
}

func TestEntraDistrict(t *testing.T) {
	d, tenant, students, groups := newEntraDistrict(t)
	d.plan(0, "create", "--create-db", "--school-year", d.schoolYear) // everything is right

	id := students["001001"]
	tenant.SetUser(id, map[string]any{"displayName": "Someone Else"})
	tenant.AddMember(groups["place-200"], id) // and also still in place-300
	d.preview(10, "--secrets", filepath.Join(d.folder, "secrets"), "--details")
	d.wantOutput("001001", "move", "update")
	d.plan(10, "create", "--school-year", d.schoolYear)
	if w := wrote(tenant); len(w) != 0 {
		t.Fatalf("a preview or plan sent %q", w)
	}

	d.applyPlan(1, "1") // it is turned off
	d.target(0, "enable", "entra")
	d.wantOutput("Turned on entra (tenant " + graphtest.Tenant + ").")
	d.applyPlan(0, "1")
	d.wantOutput("Plan 1: made 2 of 2 changes.")
	if name := tenant.User(id)["displayName"]; name != "Alex Smith" {
		t.Errorf("the name is %v", name)
	}
	if slices.Contains(tenant.Members(groups["place-200"]), id) || !slices.Contains(tenant.Members(groups["place-300"]), id) {
		t.Error("the account is not in place-300 only")
	}
	d.plan(0, "create", "--school-year", d.schoolYear) // a second run changes nothing
}

func TestEntraGroupThatMustNotChange(t *testing.T) {
	d, tenant, _, _ := newEntraDistrict(t)
	tenant.AddGroup("Everyone", true, map[string]any{"groupTypes": []string{"DynamicMembership"}})
	write(t, d.settings, readFile(t, d.settings)+"  - name: Everyone\n")
	d.plan(2, "create", "--create-db", "--school-year", d.schoolYear)
	for _, want := range []string{`"Everyone" in entra`, "it is a dynamic group"} {
		if !strings.Contains(d.stderr, want) {
			t.Errorf("stderr is %q, want %q", d.stderr, want)
		}
	}
	d.plan(0, "list")
	if strings.Contains(d.stdout, "ready") {
		t.Errorf("a plan was saved: %s", d.stdout)
	}
	if d.usernames() != 0 {
		t.Error("usernames were saved")
	}
	if w := wrote(tenant); len(w) != 0 {
		t.Errorf("sent %q", w)
	}
}

func TestEntraNeedsItsSecret(t *testing.T) {
	d, _, _, _ := newEntraDistrict(t)
	d.preview(1, "--create-db", "--secrets", filepath.Join(d.folder, "none"))
	if !strings.Contains(d.stderr, "enrollwright secrets set entra-certificate") {
		t.Errorf("stderr is %q", d.stderr)
	}
	if _, err := os.Stat(d.export); err != nil {
		t.Errorf("the export was used up: %v", err)
	}
}

func TestTargetCheck(t *testing.T) {
	d, tenant, _, _ := newEntraDistrict(t)
	d.target(0, "check", "entra") // there is no database yet
	d.wantOutput("The sign-in works.", "User Administrator role on the administrative unit", "No problems found.")
	tenant.RoleScope = ""
	tenant.Permissions = []string{"Directory.Read.All"}
	d.target(1, "check", "entra")
	d.wantOutput("Problem: The application permission RoleEligibilitySchedule.Read.Directory is missing.",
		"Problem: The app does not have the User Administrator role", "to reset passwords", "The app can't create accounts.")
	if w := wrote(tenant); len(w) != 0 {
		t.Errorf("sent %q", w)
	}

	newDistrict(t, "empty.csv").target(0, "check", "google")
}
