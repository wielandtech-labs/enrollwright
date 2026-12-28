// SPDX-License-Identifier: AGPL-3.0-or-later

// Package preview works out what a run would do, from the last import and the
// directories as they are now, and reports it. It can't change either: it gets
// the database as a store.View and each directory as a core.Reader, and neither
// has a way to write.
package preview
