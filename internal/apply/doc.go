// SPDX-License-Identifier: AGPL-3.0-or-later

// Package apply carries out plans that guard has allowed.
//
// A run that was cut off can be started again. A change whose result was saved is
// not repeated. One whose result was lost is, and the connector then finds that
// the account is already as it should be. See core.Connector.
package apply
