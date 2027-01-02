// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

const (
	groupA = "aaaaaaaa-0000-4000-8000-000000000001"
	groupB = "aaaaaaaa-0000-4000-8000-000000000002"
	tenant = "bbbbbbbb-0000-4000-8000-000000000001"
)

// microsoft is a dashboard section on lines 1 to 9.
const microsoft = `dashboard:
  url: https://enrollwright.example.org
  listen: 0.0.0.0:443
  certificate: cert.pem
  sign_in: microsoft
  tenant: ` + tenant + `
  client_id: app-1
  roles:
    admin: [` + groupA + `]
`

const google = `dashboard:
  url: http://localhost:8080
  listen: 127.0.0.1:8080
  sign_in: google
  domain: Example.org
  client_id: app-1.apps.example.com
  roles:
    viewer: [Tech@Example.org]
`

// helpDesk goes after google, on lines 9 to 13.
const helpDesk = `    helpdesk:
      - member: Desk@Example.org
        schools: [0100, '200', '200']
      - member: tech@example.org
        schools: ['300']
`

func TestDashboardSettings(t *testing.T) {
	for text, want := range map[string]Dashboard{
		strings.Replace(microsoft, "https://enrollwright.example.org", "HTTPS://Enrollwright.Example.org:443/", 1): {
			DashboardServer: DashboardServer{
				URL: "https://enrollwright.example.org", Listen: netip.MustParseAddrPort("0.0.0.0:443"), Certificate: "cert.pem",
				SignIn: SignInMicrosoft, Tenant: tenant, ClientID: "app-1",
			},
			Access: Access{Roles: map[Role][]string{RoleAdmin: {groupA}}, ResetsPerHour: 30},
		},
		google: {
			DashboardServer: DashboardServer{
				URL: "http://localhost:8080", Listen: netip.MustParseAddrPort("127.0.0.1:8080"),
				SignIn: SignInGoogle, Domain: "example.org", ClientID: "app-1.apps.example.com",
			},
			Access: Access{Roles: map[Role][]string{RoleViewer: {"tech@example.org"}}, ResetsPerHour: 30},
		},
		google + "  metrics: true\n": {
			DashboardServer: DashboardServer{
				URL: "http://localhost:8080", Listen: netip.MustParseAddrPort("127.0.0.1:8080"),
				SignIn: SignInGoogle, Domain: "example.org", ClientID: "app-1.apps.example.com", Metrics: true,
			},
			Access: Access{Roles: map[Role][]string{RoleViewer: {"tech@example.org"}}, ResetsPerHour: 30},
		},
		google + helpDesk + "  resets_per_hour: 5\n": {
			DashboardServer: DashboardServer{
				URL: "http://localhost:8080", Listen: netip.MustParseAddrPort("127.0.0.1:8080"),
				SignIn: SignInGoogle, Domain: "example.org", ClientID: "app-1.apps.example.com",
			},
			Access: Access{
				Roles: map[Role][]string{RoleViewer: {"tech@example.org"}}, ResetsPerHour: 5,
				HelpDesk: []HelpDesk{{"desk@example.org", []string{"0100", "200"}}, {"tech@example.org", []string{"300"}}},
			},
		},
	} {
		settings, err := Parse("test.yaml", []byte(replaceSections(text)))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(*settings.Dashboard, want) {
			t.Errorf("got  %+v\nwant %+v", *settings.Dashboard, want)
		}
	}
	settings, err := Parse("test.yaml", []byte(replaceSections("")))
	if err != nil || settings.Dashboard != nil {
		t.Errorf("without a dashboard: %+v, %v", settings, err)
	}
}

func TestDashboardURLs(t *testing.T) {
	for _, good := range []string{
		"https://enrollwright", "https://10.0.0.5:8443", "https://[fd00::5]:8443", "http://127.0.0.1:8080", "http://[::1]:8080",
	} {
		if got, ok := parseDashboardURL(good); !ok || got != good {
			t.Errorf("%s: %q, %v", good, got, ok)
		}
	}
	for _, bad := range []string{
		"", "enrollwright.example.org", "http://enrollwright.example.org", "http://localhost.example.org", "http://10.0.0.5",
		"https://", "https://a.example.org/path", "https://a.example.org?x", "https://a.example.org/#", "https://me@a.example.org",
		"https://a.example.org:", "https://a.example.org:0443", "https://a.example.org:99999", "https://a b.example.org",
		"https://a.example.org;x", "https://010.0.0.5", "ftp://a.example.org", "https://*.example.org",
	} {
		if got, ok := parseDashboardURL(bad); ok {
			t.Errorf("%q was accepted as %q", bad, got)
		}
	}
}

