// SPDX-License-Identifier: AGPL-3.0-or-later

package entra

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/wielandtech-labs/enrollwright/internal/core"
)

// maxStudentNumber is the most characters that employeeId holds.
const maxStudentNumber = 16

// lookAgain is how often, a second or more apart, an account is read again if it
// doesn't show our own last change yet.
const lookAgain = 4

// Apply carries out one change. If the account already matches the change, it
// succeeds without writing, so a retry is safe even when the first attempt
// succeeded and its answer was lost.
func (d *Connector) Apply(ctx context.Context, c core.Change) (core.Result, error) {
	d.writing.Lock()
	defer d.writing.Unlock()
	s, err := d.apply(ctx, c)
	if err != nil {
		return core.Result{}, fmt.Errorf("%s in entra: %w", c.Kind, err)
	}
	return core.Result{TargetID: s.ID, Version: s.version()}, nil
}

func (d *Connector) apply(ctx context.Context, c core.Change) (state, error) {
	if err := ctx.Err(); err != nil {
		return state{}, err
	}
	if !d.Capabilities().Supports(c.Kind) {
		return state{}, errors.New("entra does not support this change")
	}
	if err := checkChange(c); err != nil {
		return state{}, err
	}
	if c.Kind == core.ChangeCreate {
		return d.create(ctx, c)
	}
	return d.change(ctx, c)
}

// checkChange refuses a change that asks for something its kind doesn't do.
// Ignoring the extra part would report a success that didn't happen.
func checkChange(c core.Change) error {
	if c.StudentNumber == "" {
		return errors.New("the change has no student number")
	}
	values := c.After
	var required, allowed []string
	fields := false
	switch c.Kind {
	case core.ChangeCreate:
		required = []string{core.KeyStudentNumber, core.KeyUsername, core.KeyEmail, core.KeyEnabled, core.KeyPlacement}
		allowed = []string{core.KeyMustChangePassword}
		fields = true
	case core.ChangeUpdate:
		allowed = []string{core.KeyStudentNumber, core.KeyEmail}
		fields = true
	case core.ChangeMove:
		required = []string{core.KeyPlacement}
	case core.ChangeDisable, core.ChangeEnable:
		required = []string{core.KeyEnabled}
	case core.ChangeSetPassword:
		allowed = []string{core.KeyMustChangePassword}
	case core.ChangeAddGroup:
		required = []string{core.KeyGroup}
	case core.ChangeRemoveGroup:
		if len(c.After) > 0 {
			return errors.New("remove_group names its group in the before values")
		}
		required = []string{core.KeyGroup}
		values = c.Before
	}
	needsPassword := c.Kind == core.ChangeCreate || c.Kind == core.ChangeSetPassword
	if needsPassword == c.Password.IsZero() {
		return errors.New("only create and set_password have a password, and they need one")
	}
	for _, key := range required {
		if values[key] == "" {
			return fmt.Errorf("the change has no %s", key)
		}
	}
	for key, value := range values {
		_, isField := fieldProperties[strings.TrimPrefix(key, core.FieldKey(""))]
		isField = isField && fields && strings.HasPrefix(key, core.FieldKey(""))
		if !isField && !slices.Contains(required, key) && !slices.Contains(allowed, key) {
			return fmt.Errorf("this change can't set %q", key)
		}
		if value == "" && (key == core.KeyEmail || key == core.KeyStudentNumber || key == core.FieldKey(core.FieldDisplayName)) {
			return fmt.Errorf("entra can't clear %s", key)
		}
		if !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("%q contains a control character or invalid text", key)
		}
	}
	if c.Kind == core.ChangeUpdate && len(values) == 0 {
		return errors.New("the change has nothing to update")
	}
	if number, ok := values[core.KeyStudentNumber]; ok && number != c.StudentNumber {
		return errors.New("the change names two student numbers")
	}
	if must, ok := values[core.KeyMustChangePassword]; ok && must != "true" {
		return fmt.Errorf("%s can only be true", core.KeyMustChangePassword)
	}
	switch enabled := values[core.KeyEnabled]; c.Kind {
	case core.ChangeCreate:
		if enabled != "true" && enabled != "false" {
			return errors.New("enabled must be true or false")
		}
	case core.ChangeDisable, core.ChangeEnable:
		if enabled != strconv.FormatBool(c.Kind == core.ChangeEnable) {
			return errors.New("the enabled value contradicts the kind of change")
		}
	}
	return nil
}

