// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"golang.org/x/term"

	"github.com/wielandtech-labs/enrollwright/internal/core"
	"github.com/wielandtech-labs/enrollwright/internal/secrets"
)

const (
	defaultSecrets = "secrets"
	// Far more than any key file needs.
	maxSecretSize = 64 << 10
)

const secretsUsage = `Usage: enrollwright secrets <command> [--secrets PATH]

Commands:
  set NAME      Store a credential, replacing any earlier one
  list          Print the names of the stored credentials, never their values
  delete NAME   Remove a credential

"set" asks for the value without showing it. For a key file, or a value from
another program, send it to standard input instead:
  enrollwright secrets set NAME < FILE
  Get-Content -Raw FILE | enrollwright secrets set NAME      (PowerShell)

  --secrets PATH           The folder of credentials (default "` + defaultSecrets + `" in the current folder)
  --service-account NAME   With "set" on Windows: also let this account read the
                           folder. Needed once
`

// runSecrets returns 0 if it worked, 1 if it didn't and 2 for wrong arguments.
// It never repeats an argument it doesn't understand, which could be a
// credential.
func runSecrets(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	wrongUsage := func() int {
		_, _ = fmt.Fprint(stderr, secretsUsage)
		return 2
	}
	if len(args) == 0 {
		return wrongUsage()
	}
	command := args[0]
	wantNames := 1
	switch command {
	case "set", "delete":
	case "list":
		wantNames = 0
	default:
		return wrongUsage()
	}

	flags := flag.NewFlagSet("secrets "+command, flag.ContinueOnError)
	flags.SetOutput(io.Discard) // its errors repeat the argument
	folder := flags.String("secrets", defaultSecrets, "")
	account := ""
	if command == "set" {
		flags.StringVar(&account, "service-account", "", "")
	}
	// Flags work on either side of NAME.
	var names []string
	for rest := args[1:]; ; {
		if err := flags.Parse(rest); err != nil {
			return wrongUsage()
		}
		if flags.NArg() == 0 {
			break
		}
		names = append(names, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if command == "set" && len(names) > 1 {
		_, _ = fmt.Fprintln(stderr, "enrollwright: give only the name. The value is asked for, so that it stays out of the command history. "+
			"If you just typed a credential, clear it from that history.")
		return 2
	}
	if len(names) != wantNames || *folder == "" {
		return wrongUsage()
	}

	err := func() error {
		s, err := secrets.Open(*folder)
		if err != nil {
			return err
		}
		switch command {
		case "set":
			return setSecret(s, names[0], account, stdin, stdout, stderr)
		case "delete":
			if err := s.Delete(names[0]); err != nil {
				return err
			}
			_, err = fmt.Fprintf(stdout, "Deleted %s from %s.\n", names[0], *folder)
			return err
		default:
			list, err := s.List()
			if err != nil {
				return err
			}
			if len(list) == 0 {
				_, err = fmt.Fprintf(stderr, "No credentials in %s.\n", *folder)
				return err
			}
			for _, name := range list {
				if _, err := fmt.Fprintln(stdout, name); err != nil {
					return err
				}
			}
			return nil
		}
	}()
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "enrollwright: %v\n", err)
		return 1
	}
	return 0
}

func setSecret(s *secrets.Store, name, account string, stdin io.Reader, stdout, stderr io.Writer) error {
	// Before asking for a value that could not be stored.
	if err := secrets.CheckName(name); err != nil {
		return err
	}
	if account != "" {
		if err := s.GrantRead(account); err != nil {
			return err
		}
	}
	value, err := readSecret(name, stdin, stderr)
	if err != nil {
		return err
	}
	if err := s.Set(name, value); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "Stored %s.\n", name)
	return err
}

// readSecret asks for the value if a person is typing, and otherwise reads all
// of stdin.
func readSecret(name string, stdin io.Reader, stderr io.Writer) (core.Secret, error) {
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		return promptTwice(name, stderr, func() ([]byte, error) { return readHidden(int(f.Fd())) })
	}
	data, err := io.ReadAll(io.LimitReader(stdin, maxSecretSize+1))
	if err != nil {
		return core.Secret{}, fmt.Errorf("read the value: %w", err)
	}
	if len(data) > maxSecretSize {
		return core.Secret{}, fmt.Errorf("the value is longer than %d KiB", maxSecretSize>>10)
	}
	return core.NewSecret(string(data)), nil
}

func promptTwice(name string, stderr io.Writer, read func() ([]byte, error)) (core.Secret, error) {
	var values [2]string
	for i, prompt := range []string{"Value for " + name + " (one line, not shown): ", "The same value again: "} {
		_, _ = fmt.Fprint(stderr, prompt)
		value, err := read()
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return core.Secret{}, fmt.Errorf("read the value: %w", err)
		}
		values[i] = string(value)
	}
	if values[0] != values[1] {
		return core.Secret{}, errors.New("the two values are different, so nothing was stored")
	}
	return core.NewSecret(values[0]), nil
}

// readHidden reads a line without showing it. Ctrl+C would otherwise leave the
// terminal hiding everything typed afterwards.
func readHidden(terminal int) ([]byte, error) {
	state, err := term.GetState(terminal)
	if err != nil {
		return nil, err
	}
	interrupt, done := make(chan os.Signal, 1), make(chan struct{})
	signal.Notify(interrupt, os.Interrupt)
	defer func() {
		signal.Stop(interrupt)
		close(done)
	}()
	go func() {
		select {
		case <-interrupt:
			_ = term.Restore(terminal, state)
			os.Exit(130)
		case <-done:
		}
	}()
	return term.ReadPassword(terminal)
}
