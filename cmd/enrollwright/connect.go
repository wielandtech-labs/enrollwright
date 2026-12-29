// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

func closeReaders(readers map[config.Target]core.Reader) error {
	var err error
	for _, reader := range readers {
		if c, ok := reader.(io.Closer); ok {
			err = errors.Join(err, c.Close())
		}
	}
	return err
}

func adOptions(settings *config.Settings, secretsFolder string) (ad.Options, error) {
	d := settings.ActiveDirectory
	if d == nil {
		return ad.Options{}, fmt.Errorf("%w: the settings need an active_directory section with domain and user", errNoConnector)
	}
	keys, err := secrets.Open(secretsFolder)
	if err != nil {
		return ad.Options{}, err
	}
	password, err := keys.Get(ad.PasswordName)
	if err != nil {
		return ad.Options{}, fmt.Errorf("connecting to Active Directory needs the password of its service account: %w", err)
	}
	options := ad.Options{Domain: d.Domain, User: d.User, Password: password, Controller: d.Controller, CAFile: d.CAFile}
	if field := settings.NumberFields[config.TargetAD]; field != config.NumberInUsername {
		options.NumberFrom = string(field)
	}
	for _, names := range settings.Placement.ManagedOUs {
		path, err := rules.Placement(config.TargetAD, names)
		if err != nil {
			return ad.Options{}, err
		}
		options.ManagedOUs = append(options.ManagedOUs, path)
	}
	return options, nil
}

// pinned is a connector that must go on with the server it used before.
type pinned interface {
	Prefer(server string, orAny bool) error
	Require(server string) error
	Notice() string
}

// preferLastServers makes each target use the server of the last plan. If orAny is
// true, one that can't be reached is replaced by another, which can be behind.
func preferLastServers(ctx context.Context, view *store.View, settings *config.Settings, secretsFolder string, readers map[config.Target]core.Reader, orAny bool) error {
	names := map[config.Target]string{}
	for target, reader := range readers {
		if _, ok := reader.(pinned); ok {
			names[target] = reader.Name()
		}
	}
	if len(names) == 0 {
		return nil
	}
	keys, err := secrets.Open(secretsFolder)
	if err != nil {
		return err
	}
	plans, err := planstore.NewReader(view, keys, settings, time.Now)
	if err != nil {
		return err
	}
	servers, err := plans.LastServers(ctx, names)
	if err != nil {
		return err
	}
	for target, server := range servers {
		if err := readers[target].(pinned).Prefer(server, orAny); err != nil {
			return err
		}
	}
	return nil
}
