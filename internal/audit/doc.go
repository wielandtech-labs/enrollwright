// SPDX-License-Identifier: AGPL-3.0-or-later

// Package audit writes the append-only log of what was done and why. Each event
// is tied to the one before it with a keyed hash, so that edits can be found.
//
// It can't notice edits by someone who also has the key, or that the newest
// events were removed, unless a Checkpoint was kept elsewhere.
package audit