// setValues changes the properties in the state that a create, update, enable or
// disable sets, and returns the body for Graph.
func setValues(s *state, after map[string]string) map[string]any {
	body := map[string]any{}
	for key, value := range after {
		property := ""
		switch key {
		case core.KeyPlacement, core.KeyMustChangePassword:
			continue // groups, and part of the password
		case core.KeyEnabled:
			s.AccountEnabled = value == "true"
			body["accountEnabled"] = s.AccountEnabled
			continue
		case core.KeyStudentNumber:
			property = "employeeId"
		case core.KeyUsername:
			property = "mailNickname"
		case core.KeyEmail:
			property = "userPrincipalName"
		default:
			property = fieldProperties[strings.TrimPrefix(key, core.FieldKey(""))]
		}
		*s.text(property) = value
		if body[property] = value; value == "" {
			body[property] = nil // Graph refuses empty text
		}
	}
	return body
}

// current reads an account. Graph can show an old copy for a moment, so if the
// account isn't as our own last change left it, current looks again a few times.
// After that, someone else must have changed it.
func (d *Connector) current(ctx context.Context, id string) (state, error) {
	expected, ours := d.last[id]
	for try := 1; ; try++ {
		s, err := d.state(ctx, id)
		if err != nil && (!ours || !errors.Is(err, core.ErrNotFound)) {
			return state{}, err
		}
		if !ours || err == nil && s.looksLike(expected) {
			return s, err
		}
		if try > lookAgain {
			delete(d.last, id)
			return s, err
		}
		if err := d.client.wait(ctx, time.Duration(try)*time.Second); err != nil {
			return state{}, err
		}
	}
}

// refuse returns an error for an account that must not be changed.
func refuse(s state) error {
	switch {
	case s.OnPremisesSyncEnabled:
		return fmt.Errorf("the account is synced from Active Directory, so only the active_directory target can change it: %w", core.ErrRefused)
	case s.privileged:
		return fmt.Errorf("the account has an admin role, or is in a group that can hold one: %w", core.ErrRefused)
	}
	return nil
}

func (d *Connector) change(ctx context.Context, c core.Change) (state, error) {
	s, err := d.current(ctx, c.TargetID)
	if err != nil {
		return state{}, err
	}
	if err := refuse(s); err != nil {
		return state{}, err
	}
	_, linking := c.After[core.KeyStudentNumber]
	switch {
	case !s.inUnit:
		return state{}, fmt.Errorf("the account is outside the administrative unit: %w", core.ErrRefused)
	case s.EmployeeID == "" && !linking:
		return state{}, fmt.Errorf("the account is not linked to a student: %w", core.ErrRefused)
	case s.EmployeeID != "" && s.EmployeeID != c.StudentNumber:
		return state{}, fmt.Errorf("the account is linked to another student: %w", core.ErrRefused)
	case linking && utf8.RuneCountInString(c.StudentNumber) > maxStudentNumber:
		return state{}, errLongNumber
	}
	switch c.Kind {
	case core.ChangeMove:
		return d.move(ctx, s, c)
	case core.ChangeSetPassword:
		return d.setPassword(ctx, s, c)
	case core.ChangeAddGroup, core.ChangeRemoveGroup:
		return d.changeGroup(ctx, s, c)
	}
	next := s.copy()
	body := setValues(&next, c.After)
	if next.identity() == s.identity() {
		return s, nil
	}
	if !unchanged(s, c.BaseVersion) {
		return state{}, core.ErrStaleVersion
	}
	d.tried[c.ID] = true
	if err := d.write(ctx, http.MethodPatch, "/users/"+s.ID, body, c.Password); err != nil {
		return state{}, err
	}
	d.last[s.ID] = next
	return next, nil
}

// splitVersion returns the parts of state.version.
func splitVersion(version string) (identity, places, password string) {
	identity, rest, _ := strings.Cut(version, ".")
	places, password, _ = strings.Cut(rest, ".")
	return identity, places, password
}

// unchanged reports whether an account is as it was at a version, apart from its
// password.
func unchanged(s state, version string) bool {
	identity, places, _ := splitVersion(version)
	return identity == s.identity() && places == s.placeHash()
}

