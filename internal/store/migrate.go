// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrations holds the SQL for each version, in order. The first one brings an
// empty database to version 1.
var migrations = mustLoadMigrations(migrationFiles)

// applicationID marks a SQLite file as Enrollwright's. It spells "Enrl".
const applicationID = 0x456e726c

var errNotOurs = errors.New("this file is not an Enrollwright database")

// mustLoadMigrations panics if the files are not numbered 0001, 0002 and so on,
// which can only be a mistake made when building the program.
func mustLoadMigrations(files fs.FS) []string {
	names, err := fs.Glob(files, "migrations/*.sql") // sorted
	if err != nil {
		panic(err)
	}
	var loaded []string
	for i, name := range names {
		if !strings.HasPrefix(name, fmt.Sprintf("migrations/%04d_", i+1)) {
			panic(fmt.Sprintf("%s should be migration number %d", name, i+1))
		}
		text, err := fs.ReadFile(files, name)
		if err != nil {
			panic(err)
		}
		loaded = append(loaded, string(text))
	}
	return loaded
}

func latestVersion() int { return len(migrations) }

// migrate applies the migrations the database does not have yet, each in its
// own transaction.
func migrate(ctx context.Context, db *sql.DB) error {
	version, err := schemaVersion(ctx, db)
	if err != nil {
		return err
	}
	for ; version < latestVersion(); version++ {
		next := version + 1
		err := inTx(ctx, db, func(tx *sql.Tx) error {
			// SQLite undoes these two settings with the rest if this fails.
			_, err := tx.ExecContext(ctx, fmt.Sprintf("%s\n;PRAGMA application_id = %d; PRAGMA user_version = %d;",
				migrations[version], applicationID, next))
			return err
		})
		if err != nil {
			return fmt.Errorf("migration %d: %w", next, err)
		}
	}
	return nil
}

// schemaVersion returns the number of the last migration applied, or zero for
// an empty database. It refuses a file that belongs to another program or to a
// newer version of this one.
func schemaVersion(ctx context.Context, db *sql.DB) (int, error) {
	var version, application, objects int
	err := db.QueryRowContext(ctx, `
		SELECT (SELECT user_version FROM pragma_user_version),
		       (SELECT application_id FROM pragma_application_id),
		       (SELECT count(*) FROM sqlite_schema)`).Scan(&version, &application, &objects)
	switch {
	case err != nil:
		return 0, err
	case version == 0 && application == 0 && objects == 0:
		return 0, nil
	case application != applicationID || version < 1:
		return 0, errNotOurs
	case version > latestVersion():
		return 0, fmt.Errorf("this database is from a newer version of Enrollwright (database version %d, this program knows %d): update the program",
			version, latestVersion())
	}
	return version, nil
}
