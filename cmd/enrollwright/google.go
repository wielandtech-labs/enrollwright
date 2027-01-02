// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/google"
	"github.com/wielandtech-labs/enrollwright/internal/metrics"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

// googleKeyName is the credential with the key file of the service account.
const googleKeyName = "google-service-account"

func googleOptions(settings *config.Settings, secretsFolder string) (google.Options, error) {
	keys, err := secrets.Open(secretsFolder)
	if err != nil {
		return google.Options{}, err
	}
	key, err := keys.Get(googleKeyName)
	if err != nil {
		return google.Options{}, fmt.Errorf("connecting to Google needs the key of a service account: %w", err)
	}
	return google.Options{
		CustomerID: settings.Google.CustomerID, GroupDomain: settings.Google.GroupDomain,
		Key: key, ManagedOUs: settings.Placement.ManagedOUs,
		EmployeeID: settings.NumberFields[config.TargetGoogle] == config.NumberInEmployeeID,
		Count:      directoryRequests.Counter(metrics.Google),
	}, nil
}
