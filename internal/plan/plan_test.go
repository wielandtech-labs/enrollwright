// SPDX-License-Identifier: AGPL-3.0-or-later

package plan

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
)

const google = config.TargetGoogle

var allKinds = slices.Collect(maps.Keys(order))

// desired is the account every small test starts from.
func desired(number string) core.DesiredAccount {
	return core.DesiredAccount{
		Target: string(google), StudentNumber: number, Username: "u" + number,
		Email: "u" + number + "@students.example.org", Enabled: true,
		Placement: "/Students/300", Groups: []string{"students-300"},
		Fields: map[string]string{core.FieldFirstName: "Alex", core.FieldTitle: ""},
	}
}

// matching is an account that needs no changes to become desired(number).
func matching(number string) core.Account {
	return core.Account{
		TargetID: "id-" + number, StudentNumber: number, Username: "u" + number,
		Email: "u" + number + "@students.example.org", Enabled: true,
		Placement: "/Students/300", Groups: []string{"students-300", "chess"},
		Fields:  map[string]string{core.FieldFirstName: "Alex", core.FieldOffice: "12B"},
		Version: "v1",
	}
}

func input(want []core.DesiredAccount, have ...core.Account) Input {
	in := Input{
		Targets:  []config.Target{google},
		Existing: map[config.Target]Existing{google: {Accounts: have, OUs: []string{"/Students", "/Students/300"}, Capabilities: core.Capabilities{Changes: allKinds}}},
		Desired:  want,
	}
	for _, d := range want {
		in.Students = append(in.Students, d.StudentNumber)
	}
	return in
}

