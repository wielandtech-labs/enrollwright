// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/devdata"
)

type devdataOptions struct {
	students int
	seed     uint64
	out      string
	format   devdata.Format
	timeline bool
	fault    devdata.Fault
}

// runDevdata writes made-up exports and returns the process exit code.
func runDevdata(args []string, stdout, stderr io.Writer) int {
	opts, err := parseDevdata(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2 // parseDevdata has said why
	}
	summary, err := writeDevdata(opts)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "enrollwright devdata:", err)
		return 1
	}
	if _, err := fmt.Fprintln(stdout, summary); err != nil {
		return 1
	}
	return 0
}

// parseDevdata prints any problem to stderr, as the flag package does.
func parseDevdata(args []string, stderr io.Writer) (devdataOptions, error) {
	var opts devdataOptions
	var format, version, fault string
	var faults []string
	for _, f := range devdata.Faults() {
		faults = append(faults, string(f))
	}

	flags := flag.NewFlagSet("enrollwright devdata", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.IntVar(&opts.students, "students", 500, fmt.Sprintf("number of students, from %d to %d", devdata.MinStudents, devdata.MaxStudents))
	flags.Uint64Var(&opts.seed, "seed", 1, "the same seed always gives the same files")
	flags.StringVar(&opts.out, "out", "", "folder to write to; it must be empty or not exist yet (required)")
	flags.StringVar(&format, "format", "mapped", "mapped, oneroster or powerschool")
	flags.StringVar(&version, "oneroster-version", "1.1", "1.1 or 1.2")
	flags.BoolVar(&opts.timeline, "timeline", false, "write one dated folder for each day of a school year")
	flags.StringVar(&fault, "fault", "", "write a broken export: "+strings.Join(faults, ", "))
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	given := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { given[f.Name] = true })

	fail := func(problem string) (devdataOptions, error) {
		_, _ = fmt.Fprintln(stderr, "enrollwright devdata:", problem)
		return opts, errors.New(problem)
	}
	if flags.NArg() > 0 {
		return fail("unexpected argument: " + flags.Arg(0))
	}
	if opts.out == "" {
		return fail("--out is required")
	}
	if opts.students < devdata.MinStudents || opts.students > devdata.MaxStudents {
		return fail(fmt.Sprintf("--students must be from %d to %d", devdata.MinStudents, devdata.MaxStudents))
	}
	if format != "oneroster" && given["oneroster-version"] {
		return fail("--oneroster-version needs --format oneroster")
	}
	switch {
	case format == "mapped":
		opts.format = devdata.FormatMapped
	case format == "powerschool":
		opts.format = devdata.FormatPowerSchool
	case format == "oneroster" && version == "1.1":
		opts.format = devdata.FormatOneRoster11
	case format == "oneroster" && version == "1.2":
		opts.format = devdata.FormatOneRoster12
	case format == "oneroster":
		return fail("--oneroster-version must be 1.1 or 1.2")
	default:
		return fail("--format must be mapped, oneroster or powerschool")
	}
	if given["fault"] {
		if !slices.Contains(faults, fault) {
			return fail("--fault must be one of: " + strings.Join(faults, ", "))
		}
		if opts.timeline {
			return fail("--fault can't be used with --timeline")
		}
		opts.fault = devdata.Fault(fault)
	}
	return opts, nil
}

func writeDevdata(opts devdataOptions) (string, error) {
	if err := requireEmpty(opts.out); err != nil {
		return "", err
	}
	if !opts.timeline {
		students, err := devdata.Students(opts.students, opts.seed)
		if err != nil {
			return "", err
		}
		if err := writeExport(opts.out, students, opts); err != nil {
			return "", err
		}
		return "Wrote one export to " + opts.out, nil
	}

	days, err := devdata.Timeline(opts.students, opts.seed)
	if err != nil {
		return "", err
	}
	count := 0
	for day, students := range days {
		if err := writeExport(filepath.Join(opts.out, day.Format(time.DateOnly)), students, opts); err != nil {
			return "", err
		}
		count++
	}
	return fmt.Sprintf("Wrote %d daily exports to %s", count, opts.out), nil
}

// requireEmpty protects real files, such as an export or a settings file, from
// being overwritten or mixed with made-up ones.
func requireEmpty(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s is not empty; choose another folder", dir)
	}
	return nil
}

func writeExport(dir string, students []core.Student, opts devdataOptions) error {
	files, err := devdata.Export(students, opts.format, opts.fault)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, f.Name), f.Data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