func TestDashboardProblems(t *testing.T) {
	swap := func(text, from, to string) string {
		if !strings.Contains(text, from) {
			t.Fatalf("%q is not in the settings", from)
		}
		return strings.Replace(text, from, to, 1)
	}
	tests := []struct {
		name string
		text string
		line int
		key  string
		want string
	}{
		{"plain HTTP on the network", swap(microsoft, "https:", "http:"), 2, "dashboard.url", "only for localhost"},
		{"no certificate on the network", swap(microsoft, "  certificate: cert.pem\n", ""), 3, "dashboard.certificate", "needs HTTPS"},
		{"certificate for plain HTTP", google + "  certificate: cert.pem", 2, "dashboard.url", "must start with https://"},
		{"a name to listen on", swap(google, "127.0.0.1:8080", "localhost:8080"), 3, "dashboard.listen", "IP address and port"},
		{"unknown provider", swap(microsoft, "microsoft", "okta"), 5, "dashboard.sign_in", "microsoft or google"},
		{"any tenant", swap(microsoft, tenant, "common"), 6, "dashboard.tenant", "tenant ID"},
		{"personal accounts", swap(microsoft, tenant, personalTenant), 6, "dashboard.tenant", "tenant ID"},
		{"no tenant", swap(microsoft, "  tenant: "+tenant+"\n", ""), 2, "dashboard.tenant", "required"},
		{"tenant for Google", google + "  tenant: " + tenant, 9, "dashboard.tenant", "only for sign_in: microsoft"},
		{"no domain", swap(google, "  domain: Example.org\n", ""), 2, "dashboard.domain", "required"},
		{"any domain", swap(google, "Example.org", "'*'"), 5, "dashboard.domain", "Workspace domain"},
		{"email for Microsoft", swap(microsoft, groupA, "tech@example.org"), 9, "dashboard.roles.admin[0]", "group's object ID"},
		{"group for Google", swap(google, "Tech@Example.org", groupA), 8, "dashboard.roles.viewer[0]", "email address"},
		{"whole domain", swap(google, "Tech@Example.org", "'@example.org'"), 8, "dashboard.roles.viewer[0]", "email address"},
		{"two roles", microsoft + "    viewer: [" + groupB + ", " + strings.ToUpper(groupB) + "]", 10, "dashboard.roles.viewer[1]", "already listed on line 10"},
		{"unknown role", microsoft + "    owner: [" + groupB + "]", 10, "dashboard.roles.owner", "allowed here: viewer, operator, admin, helpdesk"},
		{"no roles", swap(microsoft, "    admin: ["+groupA+"]\n", "    {}\n"), 9, "dashboard.roles", "nobody could sign in"},
		{"empty role", swap(microsoft, "["+groupA+"]", "[]"), 9, "dashboard.roles", "nobody could sign in"},
		{"roles left out", swap(swap(microsoft, "  roles:\n", ""), "    admin: ["+groupA+"]\n", ""), 2, "dashboard.roles", "required"},
		{"help desk without schools", swap(google+helpDesk, "        schools: ['300']\n", ""), 12, "dashboard.roles.helpdesk[1].schools", "required"},
		{"help desk with no school", swap(google+helpDesk, "['300']", "[]"), 13, "dashboard.roles.helpdesk[1].schools", "school codes"},
		{"help desk with an empty school", swap(google+helpDesk, "['300']", "[' ']"), 13, "dashboard.roles.helpdesk[1].schools[0]", "a school code"},
		{"help desk without a member", swap(google+helpDesk, "- member: tech@example.org\n        schools", "- schools"), 12, "dashboard.roles.helpdesk[1].member", "required"},
		{"help desk group for Google", swap(google+helpDesk, "Desk@Example.org", groupA), 10, "dashboard.roles.helpdesk[0].member", "email address"},
		{"help desk member twice", swap(google+helpDesk, "tech@example.org", "desk@example.org"), 12, "dashboard.roles.helpdesk[1].member", "already listed on line 10"},
		{"help desk as a plain list", google + "    helpdesk: [tech@example.org]", 9, "dashboard.roles.helpdesk[0]", "member, schools"},
		{"no resets", google + "  resets_per_hour: 0", 9, "dashboard.resets_per_hour", "1 to 200"},
		{"too many resets", google + "  resets_per_hour: 201", 9, "dashboard.resets_per_hour", "1 to 200"},
		{"client secret", microsoft + "  client_secret: abc", 10, "dashboard.client_secret", "enrollwright secrets set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkOne(t, tt.text, tt.line, tt.key, tt.want)
		})
	}
}

func TestSpecDashboardExampleIsValid(t *testing.T) {
	spec := readFile(t, "../../docs/SPEC.md")
	_, rest, _ := strings.Cut(spec, "\n### Dashboard sign-in\n")
	_, rest, _ = strings.Cut(rest, "\n```yaml\n")
	block, _, found := strings.Cut(rest, "```\n")
	if !found {
		t.Fatal("no example found under Dashboard sign-in in docs/SPEC.md")
	}
	if problems := problemsOf(t, replaceSections(block)); problems != nil {
		t.Error(problems)
	}
}