func mustMake(t *testing.T, in Input) Plan {
	t.Helper()
	p, err := Make(in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// summary writes each step as "target kind number before>after".
func summary(p Plan) []string {
	var list []string
	for _, s := range p.Steps {
		c := s.Change
		list = append(list, fmt.Sprintf("%s %s %s %s>%s", s.Target, c.Kind, c.StudentNumber, values(c.Before), values(c.After)))
	}
	return list
}

func values(m map[string]string) string {
	var list []string
	for _, key := range slices.Sorted(maps.Keys(m)) {
		list = append(list, key+"="+m[key])
	}
	return strings.Join(list, " ")
}

func reviews(p Plan) []string {
	var list []string
	for _, r := range p.Review {
		list = append(list, r.StudentNumber+":"+string(r.Kind))
	}
	return list
}

func expect(t *testing.T, p Plan, steps, review []string) {
	t.Helper()
	if got := summary(p); !slices.Equal(got, steps) {
		t.Errorf("steps:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(steps, "\n"))
	}
	if got := reviews(p); !slices.Equal(got, review) {
		t.Errorf("review = %q, want %q (%+v)", got, review, p.Review)
	}
}

func TestEachChange(t *testing.T) {
	type edit struct {
		in   *Input
		want *core.DesiredAccount
		have *core.Account
	}
	tests := []struct {
		name   string
		edit   func(edit)
		steps  []string
		review []string
	}{
		{"nothing", func(edit) {}, nil, nil},
		{"update", func(e edit) {
			e.have.Email = ""
			e.want.Fields[core.FieldFirstName] = "Sam"
		}, []string{"google update 1 email= field.first_name=Alex>email=u1@students.example.org field.first_name=Sam"}, nil},
		{"no email worked out", func(e edit) { e.want.Email = "" }, nil, nil},
		{"clear a field", func(e edit) { e.have.Fields[core.FieldTitle] = "Student" },
			[]string{"google update 1 field.title=Student>field.title="}, nil},
		{"move to a new school", func(e edit) { e.want.Placement = "/Students/400/Grade 9" }, []string{
			"google create_ou  >placement=/Students/400",
			"google create_ou  >placement=/Students/400/Grade 9",
			"google move 1 placement=/Students/300>placement=/Students/400/Grade 9",
		}, nil},
		{"move into an OU spelled in another case", func(e edit) { e.want.Placement = "/STUDENTS/300/Grade 9" }, []string{
			"google create_ou  >placement=/Students/300/Grade 9",
			"google move 1 placement=/Students/300>placement=/Students/300/Grade 9",
		}, nil},
		{"letter case alone", func(e edit) {
			e.have.Placement, e.have.Groups = "/students/300", []string{"Students-300"}
			e.have.Username = "U1"
		}, nil, nil},
		{"groups", func(e edit) {
			e.want.Groups = []string{"students-400"}
			e.in.Groups = []string{"STUDENTS-300", "students-500"}
		}, []string{
			"google add_group 1 >group=students-400",
			"google remove_group 1 group=students-300>",
		}, nil},
		{"group that is not in the settings", func(e edit) { e.want.Groups = nil }, nil, nil},
		{"disable updates nothing", func(e edit) {
			*e.want = core.DesiredAccount{Target: "google", StudentNumber: "1", Username: "u1", Placement: e.have.Placement}
			e.in.Groups = []string{"students-300"}
		}, []string{"google disable 1 enabled=true>enabled=false", "google remove_group 1 group=students-300>"}, nil},
		{"already disabled", func(e edit) { e.want.Enabled, e.have.Enabled = false, false }, nil, nil},
		{"enable with a new password", func(e edit) {
			e.have.Enabled = false
			e.in.Enable, e.in.SetPassword = map[config.Target][]string{google: {"1"}}, map[config.Target][]string{google: {"1"}}
		}, []string{
			"google set_password 1 >",
			"google enable 1 enabled=false>enabled=true",
		}, nil},
		{"a password that must be changed", func(e edit) {
			e.in.SetPassword = map[config.Target][]string{google: {"1"}}
			e.in.MustChange = map[config.Target][]string{google: {"1"}}
		}, []string{"google set_password 1 >must_change_password=true"}, nil},
		{"must change, but gets no password", func(e edit) {
			e.in.MustChange = map[config.Target][]string{google: {"1"}}
		}, nil, nil},
		{"turned off by someone else", func(e edit) { e.have.Enabled, e.want.Placement = false, "/Students/400" },
			nil, []string{"1:account_disabled"}},
		{"no password for an account that goes off", func(e edit) {
			e.want.Enabled, e.in.SetPassword = false, map[config.Target][]string{google: {"1"}}
		}, []string{"google disable 1 enabled=true>enabled=false"}, nil},
		{"admin", func(e edit) { e.have.Privileged, e.want.Placement = true, "/Students/400" },
			nil, []string{"1:protected_account"}},
		{"read-only", func(e edit) { e.have.ReadOnly, e.want.Enabled = true, false },
			nil, []string{"1:protected_account"}},
		{"admin who needs nothing", func(e edit) { e.have.Privileged = true }, nil, nil},
		{"another username", func(e edit) { e.have.Username, e.want.Placement = "other", "/Students/400" },
			nil, []string{"1:usernames_disagree"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want, have := desired("1"), matching("1")
			in := input(nil)
			in.Students = []string{"1"}
			tt.edit(edit{&in, &want, &have})
			in.Desired = []core.DesiredAccount{want}
			existing := in.Existing[google]
			existing.Accounts = []core.Account{have}
			in.Existing[google] = existing

			p := mustMake(t, in)
			expect(t, p, tt.steps, tt.review)
			for _, s := range p.Steps {
				c := s.Change
				if c.ID == "" || c.Reason == "" || !c.Password.IsZero() {
					t.Errorf("%s has no ID or reason, or has a password: %+v", c.Kind, c)
				}
				if c.Kind != core.ChangeCreateOU && (c.TargetID != "id-1" || c.BaseVersion != "v1") {
					t.Errorf("%s is for account %q version %q", c.Kind, c.TargetID, c.BaseVersion)
				}
			}
		})
	}
}

func TestCreateWithMustChange(t *testing.T) {
	const ad = config.TargetAD
	forAD := desired("1")
	forAD.Target, forAD.Placement = string(ad), "OU=300,OU=Students"
	in := input([]core.DesiredAccount{desired("1"), forAD})
	in.Targets = append(in.Targets, ad)
	in.Existing[ad] = Existing{OUs: []string{"OU=Students", "OU=300,OU=Students"}, Capabilities: core.Capabilities{Changes: allKinds}}
	in.MustChange = map[config.Target][]string{ad: {"1"}}
	found := 0
	for _, s := range mustMake(t, in).Steps {
		if s.Change.Kind != core.ChangeCreate {
			continue
		}
		found++
		if value, ok := s.Change.After[core.KeyMustChangePassword]; ok != (s.Target == ad) || ok && value != "true" {
			t.Errorf("%s: must change = %q, %v", s.Target, value, ok)
		}
	}
	if found != 2 {
		t.Errorf("%d creates, want 2", found)
	}
}

func TestCreate(t *testing.T) {
	p := mustMake(t, input([]core.DesiredAccount{desired("1")}))
	expect(t, p, []string{
		"google create 1 >email=u1@students.example.org enabled=true field.first_name=Alex placement=/Students/300 student_number=1 username=u1",
		"google add_group 1 >group=students-300",
	}, nil)

	off := desired("1")
	off.Enabled = false
	expect(t, mustMake(t, input([]core.DesiredAccount{off})), nil, nil)
}

func TestOrder(t *testing.T) {
	ad := config.TargetAD
	in := input([]core.DesiredAccount{desired("9"), desired("5"), desired("2"), desired("1")}, matching("1"), matching("2"), matching("5"))
	in.Desired[0].Placement = "/Students/400" // created
	in.Desired[1].Enabled = false             // disabled
	in.Desired[2].Placement = "/Students/400" // moved, renamed, regrouped, enabled
	in.Desired[2].Fields[core.FieldFirstName] = "Sam"
	in.Desired[2].Groups = []string{"students-400"}
	in.Existing[google].Accounts[1].Enabled = false
	in.Enable, in.SetPassword = map[config.Target][]string{google: {"2"}}, map[config.Target][]string{google: {"2"}}

	forAD := desired("9")
	forAD.Target, forAD.Placement = string(ad), "OU=300,OU=Students"
	in.Desired = append(in.Desired, forAD)
	in.Targets = []config.Target{ad, google}
	in.Existing[ad] = Existing{OUs: []string{}, Capabilities: core.Capabilities{Changes: allKinds}}

	var got []string
	for _, s := range mustMake(t, in).Steps {
		got = append(got, fmt.Sprintf("%s %s %s", s.Target, s.Change.Kind, s.Change.StudentNumber))
	}
	want := []string{
		"active_directory create_ou ", "active_directory create_ou ", "google create_ou ",
		"active_directory create 9", "google create 9",
		"google update 2", "google move 2",
		"active_directory add_group 9", "google add_group 2", "google add_group 9", "google remove_group 2",
		"google set_password 2", "google enable 2", "google disable 5", "google remove_group 5",
	}
	if !slices.Equal(got, want) {
		t.Errorf("order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Two accounts in one target stop every change for that student, also in the
// other target and also a disable.
func TestDuplicateAccounts(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		twin := matching("1")
		twin.TargetID = "id-twin"
		one, two := desired("1"), desired("2")
		one.Enabled, one.Placement = enabled, "/Students/400"
		in := input([]core.DesiredAccount{one, two}, matching("1"), twin)
		inEntra := one
		inEntra.Target = "entra"
		in.Desired = append(in.Desired, inEntra)
		in.Targets = append(in.Targets, config.TargetEntra)
		in.Existing[config.TargetEntra] = Existing{
			Accounts: []core.Account{matching("1")}, OUs: []string{}, Capabilities: core.Capabilities{Changes: allKinds},
		}
		p := mustMake(t, in)
		if got := reviews(p); !slices.Equal(got, []string{"1:duplicate_accounts"}) {
			t.Errorf("review = %q", got)
		}
		for _, s := range p.Steps {
			if s.Change.StudentNumber != "2" {
				t.Errorf("%s for %q", s.Change.Kind, s.Change.StudentNumber)
			}
		}
		if len(p.Steps) != 2 {
			t.Errorf("the other student got %d changes, want 2", len(p.Steps))
		}
	}
}

func TestAccountsWithoutAStudent(t *testing.T) {
	staff, other, unknown, held := matching(""), matching(""), matching("77"), matching("3")
	in := input([]core.DesiredAccount{desired("1")}, matching("1"), staff, other, unknown, held)
	in.Students = append(in.Students, "3") // held back, so nothing is desired
	in.Review = []rules.ReviewItem{{StudentNumber: "3", Kind: rules.ReviewTemplateFailed, Detail: "why"}}
	p := mustMake(t, in)
	expect(t, p, nil, []string{":unlinked_accounts", "3:template_failed", "77:unknown_student"})
	if !strings.HasPrefix(p.Review[0].Detail, "2 accounts in google") {
		t.Errorf("detail = %q", p.Review[0].Detail)
	}
}

// AD carries its own changes to Entra, so a synced account needs no review.
func TestSyncedEntraAccount(t *testing.T) {
	inAD, inEntra := desired("1"), desired("1")
	inAD.Target, inAD.Enabled = "active_directory", false
	inEntra.Target, inEntra.Enabled = "entra", false
	synced := matching("1")
	synced.ReadOnly = true
	in := input([]core.DesiredAccount{inAD, inEntra})
	in.Targets = []config.Target{config.TargetAD, config.TargetEntra}
	all := core.Capabilities{Changes: allKinds}
	in.Existing = map[config.Target]Existing{
		config.TargetAD:    {Accounts: []core.Account{matching("1")}, OUs: []string{}, Capabilities: all},
		config.TargetEntra: {Accounts: []core.Account{synced}, OUs: []string{}, Capabilities: all},
	}
	disable := []string{"active_directory disable 1 enabled=true>enabled=false"}
	expect(t, mustMake(t, in), disable, nil)

	// An admin role still needs a person.
	in.Existing[config.TargetEntra].Accounts[0].Privileged = true
	expect(t, mustMake(t, in), disable, []string{"1:protected_account"})
	in.Existing[config.TargetEntra].Accounts[0].Privileged = false

	// So does an account that nothing in AD will turn off.
	none := in.Existing[config.TargetAD]
	none.Accounts = nil
	in.Existing[config.TargetAD] = none
	expect(t, mustMake(t, in), nil, []string{"1:protected_account"})
	if detail := mustMake(t, in).Review[0].Detail; !strings.Contains(detail, "synced from Active Directory") || !strings.Contains(detail, "active_directory target") {
		t.Errorf("detail = %q", detail)
	}

	// AD does not sync to Google.
	in.Existing[config.TargetAD] = Existing{Accounts: []core.Account{matching("1")}, OUs: []string{}, Capabilities: all}
	in.Existing[google] = in.Existing[config.TargetEntra]
	in.Targets[1], in.Desired[1].Target = google, "google"
	expect(t, mustMake(t, in), disable, []string{"1:protected_account"})
}

func TestUnownedFieldsNeverAppear(t *testing.T) {
	const secret = "written by a technician"
	have := matching("1")
	have.Fields[core.FieldOffice], have.Fields["employee_type"] = secret, secret
	have.Fields[core.FieldFirstName], have.Placement, have.Groups = "Old", "/Elsewhere", nil
	in := input([]core.DesiredAccount{desired("1"), desired("2")}, have)
	b, err := json.Marshal(mustMake(t, in))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{secret, core.FieldOffice, "employee_type"} {
		if strings.Contains(string(b), text) {
			t.Errorf("the plan mentions %q: %s", text, b)
		}
	}
}

// Staff turned off the account in one target. Enrollwright turned off the other
// when the student left. Only that one comes back on.
func TestEnableIsForOneTarget(t *testing.T) {
	inGoogle, inEntra := desired("1"), desired("1")
	inEntra.Target = "entra"
	off := matching("1")
	off.Enabled = false
	in := input([]core.DesiredAccount{inGoogle, inEntra}, off)
	in.Targets = append(in.Targets, config.TargetEntra)
	in.Existing[config.TargetEntra] = in.Existing[google]
	in.Enable = map[config.Target][]string{config.TargetEntra: {"1"}}
	expect(t, mustMake(t, in), []string{"entra enable 1 enabled=false>enabled=true"}, []string{"1:account_disabled"})
}

// The desired groups of a disabled student are a copy of what the account has.
// They don't make a group that staff use Enrollwright's to remove.
func TestDisabledStudentsGroupsAreNotManaged(t *testing.T) {
	leaving := desired("1")
	leaving.Enabled, leaving.Groups = false, []string{"students-300", "chess"}
	in := input([]core.DesiredAccount{leaving, desired("2")}, matching("1"), matching("2"))
	expect(t, mustMake(t, in), []string{"google disable 1 enabled=true>enabled=false", "google remove_group 1 group=students-300>"}, nil)
}

func TestReasons(t *testing.T) {
	in := input([]core.DesiredAccount{desired("1")}, matching("1"))
	in.Desired[0].Enabled = false
	in.Reasons = map[string]string{"1": "The SIS marked the student inactive on 2026-12-01."}
	if got := mustMake(t, in).Steps[0].Change.Reason; got != in.Reasons["1"] {
		t.Errorf("reason = %q", got)
	}
}

func TestChangeID(t *testing.T) {
	in := input([]core.DesiredAccount{desired("1"), desired("2")}, matching("1"))
	in.Desired[0].Placement = "/Students/400"
	inEntra := desired("2") // the same as in Google, but for the target
	inEntra.Target = "entra"
	in.Desired = append(in.Desired, inEntra)
	in.Targets = append(in.Targets, config.TargetEntra)
	in.Existing[config.TargetEntra] = Existing{OUs: []string{}, Capabilities: core.Capabilities{Changes: allKinds}}
	first := mustMake(t, in)
	seen := map[string]bool{}
	for _, s := range first.Steps {
		if seen[s.Change.ID] {
			t.Errorf("two changes have the ID %s", s.Change.ID)
		}
		seen[s.Change.ID] = true
	}
	in.Existing[google].Accounts[0].Version = "v2"
	for _, s := range mustMake(t, in).Steps {
		if same := seen[s.Change.ID]; same != (s.Change.BaseVersion == "") {
			t.Errorf("%s: same ID = %v after the account changed", s.Change.Kind, same)
		}
	}
}

// setGroups says which groups a target has.
func setGroups(in Input, target config.Target, names []string) {
	existing := in.Existing[target]
	existing.Groups = names
	in.Existing[target] = existing
}

func TestMissingGroup(t *testing.T) {
	const students = 30
	entra := config.TargetEntra
	var want []core.DesiredAccount
	var have []core.Account
	for i := range students {
		number := fmt.Sprintf("%02d", i)
		d := desired(number)
		d.Groups = []string{"students-300", "grade-9"}
		inEntra := d
		inEntra.Target = string(entra)
		want = append(want, d, inEntra)
		if i%2 == 0 { // the others are created
			a := matching(number)
			a.Placement = "/Students"
			have = append(have, a)
		}
	}
	in := input(want, have...)
	in.Targets = append(in.Targets, entra)
	in.Existing[entra] = in.Existing[google]
	count := func(p Plan) map[string]int {
		n := map[string]int{}
		for _, s := range p.Steps {
			n[fmt.Sprintf("%s %s %s", s.Target, s.Change.Kind, s.Change.After[core.KeyGroup])]++
		}
		return n
	}

	// A target that can't list groups plans every one.
	unchecked := mustMake(t, in)
	all := count(unchecked)
	if all["google add_group grade-9"] != students || len(unchecked.Review) > 0 {
		t.Fatalf("unchecked: %v, review %+v", all, unchecked.Review)
	}

	setGroups(in, google, []string{"students-300"})
	setGroups(in, entra, []string{})
	p := mustMake(t, in)
	expected := maps.Clone(all)
	delete(expected, "google add_group grade-9")
	delete(expected, "entra add_group grade-9")
	delete(expected, "entra add_group students-300")
	if got := count(p); !maps.Equal(got, expected) {
		t.Errorf("steps = %v, want %v", got, expected)
	}
	// Half of the students are in students-300 already.
	details := []string{
		`group "grade-9" does not exist in entra, and Enrollwright never creates groups; students waiting to be added: 30`,
		`group "grade-9" does not exist in google, and Enrollwright never creates groups; students waiting to be added: 30`,
		`group "students-300" does not exist in entra, and Enrollwright never creates groups; students waiting to be added: 15`,
	}
	var got []string
	for _, r := range p.Review {
		if r.Kind != ReviewMissingGroup || r.StudentNumber != "" {
			t.Errorf("review item %+v", r)
		}
		got = append(got, r.Detail)
	}
	if !slices.Equal(got, details) {
		t.Errorf("review:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(details, "\n"))
	}

	// Once someone creates the groups, the plan is the one without the check.
	for _, target := range in.Targets {
		setGroups(in, target, []string{"students-300", "grade-9"})
	}
	if p := mustMake(t, in); !slices.EqualFunc(p.Steps, unchecked.Steps, func(x, y Step) bool { return x.Change.ID == y.Change.ID }) || len(p.Review) > 0 {
		t.Errorf("after creating the groups: %v, review %+v", count(p), p.Review)
	}
}

func TestMissingGroupLetterCase(t *testing.T) {
	one, two := desired("1"), desired("2")
	one.Groups, two.Groups = []string{"Grade-9", "CHESS"}, []string{"grade-9", "Chess"}
	in := input([]core.DesiredAccount{two, one}, matching("1")) // already in chess
	setGroups(in, google, []string{"chess"})
	p := mustMake(t, in)
	expect(t, p, []string{
		"google create 2 >email=u2@students.example.org enabled=true field.first_name=Alex placement=/Students/300 student_number=2 username=u2",
		"google add_group 2 >group=chess",
	}, []string{":missing_group"})
	if d := p.Review[0].Detail; !strings.HasPrefix(d, `group "Grade-9" `) || !strings.HasSuffix(d, ": 2") {
		t.Errorf("detail = %q", d)
	}
}

// If a target has a group in two spellings, the one in the settings wins.
func TestGroupInTwoSpellings(t *testing.T) {
	for want, group := range map[string]string{"Grade-1": "Grade-1", "grade-1": "grade-1", "GRADE-1": "Grade-1"} {
		d := desired("1")
		d.Groups = []string{"students-300", want}
		in := input([]core.DesiredAccount{d}, matching("1"))
		setGroups(in, google, []string{"grade-1", "students-300", "Grade-1"})
		expect(t, mustMake(t, in), []string{"google add_group 1 >group=" + group}, nil)
	}
}

// Accounts that the plan leaves alone keep their own review item, and don't
// count as waiting for the group.
func TestMissingGroupOnUntouchedAccounts(t *testing.T) {
	var want []core.DesiredAccount
	for _, number := range []string{"1", "2", "3"} {
		d := desired(number)
		d.Groups = []string{"students-300", "grade-9"}
		want = append(want, d)
	}
	want[2].Enabled = false
	admin, off, leaving := matching("1"), matching("2"), matching("3")
	admin.Privileged, off.Enabled = true, false
	in := input(want, admin, off, leaving)
	setGroups(in, google, []string{"students-300"})
	expect(t, mustMake(t, in), []string{"google disable 3 enabled=true>enabled=false", "google remove_group 3 group=students-300>"},
		[]string{"1:protected_account", "2:account_disabled"})
}

func TestWrongInput(t *testing.T) {
	tests := map[string]func(*Input){
		"no targets":        func(in *Input) { in.Targets = nil },
		"repeated target":   func(in *Input) { in.Targets = append(in.Targets, google) },
		"accounts not read": func(in *Input) { in.Existing = nil },
		"OUs not read": func(in *Input) {
			in.Existing[google] = Existing{Capabilities: core.Capabilities{Changes: allKinds}}
		},
		"target not in settings":   func(in *Input) { in.Desired[0].Target = "entra" },
		"unknown desired student":  func(in *Input) { in.Students = nil },
		"two desired accounts":     func(in *Input) { in.Desired = append(in.Desired, desired("1")) },
		"unsupported kind of step": func(in *Input) { in.Existing[google] = Existing{} },
	}
	for name, edit := range tests {
		in := input([]core.DesiredAccount{desired("1")})
		edit(&in)
		if p, err := Make(in); err == nil || len(p.Steps) > 0 {
			t.Errorf("%s: got %d steps and error %v", name, len(p.Steps), err)
		}
	}
}

func TestCreateOff(t *testing.T) {
	want := desired("1")
	want.Enabled, want.Fields = false, nil
	in := input([]core.DesiredAccount{want})
	in.CreateOff = []string{"1"}
	expect(t, mustMake(t, in), []string{
		"google create 1 >email=u1@students.example.org enabled=false placement=/Students/300 student_number=1 username=u1",
		"google add_group 1 >group=students-300",
	}, nil)
	// Never a disable, even if someone else made an account in the meantime.
	in = input([]core.DesiredAccount{want}, matching("1"))
	in.CreateOff = []string{"1"}
	expect(t, mustMake(t, in), nil, nil)
}

// An account that Enrollwright did not turn off is never turned on or moved.
func TestAccountTurnedOffByStaff(t *testing.T) {
	off := matching("1")
	off.Enabled = false
	want := desired("1")
	want.Placement = "/Students/200"
	in := input([]core.DesiredAccount{want}, off)
	expect(t, mustMake(t, in), nil, []string{"1:account_disabled"})
	want.Enabled = false
	in.Desired = []core.DesiredAccount{want}
	expect(t, mustMake(t, in), nil, nil)
}

// An account is off before anything else happens to it, so that a failed move
// doesn't leave it on. If some of it failed, the next plan has the rest.
func TestLeaving(t *testing.T) {
	on := matching("1")
	on.Groups = append(on.Groups, "chess")
	want := desired("1")
	want.Enabled, want.Placement, want.Groups = false, "/Students/Disabled", on.Groups
	other := desired("2")
	other.Placement = "/Students/200"
	in := input([]core.DesiredAccount{want, other}, on, matching("2"))
	existing := in.Existing[google]
	existing.OUs = append(existing.OUs, "/Students/Disabled", "/Students/200")
	in.Existing[google] = existing
	in.Groups = []string{"students-300"}
	in.KeepGroups = in.Groups // doesn't matter for this
	disable := []string{
		"google disable 1 enabled=true>enabled=false",
	}
	rest := []string{
		"google remove_group 1 group=students-300>",
		"google move 1 placement=/Students/300>placement=/Students/Disabled",
	}
	move := []string{"google move 2 placement=/Students/300>placement=/Students/200"}
	expect(t, mustMake(t, in), slices.Concat(move, disable, rest), nil)

	on.Enabled = false
	existing.Accounts = []core.Account{on, matching("2")}
	in.Existing[google] = existing
	in.Enable = map[config.Target][]string{google: {"1"}}
	expect(t, mustMake(t, in), slices.Concat(move, rest), nil)
}

func TestReturning(t *testing.T) {
	off := matching("1")
	off.Enabled, off.Placement, off.Groups = false, "/Students/Disabled", []string{"students-200", "chess"}
	in := input([]core.DesiredAccount{desired("1")}, off)
	in.Groups = []string{"students-200"}
	in.KeepGroups = in.Groups // doesn't matter for this
	in.Enable = map[config.Target][]string{google: {"1"}}
	in.SetPassword = in.Enable
	expect(t, mustMake(t, in), []string{
		"google move 1 placement=/Students/Disabled>placement=/Students/300",
		"google add_group 1 >group=students-300",
		"google remove_group 1 group=students-200>",
		"google set_password 1 >",
		"google enable 1 enabled=false>enabled=true",
	}, nil)
}
