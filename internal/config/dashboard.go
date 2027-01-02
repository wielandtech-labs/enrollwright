// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Dashboard says how staff reach the web dashboard and who may use it.
type Dashboard struct {
	DashboardServer
	Access
}

// Access says who may do what in the dashboard. A change applies at once. Members
// are group IDs for Microsoft, and email addresses for Google, in lowercase.
type Access struct {
	// Roles lists who has each role but RoleHelpdesk. Each member appears once.
	Roles    map[Role][]string
	HelpDesk []HelpDesk
	// ResetsPerHour is how many passwords one person may reset in an hour.
	ResetsPerHour int
}

// HelpDesk lets a member reset the passwords of students in some schools.
type HelpDesk struct {
	Member  string
	Schools []string // never empty
}

// DashboardServer is everything about the dashboard but the roles. A change
// takes effect at the next start.
type DashboardServer struct {
	URL         string // such as https://enrollwright.example.org, without a path
	Listen      netip.AddrPort
	Certificate string // a PEM file; empty for plain HTTP, which only a loopback Listen may use
	SignIn      SignInProvider
	Tenant      string // the Entra tenant ID; only for SignInMicrosoft
	Domain      string // the Google Workspace domain; only for SignInGoogle
	ClientID    string
	Metrics     bool // serve numbers for a monitoring tool
}

// SignInProvider is the service that staff sign in with.
type SignInProvider string

// The known sign-in providers.
const (
	SignInMicrosoft SignInProvider = "microsoft"
	SignInGoogle    SignInProvider = "google"
)

// Role is what someone may do in the dashboard.
type Role string

// The known roles. Of the first three, each one may also do what those before it
// may.
const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
	RoleAdmin    Role = "admin"
	// RoleHelpdesk may only reset passwords. Someone can have it next to another
	// role.
	RoleHelpdesk Role = "helpdesk"
)

const defaultResetsPerHour = 30

// personalTenant is the Entra tenant that holds every personal Microsoft
// account, so anyone in the world can sign in to it.
const personalTenant = "9188040d-6c67-4c5b-b112-36a304b66dad"

