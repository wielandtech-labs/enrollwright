// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves the dashboard. Every page and file it needs is embedded.
//
// Add a page to the table in Server.routes, with the lowest role that may use
// it. There is no other way to register one.
package web
