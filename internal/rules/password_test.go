// SPDX-License-Identifier: AGPL-3.0-or-later

package rules

import (
	"strings"
	"testing"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// Every mix of targets, with every grade.
func TestMustChangePassword(t *testing.T) {
	order := []config.Target{config.TargetAD, config.TargetEntra, config.TargetGoogle}
	grades := []string{"PK", "K", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}
	parse := func(text string) core.Grade {
		g, err := core.ParseGrade(text)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	for mix := 1; mix < 8; mix++ {
		settings := &config.Settings{Password: config.Password{ForceChangeFromGrade: parse("3")}}
		for i := len(order) - 1; i >= 0; i-- { // the order in the settings makes no difference
			if mix&(1<<i) != 0 {
				settings.Targets = append(settings.Targets, order[i])
			}
		}
		first := settings.Targets[len(settings.Targets)-1]
		for i, text := range grades {
			for _, target := range settings.Targets {
				if got, want := MustChangePassword(settings, target, parse(text)), i >= 4 && target == first; got != want {
					t.Errorf("targets %v, grade %s: %s must change = %v", settings.Targets, text, target, got)
				}
			}
		}
		settings.Password.ForceChangeFromGrade = core.Grade{} // never
		if MustChangePassword(settings, first, parse("12")) {
			t.Error("a change was forced, although the setting is never")
		}
	}
}

// A password that a target would refuse holds the account back from all of them.
func TestPasswordTemplateIsChecked(t *testing.T) {
	for name, tt := range map[string]struct{ template, why string }{
		"fits":         {"Go-{{ .StudentNumber }}-now", ""},
		"too short":    {"Go-{{ .StudentNumber }}", "shorter than password.min_length, which is 8"},
		"not ASCII":    {"Gö-{{ .StudentNumber }}-now", "not plain ASCII"},
		"too long":     {strings.Repeat("a", 101) + "{{ .StudentNumber }}", "longer than 100"},
		"space at end": {"Go-now-{{ .StudentNumber }} ", "starts or ends with a space"},
	} {
		t.Run(name, func(t *testing.T) {
			settings := district(t, "grade", gradeOU, "active_directory, google", "password: {initial: '"+tt.template+"'}")
			in := accountInput(settings, pupil("1", "Alex", "Smith"))
			result := mustAccounts(t, in)
			if tt.why == "" {
				if len(result.Accounts) != 2 || len(result.Review) != 0 {
					t.Errorf("%+v", result)
				}
				return
			}
			if len(result.Accounts) != 0 || len(result.Review) != 1 || !strings.Contains(result.Review[0].Detail, tt.why) {
				t.Errorf("%d accounts, review %+v", len(result.Accounts), result.Review)
			}
			// A student who has both accounts needs no first password.
			for _, target := range settings.Targets {
				in.Accounts[target] = []core.Account{{TargetID: "x", StudentNumber: "1", Username: "30asmith", Email: "30asmith@students.example.org", Enabled: true}}
			}
			if result := mustAccounts(t, in); len(result.Accounts) != 2 || len(result.Review) != 0 {
				t.Errorf("with accounts: %+v", result)
			}
		})
	}
}
