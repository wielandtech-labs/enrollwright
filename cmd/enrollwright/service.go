// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/wielandtech-labs/enrollwright/internal/config"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

const serviceUsage = `Usage: enrollwright service <command>

Runs "enrollwright serve" as a Windows service. Use a terminal that was opened with
"Run as administrator". On Linux, use systemd: see docs/background-service.md.

Commands:
  install --config PATH [--db PATH] [--secrets PATH] [--account NAME]
      Install the service, which then starts with Windows. It gives the service's
      account access to the credentials and to the folder of the database.
  start
      Start the service.
  stop
      Stop the service, after the change that it is making.
  remove
      Stop and remove the service. All data stays.

  --config PATH    The settings file, with a schedule section, a dashboard section
                   or both
  --db PATH        The database (default "` + defaultDatabase + `" in the current folder)
  --secrets PATH   The folder of credentials (default "` + defaultSecrets + `" in the current folder)
  --account NAME   A group managed service account, such as EXAMPLE\enrollwright$.
                   By default, the service gets an account of its own
`

// serviceFiles are the files that the service and the dashboard commands use.
type serviceFiles struct {
	settings, database, secrets string
}

type serviceOptions struct {
	command string
	files   serviceFiles
	account string
}

func runService(args []string, stdout, stderr io.Writer) int {
	opts, ok := parseService(args, stderr)
	if !ok {
		return 2
	}
	return serviceCommand(opts, stdout, stderr)
}

func parseService(args []string, stderr io.Writer) (opts serviceOptions, ok bool) {
	wrong := func() (serviceOptions, bool) {
		_, _ = fmt.Fprint(stderr, serviceUsage)
		return serviceOptions{}, false
	}
	if len(args) == 0 || !slices.Contains([]string{"install", "start", "stop", "remove"}, args[0]) {
		return wrong()
	}
	opts.command = args[0]
	flags := flag.NewFlagSet("service "+opts.command, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { _, _ = fmt.Fprint(stderr, serviceUsage) }
	if opts.command == "install" {
		flags.StringVar(&opts.files.settings, "config", "", "")
		flags.StringVar(&opts.files.database, "db", defaultDatabase, "")
		flags.StringVar(&opts.files.secrets, "secrets", defaultSecrets, "")
		flags.StringVar(&opts.account, "account", "", "")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return serviceOptions{}, false
	}
	if flags.NArg() > 0 || opts.command == "install" && (opts.files.settings == "" || opts.files.database == "" || opts.files.secrets == "") {
		return wrong()
	}
	return opts, true
}

// checkInstall finds the mistakes that would only show once the service starts. It
// returns full paths, because a service starts in a Windows folder.
func checkInstall(files serviceFiles, account, program string) (serviceFiles, *config.Settings, error) {
	fail := func(format string, args ...any) (serviceFiles, *config.Settings, error) {
		return serviceFiles{}, nil, fmt.Errorf(format, args...)
	}
	if account != "" && !strings.HasSuffix(account, "$") {
		return fail("--account takes only a managed service account, whose name ends with $. Any other account would need a password that someone has to keep up to date")
	}
	for _, path := range []*string{&files.settings, &files.database, &files.secrets} {
		full, err := filepath.Abs(*path)
		if err != nil {
			return serviceFiles{}, nil, err
		}
		*path = full
	}
	settings, err := config.Load(files.settings)
	if err != nil {
		return serviceFiles{}, nil, err
	}
	if settings.Dashboard == nil && settings.Schedule == nil {
		return fail("%s has neither a schedule nor a dashboard section, so there is nothing to do; %w", files.settings, errNoSection)
	}
	if relative := relativePaths(settings); len(relative) > 0 {
		return fail("the service needs full paths in the settings, such as 'D:\\enrollwright\\incoming'. These are not: %s", strings.Join(relative, ", "))
	}
	if _, err := os.Stat(files.database); err != nil {
		return fail("open the database: %w. To make one, run \"enrollwright import --create-db\"", err)
	}
	if _, err := secrets.Open(files.secrets); err != nil {
		return serviceFiles{}, nil, err
	}
	// The service may write to the database's folder. Whoever took over the service
	// could otherwise replace the program, which administrators run too.
	folder := filepath.Dir(files.database)
	if folder == filepath.Dir(folder) {
		return fail("the service gets access to the folder of the database, so that can't be a whole drive. Move %s to a folder of its own", files.database)
	}
	if inside(program, folder) {
		return fail("the service gets access to the folder of the database, so the program can't be in it too. Move %s to a folder of its own, such as D:\\enrollwright\\data", files.database)
	}
	return files, settings, nil
}

func inside(path, folder string) bool {
	relative, err := filepath.Rel(folder, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// relativePaths returns the settings with a path that depends on the current folder.
func relativePaths(s *config.Settings) []string {
	paths := map[string]string{"source.path": s.Source.Path, "source.archive_path": s.Source.ArchivePath}
	for target, path := range s.FileTargets {
		paths["file_targets."+string(target)] = path
	}
	if s.Dashboard != nil {
		paths["dashboard.certificate"] = s.Dashboard.Certificate
	}
	if s.ActiveDirectory != nil {
		paths["active_directory.ca_file"] = s.ActiveDirectory.CAFile
	}
	var found []string
	for key, path := range paths {
		if path != "" && !filepath.IsAbs(path) {
			found = append(found, key)
		}
	}
	slices.Sort(found)
	return found
}
