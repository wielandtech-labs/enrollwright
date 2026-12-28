// SPDX-License-Identifier: AGPL-3.0-or-later

// Package entra connects to Microsoft Entra ID through Microsoft Graph.
//
// It changes only cloud accounts and groups inside one administrative unit.
// Accounts that Active Directory syncs or that hold a directory role are
// refused. Entra has no OUs, so a placement stands for a group, or for the unit
// itself.
//
// Graph can return old data for a short time after a change. The connector
// remembers what it last did to an account and reads again if the account
// doesn't look like that yet.
package entra
