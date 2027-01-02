// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/entra"
	"github.com/wielandtech-labs/enrollwright/internal/metrics"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

// entraHTTP is nil except in tests, which send requests to a server of their own.
var entraHTTP *http.Client

// entraOptions says how to connect to the tenant in the settings.
func entraOptions(settings *config.Settings, secretsFolder string) (entra.Options, error) {
	keys, err := secrets.Open(secretsFolder)
	if err != nil {
		return entra.Options{}, err
	}
	certificate, err := keys.Get(entra.SecretName)
	if errors.Is(err, secrets.ErrNotFound) {
		err = fmt.Errorf("%w. Store the app's certificate and private key with \"enrollwright secrets set %s\"", err, entra.SecretName)
	}
	if err != nil {
		return entra.Options{}, err
	}
	opts := entra.Options{
		Tenant: settings.Entra.Tenant, ClientID: settings.Entra.ClientID, Unit: settings.Entra.AdministrativeUnit,
		Certificate: certificate, PlacementGroups: map[string]string{}, HTTP: entraHTTP,
		Count: directoryRequests.Counter(metrics.Entra),
	}
	if field := settings.NumberFields[config.TargetEntra]; field != config.NumberInUsername {
		opts.NumberFrom = string(field)
	}
	if opts.Root, err = rules.Placement(config.TargetEntra, settings.Placement.ManagedOUs[0]); err != nil {
		return entra.Options{}, err
	}
	for _, p := range settings.Entra.PlacementGroups {
		path, err := rules.Placement(config.TargetEntra, p.OU)
		if err != nil {
			return entra.Options{}, err
		}
		opts.PlacementGroups[path] = p.Group
	}
	return opts, nil
}