var (
	guidPattern     = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
	domainPattern   = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	emailPattern    = regexp.MustCompile(`^[^\s@<>,;:"()\[\]\\]+@[^\s@]+$`)
	clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func (c *checker) dashboard(root *section, out *Settings) {
	if root.fields["dashboard"] == nil {
		return
	}
	var d Dashboard
	s := root.section("dashboard", "url", "listen", "certificate", "sign_in", "tenant", "domain", "client_id", "roles", "resets_per_hour", "metrics")
	required(s, "url", "the address people type, such as https://enrollwright.example.org, without a path. "+
		"http:// is only for localhost", &d.URL, parseDashboardURL)
	required(s, "listen", "an IP address and port, such as '127.0.0.1:8080', or '0.0.0.0:443' for every network", &d.Listen, parseListen)
	optional(s, "certificate", "the path of a PEM file, in 'single quotes'", &d.Certificate, parseText)
	if d.Listen.IsValid() && !d.Listen.Addr().IsLoopback() && s.fields["certificate"] == nil {
		c.add(s.fields["listen"].Line, s.join("certificate"),
			"required, because other computers can reach this address and the dashboard needs HTTPS. "+
				"Or listen on 127.0.0.1, behind a proxy on this server that has a certificate")
	}
	if d.Certificate != "" && strings.HasPrefix(d.URL, "http://") {
		c.add(s.fields["url"].Line, s.join("url"), "must start with https://, because there is a certificate")
	}

	required(s, "sign_in", "microsoft or google", &d.SignIn, oneOf(SignInMicrosoft, SignInGoogle))
	// Each provider has its own key for whose accounts it accepts.
	limits := func(key, allowed string, provider SignInProvider, dst *string, parse func(string) (string, bool)) {
		if d.SignIn == provider {
			required(s, key, allowed, dst, parse)
		} else if d.SignIn != "" && s.fields[key] != nil {
			c.add(s.fields[key].Line, s.join(key), "only for sign_in: "+string(provider)+"; remove it")
		}
	}
	limits("tenant", "the district's tenant ID, such as 11111111-2222-3333-4444-555555555555", SignInMicrosoft, &d.Tenant,
		func(s string) (string, bool) {
			id, ok := parseGUID(s)
			return id, ok && id != personalTenant
		})
	limits("domain", "the district's Google Workspace domain, such as example.org", SignInGoogle, &d.Domain,
		func(s string) (string, bool) {
			s = strings.ToLower(s)
			return s, domainPattern.MatchString(s)
		})
	required(s, "client_id", "the ID the provider gave Enrollwright", &d.ClientID, func(s string) (string, bool) {
		return s, clientIDPattern.MatchString(s)
	})
	optional(s, "metrics", "true or false", &d.Metrics, parseBool)
	c.dashboardRoles(s, &d)
	d.ResetsPerHour = defaultResetsPerHour
	optional(s, "resets_per_hour", "a whole number from 1 to 200", &d.ResetsPerHour, func(s string) (int, bool) {
		n, ok := parseCount(s)
		return n, ok && n >= 1 && n <= 200
	})
	out.Dashboard = &d
}

func (c *checker) dashboardRoles(s *section, d *Dashboard) {
	all := []Role{RoleViewer, RoleOperator, RoleAdmin}
	const some = "at least one of viewer, operator, admin and helpdesk, each with a list"
	if s.fields["roles"] == nil {
		s.missing("roles", some)
		return
	}
	roles := s.section("roles", string(RoleViewer), string(RoleOperator), string(RoleAdmin), string(RoleHelpdesk))
	allowed, parse := "an email address", parseEmail
	if d.SignIn == SignInMicrosoft {
		allowed, parse = "a group's object ID, such as 11111111-2222-3333-4444-555555555555", parseGUID
	}
	d.Roles = map[Role][]string{}
	lines := map[string]int{}
	found, problems := 0, len(c.problems)
	for _, role := range all {
		for _, item := range roles.list(string(role), "a list", false) {
			found++
			if d.SignIn == "" {
				continue // already reported, and it decides what is allowed here
			}
			who, ok := value(c, item.node, item.path, allowed, parse)
			if !ok {
				continue
			}
			if first, repeated := lines[who]; repeated {
				c.add(item.node.Line, item.path, fmt.Sprintf("already listed on line %d; list each one once, under its highest role", first))
				continue
			}
			lines[who] = item.node.Line
			d.Roles[role] = append(d.Roles[role], who)
		}
	}
	lines = map[string]int{} // the help desk can also have another role
	for _, item := range roles.list(string(RoleHelpdesk), "a list, each with a member and schools", false) {
		found++
		desk := c.section(item.node, item.path, item.node.Line, "member", "schools")
		h := HelpDesk{}
		if d.SignIn != "" {
			required(desk, "member", allowed, &h.Member, parse)
		}
		if first, repeated := lines[h.Member]; repeated && h.Member != "" {
			c.add(desk.fields["member"].Line, desk.join("member"), fmt.Sprintf("already listed on line %d; list each one once, with all its schools", first))
		} else if h.Member != "" {
			lines[h.Member] = desk.fields["member"].Line
		}
		const codes = "a list of school codes in quotes, such as ['100', '200']"
		for _, school := range desk.list("schools", codes, true) {
			if code, ok := value(c, school.node, school.path, "a school code", parseTrimmed); ok && !slices.Contains(h.Schools, code) {
				h.Schools = append(h.Schools, code)
			}
		}
		d.HelpDesk = append(d.HelpDesk, h)
	}
	if found == 0 && !roles.broken && len(c.problems) == problems {
		c.add(roles.line, roles.path, "nobody could sign in; use "+some)
	}
}

func parseGUID(s string) (string, bool) {
	s = strings.ToLower(s)
	return s, guidPattern.MatchString(s)
}

func parseEmail(s string) (string, bool) {
	s = strings.ToLower(s)
	return s, emailPattern.MatchString(s)
}

// parseDashboardURL returns the URL as a browser writes it in an Origin header:
// in lowercase, without a slash at the end or the usual port.
func parseDashboardURL(s string) (string, bool) {
	u, err := url.Parse(strings.ToLower(s))
	if err != nil || u.User != nil || (u.Path != "" && u.Path != "/") || strings.ContainsAny(s, "?#") {
		return "", false
	}
	host, port := u.Hostname(), u.Port()
	if ip, err := netip.ParseAddr(host); err != nil {
		if host != "localhost" && !domainPattern.MatchString(host) && !hostPattern.MatchString(host) {
			return "", false
		}
	} else if ip.Zone() != "" || ip.String() != host {
		return "", false
	}
	if strings.HasSuffix(u.Host, ":") {
		return "", false
	}
	if port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || strconv.FormatUint(n, 10) != port {
			return "", false
		}
	}
	switch u.Scheme {
	case "https":
		return "https://" + strings.TrimSuffix(u.Host, ":443"), true
	case "http":
		return "http://" + strings.TrimSuffix(u.Host, ":80"), host == "localhost" || host == "127.0.0.1" || host == "::1"
	}
	return "", false
}

// hostPattern is a name without a dot, as on a school's own network.
var hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func parseListen(s string) (netip.AddrPort, bool) {
	a, err := netip.ParseAddrPort(s)
	return a, err == nil && a.Port() != 0
}