func (d *Connector) setPassword(ctx context.Context, s state, c core.Change) (state, error) {
	// Nothing can read a password back. This is how a repeated change is noticed.
	if version, done := d.passwords[c.ID]; done && version == s.version() {
		return s, nil
	}
	_, _, password := splitVersion(c.BaseVersion)
	// If the answer to an earlier try was lost, sending the same password again
	// does no harm.
	if !unchanged(s, c.BaseVersion) || password != s.passwordTime() && !d.tried[c.ID] {
		return state{}, core.ErrStaleVersion
	}
	d.tried[c.ID] = true
	body := map[string]any{"passwordProfile": passwordProfile(c)}
	if err := d.write(ctx, http.MethodPatch, "/users/"+s.ID, body, c.Password); err != nil {
		return state{}, err
	}
	// The time of the change comes from Entra, and can take a moment to show.
	before := s
	for try := 1; ; try++ {
		var err error
		if s, err = d.current(ctx, before.ID); err != nil {
			// The password is set, and only the time is missing.
			s = before
			break
		}
		if s.passwordTime() != before.passwordTime() || try > lookAgain {
			break
		}
		if d.client.wait(ctx, time.Duration(try)*time.Second) != nil {
			break
		}
	}
	d.passwords[c.ID] = s.version()
	return s, nil
}

// passwordProfile says whether the student must choose another password. Without
// a word on that, Entra decides by itself.
func passwordProfile(c core.Change) map[string]any {
	return map[string]any{"password": c.Password.Reveal(), "forceChangePasswordNextSignIn": c.After[core.KeyMustChangePassword] == "true"}
}

func (d *Connector) changeGroup(ctx context.Context, s state, c core.Change) (state, error) {
	adding := c.Kind == core.ChangeAddGroup
	name := c.After[core.KeyGroup]
	if !adding {
		name = c.Before[core.KeyGroup]
	}
	catalog, err := d.groups(ctx)
	if err != nil {
		return state{}, err
	}
	key := core.FoldCase(name)
	id := catalog.byName[key]
	if why := catalog.problems[key]; why != "" {
		return state{}, fmt.Errorf("the settings name a group that can't be used: %s: %w", why, core.ErrRefused)
	}
	if _, isPlacement := catalog.placementOf[id]; isPlacement {
		return state{}, fmt.Errorf("the group stands for an OU, so only a move changes it: %w", core.ErrRefused)
	}
	if id == "" && adding {
		return state{}, errors.New("the group does not exist")
	}
	if slices.Contains(s.groups, id) == adding {
		return s, nil
	}
	if !unchanged(s, c.BaseVersion) {
		return state{}, core.ErrStaleVersion
	}
	next := s.copy()
	if adding {
		next.groups = append(next.groups, id)
		next.names[id] = catalog.byID[id].DisplayName
	} else {
		next.groups = slices.DeleteFunc(next.groups, func(g string) bool { return g == id })
	}
	next.sort()
	if err := d.setMember(ctx, id, s.ID, adding); err != nil {
		return state{}, err
	}
	d.last[s.ID] = next
	return next, nil
}

// placeFor returns the placement group for a path. It has no group if the path
// stands for the whole unit.
func (d *Connector) placeFor(ctx context.Context, path string) (place, error) {
	name := d.groupFor(path)
	if name == "" {
		if core.FoldCase(path) != core.FoldCase(d.options.Root) {
			return place{}, errors.New("the settings have no placement group for this OU")
		}
		return place{}, nil
	}
	catalog, err := d.groups(ctx)
	if err != nil {
		return place{}, err
	}
	key := core.FoldCase(name)
	if why := catalog.problems[key]; why != "" {
		return place{}, fmt.Errorf("the group for this OU can't be used: %s: %w", why, core.ErrRefused)
	}
	id := catalog.byName[key]
	if id == "" {
		return place{}, errors.New("the group for this OU does not exist")
	}
	return place{id, catalog.placementOf[id]}, nil
}

// inPlace reports whether an account is in this placement group and no other.
func inPlace(s state, to place) bool {
	if to.group == "" {
		return len(s.places) == 0
	}
	return len(s.places) == 1 && s.places[0].group == to.group
}

func (d *Connector) move(ctx context.Context, s state, c core.Change) (state, error) {
	to, err := d.placeFor(ctx, c.After[core.KeyPlacement])
	if err != nil {
		return state{}, err
	}
	if inPlace(s, to) {
		return s, nil
	}
	if !unchanged(s, c.BaseVersion) && !d.isHalfMoved(s, to, c) {
		return state{}, core.ErrStaleVersion
	}
	d.tried[c.ID] = true
	return d.putIn(ctx, s, to)
}

