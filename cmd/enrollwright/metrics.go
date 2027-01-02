// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/metrics"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
	"github.com/wielandtech-labs/enrollwright/internal/web"
)

// metricsTime is how long reading the numbers may take. Prometheus waits for 10
// seconds, unless it is told otherwise.
const metricsTime = 5 * time.Second

// directoryRequests counts for the whole program, because each run opens its
// connectors again.
var directoryRequests metrics.Requests

// readMetrics returns the page for a monitoring tool. It only reads, without the lock
// that runs need.
func readMetrics(ctx context.Context, files serviceFiles, runs *scheduler) (page []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, metricsTime)
	defer cancel()
	view, err := store.OpenReadOnly(ctx, files.database)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, view.Close()) }()
	totals, err := view.RunTotals(ctx)
	if err != nil {
		return nil, err
	}
	return metrics.Write(metrics.Snapshot{
		Version: currentBuild().version, Healthy: runs.watch.healthy(), RunActive: runs.now.ID() != 0,
		Runs: totals, Requests: &directoryRequests,
	}), nil
}

// metricsToken returns the token that a monitoring tool has to send.
func metricsToken(keys *secrets.Store) (core.Secret, error) {
	token, err := keys.Get(web.MetricsTokenName)
	if err == nil {
		err = web.CheckMetricsToken(token)
	}
	if err != nil {
		return core.Secret{}, fmt.Errorf("dashboard.metrics needs a long random token. Store one with \"enrollwright secrets set %s\": %w", web.MetricsTokenName, err)
	}
	return token, nil
}
