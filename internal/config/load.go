// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // Windows has no time zone files that Go can read
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/rules/tmpl"
)

// Load reads and checks a settings file. If the file was read but is not
// valid, the error is of type Problems.
func Load(path string) (*Settings, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("can't read the settings file: %w", err)
	}
	return Parse(path, data)
}

// Parse checks the contents of a settings file. The name is used only in
// problems. Any error is of type Problems.
func Parse(name string, data []byte) (*Settings, error) {
	c := &checker{file: name}
	settings := defaults()
	if root := c.document(data); root != nil {
		c.settings(root, &settings)
	}
	if len(c.problems) > 0 {
		return nil, c.sorted()
	}
	return &settings, nil
}

// settings checks every key. A new key goes in the list for its section and in
// the table in docs/SPEC.md.
func (c *checker) settings(node *yaml.Node, out *Settings) {
	root := c.section(node, "", 1,
		"district", "source", "targets", "allow_ad_and_entra", "file_targets", "active_directory", "username", "email",
		"password", "placement", "groups", "fields", "lifecycle", "rollover", "limits", "schedule", "dashboard", "alerts", "google", "entra", "adopt")

	district := root.section("district", "timezone")
	required(district, "timezone", "an IANA time zone, such as America/Detroit", &out.District.Timezone, parseTimezone)

	c.source(root, &out.Source)
	extra := out.Source.ExtraNames()

	optional(root, "allow_ad_and_entra", "true or false", &out.AllowADAndEntra, parseBool)
	c.targets(root, out)
	c.fileTargets(root, out)
	c.activeDirectory(root, out)

	username := root.section("username", "templates", "on_collision", "on_name_change")
	const templates = "a list of one or more templates"
	for _, item := range username.list("templates", templates, true) {
		if text, ok := value(c, item.node, item.path, "a template, in quotes", parseText); ok {
			out.Username.Templates = append(out.Username.Templates, text)
			c.template(item.node.Line, item.path, text, tmpl.Scope{Extra: extra})
		}
	}
	optional(username, "on_collision", "append_number", &out.Username.OnCollision, oneOf(CollisionAppendNumber))
	optional(username, "on_name_change", "keep or flag", &out.Username.OnNameChange, oneOf(NameChangeKeep, NameChangeFlag))

	required(root, "email", "a template, such as '{{ .Username }}@students.example.org'", &out.Email, parseText)
	root.template("email", out.Email, tmpl.Scope{Username: true, Extra: extra})

	password := root.section("password", "initial", "min_length", "force_change_from_grade")
	optional(password, "initial",
		"passphrase, or a template containing {{ }}. One fixed password for every student is not allowed. "+
			"For a connector's password, "+secretsHint,
		&out.Password.Initial, parseInitialPassword)
	if out.Password.Initial != PasswordPassphrase {
		password.template("initial", out.Password.Initial, tmpl.Scope{Username: true, Extra: extra, Password: true})
	}
	optional(password, "min_length", "a whole number from 8 to 100", &out.Password.MinLength, parsePasswordLength)
	optional(password, "force_change_from_grade", "PK, K, 1 to 12, or never", &out.Password.ForceChangeFromGrade, parseGradeOrNever)

	placement := root.section("placement", "mode", "ou", "managed_ous")
	required(placement, "mode", "grade or cohort", &out.Placement.Mode, oneOf(PlacementGrade, PlacementCohort))
	required(placement, "ou", "a template, such as '/Students/{{ .School }}'", &out.Placement.OU, parseText)
	c.placementOU(placement, out.Placement, tmpl.Scope{Username: true, Extra: extra})
	const managed = "a list of one or more OUs, such as ['/Students']"
	for _, item := range placement.list("managed_ous", managed, true) {
		if names, ok := value(c, item.node, item.path, "a path such as '/Students'. "+
			"It can't be a template, or the top level /, which would let Enrollwright touch every account", parseOU); ok {
			out.Placement.ManagedOUs = append(out.Placement.ManagedOUs, names)
		}
	}
	for i, names := range out.Placement.ManagedOUs {
		tooLong := func(name string) bool { return utf8.RuneCountInString(name) > 64 }
		if slices.Contains(out.Targets, TargetAD) && slices.ContainsFunc(names, tooLong) {
			c.add(placement.fields["managed_ous"].Line, fmt.Sprintf("placement.managed_ous[%d]", i),
				"an OU name is longer than 64 characters, the limit in AD")
		}
	}
	c.placementManaged(placement, out.Placement)

	for _, item := range root.list("groups", "a list of groups, each with a name", false) {
		var group Group
		entry := c.section(item.node, item.path, item.node.Line, "name")
		required(entry, "name", "a template, such as 'students-{{ .School }}'", &group.Name, parseText)
		entry.template("name", group.Name, tmpl.Scope{Username: true, Extra: extra})
		out.Groups = append(out.Groups, group)
	}

	names := []string{core.FieldDepartment, core.FieldTitle, core.FieldOffice, core.FieldCompany}
	fields := root.section("fields", names...)
	for _, name := range names {
		var text string
		if optional(fields, name, "a template, such as '{{ .School }}'", &text, parseText) && text != "" {
			fields.template(name, text, tmpl.Scope{Username: true, Extra: extra})
			if out.Fields == nil {
				out.Fields = map[string]string{}
			}
			out.Fields[name] = text
		}
	}

	const days = "whole days, such as 0d or 60d, up to 9999d"
	lifecycle := root.section("lifecycle", "inactive_disable_after", "graduate_disable_after", "missing_imports_before_inactive", "create_pre_enrolled", "graduates_from", "holding_ou")
	optional(lifecycle, "inactive_disable_after", days, &out.Lifecycle.InactiveDisableAfter, parseDays)
	optional(lifecycle, "graduate_disable_after", days, &out.Lifecycle.GraduateDisableAfter, parseDays)
	optional(lifecycle, "missing_imports_before_inactive", "a whole number, 1 or more",
		&out.Lifecycle.MissingImportsBeforeInactive, parseCount)
	optional(lifecycle, "create_pre_enrolled", "true or false", &out.Lifecycle.CreatePreEnrolled, parseBool)
	graduatesOK := optional(lifecycle, "graduates_from", monthDay, &out.Lifecycle.GraduatesFrom, parseMonthDay)
	c.holdingOU(lifecycle, out)

	if c.rollover(root, out) && graduatesOK && !out.Lifecycle.GraduatesFrom.Before(out.Rollover.Closes) {
		node, path := lifecycle.fields["graduates_from"], lifecycle.join("graduates_from")
		if node == nil {
			node, path = root.fields["rollover"], "rollover.closes"
		}
		c.add(node.Line, path, fmt.Sprintf("lifecycle.graduates_from must be before rollover.closes; the defaults are %s and %s",
			defaults().Lifecycle.GraduatesFrom, defaults().Rollover.Closes))
	}

	percent := fmt.Sprintf("a number from 0 to %d", MaxLimitPercent)
	limits := root.section("limits", "max_disable_percent", "max_import_drop_percent", "stop_after_failures")
	optional(limits, "max_disable_percent", percent, &out.Limits.MaxDisablePercent, parsePercent)
	optional(limits, "max_import_drop_percent", percent, &out.Limits.MaxImportDropPercent, parsePercent)
	optional(limits, "stop_after_failures", fmt.Sprintf("a whole number from 1 to %d", MaxStopAfterFailures),
		&out.Limits.StopAfterFailures, func(s string) (int, bool) {
			n, ok := parseCount(s)
			return n, ok && n <= MaxStopAfterFailures
		})

	c.schedule(root, out)
	c.dashboard(root, out)
	c.alerts(root, out)
	c.google(root, out)
	c.entra(root, out) // after targets, placement and groups
	c.adopt(root, out)
}

