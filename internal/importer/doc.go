// SPDX-License-Identifier: AGPL-3.0-or-later

// Package importer turns SIS export files into student records. An export is
// accepted whole or not at all.
//
// Its errors say where a problem is, by row and column. They never repeat what
// a cell holds, not even a student number, so they are safe to log.
package importer
