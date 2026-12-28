// SPDX-License-Identifier: AGPL-3.0-or-later

package devdata

import (
	"slices"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// The columns, their order and the manifest follow the CSV bindings of
// OneRoster 1.1 (https://www.imsglobal.org/node/151096) and 1.2
// (https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv).
// In a bulk file, status and dateLastModified must be blank.

const (
	districtOrgID = "org-district"
	emailDomain   = "@students.example.org"
)

func orgID(school string) string { return "org-" + school }

func userID(s core.Student) string { return "user-" + s.StudentNumber }

func username(s core.Student) string { return "student" + s.StudentNumber }

// cedsGrade gives the CEDS code that OneRoster uses, such as KG or 09.
func cedsGrade(g core.Grade) string {
	switch name := g.String(); {
	case g == gradeK:
		return "KG"
	case len(name) == 1:
		return "0" + name
	default:
		return name
	}
}

func oneRoster11Tables(students []core.Student) []table {
	users := [][]string{{
		"sourcedId", "status", "dateLastModified", "enabledUser", "orgSourcedIds", "role",
		"username", "userIds", "givenName", "familyName", "middleName", "identifier",
		"email", "sms", "phone", "agentSourcedIds", "grades", "password",
	}}
	for _, s := range students {
		users = append(users, []string{
			userID(s), "", "", "true", orgID(s.School), "student",
			username(s), "{SIS:" + s.StudentNumber + "}", s.First, s.Last, s.Middle, s.StudentNumber,
			username(s) + emailDomain, "", "", "", cedsGrade(s.Grade), "",
		})
	}
	return []table{
		{"users.csv", users},
		orgsTable(),
		manifestTable("1.1", []string{
			"academicSessions", "categories", "classes", "classResources", "courses",
			"courseResources", "demographics", "enrollments", "lineItems", "orgs",
			"resources", "results", "users",
		}, "orgs", "users"),
	}
}

func oneRoster12Tables(students []core.Student) []table {
	users := [][]string{{
		"sourcedId", "status", "dateLastModified", "enabledUser", "username", "userIds",
		"givenName", "familyName", "middleName", "identifier", "email", "sms", "phone",
		"agentSourcedIds", "grades", "password", "userMasterIdentifier",
		"resourceSourcedIds", "preferredGivenName", "preferredMiddleName",
		"preferredFamilyName", "primaryOrgSourcedId", "pronouns",
	}}
	roles := [][]string{{
		"sourcedId", "status", "dateLastModified", "userSourcedId", "roleType", "role",
		"beginDate", "endDate", "orgSourcedId", "userProfileSourcedId",
	}}
	for _, s := range students {
		users = append(users, []string{
			userID(s), "", "", "true", username(s), "{SIS:" + s.StudentNumber + "}",
			s.First, s.Last, s.Middle, s.StudentNumber, username(s) + emailDomain, "", "",
			"", cedsGrade(s.Grade), "", "",
			"", s.Preferred, "",
			"", orgID(s.School), "",
		})
		roles = append(roles, []string{
			"role-" + s.StudentNumber, "", "", userID(s), "primary", "student",
			"", "", orgID(s.School), "",
		})
	}
	return []table{
		{"users.csv", users},
		{"roles.csv", roles},
		orgsTable(),
		manifestTable("1.2", []string{
			"academicSessions", "categories", "classes", "classResources", "courses",
			"courseResources", "demographics", "enrollments",
			"lineItemLearningObjectiveIds", "lineItems", "lineItemScoreScales", "orgs",
			"resources", "resultLearningObjectiveIds", "results", "resultScoreScales",
			"roles", "scoreScales", "userProfiles", "userResources", "users",
		}, "orgs", "roles", "users"),
	}
}

func orgsTable() table {
	rows := [][]string{
		{"sourcedId", "status", "dateLastModified", "name", "type", "identifier", "parentSourcedId"},
		{districtOrgID, "", "", "Example District", "district", "", ""},
	}
	for _, level := range []struct {
		name    string
		schools [2]string
	}{
		{"Elementary", elementarySchools},
		{"Middle", middleSchools},
		{"High", highSchools},
	} {
		for _, school := range level.schools {
			name := "Example " + level.name + " School " + school
			rows = append(rows, []string{orgID(school), "", "", name, "school", school, districtOrgID})
		}
	}
	return table{"orgs.csv", rows}
}

func manifestTable(version string, known []string, present ...string) table {
	rows := [][]string{
		{"propertyName", "value"},
		{"manifest.version", "1.0"},
		{"oneroster.version", version},
	}
	for _, name := range known {
		mode := "absent"
		if slices.Contains(present, name) {
			mode = "bulk"
		}
		rows = append(rows, []string{"file." + name, mode})
	}
	return table{"manifest.csv", rows}
}