// template reports every mistake in a template that has been read. An empty one
// was missing or not allowed, which is already reported.
func (s *section) template(key, text string, scope tmpl.Scope) {
	if node := s.fields[key]; node != nil && text != "" {
		s.c.template(node.Line, s.join(key), text, scope)
	}
}

func (c *checker) template(line int, path, text string, scope tmpl.Scope) {
	_, err := tmpl.Parse(text, scope)
	c.templateError(line, path, err)
}

// placementOU also checks that the OU moves with the grade only in a grade
// district. In a cohort district, a rollover would otherwise move everyone.
func (c *checker) placementOU(s *section, p Placement, scope tmpl.Scope) {
	node := s.fields["ou"]
	if node == nil || p.OU == "" {
		return
	}
	path := s.join("ou")
	t, err := tmpl.ParsePath(p.OU, scope)
	if err != nil {
		c.templateError(node.Line, path, err)
		return
	}
	if p.Mode == PlacementCohort && t.Uses("Grade") {
		c.add(node.Line, path, ".Grade can't be used with mode: cohort, because it changes every year; use .GradYear")
	}
	if p.Mode == PlacementGrade && t.Uses("GradYear") {
		c.add(node.Line, path, ".GradYear can't be used with mode: grade; use .Grade, or set mode: cohort")
	}
}

// placementManaged reports a placement.ou that can't be inside a managed OU, as
// far as the text before its first template shows. The guard checks the rest.
func (c *checker) placementManaged(s *section, p Placement) {
	node := s.fields["ou"]
	if node == nil || !strings.HasPrefix(p.OU, "/") || len(p.ManagedOUs) == 0 {
		return
	}
	fixed, _, isTemplate := strings.Cut(p.OU, "{{")
	names := strings.Split(fixed[1:], "/")
	if isTemplate {
		names = names[:len(names)-1] // the last one goes on in the template
	}
	for _, managed := range p.ManagedOUs {
		if len(names) < len(managed) && !isTemplate {
			continue
		}
		n := min(len(names), len(managed))
		if slices.EqualFunc(names[:n], managed[:n], strings.EqualFold) {
			return
		}
	}
	c.add(node.Line, s.join("ou"), "not inside any of placement.managed_ous, so every new account would be refused")
}

