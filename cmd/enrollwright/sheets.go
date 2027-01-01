// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/helpdesk"
	"github.com/wielandtech-labs/enrollwright/internal/passwords"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// SheetSchools returns what there is to print in the scope.
func (d deskWork) SheetSchools(ctx context.Context, scope helpdesk.Scope) (list []passwords.SchoolCount, err error) {
	settings, err := config.Load(d.files.settings)
	if err != nil {
		return nil, sheetError(err)
	}
	err = d.view(ctx, func(view *store.View) error {
		list, err = passwords.Schools(ctx, view, time.Now())
		return err
	})
	list = slices.DeleteFunc(list, func(c passwords.SchoolCount) bool { return !scope.Covers(c.School) })
	for i := range list {
		list[i].Expires = list[i].Expires.In(settings.District.Timezone)
	}
	return list, sheetError(err)
}

// OpenSheet makes a school's sheet, as "passwords export" does. During a run it
// waits, because the sheet could miss students whose accounts are about to be made.
func (d deskWork) OpenSheet(ctx context.Context, who helpdesk.Person, school string) (*passwords.OpenedSheet, error) {
	if !who.Scope.Covers(school) {
		return nil, sheetError(d.view(ctx, func(view *store.View) error {
			students, err := view.Students(ctx)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(students, func(s store.SavedStudent) bool { return s.School == school }) {
				return helpdesk.ErrOtherSchool
			}
			return passwords.ErrUnknownSchool
		}))
	}
	sheet, err := d.openSheet(ctx, who, school)
	return sheet, sheetError(err)
}

func (d deskWork) openSheet(ctx context.Context, who helpdesk.Person, school string) (sheet *passwords.OpenedSheet, err error) {
	keys, err := secrets.Open(d.files.secrets)
	if err != nil {
		return nil, err
	}
	db, err := openWhenFree(ctx, d.files.database)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	return passwords.OpenSheet(ctx, db, keys, passwords.Opening{Person: who.Name, School: school, Dashboard: who.ID}, time.Now)
}

// SheetsOpened returns who opened sheets since then, newest first.
func (d deskWork) SheetsOpened(ctx context.Context, since time.Time) (list []passwords.OpenedBy, err error) {
	settings, err := config.Load(d.files.settings)
	if err != nil {
		return nil, sheetError(err)
	}
	err = d.view(ctx, func(view *store.View) error {
		list, err = passwords.OpenedSince(ctx, view, since)
		return err
	})
	for i := range list {
		list[i].At = list[i].At.In(settings.District.Timezone)
	}
	return list, sheetError(err)
}

// sheetError keeps the errors that the page explains, and leaves out what another one
// could say about a student.
func sheetError(err error) error {
	for _, known := range []error{passwords.ErrNothing, passwords.ErrUnknownSchool, helpdesk.ErrOtherSchool} {
		if errors.Is(err, known) {
			return known
		}
	}
	if errors.Is(err, passwords.ErrNotRecorded) {
		if text, known := knownProblem(err); known {
			return errors.New(text)
		}
		return passwords.ErrNotRecorded
	}
	return officeError("passwords export", err)
}
