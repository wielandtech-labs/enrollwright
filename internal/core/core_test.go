// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestOnlyStandardLibrary(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), e.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			// Only paths outside the standard library start with a domain.
			first, _, _ := strings.Cut(path, "/")
			if strings.Contains(first, ".") || first == "C" {
				t.Errorf("%s imports %s", e.Name(), path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no files were checked")
	}
}

func TestChangeKinds(t *testing.T) {
	for _, k := range []ChangeKind{
		"create", "update", "move", "disable", "enable",
		"set_password", "add_group", "remove_group", "create_ou",
	} {
		if !k.Valid() {
			t.Errorf("%s is not valid", k)
		}
	}
	for _, k := range []ChangeKind{"", "delete", "Create"} {
		if k.Valid() {
			t.Errorf("%q is valid", k)
		}
	}
}

func TestCapabilities(t *testing.T) {
	c := Capabilities{Changes: []ChangeKind{ChangeCreate}}
	if !c.Supports(ChangeCreate) || c.Supports(ChangeCreateOU) {
		t.Error("Supports does not match the list")
	}
}

func TestFieldKeyIsSeparate(t *testing.T) {
	for _, key := range []string{
		KeyStudentNumber, KeyUsername, KeyEmail, KeyEnabled, KeyPlacement, KeyGroup,
	} {
		if FieldKey(key) == key {
			t.Errorf("a district field named %s hides the account's own", key)
		}
	}
}

func TestRetryableError(t *testing.T) {
	cause := errors.New("rate limited")
	err := fmt.Errorf("google: %w", &RetryableError{Err: cause, After: time.Minute})
	var retry *RetryableError
	if !errors.As(err, &retry) || retry.After != time.Minute {
		t.Errorf("errors.As did not find the wait in %v", err)
	}
	if !errors.Is(err, cause) {
		t.Error("the cause is lost")
	}
	if (&RetryableError{}).Error() == "" {
		t.Error("no message without a cause")
	}
}
