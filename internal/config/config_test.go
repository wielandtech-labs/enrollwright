// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

const file = "enrollwright.yaml"

// minimal has only the required keys, and the group domain for tests that add groups,
// on lines 1 to 18.
const minimal = `district:
  timezone: America/Detroit
source:
  type: oneroster-csv
  path: 'D:\incoming'
  after_import: delete
  student_key: identifier
targets:
  - google
username:
  templates:
    - '{{ .StudentNumber }}'
email: '{{ .Username }}@students.example.org'
placement:
  mode: cohort
  ou: '/Students/{{ .GradYear }}'
  managed_ous: ['/Students']
google: {customer_id: C01abc234, group_domain: students.example.org}
`

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(data), "\r\n", "\n")
}

func problemsOf(t *testing.T, text string) Problems {
	t.Helper()
	settings, err := Parse(file, []byte(text))
	if err == nil {
		return nil
	}
	if settings != nil {
		t.Error("got settings together with an error")
	}
	var problems Problems
	if !errors.As(err, &problems) {
		t.Fatalf("error is %T, want Problems", err)
	}
	return problems
}

func TestExampleMatchesSpec(t *testing.T) {
	spec := readFile(t, filepath.Join("..", "..", "docs", "SPEC.md"))
	_, rest, _ := strings.Cut(spec, "\n## Account rules\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	block, _, found := strings.Cut(rest, "```\n")
	if !found {
		t.Fatal("no example found under Account rules in docs/SPEC.md")
	}
	if block != readFile(t, filepath.Join("testdata", "example.yaml")) {
		t.Error("testdata/example.yaml differs from the example in docs/SPEC.md")
	}
}

func TestLoadExample(t *testing.T) {
	got, err := Load(filepath.Join("testdata", "example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	detroit, err := time.LoadLocation("America/Detroit")
	if err != nil {
		t.Fatal(err)
	}
	grade3, err := core.ParseGrade("3")
	if err != nil {
		t.Fatal(err)
	}
	want := &Settings{
		District: District{Timezone: detroit},
		Source: Source{
			Type: SourceOneRoster, Path: `D:\enrollwright\incoming`, SettleFor: time.Minute,
			AfterImport: AfterImportArchive, ArchivePath: `D:\enrollwright\archive`,
			OneRoster: &OneRoster{StudentKey: StudentKey{Column: KeyIdentifier}},
		},
		Targets:         []Target{TargetAD, TargetGoogle},
		ActiveDirectory: &ActiveDirectory{Domain: "ad.example.org", User: "enrollwright@ad.example.org"},
		Google:          Google{CustomerID: "C01abc234", GroupDomain: "students.example.org"},
		Username: Username{
			Templates: []string{
				"{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}",
				"{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}",
			},
			OnCollision:  CollisionAppendNumber,
			OnNameChange: NameChangeKeep,
		},
		Email:     "{{ .Username }}@students.example.org",
		Password:  Password{Initial: PasswordPassphrase, MinLength: 8, ForceChangeFromGrade: grade3},
		Placement: Placement{Mode: PlacementGrade, OU: "/Students/{{ .School }}/Grade {{ .Grade }}", ManagedOUs: [][]string{{"Students"}}},
		Groups:    []Group{{Name: "students-{{ .School }}"}},
		Lifecycle: Lifecycle{InactiveDisableAfter: 0, GraduateDisableAfter: 60, MissingImportsBeforeInactive: 3, GraduatesFrom: MonthDay{time.May, 1}, HoldingOU: []string{"Students", "Disabled"}},
		Rollover:  Rollover{Opens: MonthDay{time.July, 1}, Closes: MonthDay{time.August, 31}, ReadyPercent: 80, ReadyImports: 2},
		Limits:    Limits{MaxDisablePercent: 2, MaxImportDropPercent: 5, StopAfterFailures: 20},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

// The example spells out every default, so leaving them out must change nothing.
func TestDefaultsMatchExample(t *testing.T) {
	example, err := Load(filepath.Join("testdata", "example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(file, []byte(minimal))
	if err != nil {
		t.Fatal(err)
	}
	if got.Groups != nil {
		t.Errorf("groups = %v, want none", got.Groups)
	}
	if got.FileTargets != nil {
		t.Errorf("file targets = %v, want none", got.FileTargets)
	}
	if got.AllowADAndEntra {
		t.Error("allow_ad_and_entra is on by default")
	}
	if got.Lifecycle.HoldingOU != nil {
		t.Errorf("holding OU = %v, want none", got.Lifecycle.HoldingOU)
	}
	example.Lifecycle.HoldingOU = nil
	if got.Username.OnCollision != example.Username.OnCollision || got.Username.OnNameChange != example.Username.OnNameChange ||
		got.Source.SettleFor != example.Source.SettleFor ||
		got.Password != example.Password || !reflect.DeepEqual(got.Lifecycle, example.Lifecycle) ||
		got.Rollover != example.Rollover || got.Limits != example.Limits {
		t.Errorf("defaults differ from the example:\ngot  %+v\nwant %+v", got, example)
	}
}

func TestAllowedValues(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		check func(*Settings) bool
	}{
		{"0 days", "lifecycle: {graduate_disable_after: 0d}", func(s *Settings) bool { return s.Lifecycle.GraduateDisableAfter == 0 }},
		{"many days", "lifecycle: {inactive_disable_after: 9999d}", func(s *Settings) bool { return s.Lifecycle.InactiveDisableAfter == 9999 }},
		{"1 import", "lifecycle: {missing_imports_before_inactive: 1}", func(s *Settings) bool { return s.Lifecycle.MissingImportsBeforeInactive == 1 }},
		{"pre-enrolled", "lifecycle: {create_pre_enrolled: true}", func(s *Settings) bool { return s.Lifecycle.CreatePreEnrolled }},
		{"graduates in March", "lifecycle: {graduates_from: '03-01'}", func(s *Settings) bool { return s.Lifecycle.GraduatesFrom == MonthDay{time.March, 1} }},
		{"date without quotes", "rollover: {opens: 06-15}", func(s *Settings) bool { return s.Rollover.Opens == MonthDay{time.June, 15} }},
		{"reset passwords", "rollover: {reset_passwords: true}", func(s *Settings) bool { return s.Rollover.ResetPasswords }},
		{"ready percent", "rollover: {ready_percent: 92.5}", func(s *Settings) bool { return s.Rollover.ReadyPercent == 92.5 }},
		{"ready imports", "rollover: {ready_imports: 1}", func(s *Settings) bool { return s.Rollover.ReadyImports == 1 }},
		{"highest limit", "limits: {max_disable_percent: 25}", func(s *Settings) bool { return s.Limits.MaxDisablePercent == 25 }},
		{"stop early", "limits: {stop_after_failures: 1}", func(s *Settings) bool { return s.Limits.StopAfterFailures == 1 }},
		{"decimal limit", "limits: {max_import_drop_percent: 2.5}", func(s *Settings) bool { return s.Limits.MaxImportDropPercent == 2.5 }},
		{"zero limit", "limits: {max_disable_percent: 0}", func(s *Settings) bool { return s.Limits.MaxDisablePercent == 0 }},
		{"kindergarten", "password: {force_change_from_grade: K}", func(s *Settings) bool { return s.Password.ForceChangeFromGrade.String() == "K" }},
		{"no forced change", "password: {force_change_from_grade: never}", func(s *Settings) bool { return !s.Password.ForceChangeFromGrade.Valid() }},
		{"password length", "password: {min_length: 14}", func(s *Settings) bool { return s.Password.MinLength == 14 }},
		{"password template", "password: {initial: 'School-{{ .StudentNumber }}'}", func(s *Settings) bool { return s.Password.Initial == "School-{{ .StudentNumber }}" }},
		{"flag name changes", "username: {templates: ['{{ .Last }}'], on_name_change: flag}", func(s *Settings) bool { return s.Username.OnNameChange == NameChangeFlag }},
		{"no groups", "groups: []", func(s *Settings) bool { return len(s.Groups) == 0 }},
		{"account fields", "fields: {department: '{{ .School }}', office: a}", func(s *Settings) bool {
			return len(s.Fields) == 2 && s.Fields["department"] == "{{ .School }}" && s.Fields["office"] == "a"
		}},
		{"mixed district", "targets: [active_directory, entra]\nallow_ad_and_entra: true\n" + entraIDs, func(s *Settings) bool { return len(s.Targets) == 2 && s.AllowADAndEntra }},
		{"google", "google: {customer_id: C0test, group_domain: g.example.org}\ngroups: [{name: a}]", func(s *Settings) bool {
			return s.Google == Google{CustomerID: "C0test", GroupDomain: "g.example.org"}
		}},
		{"google without groups", "google: {customer_id: C0test}\ngroups: []", func(s *Settings) bool { return s.Google.GroupDomain == "" }},
		{"google as a file", "google: {}\nfile_targets: {google: a.csv}\ngroups: [{name: a}]", func(s *Settings) bool { return s.Google == Google{} }},
		{"file target", "file_targets: {google: 'testdata/directory/google.csv'}", func(s *Settings) bool {
			return len(s.FileTargets) == 1 && s.FileTargets[TargetGoogle] == "testdata/directory/google.csv"
		}},
		{"AD", "targets: [active_directory]\nactive_directory: {domain: AD.Example.org, user: Svc@ad.example.org}", func(s *Settings) bool {
			return *s.ActiveDirectory == ActiveDirectory{Domain: "ad.example.org", User: "Svc@ad.example.org"}
		}},
		{"AD with every key", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org, controller: DC1.ad.example.org, ca_file: 'C:\\ca.pem'}", func(s *Settings) bool {
			return s.ActiveDirectory.Controller == "dc1.ad.example.org" && s.ActiveDirectory.CAFile == `C:\ca.pem`
		}},
		{"AD not described", "targets: [active_directory]", func(s *Settings) bool { return s.ActiveDirectory == nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings, err := Parse(file, []byte(replaceSections(tt.text)))
			if err != nil {
				t.Fatal(err)
			}
			if !tt.check(settings) {
				t.Errorf("wrong value in %+v", settings)
			}
		})
	}
}

// replaceSections returns text followed by the parts of minimal that text does
// not set itself, so that text starts on line 1.
func replaceSections(text string) string {
	set := map[string]bool{}
	for _, line := range strings.Split(text, "\n") {
		if key, _, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, " ") {
			set[key] = true
		}
	}
	out := strings.TrimSuffix(text, "\n") + "\n"
	keep := true
	for _, line := range strings.SplitAfter(minimal, "\n") {
		if key, _, ok := strings.Cut(line, ":"); ok && !strings.HasPrefix(line, " ") {
			keep = !set[key]
		}
		if keep {
			out += line
		}
	}
	return out
}

// Each case is otherwise valid, and must give exactly one problem.
func TestProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		line int
		key  string
		want string // part of the message that says what is allowed
	}{
		{"unknown key", "colour: blue", 1, "colour", "allowed here: district, source, targets"},
		{"unknown nested key", "limits:\n  max_disable: 2", 2, "limits.max_disable", "allowed here: max_disable_percent, max_import_drop_percent, stop_after_failures"},
		{"unknown group key", "groups:\n  - name: a\n    owner: b", 3, "groups[0].owner", "allowed here: name"},
		{"wrong letter case", "Groups: []", 1, "Groups", "unknown key"},
		{"key with line break", "\"a\\nb\": 1", 1, `"a\nb"`, "unknown key"},
		{"key that is a list", "? [a, b]\n: 1", 1, "(not a plain key)", "unknown key"},
		{"merge key", "<<: {email: a}", 1, `"<<"`, "unknown key"},
		{"repeated key", "limits:\n  max_disable_percent: 2\n  max_disable_percent: 3", 3, "limits.max_disable_percent", "already set on line 2"},
		{"repeated section", "groups: []\ngroups: []", 2, "groups", "already set on line 1"},

		{"unknown time zone", "district:\n  timezone: Detroit", 2, "district.timezone", "America/Detroit"},
		{"server time zone", "district:\n  timezone: Local", 2, "district.timezone", "America/Detroit"},
		{"empty time zone", "district:\n  timezone: ''", 2, "district.timezone", "America/Detroit"},
		{"unknown source", "source:\n  type: xml\n  path: x\n  after_import: delete", 2, "source.type", "oneroster-csv or mapped-csv"},
		{"blank path", "source:\n  type: oneroster-csv\n  path: ' '\n  after_import: delete\n  student_key: identifier", 3, "source.path", "folder"},
		{"path changed by double quotes", "source:\n  type: oneroster-csv\n  path: \"D:\\enrollwright\"\n  after_import: delete\n  student_key: identifier", 3, "source.path", "single quotes"},
		{"unknown target", "targets:\n  - google\n  - okta", 3, "targets[1]", "active_directory, entra or google"},
		{"repeated target", "targets:\n  - google\n  - google", 3, "targets[1]", "already listed on line 2"},
		{"no targets", "targets: []", 1, "targets", "one or more"},
		{"target without a list", "targets: google", 1, "targets", "a list"},
		{"AD and Entra", "targets:\n  - active_directory\n  - google\n  - entra", 4, "targets", "allow_ad_and_entra: true"},
		{"AD and Entra refused", "allow_ad_and_entra: false\ntargets: [active_directory, entra]", 2, "targets", "allow_ad_and_entra: true"},
		{"yes is not true", "allow_ad_and_entra: yes", 1, "allow_ad_and_entra", "true or false"},
		{"google without an ID", "google: {}", 1, "google.customer_id", "required but missing"},
		{"google shortcut", "google: {customer_id: my_customer}", 1, "google.customer_id", "Admin console"},
		{"google groups without a domain", "google:\n  customer_id: C0test\ngroups: [{name: a}]", 2, "google.group_domain", "required but missing"},
		{"google group domain", "google: {customer_id: C0test, group_domain: '@example.org'}", 1, "google.group_domain", "students.example.org"},
		{"unknown file target", "file_targets:\n  okta: a.csv", 2, "file_targets.okta", "allowed here: active_directory, entra, google"},
		{"unlisted file target", "file_targets:\n  entra: a.csv", 2, "file_targets.entra", "not listed under targets"},
		{"file target with no path", "file_targets:\n  google:", 2, "file_targets.google", "path of a CSV file"},
		{"file targets as a list", "file_targets: [google]", 1, "file_targets", "these keys: active_directory"},
		{"file targets that share a file", "targets: [active_directory, google]\nfile_targets:\n  google: a.csv\n  active_directory: ./a.csv", 3, "file_targets.google", "same file as file_targets.active_directory"},
		{"AD without a domain", "targets: [active_directory]\nactive_directory:\n  user: e@ad.example.org", 3, "active_directory.domain", "required but missing"},
		{"AD without a user", "targets: [active_directory]\nactive_directory:\n  domain: ad.example.org", 3, "active_directory.user", "required but missing"},
		{"AD that is not a target", "active_directory: {domain: ad.example.org, user: e@ad.example.org}", 1, "active_directory", "not listed under targets"},
		{"AD domain as a DN", "targets: [active_directory]\nactive_directory: {domain: 'DC=ad,DC=example', user: e@ad.example.org}", 2, "active_directory.domain", "DNS name"},
		{"AD user without a domain", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: AD\\svc}", 2, "active_directory.user", "name@domain"},
		{"unencrypted AD", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org, controller: 'ldap://dc1.ad.example.org'}", 2, "active_directory.controller", "always LDAPS"},
		{"AD port", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org, controller: 'dc1.ad.example.org:389'}", 2, "active_directory.controller", "without a port"},
		{"no way to turn encryption off", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org, tls: false}", 2, "active_directory.tls", "allowed here: domain, user, controller, ca_file"},
		{"AD password", "targets: [active_directory]\nactive_directory: {domain: ad.example.org, user: e@ad.example.org, password: x}", 2, "active_directory.password", "secrets"},
		{"no templates", "username:\n  templates: []", 2, "username.templates", "one or more templates"},
		{"empty template", "username:\n  templates:\n    - ''", 3, "username.templates[0]", "a template"},
		{"template without quotes", "username:\n  templates:\n    - {{ .Last }}", 3, "username.templates[0]", "in quotes"},
		{"collision", "username:\n  templates: [a]\n  on_collision: skip", 3, "username.on_collision", "append_number"},
		{"rename", "username:\n  templates: [a]\n  on_name_change: rename", 3, "username.on_name_change", "keep or flag"},
		{"email with no value", "email:", 1, "email", "has no value; use a template"},
		{"grade", "password:\n  force_change_from_grade: 13", 2, "password.force_change_from_grade", "PK, K, 1 to 12, or never"},
		{"short passwords", "password:\n  min_length: 7", 2, "password.min_length", "8 to 100"},
		{"long passwords", "password:\n  min_length: 101", 2, "password.min_length", "8 to 100"},
		{"placement mode", "placement:\n  mode: school\n  ou: /a\n  managed_ous: [/a]", 2, "placement.mode", "grade or cohort"},
		{"OU without a slash", "placement:\n  mode: grade\n  ou: Students\n  managed_ous: [/Students]", 3, "placement.ou", "start with a slash"},
		{"OU with an empty part", "placement:\n  mode: grade\n  ou: /Students//A\n  managed_ous: [/Students]", 3, "placement.ou", "empty part"},
		{"grade in a cohort OU", "placement:\n  mode: cohort\n  ou: '/{{ .Grade }}'\n  managed_ous: [/A]", 3, "placement.ou", "use .GradYear"},
		{"cohort in a grade OU", "placement:\n  mode: grade\n  ou: '/{{ .GradYear }}'\n  managed_ous: [/A]", 3, "placement.ou", "use .Grade"},
		{"no managed OUs", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: []", 4, "placement.managed_ous", "one or more OUs"},
		{"managed top level", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: [/]", 4, "placement.managed_ous[0]", "the top level"},
		{"managed OU without a slash", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: [/A, B]", 4, "placement.managed_ous[1]", "a path"},
		{"managed OU too long for AD", "targets: [active_directory]\nplacement:\n  mode: grade\n  ou: '/{{ .School }}'\n  managed_ous: [/" + strings.Repeat("a", 65) + "]", 5, "placement.managed_ous[0]", "64 characters"},
		{"managed OU with a slash at the end", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: [/A/]", 4, "placement.managed_ous[0]", "a path"},
		{"managed OU with a blank name", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: ['/ ']", 4, "placement.managed_ous[0]", "a path"},
		{"managed OU that is a template", "placement:\n  mode: grade\n  ou: /A\n  managed_ous: ['/{{ .School }}']", 4, "placement.managed_ous[0]", "can't be a template"},
		{"OU above the managed one", "placement:\n  mode: grade\n  ou: /Students\n  managed_ous: [/Students/A]", 3, "placement.ou", "not inside any"},
		{"unknown account field", "fields:\n  memberOf: a", 2, "fields.memberOf", "allowed here: department, title, office, company"},
		{"field with a bad template", "fields:\n  title: '{{ .Nope }}'", 2, "fields.title", "unknown field"},
		{"field with no value", "fields:\n  title:", 2, "fields.title", "a template"},
		{"group without a name", "groups:\n  - {}", 2, "groups[0].name", "required"},
		{"group as text", "groups:\n  - students", 2, "groups[0]", "these keys: name"},
		{"section as text", "limits: none", 1, "limits", "these keys: max_disable_percent"},
		{"section with no value", "limits:", 1, "limits", "these keys: max_disable_percent"},
		{"alias", "groups:\n  - name: &a x\n  - name: *a", 3, "groups[1].name", "aliases"},

		{"days without a unit", "lifecycle:\n  graduate_disable_after: 60", 2, "lifecycle.graduate_disable_after", "0d or 60d"},
		{"negative days", "lifecycle:\n  graduate_disable_after: -1d", 2, "lifecycle.graduate_disable_after", "0d or 60d"},
		{"hours", "lifecycle:\n  graduate_disable_after: 24h", 2, "lifecycle.graduate_disable_after", "0d or 60d"},
		{"too many days", "lifecycle:\n  graduate_disable_after: 10000d", 2, "lifecycle.graduate_disable_after", "9999d"},
		{"no imports", "lifecycle:\n  missing_imports_before_inactive: 0", 2, "lifecycle.missing_imports_before_inactive", "1 or more"},
		{"too many imports", "lifecycle:\n  missing_imports_before_inactive: 99999999999999999999", 2, "lifecycle.missing_imports_before_inactive", "whole number"},
		{"holding OU outside the managed ones", "lifecycle:\n  holding_ou: /Disabled", 2, "lifecycle.holding_ou", "not inside any"},
		{"holding OU that is a template", "lifecycle:\n  holding_ou: '/Students/{{ .School }}'", 2, "lifecycle.holding_ou", "can't be a template"},
		{"holding OU too long for AD", "targets: [active_directory]\nlifecycle:\n  holding_ou: /Students/" + strings.Repeat("a", 65), 3, "lifecycle.holding_ou", "64 characters"},
		{"graduates on a leap day", "lifecycle:\n  graduates_from: '02-29'", 2, "lifecycle.graduates_from", "not 02-29"},
		{"graduates after the window", "lifecycle:\n  graduates_from: '08-31'", 2, "lifecycle.graduates_from", "before rollover.closes"},
		{"window that ends before the graduates", "rollover:\n  opens: '03-01'\n  closes: '04-01'", 2, "rollover.closes", "before rollover.closes"},
		{"leap day", "rollover:\n  closes: '02-29'", 2, "rollover.closes", "not 02-29"},
		{"impossible date", "rollover:\n  opens: '06-31'", 2, "rollover.opens", "MM-DD"},
		{"short date", "rollover:\n  opens: '7-1'", 2, "rollover.opens", "MM-DD"},
		{"window across new year", "rollover:\n  opens: '12-01'\n  closes: '01-31'", 3, "rollover.closes", "same calendar year"},
		{"opens after the default close", "rollover:\n  opens: '09-01'", 2, "rollover.opens", "closes 08-31"},
		{"window of no days", "rollover:\n  opens: '07-01'\n  closes: '07-01'", 3, "rollover.closes", "open before it closes"},
		{"ready too soon", "rollover:\n  ready_percent: 49.9", 2, "rollover.ready_percent", "50 to 100"},
		{"never ready", "rollover:\n  ready_percent: 101", 2, "rollover.ready_percent", "50 to 100"},
		{"no import to go by", "rollover:\n  ready_imports: 0", 2, "rollover.ready_imports", "1 to 10"},
		{"too many good imports", "rollover:\n  ready_imports: 11", 2, "rollover.ready_imports", "1 to 10"},
		{"limit too high", "limits:\n  max_disable_percent: 25.1", 2, "limits.max_disable_percent", "0 to 25"},
		{"negative limit", "limits:\n  max_import_drop_percent: -1", 2, "limits.max_import_drop_percent", "0 to 25"},
		{"never stop", "limits:\n  stop_after_failures: 0", 2, "limits.stop_after_failures", "1 to 100"},
		{"stop too late", "limits:\n  stop_after_failures: 101", 2, "limits.stop_after_failures", "1 to 100"},
		{"limit that is not a number", "limits:\n  max_disable_percent: .nan", 2, "limits.max_disable_percent", "0 to 25"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := problemsOf(t, replaceSections(tt.text))
			if len(problems) != 1 {
				t.Fatalf("got %d problems, want 1:\n%v", len(problems), problems)
			}
			p := problems[0]
			if p.File != file || p.Line != tt.line || p.Key != tt.key || !strings.Contains(p.Message, tt.want) {
				t.Errorf("got  %s\nwant %s:%d: %s: ...%s...", p, file, tt.line, tt.key, tt.want)
			}
		})
	}
}

// A template can still leave the managed OUs. The guard refuses that later.
func TestPlacementInsideManagedOUs(t *testing.T) {
	for _, tt := range []struct {
		ou, managed string
		ok          bool
	}{
		{"/Students", "/Students", true},
		{"/students/A", "/Students", true},
		{"/Students/{{ .School }}", "/Staff, /Students", true},
		{"/Students/{{ .School }}", "/Students/A/B", true}, // for school A, perhaps
		{"/{{ .School }}", "/Students", true},
		{"/Stu{{ .School }}", "/Students", true},
		{"/Student", "/Students", false},
		{"/StudentsOld/{{ .School }}", "/Students", false},
		{"/Staff/{{ .School }}", "/Students, /Pupils", false},
		{"/District/Staff/{{ .School }}", "/District/Students", false},
	} {
		problems := problemsOf(t, replaceSections("placement:\n  mode: grade\n  ou: '"+tt.ou+"'\n  managed_ous: ["+tt.managed+"]"))
		if ok := len(problems) == 0; ok != tt.ok {
			t.Errorf("%s in %s: %v", tt.ou, tt.managed, problems)
		}
	}
}

func TestTemplatesAreCheckedWhenSettingsLoad(t *testing.T) {
	text := `district:
  timezone: America/Detroit
source:
  type: oneroster-csv
  path: 'in'
  after_import: delete
  student_key: identifier
targets: [active_directory]
username:
  templates:
    - '{{ .Last | slug }}'
    - '{{ .Username }}'
email: '{{ .Frist }}{{ .Last | title }}@example.org'
password:
  initial: '{{ "Hunter2" }}'
placement:
  mode: grade
  ou: '/{{ range .School }}x{{ end }}'
  managed_ous: [/Students]
groups:
  - name: '{{ .School'
`
	want := []struct {
		line         int
		key, message string
	}{
		{12, "username.templates[1]", "not known yet"},
		{13, "email", "unknown field .Frist"},
		{13, "email", `unknown function "title"`},
		{15, "password.initial", "must always include a field"},
		{18, "placement.ou", "loops"},
		{21, "groups[0].name", "not valid"},
	}
	got := problemsOf(t, text)
	if len(got) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Line != w.line || got[i].Key != w.key || !strings.Contains(got[i].Message, w.message) {
			t.Errorf("got %v, want line %d, %s: %s", got[i], w.line, w.key, w.message)
		}
	}
	if strings.Contains(got.Error(), "Hunter2") {
		t.Errorf("a problem repeats the password: %v", got)
	}
}

func TestWholeFileProblems(t *testing.T) {
	tests := []struct {
		name string
		text string
		line int
		want string
	}{
		{"empty", "", 1, "empty"},
		{"only comments", "# nothing here\n", 1, "empty"},
		{"list", "- a\n", 1, "these keys: district"},
		{"bad indentation", minimal + "limits:\n  a: 1\n b: 2\n", 21, "not valid YAML"},
		{"Windows path in double quotes", "email: x\nsource:\n  path: \"D:\\sis\"\n", 3, "single quotes"},
		{"two documents", minimal + "---\nemail: x\n", 19, "only one YAML document"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := problemsOf(t, tt.text)
			if len(problems) != 1 {
				t.Fatalf("got %d problems, want 1:\n%v", len(problems), problems)
			}
			p := problems[0]
			if p.Line != tt.line || p.Key != "" || !strings.Contains(p.Message, tt.want) {
				t.Errorf("got  %s\nwant line %d, no key and %q", p, tt.line, tt.want)
			}
		})
	}
}

func TestEveryRequiredKeyIsReported(t *testing.T) {
	problems := problemsOf(t, "limits:\n  max_disable_percent: 101\nsource:\n  type: xml\n")
	var got []string
	for _, p := range problems {
		got = append(got, p.Key)
	}
	want := []string{
		"district.timezone", "targets", "username.templates", "email", "placement.mode", "placement.ou", "placement.managed_ous", // line 1
		"limits.max_disable_percent", "source.type", "source.path", "source.after_import",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestCredentialsAreRejected(t *testing.T) {
	const secret = "hunter2"
	tests := []struct {
		name string
		text string
		line int
		key  string
	}{
		{"at the top", "client_secret: hunter2", 1, "client_secret"},
		{"in a known section", "source:\n  type: mapped-csv\n  path: x\n  sftp-password: hunter2", 4, "source.sftp-password"},
		{"in an unknown section", "google:\n  service_account:\n    private_key: hunter2", 3, "google.service_account.private_key"},
		{"in an unknown list", "connectors:\n  - name: ad\n    bindPassword: hunter2", 3, "connectors[0].bindPassword"},
		{"password as text", "password: hunter2", 1, "password"},
		{"one password for everyone", "password:\n  initial: hunter2", 2, "password.initial"},
		{"private key", "email: |\n  -----BEGIN RSA PRIVATE KEY-----\n  hunter2", 1, "email"},
		{"address with a password", "source:\n  type: mapped-csv\n  path: sftp://sis:hunter2@files.example.org/out", 3, "source.path"},
		{"address under an unknown key", "proxy: http://user:hunter2@proxy.example.org", 1, "proxy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := problemsOf(t, replaceSections(tt.text))
			found := false
			for _, p := range problems {
				if p.Line == tt.line && p.Key == tt.key && strings.Contains(p.Message, "enrollwright secrets set NAME") {
					found = true
				}
			}
			if !found {
				t.Errorf("no credential problem on line %d for %s in:\n%v", tt.line, tt.key, problems)
			}
			if strings.Contains(problems.Error(), secret) {
				t.Errorf("the credential is repeated in:\n%v", problems)
			}
		})
	}
}

func TestMisspelledSwitchIsNotCalledACredential(t *testing.T) {
	problems := problemsOf(t, minimal+"rollover:\n  reset_password: true\n")
	if len(problems) != 1 || !strings.Contains(problems[0].Message, "reset_passwords") {
		t.Errorf("got %v, want the allowed keys", problems)
	}
}

func TestSyntaxErrorsDoNotRepeatTheFile(t *testing.T) {
	for _, text := range []string{"email: *hunter2\n", "email: \"hunter2\n", "email: hunter2: x\n", "email: !hunter2!x y\n", "%hunter2\n---\na: 1\n", "- hunter2\n"} {
		problems := problemsOf(t, text)
		if len(problems) == 0 {
			t.Errorf("Parse(%q) gave no problems", text)
		}
		if strings.Contains(problems.Error(), "hunter2") {
			t.Errorf("Parse(%q) repeats the value: %v", text, problems)
		}
	}
}

func TestWindowsTextFiles(t *testing.T) {
	text := "\ufeff" + strings.ReplaceAll(minimal, "\n", "\r\n")
	if problems := problemsOf(t, text); problems != nil {
		t.Errorf("byte order mark and CRLF: %v", problems)
	}
}

func TestLoadUnreadableFile(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("err = %v, want os.ErrNotExist", err)
	}
	if _, ok := errors.AsType[Problems](err); ok {
		t.Error("a missing file is reported as invalid settings")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(minimal))
	f.Add([]byte("a: &a [*a]\n"))
	f.Add([]byte("limits: {? [a]: b, password: {x: y}}\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		settings, err := Parse(file, data)
		if (settings == nil) == (err == nil) {
			t.Fatalf("settings = %v, err = %v; want exactly one", settings, err)
		}
	})
}
