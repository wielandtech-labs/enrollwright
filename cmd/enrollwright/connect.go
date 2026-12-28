// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/apply"
	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/connector/ad"
	"github.com/wielandtech-labs/enrollwright/internal/connector/file"
	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/planstore"
	"github.com/wielandtech-labs/enrollwright/internal/preview"
	"github.com/wielandtech-labs/enrollwright/internal/rules"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/store"
)

// errNoConnector means the settings name a real directory, but it has no connector
// or they don't say how to reach it.
var errNoConnector = errors.New("can't connect to it as a real directory")

// openReaders gets every target ready for reading, in a way that can't write. The
// secrets folder is needed only for real directories. Call closeReaders in the end.
func openReaders(settings *config.Settings, secretsFolder string) (readers map[config.Target]core.Reader, err error) {
	readers = map[config.Target]core.Reader{}
	defer func() {
		if err != nil {
			err = errors.Join(err, closeReaders(readers))
			readers = nil
		}
	}()
	for _, target := range settings.Targets {
		if path, isFile := settings.FileTargets[target]; isFile {
			reader, err := file.OpenReader(string(target), path)
			if err != nil {
				return readers, err
			}
			readers[target] = reader
			continue
		}
		switch target {
		case config.TargetAD:
			options, err := adOptions(settings, secretsFolder)
			if err != nil {
				return readers, err
			}
			reader, err := ad.OpenReader(options)
			if err != nil {
				return readers, err
			}
			readers[target] = reader
		default:
			return readers, fmt.Errorf("%s: this version %w, so it needs a CSV file under file_targets", target, errNoConnector)
		}
	}
	return readers, nil
}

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
		return ad.Options{}, fmt.Errorf("%s: %w without an active_directory section in the settings, with domain and user",
			config.TargetAD, errNoConnector)
	}
	keys, err := secrets.Open(secretsFolder)
	if err != nil {
		return ad.Options{}, err
	}
	password, err := keys.Get(ad.PasswordName)
	if err != nil {
		return ad.Options{}, fmt.Errorf("the password for Active Directory: %w", err)
	}
	return ad.Options{Domain: d.Domain, User: d.User, Password: password, Controller: d.Controller, CAFile: d.CAFile}, nil
}

// pinned is a connector that must go on with the server it used before.
type pinned interface {
	Prefer(server string, orAny bool) error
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

// openConnectors opens the targets that are turned on, for writing. Servers holds
// those that the plan was made with. CloseAll must be called even if there is an
// error.
func openConnectors(settings *config.Settings, secretsFolder string, enabled []store.EnabledTarget, servers map[config.Target]string) (connectors map[config.Target]core.Connector, closeAll func() error, err error) {
	connectors = map[config.Target]core.Connector{}
	var open []io.Closer
	closeAll = func() error {
		var err error
		for _, c := range open {
			err = errors.Join(err, c.Close())
		}
		return err
	}
	readers, err := openReaders(settings, secretsFolder)
	if err != nil {
		return nil, closeAll, err
	}
	names := map[config.Target]string{}
	for target, reader := range readers {
		names[target] = reader.Name()
	}
	if err := closeReaders(readers); err != nil {
		return nil, closeAll, err
	}
	on := apply.TargetsOn(enabled, names)
	for _, target := range settings.Targets {
		if !on[target] {
			continue
		}
		if path, isFile := settings.FileTargets[target]; isFile {
			dir, err := file.Open(string(target), path)
			if err != nil {
				return nil, closeAll, err
			}
			open = append(open, dir)
			connectors[target] = dir
			continue
		}
		// OpenReaders refuses the targets that are not here.
		if target == config.TargetAD {
			options, err := adOptions(settings, secretsFolder)
			if err != nil {
				return nil, closeAll, err
			}
			domain, err := ad.Open(options)
			if err != nil {
				return nil, closeAll, err
			}
			open = append(open, domain)
			if err := domain.Require(servers[target]); err != nil {
				return nil, closeAll, fmt.Errorf("%w: %w", err, core.ErrNewPlan)
			}
			connectors[target] = domain
		}
	}
	return connectors, closeAll, nil
}

// checkTarget reads all that a preview would read, and says what it found.
func checkTarget(ctx context.Context, settings *config.Settings, secretsFolder string, target config.Target, stdout io.Writer) (err error) {
	only := *settings
	only.Targets = []config.Target{target} // a problem with another target doesn't matter
	readers, err := openReaders(&only, secretsFolder)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeReaders(readers)) }()
	reader := readers[target]
	found, err := preview.ReadTarget(ctx, reader)
	if err != nil {
		return err
	}
	linked, protected := 0, 0
	for _, a := range found.Accounts {
		if a.StudentNumber != "" {
			linked++
		}
		if a.Privileged {
			protected++
		}
	}
	lines := []string{"Connected to " + reader.Name() + "."}
	if s, ok := reader.(interface{ Server() string }); ok {
		host, _, _ := strings.Cut(s.Server(), " ")
		lines = append(lines, "Server: "+host)
	}
	lines = append(lines, fmt.Sprintf("Accounts: %d, of which %d have a student number and %d are protected", len(found.Accounts), linked, protected))
	if found.OUs != nil {
		lines = append(lines, fmt.Sprintf("OUs: %d", len(found.OUs)))
		have := map[string]bool{}
		for _, ou := range found.OUs {
			have[core.FoldCase(ou)] = true
		}
		for _, names := range settings.Placement.ManagedOUs {
			path, err := rules.Placement(target, names)
			if err != nil {
				return err
			}
			if !have[core.FoldCase(path)] {
				lines = append(lines, fmt.Sprintf("Warning: %q from placement.managed_ous does not exist, or the service account can't see it", path))
			}
		}
	}
	if found.Groups != nil {
		lines = append(lines, fmt.Sprintf("Groups: %d", len(found.Groups)))
	}
	lines = append(lines, "Nothing was changed. This does not show whether changes are allowed.")
	_, err = fmt.Fprintln(stdout, strings.Join(lines, "\n"))
	return err
}
