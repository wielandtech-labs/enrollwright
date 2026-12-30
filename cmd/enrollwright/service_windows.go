// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
	"github.com/wielandtech-labs/enrollwright/internal/winservice"
)

// serveAsService runs "serve" if Windows started the program as a service. A
// service has no terminal, so the messages go to the event log.
func serveAsService(args []string) (code int, isService bool) {
	if is, err := winservice.IsService(); err != nil || !is {
		return 0, false
	}
	events, err := winservice.OpenLog()
	if err != nil {
		return 1, true // there is nowhere to say why
	}
	defer func() { _ = events.Close() }()
	info, problems := events.Info(), events.Problems()
	err = winservice.Run(func(ctx context.Context, ready func()) int {
		// The event log adds the time.
		return serveCommand(ctx, args, info, problems, loggers{log.New(info, "", 0), log.New(problems, "", 0)}, ready)
	})
	if err != nil {
		_, _ = fmt.Fprintf(problems, "The service failed: %v", err)
		return 1, true
	}
	return 0, true
}

func serviceCommand(opts serviceOptions, stdout, stderr io.Writer) int {
	var err error
	done := ""
	switch opts.command {
	case "install":
		err = installService(opts, stdout)
	case "start":
		err, done = winservice.Start(), "The service is running."
	case "stop":
		_, _ = fmt.Fprintln(stdout, "Stopping, after the change that is being made...")
		err, done = winservice.Stop(), "The service has stopped. It starts again with Windows."
	case "remove":
		err, done = winservice.Remove(), "The service is removed. The settings, the database and the credentials are still there."
	}
	if err == nil && done != "" {
		_, err = fmt.Fprintln(stdout, done)
	}
	return serviceExitCode(err, stderr)
}

func installService(opts serviceOptions, stdout io.Writer) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	files, settings, err := checkInstall(opts.files, opts.account, program)
	if err != nil {
		return err
	}
	account := opts.account
	if account == "" {
		account = winservice.OwnAccount
	}
	data := filepath.Dir(files.database)
	err = winservice.Install{
		Program: program, Account: account,
		Args: []string{"serve", "--config", files.settings, "--db", files.database, "--secrets", files.secrets},
		Prepare: func() error {
			keys, err := secrets.Open(files.secrets)
			if err != nil {
				return err
			}
			if err := keys.GrantRead(account); err != nil {
				return err
			}
			return winservice.GrantModify(data, account)
		},
	}.Do()
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, `Installed the service. It runs as %s and starts with Windows.
That account can now read the credentials in %s and change files in %s.
It also needs access that you have to give it:
%sTo start the service now, run "enrollwright service start".
`, account, files.secrets, data, otherAccess(files, settings))
	return err
}

// otherAccess lists the access that install doesn't give, because these folders can
// belong to other programs or be on another server.
func otherAccess(files serviceFiles, s *config.Settings) string {
	text := fmt.Sprintf("  read    %s\n  modify  %s\n", files.settings, s.Source.Path)
	if s.Source.ArchivePath != "" {
		text += fmt.Sprintf("  modify  %s\n", s.Source.ArchivePath)
	}
	for _, target := range s.Targets {
		if path, isFile := s.FileTargets[target]; isFile {
			text += fmt.Sprintf("  modify  %s\n", filepath.Dir(path))
		}
	}
	if s.Dashboard != nil && s.Dashboard.Certificate != "" {
		text += fmt.Sprintf("  read    %s\n", s.Dashboard.Certificate)
	}
	if s.ActiveDirectory != nil && s.ActiveDirectory.CAFile != "" {
		text += fmt.Sprintf("  read    %s\n", s.ActiveDirectory.CAFile)
	}
	return text
}

func serviceExitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
	if _, invalid := errors.AsType[config.Problems](err); invalid || errors.Is(err, errNoSection) {
		return 2
	}
	return 1
}
