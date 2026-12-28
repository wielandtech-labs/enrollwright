// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/wielandtech-labs/enrollwright/internal/config"
)

// configCheck returns 0 for valid settings, 2 for invalid ones or wrong
// arguments, and 1 if the file can't be read.
func configCheck(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config check", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("config", "", "")
	if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}

	settings, err := config.Load(*path)
	var problems config.Problems
	switch {
	case errors.As(err, &problems):
		_, _ = fmt.Fprintln(stderr, problems)
		return 2
	case err != nil:
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	if _, err := fmt.Fprintf(stdout, "%s: settings are valid\n", *path); err != nil {
		return 1
	}
	printWarnings(settings, stderr)
	if settings.Source.Preset() != "" {
		_, _ = fmt.Fprintln(stderr, config.ExperimentalNotice)
	}
	return 0
}

// configInit writes a commented settings file for one SIS. It returns 0 if the
// file was written, 2 for wrong arguments, and 1 if it can't be written, such as
// when there already is one.
func configInit(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("config init", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	sis := flags.String("sis", "", "")
	path := flags.String("config", "", "")
	if err := flags.Parse(args); err != nil || *path == "" || flags.NArg() > 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}
	text, found := config.Template(config.PresetName(*sis))
	if !found {
		_, _ = fmt.Fprintf(stderr, "enrollwright: --sis must be %s\n", config.PresetPowerSchool)
		return 2
	}

	if err := writeNew(*path, text); err != nil {
		if errors.Is(err, fs.ErrExist) {
			err = fmt.Errorf("%s already exists, and was not changed", *path)
		}
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		return 1
	}
	_, err := fmt.Fprintf(stdout, "Wrote %s. %s\nFill in the settings that have no value, then run: enrollwright config check --config PATH\n",
		*path, config.ExperimentalNotice)
	if err != nil {
		return 1
	}
	return 0
}

// writeNew never replaces a file.
func writeNew(path string, text []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(text)
	if err = errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, os.Remove(path)) // not a whole file
	}
	return nil
}