func (c *checker) templateError(line int, path string, err error) {
	if err == nil {
		return
	}
	if several, ok := err.(interface{ Unwrap() []error }); ok {
		for _, problem := range several.Unwrap() {
			c.add(line, path, problem.Error())
		}
		return
	}
	c.add(line, path, err.Error())
}

func (c *checker) targets(root *section, out *Settings) {
	const allowed = "active_directory, entra or google"
	lines := map[Target]int{}
	for _, item := range root.list("targets", "a list with one or more of active_directory, entra and google", true) {
		target, ok := value(c, item.node, item.path, allowed, oneOf(TargetAD, TargetEntra, TargetGoogle))
		if !ok {
			continue
		}
		if first, repeated := lines[target]; repeated {
			c.add(item.node.Line, item.path, fmt.Sprintf("already listed on line %d; list each target once", first))
			continue
		}
		lines[target] = item.node.Line
		out.Targets = append(out.Targets, target)
	}
	if lines[TargetAD] > 0 && lines[TargetEntra] > 0 && !out.AllowADAndEntra {
		c.add(max(lines[TargetAD], lines[TargetEntra]), "targets",
			"use active_directory or entra, not both. If AD syncs to Entra, use only active_directory. "+
				"If some students exist only in Entra, also set allow_ad_and_entra: true")
	}
}

func (c *checker) fileTargets(root *section, out *Settings) {
	s := root.section("file_targets", string(TargetAD), string(TargetEntra), string(TargetGoogle))
	users := map[string]Target{} // path to the target that uses it
	for _, target := range allTargets {
		key, path := string(target), ""
		if !optional(s, key, "the path of a CSV file, in 'single quotes'", &path, parseText) || path == "" {
			continue
		}
		line := s.fields[key].Line
		if len(out.Targets) > 0 && !slices.Contains(out.Targets, target) {
			c.add(line, s.join(key), "not listed under targets; add it there or remove it here")
			continue
		}
		clean := filepath.Clean(path)
		if other, used := users[clean]; used {
			c.add(line, s.join(key), fmt.Sprintf("same file as %s; give each target its own", s.join(string(other))))
			continue
		}
		users[clean] = target
		if out.FileTargets == nil {
			out.FileTargets = map[Target]string{}
		}
		out.FileTargets[target] = path
	}
}

var customerIDPattern = regexp.MustCompile(`^C[0-9A-Za-z]{3,40}$`)

func (c *checker) google(root *section, out *Settings) {
	s := root.section("google", "customer_id", "group_domain")
	pattern := func(p *regexp.Regexp) func(string) (string, bool) {
		return func(text string) (string, bool) { return text, p.MatchString(text) }
	}
	const (
		id     = "the customer ID, such as C01abc234, from Account > Account settings in the Google Admin console"
		domain = "the domain of the groups' addresses in lower case, such as students.example.org"
	)
	_, isFile := out.FileTargets[TargetGoogle]
	isReal := !isFile && slices.Contains(out.Targets, TargetGoogle)
	if isReal {
		required(s, "customer_id", id, &out.Google.CustomerID, pattern(customerIDPattern))
	} else {
		optional(s, "customer_id", id, &out.Google.CustomerID, pattern(customerIDPattern))
	}
	if isReal && len(out.Groups) > 0 {
		required(s, "group_domain", domain, &out.Google.GroupDomain, pattern(domainPattern))
	} else {
		optional(s, "group_domain", domain, &out.Google.GroupDomain, pattern(domainPattern))
	}
}

// holdingOU also checks that the OU is one that accounts can be moved to.
func (c *checker) holdingOU(s *section, out *Settings) {
	if !optional(s, "holding_ou", "a path such as '/Students/Disabled'. It can't be a template", &out.Lifecycle.HoldingOU, parseOU) || len(out.Lifecycle.HoldingOU) == 0 {
		return
	}
	line, path, names := s.fields["holding_ou"].Line, s.join("holding_ou"), out.Lifecycle.HoldingOU
	if managed := out.Placement.ManagedOUs; len(managed) > 0 && !slices.ContainsFunc(managed, func(ou []string) bool { return within(names, ou) }) {
		c.add(line, path, "not inside any of placement.managed_ous, so every move to it would be refused")
	}
	if slices.Contains(out.Targets, TargetAD) && slices.ContainsFunc(names, func(name string) bool { return utf8.RuneCountInString(name) > 64 }) {
		c.add(line, path, "an OU name is longer than 64 characters, the limit in AD")
	}
}

