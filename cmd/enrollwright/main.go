// SPDX-License-Identifier: AGPL-3.0-or-later

// Command enrollwright keeps student accounts in step with a school district's
// student information system.
package main

import (
	"fmt"
	"io"
	"os"
)

const usage = `Usage: enrollwright <command>

Commands:
  account allow-new STUDENT_NUMBER --target NAME --reason TEXT --config PATH
                               Let a student get a new account after theirs was
                               deleted by hand
  account grad-year STUDENT_NUMBER --set YEAR --reason TEXT --config PATH
                               Correct the graduation year that is kept for a student
  adopt scan --out FILE --config PATH
                               Look for accounts that students already have, and
                               write the matches to a file for you to decide
  adopt apply FILE --config PATH
                               Link the accounts that you accepted in that file
  apply PLAN_ID --config PATH  Carry out a saved plan, or go on with one that was
                               cut off
  audit search                 Show who changed an account, when and why
  audit verify                 Check that nobody edited the audit log
  audit new-key --reason TEXT  Go on after the audit log's key was lost
  config init --sis powerschool --config PATH
                               Write a commented settings file to fill in (experimental)
  config check --config PATH   Check a settings file and print every problem
  db backup BACKUP             Copy the database, even while it is in use
  devdata --out DIR            Write made-up student exports for development and tests
  doctor --config PATH         Check settings, credentials, folders, directories and
                               the mail server, and say how to fix each problem
  hold add STUDENT_NUMBER --until DATE --reason TEXT --config PATH
                               Keep a student's accounts from being disabled
  hold list --config PATH      List the holds
  hold remove STUDENT_NUMBER --reason TEXT --config PATH
                               End a hold now
  import --config PATH         Read the SIS export and save its students
  import accept ID --reason TEXT --config PATH
                               Import an export that was rejected for having too
                               few active students
  passwords export --school CODE --out FILE --config PATH
                               Write a page with a school's first passwords, to print
  passwords reset --student-number N --config PATH
                               Give a student a new password everywhere, and show it once
  passwords retry --config PATH
                               Finish the resets that did not reach every directory
  passwords status --config PATH
                               List the students whose passwords may differ
  plan create --config PATH    Save what a run would change, to approve and apply
  plan list --config PATH      List the saved plans
  plan show ID --config PATH   Show one plan
  plan approve ID --reason TEXT --config PATH
                               Approve a plan that is over a limit
  plan reject ID --config PATH
                               Reject a plan that has not started
  preview --config PATH        Show what a run would change, without changing any
                               account
  rehearse --plan ID --config PATH
                               Compare a plan with what staff did by hand
  rollover preview --config PATH
                               Save a plan for the yearly change of grades
  rollover approve ID --reason TEXT --config PATH
                               Approve that plan
  rollover apply ID --config PATH
                               Carry out that plan, or go on with it
  rollover finish --reason TEXT --config PATH
                               End a rollover that can't be done in full
  rollover status --config PATH
                               Explain how far the yearly change of grades is
  rules test --config PATH --student-number N
                               Show what the templates give for one student
  secrets set NAME             Store a credential for a directory
  secrets list                 Print the names of the stored credentials
  secrets delete NAME          Remove a stored credential
  serve --config PATH          Run on the schedule and serve the dashboard, until
                               it is stopped
  service install --config PATH
                               Do that as a Windows service
  service start|stop|remove    Control the Windows service
  target list --config PATH    Show which directories may be changed
  target enable NAME --config PATH
                               Let runs change a directory
  target disable NAME --config PATH
                               Stop runs from changing a directory
  version                      Print the version, commit and build date
  web local-login --config PATH
                               Make an emergency link to the dashboard
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run carries out one command and returns the process exit code.
func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		if _, err := fmt.Fprint(stdout, currentBuild()); err != nil {
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "account" {
		return runAccount(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "adopt" {
		return runAdopt(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "apply" {
		return runApply(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "target" {
		return runTarget(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "audit" {
		return runAudit(args[1:], stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "config" && args[1] == "check" {
		return configCheck(args[2:], stdout, stderr)
	}
	if len(args) >= 2 && args[0] == "config" && args[1] == "init" {
		return configInit(args[2:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "db" {
		return runDB(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "devdata" {
		return runDevdata(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "doctor" {
		return runDoctor(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "hold" {
		return runHold(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "import" {
		return runImport(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "passwords" {
		return runPasswords(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "plan" {
		return runPlan(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "preview" {
		return runPreview(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "rehearse" {
		return runRehearse(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "rollover" {
		return runRollover(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "rules" {
		return runRules(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "secrets" {
		return runSecrets(args[1:], os.Stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "serve" {
		return runServe(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "service" {
		return runService(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "web" {
		return runWeb(args[1:], stdout, stderr)
	}
	// Nothing useful can be done if writing to stderr fails.
	_, _ = fmt.Fprint(stderr, usage)
	return 2
}
