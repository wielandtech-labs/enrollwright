// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// Hash names this version of the settings. It is the same for files that mean
// the same, such as with another comment. The dashboard, schedule and
// alerts sections don't count, because they have no effect on what a plan does.
func (s *Settings) Hash() (string, error) {
	counted := *s
	counted.Dashboard, counted.Schedule, counted.Alerts = nil, nil, nil
	data, err := json.Marshal(struct {
		Settings
		Timezone string // a time.Location is written as {}
	}{counted, s.District.Timezone.String()})
	if err != nil {
		return "", fmt.Errorf("work out the version of the settings: %w", err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