// isHalfMoved reports whether an earlier try of this move was cut off: the
// account is in the new group, and also still in the old one.
func (d *Connector) isHalfMoved(s state, to place, c core.Change) bool {
	identity, _, _ := splitVersion(c.BaseVersion)
	if identity != s.identity() {
		return false
	}
	isNew := func(p place) bool { return p.group == to.group }
	isOld := func(p place) bool { return core.FoldCase(p.path) == core.FoldCase(c.Before[core.KeyPlacement]) }
	expected := slices.ContainsFunc(s.places, isNew) &&
		!slices.ContainsFunc(s.places, func(p place) bool { return !isNew(p) && !isOld(p) })
	return expected || d.tried[c.ID]
}

// putIn puts an account in one placement group and takes it out of the others.
// It joins the new one first, so that it is never in none.
func (d *Connector) putIn(ctx context.Context, s state, to place) (state, error) {
	next := s.copy()
	next.places = nil
	if to.group != "" {
		next.places = []place{to}
		if !slices.Contains(s.places, to) {
			if err := d.setMember(ctx, to.group, s.ID, true); err != nil {
				return state{}, err
			}
			half := s.copy()
			half.places = append(half.places, to)
			half.sort()
			d.last[s.ID] = half
		}
	}
	for _, p := range s.places {
		if p.group == to.group {
			continue
		}
		if err := d.setMember(ctx, p.group, s.ID, false); err != nil {
			return state{}, err
		}
		half := d.last[s.ID]
		if half.ID == "" {
			half = s.copy()
		}
		half.places = slices.DeleteFunc(slices.Clone(half.places), func(h place) bool { return h == p })
		d.last[s.ID] = half
	}
	d.last[s.ID] = next
	return next, nil
}

var errLongNumber = fmt.Errorf("the student number has more than %d characters, the most that Entra can store", maxStudentNumber)

func (d *Connector) create(ctx context.Context, c core.Change) (state, error) {
	if utf8.RuneCountInString(c.StudentNumber) > maxStudentNumber {
		return state{}, errLongNumber
	}
	to, err := d.placeFor(ctx, c.After[core.KeyPlacement])
	if err != nil {
		return state{}, err
	}
	existing, err := d.findExisting(ctx, c)
	if err != nil {
		return state{}, err
	}
	if existing != "" {
		s, err := d.current(ctx, existing)
		if err != nil {
			return state{}, err
		}
		if err := refuse(s); err != nil {
			return state{}, err
		}
		wanted := s.copy()
		setValues(&wanted, c.After)
		complete := s.inUnit && inPlace(s, to)
		if wanted.identity() != s.identity() || !complete && !d.tried[c.ID] {
			return state{}, fmt.Errorf("the student already has a different account: %w", core.ErrStaleVersion)
		}
		if complete {
			return s, nil
		}
		return d.finishCreate(ctx, s, to)
	}

	again := d.tried[c.ID]
	d.tried[c.ID] = true
	var s state
	body := setValues(&s, c.After)
	if body["displayName"] == nil { // Entra requires one
		s.DisplayName = c.After[core.KeyUsername]
		body["displayName"] = s.DisplayName
	}
	body["passwordProfile"] = passwordProfile(c)
	var created struct {
		ID string `json:"id"`
	}
	err = d.writeAndRead(ctx, http.MethodPost, "/users", body, c.Password, &created)
	if again && hasStatus(err, http.StatusBadRequest) {
		// The first try may have worked, but the account can't be found yet.
		err = &core.RetryableError{Err: err}
	}
	if err != nil {
		return state{}, err
	}
	if !guid.MatchString(created.ID) {
		return state{}, errors.New("the answer from Microsoft Graph has no ID for the new account")
	}
	s.ID = created.ID
	return d.finishCreate(ctx, s, to)
}