const monthDay = "a date as MM-DD, such as '07-01', but not 02-29"

// rollover reports whether the window is valid.
func (c *checker) rollover(root *section, out *Settings) bool {
	s := root.section("rollover", "opens", "closes", "reset_passwords", "ready_percent", "ready_imports")
	opensOK := optional(s, "opens", monthDay, &out.Rollover.Opens, parseMonthDay)
	closesOK := optional(s, "closes", monthDay, &out.Rollover.Closes, parseMonthDay)
	optional(s, "reset_passwords", "true or false", &out.Rollover.ResetPasswords, parseBool)
	optional(s, "ready_percent", fmt.Sprintf("a number from %d to 100", MinReadyPercent), &out.Rollover.ReadyPercent, parseReadyPercent)
	optional(s, "ready_imports", fmt.Sprintf("a whole number from 1 to %d", MaxReadyImports), &out.Rollover.ReadyImports,
		func(s string) (int, bool) {
			n, ok := parseCount(s)
			return n, ok && n <= MaxReadyImports
		})

	if opensOK && closesOK && !out.Rollover.Opens.Before(out.Rollover.Closes) {
		key := "closes"
		if s.fields[key] == nil {
			key = "opens"
		}
		c.add(s.fields[key].Line, s.join(key), fmt.Sprintf(
			"the window must open before it closes in the same calendar year; the defaults are opens %s and closes %s",
			defaults().Rollover.Opens, defaults().Rollover.Closes))
		return false
	}
	return opensOK && closesOK
}

// parseText refuses control characters. In double quotes, YAML turns
// "D:\enrollwright" into an escape character followed by "nrollwright".
func parseText(s string) (string, bool) {
	return s, strings.TrimSpace(s) != "" && !strings.ContainsFunc(s, unicode.IsControl)
}

// parseOU reads a plain OU path into the names of its OUs.
func parseOU(s string) ([]string, bool) {
	if _, ok := parseText(s); !ok || !strings.HasPrefix(s, "/") || strings.Contains(s, "{{") {
		return nil, false
	}
	names := strings.Split(s[1:], "/")
	for _, name := range names {
		if name == "" || strings.TrimSpace(name) != name {
			return nil, false
		}
	}
	return names, true
}

func parseBool(s string) (value, ok bool) {
	return s == "true", s == "true" || s == "false"
}

func oneOf[T ~string](allowed ...T) func(string) (T, bool) {
	return func(s string) (T, bool) {
		for _, a := range allowed {
			if s == string(a) {
				return a, true
			}
		}
		return "", false
	}
}

func parseTimezone(s string) (*time.Location, bool) {
	// Go reads these two as UTC and as the server's own time zone.
	if s == "" || s == "Local" {
		return nil, false
	}
	location, err := time.LoadLocation(s)
	return location, err == nil
}

func parseGrade(s string) (core.Grade, bool) {
	grade, err := core.ParseGrade(s)
	return grade, err == nil
}

func parseGradeOrNever(s string) (core.Grade, bool) {
	if s == "never" {
		return core.Grade{}, true
	}
	return parseGrade(s)
}

func parsePasswordLength(s string) (int, bool) {
	n, ok := parseCount(s)
	return n, ok && n >= MinPasswordLength && n <= MaxPasswordLength
}

var templateAction = regexp.MustCompile(`(?s)\{\{.+\}\}`)

func parseInitialPassword(s string) (string, bool) {
	_, ok := parseText(s)
	return s, ok && (s == PasswordPassphrase || templateAction.MatchString(s))
}

// These allow no leading zeros, which YAML would read as octal.
var (
	daysPattern    = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})d$`)
	countPattern   = regexp.MustCompile(`^[1-9][0-9]*$`)
	percentPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]+)?$`)
)

func parseDays(s string) (Days, bool) {
	if !daysPattern.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
	return Days(n), err == nil
}

func parseCount(s string) (int, bool) {
	if !countPattern.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	return n, err == nil
}

func parsePercent(s string) (float64, bool) {
	n, ok := parseNumber(s)
	return n, ok && n <= MaxLimitPercent
}

func parseReadyPercent(s string) (float64, bool) {
	n, ok := parseNumber(s)
	return n, ok && n >= MinReadyPercent && n <= 100
}

func parseNumber(s string) (float64, bool) {
	if !percentPattern.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil
}

func parseMonthDay(s string) (MonthDay, bool) {
	// Without a year, Go uses year 0, which is a leap year.
	date, err := time.Parse("01-02", s)
	if err != nil || (date.Month() == time.February && date.Day() == 29) {
		return MonthDay{}, false
	}
	return MonthDay{date.Month(), date.Day()}, true
}