// findExisting returns the ID of the student's account, if there is one. It
// fails if there are several, or if another account has the username or email.
func (d *Connector) findExisting(ctx context.Context, c core.Change) (string, error) {
	// A search can miss an account made a moment ago, but reading it by its
	// sign-in name can't.
	replies, err := d.client.batch(ctx,
		"/users?"+equals("employeeId", c.StudentNumber)+"&$select=id,employeeId",
		"/users/"+escape(c.After[core.KeyEmail])+"?$select=id,employeeId",
		"/users?"+equals("mailNickname", c.After[core.KeyUsername])+"&$select=id,employeeId")
	if err != nil {
		return "", err
	}
	var byNumber, byName page[user]
	var byEmail user
	if err := replies[0].read(&byNumber); err != nil {
		return "", err
	}
	if err := replies[1].read(&byEmail); err != nil && !hasStatus(err, http.StatusNotFound) {
		return "", err
	}
	if err := replies[2].read(&byName); err != nil {
		return "", err
	}
	var own []string
	for _, u := range append(byNumber.Value, byEmail) {
		if u.ID != "" && u.EmployeeID == c.StudentNumber && !slices.Contains(own, u.ID) {
			own = append(own, u.ID)
		}
	}
	isOther := func(u user) bool { return u.ID != "" && !slices.Contains(own, u.ID) }
	switch {
	case len(own) > 1 || byNumber.Next != "":
		return "", fmt.Errorf("the student has several accounts: %w", core.ErrStaleVersion)
	case isOther(byEmail):
		return "", fmt.Errorf("the email address is taken: %w", core.ErrStaleVersion)
	case slices.ContainsFunc(byName.Value, isOther):
		return "", fmt.Errorf("the username is taken: %w", core.ErrStaleVersion)
	case len(own) == 1:
		return own[0], nil
	}
	return "", nil
}

// finishCreate puts a new account in the unit and in its placement group. If it
// is cut off, trying the create again goes on from there.
func (d *Connector) finishCreate(ctx context.Context, s state, to place) (state, error) {
	if !s.inUnit {
		path := "/directory/administrativeUnits/" + d.options.Unit + "/members/$ref"
		if err := d.write(ctx, http.MethodPost, path, reference("users", s.ID), core.Secret{}); err != nil && !alreadyMember(err) {
			return state{}, notReady(err)
		}
		s.inUnit = true
	}
	d.last[s.ID] = s
	s, err := d.putIn(ctx, s, to)
	if err != nil {
		return state{}, notReady(err)
	}
	// Entra sets the time of the password, which is part of the version.
	now, err := d.current(ctx, s.ID)
	if err != nil {
		return state{}, notReady(err)
	}
	return now, nil
}

// notReady makes a 404 temporary. A new account can take a moment to be known
// everywhere.
func notReady(err error) error {
	if hasStatus(err, http.StatusNotFound) || errors.Is(err, core.ErrNotFound) {
		return &core.RetryableError{Err: errors.New("the new account is not ready yet")}
	}
	return err
}

func reference(kind, id string) map[string]any {
	return map[string]any{"@odata.id": graphRoot + "/" + kind + "/" + id}
}

// alreadyMember recognizes the answer to adding a member twice. Graph has no
// code of its own for it.
func alreadyMember(err error) bool {
	e, ok := errors.AsType[*graphError](err)
	return ok && e.status == http.StatusBadRequest && strings.Contains(e.message, "already exist")
}

// setMember adds an account to a group or takes it out.
func (d *Connector) setMember(ctx context.Context, groupID, userID string, member bool) error {
	path := "/groups/" + groupID + "/members/"
	if member {
		err := d.write(ctx, http.MethodPost, path+"$ref", reference("directoryObjects", userID), core.Secret{})
		if alreadyMember(err) {
			return nil
		}
		return err
	}
	// Without $ref at the end, Graph would delete the account itself.
	err := d.write(ctx, http.MethodDelete, path+userID+"/$ref", nil, core.Secret{})
	if hasStatus(err, http.StatusNotFound) {
		return nil // not a member any more
	}
	return err
}

func (d *Connector) write(ctx context.Context, method, path string, body any, password core.Secret) error {
	return d.writeAndRead(ctx, method, path, body, password, nil)
}

// writeAndRead makes one change. It doesn't retry. Its error has Graph's own
// message, which can contain names but never the password.
func (d *Connector) writeAndRead(ctx context.Context, method, path string, body any, password core.Secret, out any) error {
	err := d.client.call(ctx, method, path, body, out)
	if e, ok := errors.AsType[*graphError](err); ok && e.message != "" {
		message := e.message
		if !password.IsZero() {
			message = strings.ReplaceAll(message, password.Reveal(), "[redacted]")
		}
		return fmt.Errorf("%w (%s)", err, message)
	}
	return err
}
