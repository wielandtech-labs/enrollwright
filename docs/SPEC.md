# Enrollwright: spec and roadmap

Version of Dec 22, 2026

## Summary

Enrollwright creates, updates and disables student accounts in Active Directory (AD), Microsoft Entra ID and Google Workspace from a scheduled export of the student information system (SIS). It runs on a server inside the district. Student data goes only to the district’s own Microsoft and Google tenants. The name joins enrollment with “wright”, a builder.

| Topic | Decision | Reason |
| --- | --- | --- |
| Source of truth | SIS export files first, starting with PowerSchool; direct SIS APIs later | Every district can schedule a file; API access varies by vendor and contract |
| How changes happen | Each run builds a plan, checks it against limits, then applies it | A bad export must not be able to disable a whole district |
| Password sync | Google’s Password Sync tool, or single sign-on; not LDAP | AD never reveals a password over LDAP |
| Year rollover | A separate, approved run in a window that opens July 1 | Thousands of accounts change at once, and the SIS may roll over on another day |
| Hosting | On premises first; a hosted dashboard without student data later | Keeps student records and admin credentials inside the district |
| First release | Students only | Staff records often live in an HR system with different rules |

## Goals and scope

A district technician should be able to install Enrollwright, point it at an export, and see exactly what it would change before it changes anything.

**In scope for version 1.0**

- Create accounts when a student first appears as active in the SIS.
- Set usernames, emails, passwords, fields, organizational units (OUs) and groups from district rules.
- Disable accounts at once or after a delay, with a separate delay for graduates.
- Run the yearly grade change, by grade or by cohort.
- Keep AD and Google passwords the same, using the routes under Password sync.

**Out of scope for version 1.0**

- Staff accounts, class rosters, and writing back to the SIS.
- Deleting accounts. Enrollwright disables them; people delete them.
- Acting as a single sign-on provider.

### Supported district setups

| Setup | Enrollwright writes to | Password route |
| --- | --- | --- |
| AD synced to Entra, plus Google | AD and Google | Google Password Sync, or single sign-on |
| Entra only, plus Google | Entra and Google | Single sign-on, or the Enrollwright reset page |
| AD only, plus Google | AD and Google | Google Password Sync |
| Google only | Google | None needed |

In the first setup Enrollwright must write to AD, not Entra. Users synced from AD are [read-only in the cloud](https://learn.microsoft.com/en-us/entra/identity/hybrid/how-to-user-source-of-authority-configure), so direct writes fail. Enrollwright detects this and refuses to use the Entra connector for those users.

### Similar projects

Enrollwright is a new project, but two open projects overlap with it.

- [Chalk](https://awesome.ecosyste.ms/projects/github.com%2Fusechalk%2Fchalk) is the closest match. It is self-hosted, licensed under the AGPL, and lists PowerSchool, Infinite Campus and Skyward import, AD and Google provisioning, and single sign-on. It was about four months old when that listing was last updated, and the listing mentions neither Entra nor password sync.
- [IDBridge](https://www.powershellgallery.com/packages/IDBridge/26.7.13.2) is a PowerShell module that provisions AD and Google from Skyward, Infinite Campus or a Google Sheet.

Enrollwright sets out to add Entra support, a plan people review before anything changes, and a full rollover workflow. Neither project has been tested against that list.

## Architecture

Every run follows the same five steps. The first four only read, so a preview is the real run stopped before step 5.

```mermaid
flowchart TD
  SIS[Student information system] -->|scheduled export files| I[1. Import]
  I --> RU[2. Rules] --> P[3. Plan] --> C[4. Check] --> A[5. Apply]
  T[Technician approves] --> C
  A -->|encrypted LDAP| AD[Active Directory]
  A -->|Directory API| G[Google Workspace]
  A -->|Microsoft Graph, Entra-only districts| E[Microsoft Entra ID]
  AD -->|Google Password Sync| G
  AD -->|Entra Connect| E
```

Three design rules follow from this.

- **The plan is saved.** What a technician approves is exactly what gets applied, and it expires after 24 hours.
- **Runs are repeatable.** Running twice on the same export changes nothing the second time.
- **Connectors are small.** Each target only lists accounts and OUs, reports what it supports and applies one change. All decisions live in the shared engine, which can be tested without a real directory.

A connector that can create OUs must also list the ones that exist, including empty ones, so that a plan creates only what is missing. Each change creates one OU and fails if the parent OU is missing. A new school and its first grade are therefore two changes, and a preview shows both.

### Plans

A plan is the ordered list of changes for one run, across every target, plus the review items. Accounts are matched by student number only. The same input always gives the same plan.

Changes run in this order, so that each one finds what it needs:

1. Create OUs, parents first
2. Create accounts
3. Update the email and fields
4. Move accounts
5. Add to groups, then remove from groups
6. Set new passwords
7. Enable accounts
8. Disable accounts, then remove them from groups, then move them to the holding OU

- Each change holds the values before and after, a reason in plain language, and the version of the account it was based on. Plans hold student names, because names are among the values. Reasons and review items don’t, except that `missing_group` repeats a group’s name, which contains a student’s name if its template uses one.
- Plans hold no passwords. A [first password](#first-passwords) is filled in when the change is applied.
- A new password comes before the enable, so that a returning student’s old password never works on an open account.
- A student is removed only from groups whose exact name the settings give for a student ever imported, or gave in an earlier run. A run counts once its plan starts, or if there was nothing to change, so a rejected plan with a wrong group name has no effect. A group such as `students-council`, made by staff, is left alone even if a template is `students-{{ .School }}`.
- An account is disabled before it leaves its groups and OU. If one of the later steps fails, the account is off already, and the next plan has the rest.
- Only accounts that Enrollwright turned off, or created turned off, are turned on again. This is tracked for each target. Staff may have suspended the others on purpose, so they are not changed at all, and don’t go to the holding OU either. If staff turned such an account on again, it no longer counts as turned off by Enrollwright, starting with the first plan made more than an hour after it was turned off.
- Enrollwright never creates groups. If a target can list its groups and a wanted one is missing, the plan leaves out adding students to it and reports it once. Everything else for those students goes ahead. The next plan after someone creates the group adds them.
- Some groups can’t be changed at all, such as a [dynamic group in Entra](entra-setup.md#5-fill-in-the-settings). If the settings put a student in one, there is no preview or plan. The error names the group, unless its name can contain a student’s, and says what is wrong. The connector refuses such a change too.
- OU, group and user names that differ only in letter case count as the same.

These review items come from comparing with the directory. Those under [Usernames](#usernames) and [Account contents](#account-contents) are repeated in the plan.

| Review item | Meaning |
| --- | --- |
| `duplicate_accounts` | Several accounts in one target have the same student number. Nothing is changed for the student in any target, not even a disable, until a person fixes it |
| `account_disabled` | The student should have an active account, but it is off, and Enrollwright did not turn it off, so it doesn’t turn it on |
| `protected_account` | The account needs changes, but has an admin role or is managed by another system. An Entra account that AD syncs is not reported if the student has an AD account that Enrollwright manages |
| `missing_group` | A group that students should be added to doesn’t exist. One item for each group and target, with the number of students. Only for a target that can list its groups |
| `unknown_student` | An account has a student number that was never imported |
| `unlinked_accounts` | How many accounts in a target have no student number, such as those of staff. One item for each target |

### Preview command

`enrollwright preview --config PATH [--db PATH] [--secrets PATH]` shows what a run would change now. It imports the export, applies the rules, makes a plan and checks it. The code that does this can’t write to a directory, so no account changes. A preview doesn’t save the usernames it proposes either.

- **Import:** the export is imported as `enrollwright import` does it, so the students are saved and the file is deleted or archived. If there is no new export, the preview uses the last import and says when that was. A rejected export stops the preview. `--create-db` is for the first import.
- **Summary:** the number of changes of each kind for each target and school, the review items, the limits that the plan is over, how many students have accounts due to be disabled later, and how many active students are missing from the last import. `--details` lists each of them.
- **Files:** `--format json --out FILE` or `--format csv --out FILE` also writes every change to a file. It never replaces one. In a CSV file, a cell that a spreadsheet could run as a formula starts with `'`.
- **Names:** the output has student numbers. Usernames, email addresses and name fields are named, but their values are left out. OUs and groups are shown, unless a template for them uses a name, the username or an extra column. The OU that an account is in now is shown as the directory has it. `--show-names` shows everything and prints a privacy reminder.
- **School year:** a missing [graduation year](#graduation-year) is worked out from the date of the last import, because the grades are from then. If that date doesn’t settle the school year, and the SIS hasn’t [clearly moved](#when-the-sis-has-moved) either, students who need that year [wait](#graduation-year), and a warning says how many. To go on with them, add `--school-year 2027`, the year it ends in. If the school year is settled and the option says something else, the option is used, with a warning.
- **Waiting for the rollover:** in summer, the preview counts the changes that [wait for the rollover](#what-waits). They aren’t part of the plan. `plan create` shows them too, but doesn’t save them.
- **Who is disabled:** see [Account lifecycle](#account-lifecycle). The students who are due to be disabled later are saved with their dates, for the [dashboard](#dashboard-pages). So are the review items, even if there is nothing to change and no plan is saved. Each preview or run replaces those of the one before.
- **Targets:** [Active Directory](active-directory-setup.md), [Entra](entra-setup.md), [Google](#google-workspace), or a CSV file under [`file_targets`](#testing-with-flat-files). `--secrets` names the folder with the credentials.
- **Domain controller:** for AD, a preview reads the controller that the last plan used. If that one can’t be reached, it reads another and prints a warning, because the other may not have the latest changes yet.

| Exit code | Meaning |
| --- | --- |
| 0 | Nothing to change. There can still be review items |
| 10 | Changes are ready |
| 11 | The changes need approval, because they are over a limit |
| 2 | The export, settings or arguments were rejected, or a group can’t be changed |
| 1 | Any other error |

[The quickstart](quickstart.md) goes from made-up students to a preview.

### Saved plans

`enrollwright plan create --config PATH [--db PATH] [--secrets PATH]` does what a preview does, then saves the plan. [Applying a plan](#applying-a-plan) carries it out.

| Command | What it does |
| --- | --- |
| `plan create` | Saves a plan, with the [usernames](#usernames) of the accounts it creates. Takes `--create-db`, `--details`, `--show-names` and `--school-year`, and has the exit codes of a preview |
| `plan list` | Lists every plan, newest first |
| `plan show ID` | Shows one plan. `--details` and `--show-names` work as in a preview |
| `plan approve ID --reason TEXT` | Approves a plan that is over a limit |
| `plan reject ID [--reason TEXT]` | Rejects a plan that has not started |

- **Usernames are permanent.** They stay saved even if the plan is rejected or expires. Check new templates with a preview first.
- **Rollover plans** always need approval, and have [their own commands](#running-the-rollover). While one is approved or started, no other plan is made.
- **What is saved:** the changes that passed the [refusals](#limits-on-every-run), the review items, the limits that the plan is over, the import, and a hash of the settings. If there is nothing to change, no plan is saved.
- **School year:** if `--school-year` contradicts the date of the import, or a SIS that has [clearly moved](#when-the-sis-has-moved), no plan is saved, because a wrong year could end up in permanent usernames.
- **Approval:** the person who approved or rejected a plan is saved with it and in the [audit log](#audit-log), with the reason. The person who made a plan may also approve it. On the command line, the person is the operating system user. On the [dashboard](#dashboard-pages), it is the sign-in name.

| State | Meaning | Can become |
| --- | --- | --- |
| `ready` | May be applied | `applying`, `rejected`, `expired` |
| `needs_approval` | Over a limit, or for the [rollover](#running-the-rollover) | `approved`, `rejected`, `expired` |
| `approved` | May be applied | `applying`, `rejected`, `expired` |
| `applying` | Started. If nothing is running, it was cut off | `applied`, `partial`, `expired`, or `applying` again |
| `partial` | Not all of it was done | `applying`, `expired` |
| `applied`, `rejected`, `expired` | Final | |

A plan can no longer be approved, started or resumed when:

- **It is 24 hours old**, counted from when it was made. Approval doesn’t extend that. A run that is already going may finish.
- **A newer import was saved**, even by a preview. An export that is the same as the last one doesn’t count.
- **The settings changed.** Comments, layout and the `dashboard` and `alerts` sections don’t count.
- **A newer plan was made.** If it would have the same changes and limits as a plan that hasn’t started, that one is kept instead, with its approval, if it has enough time left: 12 hours, or 4 hours if it is approved. Otherwise the new plan replaces it, so that a daily run never reports a plan that is about to expire.

This holds for a plan that was cut off too. A new plan compares with the directory as it is, so it has only what is left to do. It may need approval again.

**An approval never carries over** to another plan, even one with the same changes. When a plan that a person approved is replaced, for whatever reason, the output of `plan create`, `rollover preview`, the service and the dashboard names it. If the new plan needs approval, they say that it needs its own.

**Edits:** codes (HMAC-SHA256) cover every column of a saved plan, including its state and who approved it. A plan that was edited in the database can’t be approved or applied. The key is derived from the [audit key](#credentials), so after `audit new-key` earlier plans can’t be used. The codes don’t stop someone who has the audit key, and can’t show that an older copy of the plan’s row was put back. The audit log still has the decisions made since.

### Applying a plan

`enrollwright apply PLAN_ID --config PATH [--db PATH] [--secrets PATH]` carries out a plan that is `ready` or `approved`. For one that is `applying` or `partial`, it goes on with what is left.

**Targets start turned off.** A person turns on each one with `enrollwright target enable NAME`, after looking at some previews. `target disable NAME` turns it off again, and `target list` shows them. `target check NAME` tests the sign-in to a real directory and names each permission or role that is missing. They take the same options as `apply`. The audit log records who turned a target on or off. A target that was a CSV file when it was turned on doesn’t count as on once it is a real directory, and neither does a test tenant’s once the settings name the real one.

1. The plan must still be [usable](#saved-plans). If every target with changes left is off, nothing happens.
2. The [limits and refusals](#limits-on-every-run) are checked again, with the accounts as they are now. If the changes need approval and the plan has none, nothing is changed and the plan stays as it was. Make a new plan and approve that one.
3. The changes are made in order, each with two events in the audit log. What was made is saved after each change.

- **Targets that are off** are left out, and the plan ends as `partial`. Turn them on and apply the plan again for the rest.
- **Holds** are read again. If a student was put on [hold](#account-lifecycle) after the plan was made, the disable is left out, the account keeps its OU and groups, and the plan ends as `partial`. The rest of the plan and its approval stay valid.
- **When a change fails,** the later changes to the same account are left out. Everything else goes on, including changes for the same student in other targets. If an OU can’t be created, the accounts that need it are left out too.
- **If an account changed after the plan was made,** its change is not made. Applying the plan again doesn’t help, so make a new plan.
- **Temporary errors and rate limits:** a change is tried up to 6 times. The wait is about a second at first, doubles each time up to a minute, and has a random part. If the directory says how long to wait, that is followed up to 10 minutes. If it asks for more, the change has failed.
- **Many failures:** the run stops after `limits.stop_after_failures` failed changes in a row, whatever the reason. Changes that are only left out don’t count.
- **The plan no longer fits:** if a connector finds that the directory can't be compared with the plan any more, the run stops at once, in every target. Make a new plan.
- **Active Directory:** a plan is applied on the domain controller that it was read from, because the others get changes only after a delay. The plan saves the controller’s name and the ID of its database. If the settings name another controller, or the database was restored from a backup, the plan no longer fits. If the controller can’t be reached, that is a temporary error, and no other one is used. `plan create` also stays with the controller of the last plan, and stops if it can’t be reached.
- **Stopping:** Ctrl+C lets the current change finish. If the program is killed or the server restarts, apply the plan again. A change whose result was lost is sent again, and the connector finds that it was already made. A create is sent again only if the student’s account has every value that the create sets. Otherwise it is refused.
- **Accounts made halfway:** in AD, an account is made turned off, then gets its password, and is turned on last. If that is cut off, the account stays off. Applying the same plan again finishes it, but only if the audit log shows that this plan began it and every other value is right. A new plan can finish it too: it sets a first password and turns the account on. It does so only if the audit log shows that Enrollwright began the account and never finished it, and if it is still off with the same username and email. Only the first `plan create` after that does so. If the account is off later on, it counts as turned off by a person, who has to look at it.
- **New accounts** need a finished [scan for existing accounts](#adopting-existing-accounts) in their target. Before the first change, `apply` looks for matches again, so a student whose account was made by hand after the plan gets no second one.
- **First passwords** are filled in at this point. See [First passwords](#first-passwords).
- **Accounts turned off by Enrollwright** are remembered for each target, because only those are turned on again when the student is active. If a person turned the account off after the plan was made, it isn’t one of them, and the plan leaves its OU and groups as they are.
- **Edits:** the saved progress has codes like those of the plan. If it was edited in the database, the plan can’t go on.

The output uses student numbers and gives reasons in Enrollwright’s own words. `--show-names` adds the directory’s own error messages, which can contain names.

| Exit code | Meaning |
| --- | --- |
| 0 | Every change of the plan is made |
| 11 | The plan needs approval |
| 12 | Some changes were not made. Applying the plan again tries them again |
| 2 | The settings or arguments were rejected |
| 1 | Any other error. If it happened during the run, applying the plan again goes on |

There is no automatic rollback. The audit log holds the old OU, status and groups for undoing a change by hand.

### Background service

`enrollwright serve --config PATH [--db PATH] [--secrets PATH]` runs until it is stopped. It starts runs on a schedule, serves the [dashboard](#dashboard-sign-in) and the runs that people start there, or both, depending on which of the two sections the settings have. With neither, it refuses to start. [The setup guide](background-service.md) covers Windows and Linux.

```yaml
schedule:
  times: ['05:30', '13:00']    # in the district's time zone
  on_new_export: true          # also run when an export arrives
  auto_apply: false            # true applies plans that need no approval
```

A run imports the export and makes a plan, with the same code and limits as `import` and `plan create`.

- **Before any target is turned on,** a run only imports and previews. It saves no plan, because a saved plan makes its usernames permanent, and the templates may still change.
- **Applying:** with `auto_apply: true`, a run applies its plan if the plan is `ready`. A plan that needs approval is never applied by the service by itself, not even after a person approved it. A person applies it on the [dashboard](#starting-runs-on-the-dashboard) or with `enrollwright apply`. The limits are checked again when the plan is applied, as always.
- **Waiting plans:** a run that leaves a plan for a person says until when it can be used. If the export doesn’t change, the next run keeps that plan only while it has [enough time left](#saved-plans).
- **Password resets** that didn’t reach every account are [tried again](#password-resets) at the start of each run, whatever `auto_apply` says, because a person asked for them. Nothing is tried until a target is turned on. The messages only count them.
- **One run at a time:** a run takes the [database lock](#database-file). If another command has it, the run waits and tries again each minute.
- **During a rollover:** while [a rollover plan](#year-rollover) is approved or started, a run that is due waits and says so. It starts once the rollover is done or its plan has expired.
- **Clock changes:** each time in the list runs once on each day of the district’s calendar. When clocks go forward over a time, its run starts right after the change. When they go back, the second pass through the same hour starts nothing.
- **After downtime,** one run makes up for all that were missed. The first start ever makes up for nothing, and neither does a time that had passed already when it was added to the settings.
- **New exports:** the service looks at the export folder each minute, and starts once the files have stopped changing. It doesn’t try the same files twice by itself, unless it is restarted. The next fixed time does try them again.
- **Failed runs** are not repeated until the next time or the next export. [Alerts](#alerts) tell people about them.
- **Settings** are read again before each run. If they have a mistake, runs fail with a message until it is corrected. Only changes to the `dashboard` section other than its roles need a restart. Changing the schedule doesn’t make saved plans unusable.
- **Stopping** lets the current change finish, for up to five minutes. The plan stays `applying` or `partial`, so it can go on.
- **After a stop or a crash during a run,** the service goes on with the plan that it was applying when it starts again. It does so only if `auto_apply` is still on, the plan is still usable and it never needed approval. Any other plan waits for a person, and so does a run that a person started or stopped.
- **A run that a crash cut off** is marked as `interrupted` when the service starts again. Its end is unknown.
- **Credentials** that others can read stop the service when it starts, and make a run fail later.

The service writes its messages to the Windows event log, or to the journal on Linux. They have numbers of changes, reasons and commands to run next, but never a student’s name or number. The database keeps the time, reason and outcome of each run, and the changes it did not make. The audit log and the plans name `enrollwright service (ACCOUNT)` as the person, or the person who started the run on the dashboard.

`enrollwright service install --config PATH [--db PATH] [--secrets PATH] [--account NAME]` makes it a Windows service that starts with Windows, and `service start`, `service stop` and `service remove` control it. They need an administrator.

- **Account:** the service runs as `NT SERVICE\Enrollwright`, which exists only for it, has no password and is not an administrator. `--account` takes a group managed service account instead, which can reach folders on other servers. An account with a password is refused.
- **Access:** `install` lets that account read the credentials and change files in the database’s folder. It lists the other folders that the account needs, for a person to allow. The program can’t be in the database’s folder, because the service could then replace a program that administrators run.
- **Crashes:** Windows starts the service again after 1, 5 and then 15 minutes.
- **`remove`** deletes no data.

On Linux, `packaging/systemd/enrollwright.service` does the same with a user of its own.

### Alerts

With an `alerts` section, the [background service](#background-service) tells people about problems by email, with a signed webhook, or both.

```yaml
alerts:
  email:
    server: smtp-relay.gmail.com:587
    from: enrollwright@example.org
    to: [it@example.org]
  webhook: https://example.org/hooks/enrollwright
  no_export_hours: 36
  export_days: [mon, tue, wed, thu, fri]
  expires:
    dashboard-client-secret: 2028-06-30
```

| Key in `alerts` | If left out | Allowed |
| --- | --- | --- |
| `email`, `webhook` | One of them is required | |
| `email.server` | Required for email | A mail server, with a port if it isn’t 587. Port 465 starts with TLS. On every other port the server must offer STARTTLS |
| `email.from` | Required for email | One email address |
| `email.to` | Required for email | One or more email addresses |
| `email.username` | No sign-in | The user name for the mail server. Its password is stored as `smtp-password`. There is no OAuth |
| `webhook` | No webhook | An address that starts with `https://`. The key to sign with is stored as `alert-webhook-secret` |
| `no_export_hours` | `36` | 1 to 336 |
| `export_days` | Every day | A list of `sun`, `mon`, `tue`, `wed`, `thu`, `fri` and `sat`. Hours on other days don’t count toward `no_export_hours` |
| `expires` | None | The last day of a credential whose date Enrollwright can’t read: `active-directory-password`, `alert-webhook-secret`, `dashboard-client-secret`, `google-service-account` or `smtp-password`, with a date such as `2028-06-30` |

| Problem | When it is over | Repeated |
| --- | --- | --- |
| `run_failed`: the newest run that shows whether runs work failed | A run doesn’t fail | Daily |
| `run_partial`: that run did not make all of its changes | A run does | Daily |
| `run_blocked`: for an hour, no run could start, or the settings have a mistake | Runs can start | Daily |
| `export_rejected`: the last export was refused | An export is imported | Daily |
| `no_export`: nothing arrived for `no_export_hours` | An export arrives | Daily |
| `plan_needs_approval`: a plan waits for a person, or expired without one | Someone decides, or there is a newer plan or run that needs no approval | Daily |
| `rollover_ready`: the [rollover](#year-rollover) can be approved | It is approved or the window closes | Weekly, and daily in its last 7 days |
| `rollover_missed`: the window closed without approval | The rollover is done or ended | Daily |
| `credential_expires`: a credential expires within 30 days, or has expired | There is a new one | Weekly, and daily from 7 days before |
| `password_reset_limit`: someone reached the [limit on resets](#help-desk-page) | Not reported | Never |

- **No student data:** a message has kinds of problem, counts, dates, plan numbers and links to the dashboard. It never has a name, a username, a student number, a password or the text of an error.
- **At most one alert a day for each problem.** Problems found together share a message. When a problem is over, one message says so. If it comes back within a day, the next alert waits until a day after the last one. What was sent is saved, so a restart repeats nothing.
- **New exports:** an export counts when its files arrive, even if it is rejected or the same as before.
- **Runs come first.** Alerts are sent beside the runs, so a slow or broken mail server can’t hold one up. An alert that can’t be sent is tried again after 5 minutes, then less often, down to once an hour. Until one arrives, the home page and the messages of the service say so. If it is not clear whether an alert arrived, it is not sent again, because two are worse than a day’s wait.
- **Commands** that someone runs by hand raise no alert about themselves, because that person sees the result. A plan that they leave for approval does.
- **During a rollover,** runs that wait for an approved rollover raise no alert.
- **Expiry dates** of the Entra certificate and the dashboard’s certificate are read from them. The alert also comes while the dashboard still uses an old certificate and needs a restart.
- **The `alerts` section** is read each minute, so changing it needs no restart. It doesn’t make saved plans unusable.
- **If the service itself is down,** it can’t send anything. Let a monitoring tool ask for [`/healthz`](#health-checks).

The webhook gets a `POST` with JSON, signed as [Standard Webhooks](https://www.standardwebhooks.com) describes: the headers `webhook-id`, `webhook-timestamp` and `webhook-signature`, with a key of 24 to 64 random bytes in base64. Any answer from 200 to 299 counts as delivered. Redirects are not followed. If the same alert is tried again, it has the same `webhook-id`.

```json
{
  "type": "enrollwright.alert",
  "timestamp": "2027-03-02T10:30:30Z",
  "data": {
    "title": "A plan needs approval",
    "items": [
      {
        "kind": "plan_needs_approval",
        "status": "new",
        "title": "A plan needs approval",
        "text": "Plan 7 has 1234 changes and waits until a person approves or rejects it. None of them are made before that.",
        "to_do": "Look at it on the dashboard.",
        "link": "https://enrollwright.example.org/plans/7"
      }
    ]
  }
}
```

`status` is `new`, `ongoing` or `solved`. An item for `credential_expires` also has `credential`, such as `smtp-password`.

### Health checks

**`/healthz`** on the dashboard is for monitoring tools. It needs no sign-in and answers under any host name. It gives status 200 and `{"status":"ok"}`, or 503 and `{"status":"failing"}` if the service stopped looking for work for 5 minutes, or can’t read its settings or database. It says nothing else, and a failed run doesn’t change it, because alerts are for that. Without a `dashboard` section there is no such page.

**`/metrics`** has [numbers over time](#metrics), if the settings turn it on.

**`enrollwright doctor --config PATH [--db PATH] [--secrets PATH]`** checks the settings, credentials and their dates, folders, database, audit key, directories and mail server. It says how to fix each problem, and changes no account, setting or file. Warnings are things to look at that don’t stop a run, such as a target that is off. `--send-test` also sends a message by email and to the webhook. Run it as the user that the service runs as, because rights differ between users.

| Exit code | Meaning |
| --- | --- |
| 0 | No problems. There can still be warnings |
| 2 | The settings or arguments were rejected |
| 1 | Any other problem |

### Metrics

With `metrics: true` in the [`dashboard` section](#dashboard-sign-in), a district’s monitoring tool can read numbers about runs at `/metrics` on the dashboard, in [the text format of Prometheus](https://prometheus.io/docs/instrumenting/exposition_formats/). [The setup guide](background-service.md#metrics) has the steps. Without the setting there is no such page.

- **Access:** the tool sends the credential `metrics-token` in the header `Authorization: Bearer TOKEN`. It needs at least 32 characters, and the service doesn’t start without it. Anything else gets status 401 and no numbers, also someone who is signed in to the dashboard. Refused requests are not recorded, because anyone who can reach the dashboard could fill the log with them. A new token needs a restart.
- **No student data:** there are no names, numbers of students, schools, staff, files or error texts. Every label has a fixed list of values, apart from the version.
- **Runs come first:** reading the page takes no lock that a run needs. If the database can’t be read within 5 seconds, the answer is status 503.
- **Nothing is sent** by Enrollwright itself. The tool has to ask.

| Metric | Type | Meaning |
| --- | --- | --- |
| `enrollwright_build_info` | Gauge | Always 1. The label `version` has the version |
| `enrollwright_healthy` | Gauge | 1 if the service can work, as [`/healthz`](#health-checks) says, and otherwise 0 |
| `enrollwright_run_active` | Gauge | 1 while a run is going on, and otherwise 0 |
| `enrollwright_runs_total` | Counter | Runs of the service that ended, by `outcome` |
| `enrollwright_last_run_end_timestamp_seconds` | Gauge | When the last run ended |
| `enrollwright_last_run_duration_seconds` | Gauge | How long it took |
| `enrollwright_last_run_changes_not_made` | Gauge | Changes that it could not make or had to leave out, as its page on the dashboard lists them. If it stopped early, the changes after that point are not in it |
| `enrollwright_last_good_run_timestamp_seconds` | Gauge | When a run last ended as `previewed`, `nothing_to_change`, `plan_ready`, `needs_approval` or `applied` |
| `enrollwright_directory_requests_total` | Counter | Answers from a directory, by `target` and `result` |

- **`outcome`** is `previewed`, `nothing_to_change`, `plan_ready`, `needs_approval`, `applied`, `partial`, `rejected`, `failed`, `interrupted`, `stopped` or `needs_school_year`.
- **`target`** is `google` or `entra`. Active Directory has no limit on requests, so its requests are not counted.
- **`result`** is `throttled` if the directory asked for fewer requests, `failed` for any other refusal or no answer, and otherwise `ok`. An answer that something doesn’t exist is `ok`. Each request in a batch to Microsoft counts by itself. Requests to sign in don’t count.
- **After a restart,** the requests start again at 0. The numbers about runs don’t, because they come from the database.
- **The last run** is left out until there is one. A run that a crash cut off counts as `interrupted`, but is not the last run, because nobody knows when it ended.
- **Commands** that someone runs by hand are not in these numbers.

## SIS import

The first importer reads CSV files from a folder, in either OneRoster format or a custom column mapping. OneRoster is the common K-12 roster standard, and [version 1.2](https://www.imsglobal.org/node/204051) is the current final release. The SIS, or an SFTP server the district already runs, drops the files.

| SIS | First route | Watch for |
| --- | --- | --- |
| PowerSchool | [Data Export Manager](https://amplifiedlabs.zendesk.com/hc/en-us/articles/4402066448403-Sync-Job-Data-Requirements) on a schedule, `powerschool` [preset](#powerschool-preset) | Built first, and experimental until a real export confirms it. The export must include inactive students. [Status codes](https://powerschool.misd.net/State_Reporting/PowerSchool-State-Reporting-Procedures-for-General-Collections-2023-241.docx) include 0 for active, -1 for pre-registered and 3 for graduated |
| Infinite Campus | OneRoster 1.1 files from the Data Extract Utility | Campus offers the files [as a courtesy](https://files.helpdocs.io/z2y71lhe15/other/1647266852611/one-roster-csv-extract-configuration.pdf) and prefers its API |
| Skyward | Scheduled export, custom mapping | SMS 2.0 and Qmlativ are different products and need separate presets |

### Student record

Every importer produces the same record, so the rest of the system never sees a vendor format.

| Field | Required | Use |
| --- | --- | --- |
| `student_number` | Yes | Permanent match key; never reused |
| `status` | Yes | `active`, `inactive` or `pre_enrolled` |
| `first_name`, `last_name` | Yes | Username and display name |
| `middle_name`, `preferred_first_name` | No | Collision handling and display name |
| `grade` | Yes | PK, K, 1 to 12 |
| `school_code` | Yes | Primary school only |
| `grad_year` | No | Read from the SIS, or worked out from grade and school year. PK counts as one year before K |
| `exit_date`, `exit_reason` | No | Choosing the disable delay |
| `extra` | No | Any mapped column a district wants in its rules |

### Import rules

- An export is all or nothing. A missing file, a bad header or a duplicate `student_number` rejects the whole import.
- A blank or unknown grade also rejects the import, like any other required field. One blank grade holds up every student until the SIS is fixed.
- Files must stop changing before they are read, so a half-written export is never used.
- If several files match `source.file`, the import stops and lists them. Picking the newest would be a guess. The same goes for several OneRoster zip files, or a zip beside loose OneRoster files.
- Files may be UTF-8 or Windows-1252, separated by commas or tabs. A file that mixes the two encodings is rejected, because its names would be garbled.
- Errors give the row and column, never what the cell holds. The header is row 1.
- A file is skipped if both it and the settings for reading it are the same as in the latest import. A corrected column mapping can therefore be used on the same file.
- A file that is cut off inside its last column, or exactly between two rows, looks complete. Only the limit on dropped students can catch it.
- A student who disappears is not the same as one marked inactive. Some OneRoster exports [contain only active students](https://help.schoolday.com/knowledge/supported-data-standards-oneroster), so Enrollwright waits for three good imports in a row before treating a missing student as inactive.
- Exports are deleted or archived after import, as the district chooses. Enrollwright keeps only the student record above, and the name each student had when their [username](#usernames) was made.

### OneRoster files

With `type: oneroster-csv`, `source.path` holds one export: a zip file, or the loose files. Version [1.1](https://www.imsglobal.org/node/151096) and version [1.2](https://standards.1edtech.org/oneroster/specifications/standards/v1p2/csv) are read. Enrollwright reads `manifest.csv`, `orgs.csv`, `users.csv` and, for 1.2, `roles.csv`. Column names must match the standard exactly.

- **Bulk only:** a delta export has only recent changes, so every other student would seem to be missing. It is rejected if the manifest says `delta`, or if any `status` or `dateLastModified` is filled in. The standard says that both must be blank in a bulk file.
- **Student number:** `source.student_key` chooses the ID. There is no default, because the wrong one could link the wrong students.
- **Status:** a student in the file is `active`. Version 1.2 roles can have dates: if no student role is current, one that starts later makes the student `pre_enrolled`, and otherwise the student is `inactive` with the role’s end date as the exit date. The day is the one in `district.timezone`. An export with role dates is read again on another day, even if it has not changed.
- **`enabledUser`:** ignored. Some SISs fill it from portal logins, so `false` does not mean that the student left.
- **School:** the code is the `identifier` of the student’s organization of type `school`. A school that has students and no `identifier` rejects the import. Two such schools with the same one give a warning.
- **Several schools:** the import uses one school and gives a warning. For 1.2 that is `primaryOrgSourcedId`, or else the school of the primary role. If neither decides, and always for 1.1, it is the first one listed. If the SIS changes the order, such a student moves to the other school.
- **Grade:** codes that Enrollwright doesn’t know, such as `TK` or `13`, need an entry in `source.values.grade`. Two different grades for one student reject the import.
- **Zip files:** an entry with an absolute path, a parent path or a folder rejects the import, and so does a zip that unpacks to more than 512 MB. Nothing is unpacked to disk.
- **After the import:** the zip, or every loose file with a name from the standard, is deleted or archived. That includes files Enrollwright doesn’t read, such as `demographics.csv`.

### Import command

`enrollwright import --config PATH [--db PATH]` reads the export and saves the students. It changes no account. Warnings give the file and row, and don’t stop the import. A rejected file stays where it is, and the students from the last good import are kept. If the file can’t be deleted or archived after a good import, the students stay saved, and the next run tries again.

The exit code is 0 if the export was imported or skipped, 2 if it was rejected or the settings are not valid, and 1 for anything else.

## Account rules

Each district describes its accounts in one YAML file. Templates use Go’s template syntax with a small, fixed set of functions, so a rule can format text but cannot run code.

```yaml
district:
  timezone: America/Detroit
source:
  type: oneroster-csv          # or mapped-csv
  student_key: identifier      # the OneRoster ID to match students by
  path: 'D:\enrollwright\incoming'
  settle_for: 60s
  after_import: archive        # or delete
  archive_path: 'D:\enrollwright\archive'
targets: [active_directory, google]
active_directory:
  domain: ad.example.org
  user: enrollwright@ad.example.org
google:
  customer_id: C01abc234       # Admin console: Account > Account settings
  group_domain: students.example.org    # of the groups' addresses
username:
  templates:                   # tried in order until one is free
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Last | slug | max 10 }}'
    - '{{ .GradYear | last 2 }}{{ .First | initial }}{{ .Middle | initial }}{{ .Last | slug | max 10 }}'
  on_collision: append_number
  on_name_change: keep         # or flag
email: '{{ .Username }}@students.example.org'
password:
  initial: passphrase          # or a template
  min_length: 8
  force_change_from_grade: 3   # or never
placement:
  mode: grade                  # or cohort
  ou: '/Students/{{ .School }}/Grade {{ .Grade }}'
  managed_ous: ['/Students']   # accounts anywhere else are never touched
groups:
  - name: 'students-{{ .School }}'
lifecycle:
  inactive_disable_after: 0d
  graduate_disable_after: 60d
  missing_imports_before_inactive: 3
  create_pre_enrolled: false
  graduates_from: '05-01'      # seniors who leave from here to rollover.closes have graduated
  holding_ou: '/Students/Disabled'
rollover:
  opens: '07-01'
  closes: '08-31'
  reset_passwords: false
  ready_percent: 80
  ready_imports: 2
limits:
  max_disable_percent: 2
  max_import_drop_percent: 5
  stop_after_failures: 20
```

`enrollwright config check --config PATH` prints every problem in the file, with its line, its key and what is allowed. It also warns about a password template that is [easy to guess](#first-passwords). It never repeats a value, which could be a credential. For a template, it names an unknown field or function, except in a password template. The exit code is 0 if the file is valid, 2 if it is not, and 1 if it can't be read.

| Key | If left out | Allowed |
| --- | --- | --- |
| `district.timezone` | Required | An IANA time zone, such as `America/Detroit` |
| `source.type` | Required | `oneroster-csv` or `mapped-csv` |
| `source.path` | Required | A folder. It is not checked to exist |
| `source.settle_for` | `60s` | Whole seconds, `10s` to `3600s`. How long a file must stay unchanged before it is read |
| `source.after_import` | Required | `delete` or `archive`. There is no default: deleting can’t be undone, and an archive builds up files of student names |
| `source.archive_path` | Required for `archive` | A folder other than `source.path`. It is created if it does not exist |
| `source.student_key` | Required for `oneroster-csv` | `identifier`, `sourcedId`, or `userIds:TYPE` for one type of ID in the `userIds` column, such as `userIds:SIS`. See [OneRoster files](#oneroster-files) |
| `source.file` | Required for `mapped-csv` | A file name without a folder. `*` and `?` stand for other characters, and letter case is ignored |
| `source.values` | See [Column mapping](#column-mapping) | For `oneroster-csv`, only `grade` and `school_code` |
| `source.preset` | No preset | `powerschool`. Only for `mapped-csv`. See [PowerSchool preset](#powerschool-preset) |
| `source.allow_no_inactive` | `false` | `true` or `false`. Only with a preset. `true` accepts an export without any inactive student |
| `source.columns`, `source.extra`, `source.date_format` | See [Column mapping](#column-mapping) | Only for `mapped-csv` |
| `targets` | Required | One or more of `active_directory`, `entra` and `google` |
| `allow_ad_and_entra` | `false` | `true` or `false`. Listing both AD and Entra is refused unless this is `true`; it is for districts where some students exist only in Entra |
| `active_directory.domain`, `active_directory.user` | Needed to connect to AD | The domain’s DNS name, and the service account as `name@domain`. See [Set up Active Directory](active-directory-setup.md) |
| `active_directory.controller` | Found through DNS | The full name of one domain controller, without a port. The connection is always LDAPS, on port 636 |
| `active_directory.ca_file` | The certificates that the operating system trusts | A PEM file with the certificate of the authority that issued the domain controllers’ certificates |
| `file_targets` | None | For tests only. A map from a name listed in `targets` to the CSV file that stands in for it. The file is not checked to exist, and two targets can't share one |
| `entra.tenant` | Required for a real `entra` target | The tenant ID. A name such as `example.org` won’t do |
| `entra.client_id` | Same | The application (client) ID of [the app](entra-setup.md) |
| `entra.administrative_unit` | Same | The object ID of the administrative unit that holds the students and their groups. Nothing outside it is changed |
| `entra.placement_groups` | None | A map from plain OU paths inside `placement.managed_ous` to groups, such as `'/Students/High': students-high`. Each group stands for one OU, and can’t be listed under `groups` too |
| `google.customer_id` | Required if Google is a real directory | The ID that the Google Admin console shows under Account > Account settings, such as `C01abc234`. Google’s shortcut `my_customer` doesn’t work for a service account |
| `google.group_domain` | Required if Google is a real directory and there are `groups` | A domain. A name under `groups` is the part of a group’s address before `@` in this domain |
| `username.templates` | Required | One or more templates |
| `username.on_collision` | `append_number` | `append_number` |
| `username.on_name_change` | `keep` | `keep` or `flag` |
| `email` | Required | A template |
| `password.initial` | `passphrase` | `passphrase`, or a [template](#templates) that includes the student’s data. One fixed password for every student is refused |
| `password.min_length` | `8` | 8 to 100. Set it to at least what your directories ask for. Google allows no more than 100 |
| `password.force_change_from_grade` | `3` | `PK`, `K`, 1 to 12, or `never`. Students from this grade up choose a new password at the first sign-in |
| `placement.mode` | Required | `grade` or `cohort` |
| `placement.ou` | Required | A template that starts with `/`, with a `/` between OUs. It can't use `.Grade` in a cohort district, or `.GradYear` in a grade district |
| `placement.managed_ous` | Required | A list of one or more plain OU paths, such as `/Students`. Enrollwright never touches an account outside them and what is below them. The top level `/` is refused, because it would cover every account. `placement.ou` must be inside one of them, and so must `lifecycle.holding_ou` |
| `groups` | No groups | A list; each item has a `name`, which is a template. If the result is empty, the student is not in that group |
| `fields` | None | Extra [account fields](#account-contents): `department`, `title`, `office` and `company`, each with a template. No other field can be set, so a mistake can't touch one that controls access |
| `adopt.student_number_from.NAME` | None | Where the accounts in this target already have the student number, for [the scan](#adopting-existing-accounts). `username` for any target. AD also has `employeeNumber`, AD and Entra `extensionAttribute1` to `extensionAttribute15`, and Google `employee_id`, which is the Employee ID in the Admin console. It is only read |
| `lifecycle.inactive_disable_after` | `0d` | Whole days, `0d` to `9999d` |
| `lifecycle.graduate_disable_after` | `60d` | Whole days, `0d` to `9999d` |
| `lifecycle.missing_imports_before_inactive` | `3` | 1 or more. See [Account lifecycle](#account-lifecycle) |
| `lifecycle.create_pre_enrolled` | `false` | `true` or `false` |
| `lifecycle.graduates_from` | `05-01` | `MM-DD`, before `rollover.closes`. From this day until `rollover.closes`, students in grade 12 who leave [count as graduates](#graduates) |
| `lifecycle.holding_ou` | None | A plain OU path inside `placement.managed_ous`, for [disabled accounts](#disabled-accounts). Without it, they stay in their OU |
| `rollover.opens`, `rollover.closes` | `07-01`, `08-31` | `MM-DD`, except `02-29`. The window must open before it closes in the same calendar year |
| `rollover.reset_passwords` | `false` | `true` or `false`. If `true`, `rollover preview` prints a reminder when [no grades are chosen](#running-the-rollover) |
| `rollover.ready_percent` | `80` | 50 to 100. See [When the SIS has moved](#when-the-sis-has-moved) |
| `rollover.ready_imports` | `2` | 1 to 10 |
| `limits.max_disable_percent` | `2` | 0 to 25, so the limit can't be set too high to ever trip. Up to 10 disables never need approval, even at 0 |
| `limits.max_import_drop_percent` | `5` | 0 to 25 |
| `limits.stop_after_failures` | `20` | 1 to 100. How many changes in a row can fail before a [run](#applying-a-plan) stops |
| `schedule.times` | No fixed times | A list of times from `'00:00'` to `'23:59'`, in the district’s time zone and in quotes. See [Background service](#background-service) |
| `schedule.on_new_export` | `false` | `true` or `false`. A `schedule` section needs this or at least one time |
| `schedule.auto_apply` | `false` | `true` or `false` |
| `dashboard` | No dashboard | See [Dashboard sign-in](#dashboard-sign-in) |
| `alerts` | No alerts | See [Alerts](#alerts) |

Unknown and repeated keys are errors, and so are credentials. Credentials are stored with `enrollwright secrets set NAME`.

### Column mapping

With `type: mapped-csv`, the settings say which column holds each field of the student record.

```yaml
source:
  type: mapped-csv
  path: 'D:\enrollwright\incoming'
  file: 'students*.csv'
  after_import: delete
  date_format: MM/DD/YYYY
  columns:
    student_number: Student_Number
    status: Enroll_Status
    first_name: First_Name
    middle_name: Middle_Name
    last_name: Last_Name
    grade: Grade_Level
    school_code: SchoolID
    exit_date: ExitDate
    exit_reason: ExitCode
  values:
    status: { '0': active, '-1': pre_enrolled, '1': inactive, '2': inactive, '3': inactive }
    grade: { '-1': PK }
    exit_reason: { 'G1': graduated }
  extra:
    homeroom: Home_Room        # templates can then use .Extra.homeroom
```

- `columns` needs every required field of the student record. The others are optional, except that a column named here must be in the file.
- `values` translates cells of `status`, `grade`, `school_code` and `exit_reason`. A cell that is not listed is used as it is, so an unknown status or grade rejects the import.
- `extra` gives a column a name of letters, digits and `_`, starting with a letter. Names that look like a credential, such as `password`, are refused.
- `date_format` is `YYYY-MM-DD` (the default), `MM/DD/YYYY` or `DD/MM/YYYY`.
- Column names and values must match exactly, including letter case. Spaces around a cell are removed. With a preset, letter case in column names doesn’t matter.

### PowerSchool preset

`preset: powerschool` is a built-in column mapping for a Data Export Manager export of the Students table. It is experimental until a district confirms it with real headers. [docs/sis/powerschool.md](sis/powerschool.md) lists the columns, the codes and a public source for each.

```yaml
source:
  type: mapped-csv
  preset: powerschool
  path: 'D:\enrollwright\incoming'
  file: 'students*.csv'
  after_import: delete
```

- `columns`, `values`, `extra` and `date_format` still work. An entry replaces the preset’s own for that field or code only. The exception is naming another column for `status` or `grade`: the preset’s codes for that field then no longer apply, so list the column’s own codes in `values`.
- Headers may have a `STUDENTS.` prefix. If a column that is used is there both with and without it, the import is rejected.
- Rows with status `4`, historical, are left out and counted in the summary. Nothing else in them is checked.
- Status `3` gives the exit reason `graduated`, unless `values.exit_reason` lists the row’s exit code. That stays so if `values.status` lists `3` as `inactive`.
- Grade `99` means grade 12 for a student with status `3`, because PowerSchool moves graduates there. For anyone else it rejects the import, like every unknown code.
- An export without any inactive student is rejected, because it probably filters them out. `allow_no_inactive: true` accepts it.

`enrollwright config init --sis powerschool --config PATH` writes a commented settings file, and never replaces a file. The settings that only the district can decide have no value, so `config check` refuses the file until they are filled in.

### Templates

A template can use these fields: `.First`, `.Middle`, `.Last`, `.Preferred`, `.Grade`, `.GradYear`, `.School`, `.StudentNumber`, `.Username` (except in username templates) and `.Extra.name` for a mapped extra column.

| Function | Result |
| --- | --- |
| `lower`, `upper` | Changes the case |
| `slug` | Lowercases, removes accents, and keeps only `a` to `z` and `0` to `9` |
| `initial` | The first character of the slug, so Élodie gives `e` |
| `first 3`, `max 3` | The first 3 characters |
| `last 2` | The last 2 characters |
| `pad 6` | Adds zeros on the left, up to 6 characters |
| `replace "a" "b"` | Replaces every `a` with `b` |
| `default "x"` | Uses `x`, or another field, if the value is blank or missing |

`{{ if .Preferred }}…{{ else }}…{{ end }}` checks whether one field is filled in. Loops, variables, comparisons, other templates and Go’s built-in functions are refused.

- Mistakes in a template are reported when the settings load, not during a run.
- A template that uses a value the student does not have is an error. A blank middle or preferred name, or a blank extra column, is allowed.
- Output over 1,024 characters is an error. It is never cut short.
- A password template must always include a field that every student has. `{{ "word" }}` and `{{ .Middle | default "word" }}` are refused, because they give students a fixed password.

### Rules that hold in every district

- A username is generated once and saved. Later grade, cohort or template changes never rename an account.
- A username is never given to a second student, even after the first one leaves.
- Usernames are limited to 20 characters, the limit for AD sign-in names, and must be free in every target.
- Enrollwright writes only the fields it is configured to own. Anything else a technician edits stays as it is.
- The student number is stored on each account (`employeeID` in AD, `employeeId` in Entra, an external ID in Google). That is how later runs find it.

### Usernames

A student who already has a saved username, or a linked account, keeps that username. For the others, in student number order:

1. Each template is tried in turn, and the first free result is used.
2. If none is free, a number is added to the first usable result, starting at 2, as in `30asmith2`.

- Results are cut to 20 characters, and cut further to make room for a number.
- A name is taken if it was ever saved for a student, or if any account in any target has it as a username, an alias or the part of an email before the `@`. Case is ignored. Nothing else is reserved: words such as `admin` are not blocked.
- A template is skipped for a student if its result is empty, or has a character other than `a` to `z` in either case, `0` to `9`, `.`, `-` and `_`. A dot can’t come first or last, or next to another dot.
- A template is also skipped if it uses a first, last or preferred name that has no letter from `a` to `z` and no digit. Otherwise a student named 明 李 could become `30`, for good. To cover these students, end the list with a template such as `s{{ .StudentNumber }}`.
- A preview proposes usernames. Saving the plan saves the ones it uses, all or none.

Some students need a person to look at them. These review items use student numbers, never names.

| Review item | Meaning | Username |
| --- | --- | --- |
| `no_username` | No template works for the student. It says why for each template | None |
| `usernames_disagree` | The saved username and the linked accounts don’t agree on one name | None |
| `username_in_use` | The student’s username is also on an account that isn’t theirs, or was saved for someone else | Kept if already saved, or if the other account isn’t linked to anyone |
| `account_may_exist` | An unlinked account may be the student’s. They get no new account in any target until a person has decided, with [a scan](#adopting-existing-accounts) | None is saved |
| `name_changed` | With `on_name_change: flag`, the first or last name is no longer the one the username was made from. Case, accents, spaces and punctuation don’t count | Kept |

A name change is measured against the name saved with the student’s first username. The item comes back on every run.

### Account contents

An enabled student should have one account in every target, with these values.

| Value | Rule |
| --- | --- |
| Username | See [Usernames](#usernames) |
| Email | An account that has an email keeps it, even if the template changes, because it is the Google sign-in. A new account copies the email the student has in another target. Otherwise the template decides |
| First name | The preferred name if there is one, or else the first name. A legal first name that differs is not written, because classmates may see the directory |
| Last name and display name | The last name, and the first name above followed by the last name |
| OU | `placement.ou`, written for the target as below |
| Groups | The results of the `groups` templates |
| Extra fields | Those under `fields`. An empty result clears the field. One that is not in the settings is never changed |

Only the slashes written in `placement.ou` itself separate OUs. A school's name can't add or change one.

| Target | Placement for school `A/B, North` |
| --- | --- |
| AD | `OU=Grade 9,OU=A/B\, North,OU=Students`: an LDAP name without the domain. An OU name over 64 characters is a problem |
| Google | A problem, because [Google doesn’t allow a slash](https://knowledge.workspace.google.com/admin/users/advanced/add-an-organizational-unit) in an OU name. Without the slash: `/Students/AB, North/Grade 9` |
| Entra | As Google, then replaced by the nearest OU above it in `entra.placement_groups`, or by the first of `placement.managed_ous` if there is none |

**Placement in Entra.** Entra has no OUs. A group from `entra.placement_groups` stands for an OU, and an account in the administrative unit but in none of those groups is in the first of `placement.managed_ous`. A move joins the new group, then leaves the old one. An account in several placement groups is moved to the right one. Accounts outside the unit have no OU, so they are [refused](#limits-on-every-run), but their usernames and emails count as taken. [The setup guide](entra-setup.md#what-enrollwright-reads-and-writes) says where each value is kept.

To fix a slash, write `{{ .School | replace "/" "-" }}` or translate the code under `source.values.school_code`.

A student with a problem is held back and gets a review item. If only one target has the problem, accounts in the others are still updated. A student with no account yet waits until every target is ready. Being held back never disables an account.

| Review item | Meaning |
| --- | --- |
| `template_failed` | The email, OU, a group, a field or the first password can't be worked out. It names the setting |
| `grad_year_unknown` | The account needs a [graduation year](#graduation-year) that isn’t certain yet. It usually goes away by itself |
| `email_in_use` | Another student would get the same email, or another account has it. It names both student numbers, or says that the account isn't linked. A student who already has the address keeps it |
| `emails_disagree` | The student's accounts have different emails, so a new account can't copy one |
| `account_deleted` | The student had an account in the target, but it is gone or no longer has the student number. They get no new one until a person decides. See [Deleted accounts](#deleted-accounts) |

What changes on an account that should be off is under [Disabled accounts](#disabled-accounts). No account is made for the student.

**AD and Entra together.** With `allow_ad_and_entra`, new students get an account in AD, not Entra. A student with only an Entra account stays there. If that account is synced from AD but no AD account is linked, the student gets an `account_may_exist` item.

### Graduation year

If the SIS gives no `grad_year`, it is worked out from the grade and the school year. The date shows which school year it is, except between June 1 (or the start of the rollover window, if earlier) and the end of the window. The SIS can move students up on any day in that time, and a wrong year would end up in permanent usernames.

During that time a student whose account needs a year that can't be worked out waits, and becomes a `grad_year_unknown` review item. This is usually a new student. A student who has an account in every target rarely has to, because what depends on the year [waits for the rollover](#what-waits) anyway.

- **Nothing is done for a student who waits.** No account is created, turned on or changed, and no username or graduation year is saved. An account that is on stays on.
- **Everyone else’s changes go on,** however many students wait. `preview`, `plan create` and the [background service](#background-service) print a warning with the number.
- **It ends by itself** in the first run after the SIS has [clearly moved](#when-the-sis-has-moved), because the new school year is used from then on, or with the first import after the window.
- **To go on sooner,** add `--school-year` to `plan create`, map `grad_year`, or set one student’s year with `account grad-year`, as below.
- **A person has to give the school year** for `rollover preview`, `adopt scan` and `rules test`, which stop without it if they need it. A scan could otherwise miss an account that belongs to a student.

Once worked out, the year is saved for each active student by `plan create` and `rollover preview`, and kept:

- **A new school year** doesn’t change it, whatever the grade. So a retained student stays with the old class, and is listed at the [rollover](#exceptions). From then on, the new grade is the one to compare with.
- **Another grade in the same school year** corrects a mistake, so the saved year is corrected with it.
- **`enrollwright account grad-year STUDENT_NUMBER --set 2032 --reason TEXT --config PATH`** changes it, for example for a retained student who should be with the new class. The next plan makes the changes that follow, or the rollover does if they have to wait. A move made by hand in the directory would be undone. The audit log records who and why.
- **A year from the SIS always counts,** even if another one is saved. If the SIS gives a retained student another year, the student moves to the new class’s OU at the rollover.

### Trying the rules on one student

`enrollwright rules test --config PATH --student-number N [--db PATH]` shows what each template gives for one imported student, or why it fails. It only reads the settings and the database, and saves nothing.

- `.Username` is the student's saved username, or else the result of the first username template that works. The command reads no accounts, so it can't tell whether a username is taken or which of several saved ones is right. An existing account also keeps its email, whatever the template gives.
- The results pass the same checks as in a run. The OU is shown as a plain path, but fails if a target can't have it. With both AD and Entra, a problem in Entra is only a note, because new students get no account there.
- The password is always `[redacted]`. A password template is still tried, so that a failure shows.
- Students who are inactive, pre-enrolled or missing from the latest import are shown with a note.
- The [graduation year](#graduation-year) follows the date of the last import that had the student, because the grade is from then. If that date does not settle the school year, add `--school-year 2027`, the year it ends in. It is not needed for a student with a saved username, unless a template other than the username ones uses `.GradYear`.
- The output can contain the student's name, for example in the email. It goes only to the screen.

The exit code is 0 if the student gets a username and every other template works. It is 2 if not, or if the student is unknown, the school year is needed but not certain, or the settings or arguments are wrong. It is 1 for anything else.

### Adopting existing accounts

Most districts already have thousands of accounts, most of them without a student number that Enrollwright can read. A scan looks for them and proposes which student each belongs to. A person decides. Until a scan has finished for a target, no account is created there. A target that was never scanned shows up as the review item `scan_needed`.

1. `enrollwright import --config PATH` brings in the students.
2. `enrollwright adopt scan --out FILE --config PATH` reads every target and writes a CSV file. It changes no directory, and works while the targets are turned off.
3. Write `yes` or `no` in the file’s `accept` column, and save it as CSV.
4. `enrollwright adopt apply FILE --config PATH` links the accounts with a `yes`. Their targets must be turned on.

Both also take `--db` and `--secrets`. `scan` takes `--school-year`, for a scan [in summer](#graduation-year). The file has names and email addresses, so keep it as safe as the export. On Linux only its owner can read it, and it never replaces another file.

**What the scan finds**

| Result | Meaning | What you can write |
| --- | --- | --- |
| Already linked | The account has the number of a student. Only counted, not in the file | |
| `proposed` | One account and one student fit each other | `yes`, `no` or nothing |
| `conflict` | They may fit, but a person has to look. The column `why` says what is wrong | `no` or nothing |
| `no match` | An unlinked account in `placement.managed_ous` that fits nobody. It is left alone | Nothing |

Every student ever imported is compared, also those who left, except those who have a linked account in that target. The column `matched_by` has the best sign that fits:

1. **`student_number`:** the student number is in the place that `adopt.student_number_from` names. It must be exactly the same, including zeros at the start.
2. **`email`:** the account has the email that the student has in another target or would get, as its address or an alias.
3. **`username`:** the same for the username, or for the part of an address before the `@`.
4. **`name`:** the first and last name, or the display name. This is always a conflict, because Enrollwright never links on name alone. It is looked at only in the managed OUs.

Letter case is ignored in the last three, and spaces, accents and punctuation in names. A surer sign wins: an account that has a student’s number is not proposed to another student with the same expected username. The number and names that the student already has are the surest, then the ones that the templates give, then the name.

A match is a conflict if:

- only the name fits
- several accounts fit one student in the same target, or one account fits several students. After a `no` to all but one, the next scan proposes the one that is left
- the account has an admin role, is managed by another system, is outside `placement.managed_ous`, or has a student number that was never imported
- the account’s username was saved for another student

**While nothing is decided,** the student gets no new account in any target and has the review item `account_may_exist`. Everyone else goes on. A `no` is remembered for that account and student, and a later `yes` takes it back. After a `no` to every account that may be theirs, the student gets a new one.

**What `adopt apply` checks**

- The file must be from the last scan, and every row must be as the scan wrote it, except for `accept`. Rows can be sorted or left out. If one value was changed, a row was added or is there twice, or a `yes` is on a conflict, nothing in the file is carried out, and the message names the rows. Values that a spreadsheet would change, such as `001234`, start with `'`. Files with semicolons, tabs or Windows-1252 letters are read too.
- Each directory is read again. If an account’s username, email, name, OU or status changed after the scan, or the match is now a conflict, that account is left out and the others go on.
- The [refusals](#limits-on-every-run) hold for links too. Nobody gets a second account, and no account a second student.
- The username is saved for the student first, so that it is never given to anyone else. The link then writes the student number and nothing else. It has two events in the [audit log](#audit-log), as every change does. Everything else, such as groups and the OU, is up to the next plan.
- If it is interrupted, apply the same file again. What is linked already is counted and left alone.

| Exit code | Meaning |
| --- | --- |
| 0 | Done. There can still be undecided rows |
| 12 | Some accounts with a `yes` were not linked. The output says why |
| 2 | The file, settings or arguments were rejected |
| 1 | Any other error |

To undo a link, remove the student number in the directory. Enrollwright has no command for it.

If AD and Entra are both targets, accounts that AD syncs are looked at only in AD.

## Account lifecycle

The SIS status decides what happens; the district’s rules decide when.

| What changes in the SIS | What Enrollwright does | Default timing |
| --- | --- | --- |
| Student first appears as active | Creates the account in every target | Next run |
| Student is pre-enrolled | Creates the account disabled, if the district turns this on | Off |
| Name, school or grade changes | Updates owned fields, OU and groups | Next run; grade and school changes [wait for the rollover](#what-waits) in summer |
| Student becomes inactive | Disables the account, takes it out of its groups and moves it to the holding OU, if there is one | Next run |
| Student graduates | Leaves the account as it is, then does the same | 60 days after exit |
| Student vanishes from the export | Waits, then treats the student as inactive | Three good imports |
| Student returns | Re-enables the same account with a new password | Next run |

### Graduates

A student counts as a graduate if the exit reason is `graduated`, whatever the date. PowerSchool’s status `3` gives that reason, and a district can translate its own exit codes to it under `source.values.exit_reason`.

If the export gives no exit reason, or the student is just missing from it, a student in grade 12 who left from `lifecycle.graduates_from` to `rollover.closes` counts too. By default that is May 1 to August 31.

- **Any other exit reason,** such as a transfer code, means the student left like anyone else, also in June. A senior who transfers in October is never a graduate.
- **The day that counts** is the exit date. Without one, it is the day of the first import that showed the student as inactive, or that didn’t have them.
- **In grade 12:** if the SIS moves students up before the window ends, the grade from [before the summer](#when-the-sis-has-moved) counts. A student who finished grade 11 and leaves in August is no graduate.


**When a disable is due.** Days follow `district.timezone`, and each run works the dates out again from the saved students and the current settings. A changed delay therefore counts from the next run, and a disable that came due while Enrollwright was off is in the next plan.

- **Inactive:** `lifecycle.inactive_disable_after` counts from the exit date. If there is none, it counts from the first import that showed the student as inactive. A student who goes missing after that stays inactive.
- **Graduates:** `lifecycle.graduate_disable_after` counts from the same day. With `60d`, the account is still on through day 59, and the plan made on day 60 disables it.
- **Exit date of an active student:** it has no effect.
- **Missing:** a student counts as inactive after `lifecycle.missing_imports_before_inactive` imports without them, from the day of the last of these. At most one import a day counts, and never the same file twice, so trying an export several times in an afternoon doesn’t use up the wait. An export that never changes adds nothing to the count. Rejected exports don’t count. If the student appears again, the count starts over.
- **Missing seniors:** those who count as [graduates](#graduates) need the same number of imports, but their delay counts from the first import without them.
- **Active again:** the pending disable is gone.

**Pre-enrolled students.** With `lifecycle.create_pre_enrolled: true`, they get accounts that are turned off. The [username](#usernames) is permanent from then on. Once the student is active, the next run gives the account a new [first password](#first-passwords) and turns it on, because it was never in use. An account that the student already had stays as it is. If the username or email address needs a graduation year and the SIS gives none, the student waits and becomes a `grad_year_unknown` review item, because the grade may already be next year’s.

**Holds.** Pending disables are stored with their due date and shown in the [dashboard](#dashboard-pages). A technician can hold one there or on the command line, for example for a student finishing summer credit recovery.

| Command | What it does |
| --- | --- |
| `hold add STUDENT_NUMBER --until DATE --reason TEXT` | Keeps the student’s accounts from being disabled through that day, at most a year from now |
| `hold list` | Lists the holds that have not ended |
| `hold remove STUDENT_NUMBER --reason TEXT` | Ends a hold now |

All three take `--config`, `--db` and `--secrets`. A student has one hold at a time. A hold only stops a disable, with the group and OU changes that belong to it, and never turns an account on. The [audit log](#audit-log) records who added or removed it, and why.

### Disabled accounts

With `lifecycle.holding_ou`, disabled accounts go to that OU. Without it, they stay where they are. In both cases they leave the groups that Enrollwright manages, which are those from the settings. Groups that staff made stay. The audit log has each group and OU that an account had before.

- The holding OU is created if it is missing. In Entra, give it a group under `entra.placement_groups`. Otherwise these accounts are in the first of `placement.managed_ous`, like every OU without a group.
- If `lifecycle.holding_ou` is added or changed later, the next plan moves the accounts that Enrollwright turned off before.

### Returning students

A student who is active again gets the same accounts back, with the same usernames and emails, however long they were away. The OU, groups and fields are those that the settings give them now, not the earlier ones. Each account gets a new [first password](#first-passwords), and is turned on last. If only one of the accounts is off, the others keep their password.

An account that staff turned off stays off, as an `account_disabled` review item.

### Deleted accounts

Every `plan create` saves the ID of each student’s account in each target. If the account is gone later, or no longer has the student number, an active student gets the review item `account_deleted` instead of a new account in that target. Someone may have deleted it on purpose, or by mistake, and a new account would not have the old one’s files and mail.

- **Restore the account** in the directory if that is still possible. It is then the student’s again.
- **Or allow a new one:** `enrollwright account allow-new STUDENT_NUMBER --target NAME --reason TEXT`. The next plan creates it, with the original username. The command changes no account, takes `--config`, `--db` and `--secrets`, and is recorded in the [audit log](#audit-log).

An account that was deleted before the first `plan create` that saw it can’t be noticed.

## Year rollover

Rollover is its own run that a person approves, not a side effect of the nightly sync. July 1 opens the window, but grades still come from the SIS. Enrollwright never promotes a student by itself, so retained students stay correct.

1. **From June 1, grade changes wait.** Some SISs move students up before the window opens. Creates, other updates and disables go on.
2. **Window opens.** From now on, a person can approve the rollover.
3. **SIS rolls over.** Enrollwright notices when most students’ grades have gone up by one and reports that the SIS is ready.
4. **Preview.** A [rollover plan](#running-the-rollover) shows the changes by school and grade, plus [exceptions](#exceptions): retained students, skipped grades, changes of school and graduates.
5. **Approve and apply.** New OUs are created first, then students move, then any password resets run. After that, nightly runs handle grade changes normally again.
6. **Window closes.** If nobody approved a rollover, Enrollwright [alerts](#alerts) the district instead of running it. Grade changes go on waiting until a person runs the rollover late. Otherwise the first nightly run in September would move everyone.

`enrollwright rollover status --config PATH [--db PATH]` explains the state, and how many students moved up. It only reads the database and shows no student. The exit code is 11 if a person has to act, because the state is `ready`, `approved`, `applying` or `missed`. Otherwise it is 0, or as for the other commands if something is wrong.

| State | Meaning | Grade changes |
| --- | --- | --- |
| `closed` | Outside the window | Wait from June 1 until it opens. Otherwise as usual |
| `waiting_for_sis` | The window is open, and the SIS has not clearly moved | Wait |
| `ready` | The window is open, and the SIS has moved | Wait |
| `approved` | A person approved the rollover. If the plan expires before it starts, the state goes back | Wait for it |
| `applying` | The rollover has started, and not all of it is done | Wait for it |
| `complete` | The rollover is done, or a person ended it | As usual |
| `missed` | The window closed without approval | Wait |

If `rollover.opens` is before June 1, everything here that starts on June 1 starts on that day instead. A state lasts until the next June 1 at most.

- **Missed window:** from then on, every import, preview and plan prints a warning. The first `plan create` adds the event `rollover_missed` to the [audit log](#audit-log).
- **Never missed:** a district whose first import came after the window closed, or whose templates use no grade, school or graduation year for OUs, groups or fields.

### Running the rollover

All of these take `--config PATH [--db PATH] [--secrets PATH]`.

| Command | What it does |
| --- | --- |
| `rollover preview` | Imports the export and saves a plan. Takes `--reset-passwords GRADES`, `--school-year`, `--details` and `--show-names`. The exit code is 11, or 2 if there can be no rollover now |
| `rollover approve ID --reason TEXT` | Approves the plan |
| `rollover apply ID` | Carries it out, or goes on with it, with the exit codes of [`apply`](#applying-a-plan). Applying a finished rollover again does nothing |
| `rollover finish --reason TEXT` | Ends a rollover that can’t be done in full |

A rollover plan is a [saved plan](#saved-plans) with everything that a normal run would do, together with what waited. The same [limits and refusals](#limits-on-every-run) hold, except that moves don’t count toward a limit. Creates, enables and disables do.

- **Always approved by a person,** even if it is over no limit. `plan approve` and `apply` refuse it and name the right command. `plan show`, `plan list` and `plan reject` work as for any plan.
- **When:** from the day the window opens, and also after a missed window. Before that, `rollover preview` refuses, and so it does once the rollover is `complete`.
- **If the SIS has not [clearly moved](#when-the-sis-has-moved),** `rollover preview` imports the export, then stops and says how many students moved up. A person who has checked the SIS adds `--school-year 2028`, the year in which the new school year ends. No other year is accepted. This is also how a district with nothing to compare runs its first rollover.
- **Nothing else runs in between.** While a rollover plan is `approved`, `applying` or `partial`, every other command that imports an export or makes a plan stops and says why, because a newer import or plan would end the rollover. The [background service](#background-service) waits. So does `account grad-year`. This lasts 24 hours at most, because the plan expires then. Rejecting a plan that has not started ends it sooner. A plan that nobody approved stops nothing.
- **Never at the same time as another run:** each command that writes takes the [database’s lock](#database-file).
- **Nothing to change:** the plan is still saved, approved and applied, because that ends the waiting.
- **Finished** means that every change of the plan is made. If some were not, apply it again, or make a new plan with `rollover preview`. That one has only what is left, and needs approval again. If an account keeps failing, `rollover finish` ends the rollover by a person’s decision, which the audit log records. It works only once a rollover has started. Later runs then try again what is left, except new passwords.

**New passwords.** `--reset-passwords 6,9-12` also gives the students in these grades a new password. `K-2` and `all` work too. These are the grades that the SIS shows now, after the move.

- It is a choice for each rollover, and the plan names the grades. If the settings have `rollover.reset_passwords: true` and no grades are given, `rollover preview` prints a reminder. It never chooses grades by itself.
- Each student gets one new password for all their accounts, made as a [first password](#first-passwords) is. The same warning appears if the template is easy to guess.
- Nobody gets a second new password in one year’s rollover, even if the run is stopped and goes on with a new plan. A password whose result was lost is sent again, and it is the same one. A new plan keeps the grades that an earlier plan had when it started.
- If staff [reset](#password-resets) a student’s password after the plan was made, `rollover apply` leaves that student’s new password out. A new plan then doesn’t have it any more, so that the student keeps the one from staff.
- After a run, `rollover apply` prints the `passwords export` command for each school whose students have new passwords. It writes no file with passwords itself.

### Rehearsal

`enrollwright rehearse --plan ID --config PATH [--db PATH] [--secrets PATH]` compares a saved plan with the directories after staff did the same work by hand. It writes nothing to a directory or the database, and doesn’t decide which side is right. [Rehearse the yearly rollover](pilot-rehearsal.md) has the steps.

| Result | Meaning |
| --- | --- |
| `same` | The directory now has what the plan would have set |
| `differs` | Staff did something else, such as another OU |
| `extra` | Staff did something that isn’t in the plan |
| `not_done` | It is as it was before the plan. A note says if only a part of an update was made |

- **Counts** are by target, school and type of change. `--out FILE` also writes each difference to a CSV file, by student number, with the values before, planned and found. It never replaces a file.
- **Types of change** are those of a plan, and three more: `username` for an account with another username, `link` for a missing or changed student number, and `delete` for an account that is gone.
- **New accounts:** if staff made one, the create counts as `same`, and each thing that is different about it is a difference of its own. So a username chosen by staff is a `username` difference, not a missing account. Another email then belongs to that difference.
- **New accounts without a student number** are found like in [a scan](#adopting-existing-accounts), and get a `link` difference that says how. If only the name fits, a person has to check it. If several accounts or students fit, none is picked. Nothing is linked or saved.
- **Names:** without `--show-names` there are no names, usernames or email addresses. An OU or group is shown only if the plan has it too and its template can’t contain a name, because one that staff chose could be named after a student.
- **Extra work** is found with a copy of the accounts that `rollover preview` saves with its plan: username, email, OU, groups, status, student number, and the fields that Enrollwright writes. It covers accounts that are linked to a student or in a managed OU. For any other account, only the directory’s ID is saved. The copy has a code against edits, as the plan has. It is deleted when the first rollover plan of a later year is saved. Other plans have no such copy, so extra work can’t be found for them, and the output says so.
- **Students whom the plan left out** because of a review item can have extra work too. The note names the item.
- **Not compared:** new passwords are only counted. Entra accounts that AD syncs are left to AD if both are targets.
- **Which plans:** also one that expired or was rejected. It still can’t be applied. A plan that Enrollwright has started to apply, that was edited, or that is for another directory is refused.

| Exit code | Meaning |
| --- | --- |
| 0 | No differences |
| 10 | There are differences |
| 2 | The settings or arguments were rejected, or the plan can’t be compared |
| 1 | Any other error |

### Exceptions

The plan lists the students who did not simply move up, compared with the grades from before the summer. They don’t stop it. Without an import from before the summer there is nothing to compare, and the preview says so.

| Review item | Meaning |
| --- | --- |
| `rollover_retained` | Still active, in the same grade or a lower one |
| `rollover_skipped_grade` | Up by more than one grade |
| `rollover_school_changed` | In another school, although the old one still has a class in the new grade: more students than went from there to other schools. A class that goes on to high school is not listed |
| `rollover_graduate` | Left after grade 12 and [counts as a graduate](#graduates) |

### What waits

An account that exists keeps its OU, its groups and its fields where the template uses `.Grade`, `.School` or `.GradYear`. This is so even if only the school changed, because at a rollover many students change both. A transfer between schools in summer therefore waits too.

- A group that no template gives any more could be from last year, so no student is removed from it.
- A new account gets the grade that the SIS shows now, and so does the account of a [returning student](#returning-students).
- An account that is disabled doesn’t wait, and neither do its groups and OU.
- Everything else goes on as usual, including a group or field that uses an extra column, such as a homeroom.

### When the SIS has moved

Before the first import on or after June 1, Enrollwright saves the grade of every active student in the last import. Each later import is compared with these grades. The SIS has clearly moved once `rollover.ready_percent` of the students went up exactly one grade, in `rollover.ready_imports` imports in a row.

- **Who counts:** students who were active and below grade 12. Those whom the SIS now shows as inactive are left out. One who is only missing counts as not moved, so a partial export doesn’t look like a rollover.
- **In a row:** only the last import of each day counts. An export that is the same as the last one counts again on another day, because in a quiet summer the SIS may not change. This differs from [missing students](#account-lifecycle), because a person still has to approve the rollover.
- **Moved back:** if a later import is below the percentage, the count starts over.
- **Nothing to compare:** if there is no import from the school year before, such as for a district that starts in July, the state stays `waiting_for_sis`, and a person has to check the SIS.

### Grade or cohort

|  | Grade OUs | Cohort OUs |
| --- | --- | --- |
| Example | `/Students/High/Grade 9` | `/Students/Class of 2031` |
| At rollover | Students move to the next grade’s OU | OUs stay the same, also for [retained students](#graduation-year) |
| Password reset | Optional, off by default | Optional, offered during setup |

Password reset is a separate switch, so either type of district can use it. Resetting to a predictable default leaves accounts easy to guess until each student signs in. Enrollwright therefore suggests new passphrases with printable sheets by homeroom or school, and [warns](#first-passwords) when a template is easy to guess.

### Time needed

Google allows [10 new users per second and one OU change per second](https://developers.google.com/workspace/admin/directory/v1/limits?hl=en). At that rate 10,000 new accounts take at least 17 minutes. An interrupted run resumes where it stopped.

## Password sync

LDAP cannot sync passwords, because AD lets a program set a password but never read one. The only moment to catch a password is [when it is set or changed](https://knowledge.workspace.google.com/admin/users/how-does-password-sync-work?hl=en), inside the domain controller that handles the change. Enrollwright 1.0 relies on three routes that already work.

| Route | Best for | How it works | Limits |
| --- | --- | --- | --- |
| Google Password Sync | AD with Google | Google’s free tool on each writable domain controller sends a salted hash to Google | One way, AD to Google; existing passwords sync only after the next change |
| Single sign-on | Entra with Google | Students sign in to Google [with their Microsoft account](https://support.google.com/chrome/a/answer/12103994), so there is no second password | Chromebook sign-in needs extra setup and testing |
| Enrollwright [reset page](#help-desk-page) | Entra without single sign-on | Staff reset a password in Enrollwright, which writes it to both systems | Changes made elsewhere are not seen |

### What Enrollwright does itself

- It writes the same first password to every target, so new accounts match from day one.
- A plan says so when a new account or a new password must be changed at the next sign-in. Otherwise the account doesn’t ask for a change.
- In AD districts it sets “must change at next sign-in” only in AD. A change forced in Google would not travel back to AD.
- With single sign-on it sets the flag only in Microsoft, since Google [ignores its own flag](https://developers.google.com/admin-sdk/directory/reference/rest/v1/users) for those users.
- It checks that each writable domain controller has Password Sync installed and running, and alerts when one does not.

### First passwords

A first password is made when a plan is applied, just before the student's first account is created. It is saved, encrypted, before any directory gets it.

- **`passphrase`** gives grades 3 to 12 three words and two digits, such as `Maple-River-Candle-47`. PK to 2 get two shorter words, such as `Frog-Lamp-27`. A higher `password.min_length` adds words. The student's name and username are never in it, because AD refuses that. The word list is Enrollwright's own; see `internal/passwords/README.md`.
- **A template** must give 8 to 100 plain ASCII characters, and at least `password.min_length`. Otherwise the student gets a `template_failed` item, and no account is made in any target.
- **A warning** is shown by `config check`, `preview`, `plan create` and `rollover preview` if a template uses only things that others can know: the student number, name, username, grade, school or a birth date.
- **The same password** goes to every target, also when a plan is resumed or when a later plan adds the account in another target. If the first password is erased by then, the new account gets another one.
- **Must change at the next sign-in** is asked for in one target only: AD if it is a target, or else Entra, or else Google.
- **Erased after 14 days.** Every command that writes to the database first removes expired passwords from its files. They are never used or printed after that time, even if no command has run. If another program is reading the database at that moment, the next command clears the files.
- **An account that is created turned off** gets another first password when it is turned on. The one from its creation could be erased by then, and is never printed.
- **If the data key is lost,** a student whose account may already have the password gets no further accounts until it expires, and the run says why. Other students get a new password.

`enrollwright passwords export --school CODE --out FILE --config PATH` writes a web page to print and cut up, with one slip for each student.

- A slip has the name, grade, username, email and password, and says where the password works. Slips are grouped by `source.extra.homeroom` if it is mapped, and otherwise by grade.
- It has the school's active students whose password was really set in an account. A student whose change has an unknown result is named by number on the screen instead. Applying the plan again settles that.
- It can be written again until the passwords are erased. A password that was changed in a directory since then still shows the first one. After a [reset by staff](#password-resets), the student is left out.
- The file is never replaced, and on Linux only its owner can read it. Anyone who has it can sign in as those students, so print it and delete it.
- The audit log gets one event before the file is written and one with the result, with the person, the school code and the number of students.

**On the dashboard,** the page “Password sheets” at `/sheets` opens the same sheet, in a new tab. The people who may [reset passwords](#help-desk-page) can use it: admins for every school, and the `helpdesk` role for its own schools.

- The page lists the schools with something to print, with the number of students and when the first password is erased. Students with an unknown result are listed by number.
- **Recorded first:** if the first audit event can’t be saved, no password is shown. The second event says whether the sheet was sent to the browser. It can’t tell if it was printed. Opening or refreshing a sheet again makes two more events.
- **Admins are told:** their home page lists who opened sheets in the last 24 hours, also with the command. There is no limit, because one person may have to print every school in a day.
- **Another school** gets the same answer as one that doesn’t exist, and asking for it is recorded.
- **During a run** it waits up to 30 seconds for the database and then opens nothing, because the sheet could miss students.
- **Not stored:** the browser is told not to keep the page, and nothing is written on the server. Someone can still save the page, so the sheet tells them not to. The sheet’s style is the only one written in a page that the browser may use, by its checksum.
- **No new sign-in** is asked for. Google [doesn’t support that](https://developers.google.com/identity/siwg/security-bundle), and the usual [checks of a session](#dashboard-sign-in) apply.

The exit code of the command is 0 if the page was written, 2 if the settings or arguments were rejected or no student has the school code, and 1 if there is nothing to print or something else failed.

### Password resets

`enrollwright passwords reset --student-number N --config PATH` gives one student a new passphrase in every target, and shows it once on the screen. It is a passphrase also in a district that uses a template for first passwords, because a template can be easy to guess.

**Refusals.** Nothing is changed in any target if one of these is true, because the passwords would differ:

- The student is not active in the latest import, or no account is linked to them.
- One of their accounts is turned off.
- One of their accounts is in a target that is [turned off](#applying-a-plan).
- One of their accounts must not be touched, by the same [refusals](#limits-on-every-run) as in a run.

A target where the student has no account is named, and the others are reset. An account that is made there later gets another password.

**Order.** AD or Entra is written first, then Google. The password is saved, encrypted, before anything is sent. Each write is tried as often as in a run, and has two events in the [audit log](#audit-log), which never have the password.

| What happened | The password | Afterward |
| --- | --- | --- |
| Every write worked | Is shown | Nothing is saved |
| The first write was refused | Is not shown. The old one still works | Nothing is saved, and an earlier reset that waits for a retry still does |
| The first write had no clear answer | Is not shown. The old one may or may not work, and no other target is written | The student is out of step until another reset |
| A later write failed | Is shown, with the target that doesn’t have it | The password stays saved for a retry, and the student is out of step |

- **Retry:** `enrollwright passwords retry` sends every saved password again, after the same checks as a reset. The [background service](#background-service) does the same at the start of each run. If it works, the warning is gone and the password is erased.
- **A newer password wins.** If an account that has the reset password changed in any way since, the student may have chosen another password. The retry then sends nothing and erases the saved one, and the student needs another reset. In AD, one case can’t be noticed: someone resets the password again in AD’s own tools, and also makes the student change it at the next sign-in, before the student has done so.
- **A newer reset** cancels the retry of an older one.
- **Out of step:** `enrollwright passwords status` lists these students by number, with what to do.
- **Erased after 14 days.** A password that is still saved then is erased like a first password. The student stays out of step until another reset.
- **First passwords:** a reset erases the student’s saved first password, so no sheet shows an outdated one. `apply` leaves out a new password from a plan that was made before the reset.
- **A newer plan:** if a plan made after the reset gives an account a new password, such as at the [rollover](#running-the-rollover), the one from the reset is erased and never sent again. The student is out of step until every account of the reset has the newer one.
- **Must change at the next sign-in** follows `password.force_change_from_grade`, in the same target as for a first password. The exception is a district with Entra and Google but not AD: there, nobody is asked to change it. A change in Entra doesn’t reach Google, and the settings don’t say whether the district uses single sign-on.
- **One at a time:** a reset can’t run while another command writes to the database, such as `apply`. It says so and changes nothing.
- **Only the student’s accounts are read.** The reset searches each target for the student number, and reads each account it finds again by its ID. It also reads the accounts that Enrollwright remembers from [earlier plans](#deleted-accounts), because a search can lag behind: Google says that a new account can take [up to 36 hours](https://developers.google.com/admin-sdk/directory/v1/guides/search-users) to show, and Entra gives no time. If a target still shows no account of the student, all its accounts are listed, which can take minutes in a large Google Workspace.
- **Two accounts with the same number** are refused if the search shows both, or if Enrollwright remembers the one it doesn’t show. One case can’t be noticed: someone has just put the number on a second account in the directory’s own tools, and the search doesn’t show that yet. The second account then keeps its old password. The next plan that sees both flags the student as `duplicate_accounts`.

The exit code is 0 if every account has the password, 12 if some don’t or may not, 2 if the settings or arguments were rejected, and 1 if the reset was refused or something else failed. `status` and `retry` give 12 if any student is still out of step.

### Help desk page

The [dashboard](#dashboard-sign-in) has a page for the same reset, at `/passwords`. The `helpdesk` role can use it for the students of its own schools, can print their [password sheets](#first-passwords), and can do nothing else. Admins can use it for every school. Viewers and operators can’t, unless they are also listed under `helpdesk`.

1. **Search** by a whole student number, a whole username, or the beginnings of names in any order. Accents and uppercase don’t matter. At most 25 students are shown.
2. **Confirm** the name, student number, grade and school. A student who isn’t active in the latest import can’t be reset.
3. **Result:** the passphrase, which directories have it, and what to do about the others.

- **Other schools:** a student of another school gets the same answer as one who doesn’t exist, and asking for one is recorded. The school is checked again just before the reset, with the settings and the import as they are then.
- **Shown once:** each confirm page allows one reset, within 15 minutes. Browsers send a form again when its answer is refreshed, and that neither shows the password nor resets it again. If the browser never got the answer, sending the form again in the same session shows it. The password is kept in memory only, for at most 5 minutes after the reset.
- **Limit:** one person may reset `dashboard.resets_per_hour` passwords in any hour, admins too. A refused reset counts, but not one that only found the database busy. The count comes from the audit log, so a restart doesn’t clear it.
- **Alert:** when someone reaches the limit, the audit log gets a `password_reset_limit` event, at most one an hour for each person, and the home page shows it to admins for 24 hours. An [alert](#alerts) is sent too, without the person’s name.
- **During a run** a reset waits up to 30 seconds for the database. Then it says that a run is in progress, and nothing is changed.
- **Slow directories:** a reset may take up to 10 minutes, because it lists a whole directory if the student [seems to have no account there](#password-resets). A proxy in front of the dashboard may give up earlier.
- **Audit log:** a `password_reset` event has the staff member’s sign-in name, their ID at Microsoft or Google, and the student number. If the reset is refused, a second one has the reason. Each write to a directory has its usual two events.
- **Privacy:** searches are sent in a form, not in the address, so names stay out of browser history and proxy logs. A directory’s own error message is neither shown nor logged.

### Why not write our own agent

A custom agent would be a native library loaded into the Windows security process on [every domain controller](https://learn.microsoft.com/en-us/windows/win32/secmgmt/password-filter-programming-considerations). It would see every password in plain text, and a crash could take the controller down. Attackers use [the same technique](https://attack.mitre.org/techniques/T1556/002), so security tools may flag it. Google already ships one, so Enrollwright builds its own only if pilots show a real gap.

## Safety, security and privacy

The worst likely failure is a broken export that disables every student on a school morning. These limits come before any code that writes to a directory.

### Limits on every run

The numbers are proposed defaults, to be tuned with pilot districts.

| Check | Default | If it trips |
| --- | --- | --- |
| Active students drop between imports | More than 5% | Import is rejected, unless a person [accepts that one export](#accepting-an-export-over-a-limit) |
| Active students left since the latest import, even if others joined | More than 5% of active students and more than 2 | Same |
| Accounts to disable in one run | More than 2% of active accounts and more than 10 | Whole plan waits for approval |
| Accounts to create in one run | More than 10% of active accounts and more than 25 | Whole plan waits for approval |
| Accounts to turn on in one run | The same | Whole plan waits for approval |
| Accounts to move to another OU in one run | The same | Whole plan waits for approval |
| Account is outside the managed OUs or not linked to a student | Always | Enrollwright refuses to touch it |
| Account has an admin role | Always | Enrollwright refuses to touch it |
| No [scan](#adopting-existing-accounts) has finished for the target | Always | No account is created there |
| An unlinked account may be the student’s | Always | No account is created for the student |
| Directory changed after the plan was made | Always | That change is skipped and planned again |

- A count exactly at a limit doesn’t trip it.
- **Dropped students:** the number of active students is compared with the latest import. From `lifecycle.graduates_from` to `rollover.closes`, students in grade 12 who are now inactive with the exit reason `graduated` don’t count, because a whole class leaves on one day. New students make up for these graduates first, and only those beyond that number make up for other losses. An export that leaves graduates out, as OneRoster files do, has to be accepted once a year.
- **Students who left:** this catches an export that swaps many students for others while the total stays the same. Likely causes are a wrong `source.student_key` or `source.columns` setting, lost zeros at the start of the student numbers, or an export from another district. A student counts if they were active in the latest import and are now missing or not active. New students make no difference. The same graduates as above don’t count. The percentage is `limits.max_import_drop_percent` for both limits, and the minimum can’t be changed.
- **Disables, creates, enables and moves:** these are counted for each target on its own. If one target is over a limit, the whole plan waits. Only accounts that Enrollwright may touch count as active, because staff accounts would raise the limit. The numbers for creates, enables and moves can’t be changed. Enables have a limit because a wrong export or setting could show former students as active. Pre-enrolled students whose accounts are turned on count too.
- **Moves** have a limit because a wrong school code in an export, or a mistake in `placement.ou`, could move everyone. The move of an account that is off, or that the same plan turns off, doesn’t count, because disables have their own limit. An account that is turned on again and moved counts for both. The first plan after [adopting accounts](#adopting-existing-accounts) often moves most of them, so it may need approval. In a [rollover plan](#running-the-rollover) moves don’t count, because it always needs approval.
- **Refusals:** no setting and no approval turns one off. If one change to an account is refused, all its changes in that target are left out and it becomes a review item. The rest of the plan goes on.
- **Only what the kind says:** each kind of change may set only its own values, such as a move only the OU. An update can’t set a student number, a username, the OU or whether the account is on, and a new account gets the number of the student the change is for. If a plan has any other change, the check fails and nothing is applied. Enrollwright never makes such a plan. Only [`adopt apply`](#adopting-existing-accounts) can write a student number to an existing account, with a check of its own, and it can write nothing else.
- **Two checks:** a plan is checked when it is made, and again just before it is applied, against the directory as it is then. If the second check finds that approval is needed and there is none, nothing is applied.

| Review item | Meaning |
| --- | --- |
| `outside_managed_ous` | The account is, or would be put, outside `placement.managed_ous`. It also reports an OU that would have to be created outside them |
| `not_linked` | The account doesn’t belong to the student the change is for, or that student was never imported |
| `protected_account` | As under [Plans](#plans) |
| `scan_needed` | Nothing has looked yet for accounts that students already have in the target, so none is created there. One item for each target |
| `account_may_exist` | As under [Usernames](#usernames) |
| `duplicate_accounts` | Since the plan was made, another account got the student’s number, or a new account would now be a second one. An account that an earlier run of the plan made is not a second one |

New installs start in preview mode. A person [turns on writes](#applying-a-plan) for each target separately.

### Accepting an export over a limit

A rejected export stays where it is, and the message gives it an ID. The message also says which limits it is over. After checking that the students really left, such as when a school closed, run:

`enrollwright import accept ID --reason TEXT --config PATH [--db PATH] [--secrets PATH]`

This imports that one export. The ID no longer works once the file, the settings for reading it or the saved students change. For a OneRoster export with role dates, it works only on the same day. Two events in the [audit log](#audit-log) record the numbers, the reason and the operating system user: one before the students are saved and one with the result. If the first can’t be saved, nothing is imported.

### Credentials

- **AD:** a normal service account with rights only on the student OUs and on the members of the student groups, over encrypted LDAP. Its password is stored as `active-directory-password`. [Set up Active Directory](active-directory-setup.md) lists each right and the reason for it. A managed service account, which has no password to store, [may come later](https://github.com/wielandtech-labs/enrollwright/issues/85). Moving an account between OUs [needs a delete right](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-adts/6db12dc8-79d8-4d98-900c-04df669b68ee) in AD, so the service account could delete the users in those OUs. Enrollwright has no delete.
- **Entra:** an app that signs in with a certificate. It may read the directory, and has the [User Administrator role](https://learn.microsoft.com/en-us/graph/api/user-update?view=graph-rest-1.0) on one administrative unit of students, which password resets need too. Creating accounts needs two permissions for the whole tenant. [The setup guide](entra-setup.md) lists what each call needs. The certificate and its private key are stored together as `entra-certificate`, in PEM form.
- **Google:** a service account that holds two custom admin roles, without domain-wide delegation. See [Google Workspace](#google-workspace).
- **Dashboard:** sign-in through the district’s Microsoft or Google accounts, with separate viewer, operator, admin and help desk roles.

Credentials are stored on the server that runs Enrollwright, one file each.

- `enrollwright secrets set NAME` asks for the value without showing it, or reads it from standard input. It is never an argument. Line breaks at the end are dropped.
- `enrollwright secrets list` prints names only, and `enrollwright secrets delete NAME` removes one. No command prints a value.
- `--secrets PATH` names the folder. The default is `secrets` in the current folder. Names use lowercase letters, digits, `-` and `_`.
- Enrollwright checks the folder and every file in it before using any of them, and stops if other accounts have access.

| System | How a file is protected | Who may have access |
| --- | --- | --- |
| Windows | Encrypted for that machine with DPAPI, plus file permissions | Administrators, SYSTEM, the account running Enrollwright, and single accounts someone added. Any other group is refused |
| Linux | File permissions only; it is not encrypted | The file’s owner. If root owns the file, its group may read it too |

- **Windows service account:** add `--service-account NAME` to `secrets set` once. The account can then read the folder, including credentials added later. Accounts that several services share, such as Network Service, are refused.
- **Linux:** run `secrets` commands, `audit new-key`, `import accept`, `apply`, `passwords`, `target` and `plan` commands, and `preview` with a real directory, as the user the service runs as. Anyone who can read a backup of the folder can read the credentials, so leave it out of backups or encrypt them.
- **Containers:** mount secrets with mode 0400, or 0440 if root owns them and Enrollwright does not run as root. Docker’s default of 0444 is refused.
- **Data key:** the file `data-key` in the same folder encrypts first passwords with AES-256-GCM. Each is tied to its student, so it can’t be read as another’s. Enrollwright creates the key when it is first needed and never replaces it. A read-only mounted folder must supply it: 32 random bytes in base64, such as from `openssl rand -base64 32`.
- **Dashboard:** `dashboard-client-secret` is the client secret from Microsoft or Google, and `dashboard-tls-key` is the private key of the dashboard's certificate. `metrics-token` is what a monitoring tool sends to read [the metrics](#metrics).
- **Alerts:** `smtp-password` is the password for the mail server, and `alert-webhook-secret` is the key that signs webhooks.
- **Audit key:** the file `audit-key` in the same folder protects the audit log and [saved plans](#saved-plans) against edits. It is made and supplied like the data key, but is separate, so losing one doesn’t affect the other.
- **Moving to another server:** Windows credentials can’t be read on another machine, so set them again. If the data key is lost, reset any first password that was not handed out yet. If the audit key is lost, run `enrollwright audit new-key`.

### Active Directory

[The setup guide](active-directory-setup.md) lists the rights that the service account needs. The connection is always LDAPS, on port 636, and the controller’s certificate is checked.

- **Student number:** `employeeID`, which holds at most 16 characters. The username is `sAMAccountName` and, in a new account, also its name in the OU (CN).
- **Sign-in name:** the UPN is the student’s email address, and changes with it.
- **Groups:** a group’s name is its `sAMAccountName`. Only direct members count.
- **Refused:** accounts in one of Microsoft’s protected groups, directly or through other groups, and those with `adminCount` set to 1. An account in a group that can’t be read counts as one of them. This is checked again right before each change. Students are also never added to a group that gives such rights.
- **Version:** worked out from the values read, because AD’s own change number also goes up when a student signs in, and doesn’t when they join a group.
- **Passwords:** AD doesn’t show a password. If the answer to a `set_password` was lost, Enrollwright signs in once as the student to see whether it was made. “Must change at the next sign-in” is `pwdLastSet`, which is sent with every password.
- **`target check active_directory`** asks AD which rights the service account has, and sends nothing that could change something. AD doesn’t say whether the rights to delete a user, which moves need, and to reset a password are there.

### Google Workspace

[The setup guide](google-setup.md) lists the roles and scopes. [Decision 0002](decisions/0002-google-access.md) says why there is no domain-wide delegation. The service account’s key file is stored with `enrollwright secrets set google-service-account`.

- **Student number:** an external ID of the custom type `enrollwright_student_number`. The username is next to it, as `enrollwright_username`, because Google has no field for one. Without it, the username is the part of the email before the `@`. An account with two different student numbers is not touched. All other external IDs are kept.
- **Fields:** the department, title, office and company are the department, title, location and name of the primary organization of the user, or of the first one if none is primary.
- **Groups:** a group’s name is its address without `@` and `google.group_domain`. A group in another domain needs its whole address in `groups`. Display names are not used, because several groups can have the same one. Only direct members count.
- **On and off:** disabling sets `suspended`. An archived account counts as off. Enrollwright never changes `archived`, so it refuses to turn such an account on.
- **Refused:** accounts with `isAdmin` or `isDelegatedAdmin`, and guests. This is checked again right before each change. If Google shows only part of an account, reading stops, because the admin flags could be missing too.
- **Passwords:** Google doesn’t show whether a password changed. A repeated `set_password` therefore sets the same password again, and a password that someone else set after the plan was made is not noticed. “Must change at the next sign-in” is `changePasswordAtNextLogin`, which is sent with every password, on or off.
- **Speed:** at most 10 new accounts and 1 new OU per second, and 35 requests per second in all. Members are read group by group, so thousands of groups, such as those of Google Classroom, make a preview take minutes.
- **Tried again:** 429, every 5xx, and 403 with the reason `userRateLimitExceeded`, `rateLimitExceeded` or `quotaExceeded`. Any other 403 is an error. If Google still shows an account as it was before Enrollwright’s own last change, the next one waits.
- **`target check google`** tests reading by reading. To test writing it sends requests that can’t succeed, such as a new account without a name, and looks at how Google refuses them. The result is `ok`, `missing` or `not confirmed`. The exit code is 1 if anything is missing. That Google checks permissions before the request itself has not been confirmed on a real tenant yet.

### Student data

- Enrollwright sends no usage data. A district’s own tool can [read a few numbers](#metrics), none of them about a student. Logs use student numbers, never names, birth dates or passwords.
- First passwords are encrypted, shown to authorized staff, and erased after 14 days. A [reset](#password-resets) password is shown once, and saved only while a directory doesn’t have it yet.
- Every change is written to an append-only audit log with the time, the reason and the person who approved it.
- Developers and coding agents use generated students only. Real exports never enter the repository or an issue.

### Audit log

The log answers who changed an account, when and why.

- Each change has two events, one saved before it and one with its result. If the first can’t be saved, the change is not made. If the second can’t be saved, the run stops. A change with only a `started` event may or may not have been made.
- An event holds the time in UTC, run, plan, target, student number, type of change, field names, reason, the person who started the run, the approver and the result. The approver is empty if the plan needed no approval. Each start of `apply` is a new run, so a resumed plan has several.
- Old and new values are kept only for OU, status and groups. Passwords never are. An event that contains the change’s password is refused, unless the district uses the student number as the password.
- The result is one of a few fixed words, such as `ok`, `refused` or `failed`. A directory’s own error message can contain a name, and the log can’t be cleaned up later.
- The log also takes events that change no account, such as [sign-ins](#dashboard-sign-in), printed password sheets, a missed [rollover window](#year-rollover), a rollover that a person [ended](#running-the-rollover), a [graduation year](#graduation-year) that a person set, a new account [allowed](#deleted-accounts) in place of a deleted one, a [scan](#adopting-existing-accounts) for existing accounts and each `no`, [accepted exports](#accepting-an-export-over-a-limit), requests on the [help desk page](#help-desk-page), and runs that a person [started or stopped](#starting-runs-on-the-dashboard) on the dashboard (`start_run` and `stop_run`).
- `enrollwright audit search --student-number N --since DATE --format csv` shows events. Dates are in UTC, and each option can be left out.

Each event carries a code (HMAC-SHA256) made with the audit key from its contents and the code of the event before it. `enrollwright audit verify` checks them all and names the first bad event. It can’t notice:

- **Removed newest events.** `verify` prints the last event’s number and code. Note them outside the server, and give them to `enrollwright audit verify --expect NUMBER:CODE` later. It fails if that event is gone or was replaced.
- **Edits by someone who has the audit key**, such as an administrator of the server.

If the key is lost, nothing can be changed until someone runs `enrollwright audit new-key --reason TEXT`. The log records the operating system user who did that and the reason. A key that is there but can’t be read is kept in the secrets folder as `.audit-key-` and random letters. Older events stay readable, but `verify` reports that they can’t be checked.

### Dashboard sign-in

If the settings have a `dashboard` section, [`enrollwright serve --config PATH`](#background-service) serves the dashboard. Staff sign in with the district's Microsoft or Google accounts, using OpenID Connect. Students can't sign in, because only people with a role get in.

```yaml
dashboard:
  url: https://enrollwright.example.org
  listen: '0.0.0.0:443'
  certificate: 'D:\enrollwright\dashboard.pem'
  sign_in: microsoft           # or google
  tenant: 11111111-2222-3333-4444-555555555555
  client_id: 66666666-7777-8888-9999-000000000000
  roles:
    viewer: [aaaaaaaa-0000-4000-8000-000000000001]
    operator: [aaaaaaaa-0000-4000-8000-000000000002]
    admin: [aaaaaaaa-0000-4000-8000-000000000003]
    helpdesk:
      - member: aaaaaaaa-0000-4000-8000-000000000004
        schools: ['100', '200']
```

| Key in `dashboard` | If left out | Allowed |
| --- | --- | --- |
| `url` | Required | The address people type, without a path. It must start with `https://`, except for `localhost`, `127.0.0.1` and `[::1]` |
| `listen` | Required | An IP address and port. `0.0.0.0` means every network |
| `certificate` | Required unless `listen` is an address only this server can reach, such as `127.0.0.1` | A PEM file with the certificate and any intermediate ones. The private key goes in the secrets folder. A renewed certificate needs a restart |
| `sign_in` | Required | `microsoft` or `google` |
| `tenant` | Required for `microsoft` | The district's Entra tenant ID. Its name won't do, and the tenant of personal accounts is refused |
| `domain` | Required for `google` | The district's Google Workspace domain |
| `client_id` | Required | The ID that Microsoft or Google gave the app |
| `roles` | Required | One or more of `viewer`, `operator`, `admin` and `helpdesk`. The first three are lists of Entra group IDs for `microsoft`, or of email addresses for `google`. Nothing can be listed twice in them |
| `roles.helpdesk` | Nobody | A list. Each item has a `member`, which is a group ID or an email address as above, and `schools`, a list of school codes as Enrollwright saves them. A member can be listed here once, and can also have another role. New schools have to be added by hand |
| `metrics` | `false` | `true` or `false`. Serve [numbers for a monitoring tool](#metrics). They need the credential `metrics-token` |
| `resets_per_hour` | `30` | 1 to 200. How many passwords one person may [reset](#help-desk-page) in an hour |

**Set up the app.** Create a web app for one tenant in Entra, or an internal app in Google Cloud. Its redirect address is `url` followed by `/auth/callback`. Store its client secret with `enrollwright secrets set dashboard-client-secret`. In Entra, also add the groups claim to the ID token. Microsoft leaves the groups out for anyone in more than 200, unless the app is set to send only the groups assigned to it.

**Who gets in**

- The ID token must be signed by Microsoft or Google, be for this app and this sign-in, and come from the district's tenant or domain.
- A viewer can read, an operator can also approve plans, [start and stop runs](#starting-runs-on-the-dashboard) and add or end holds, and an admin can also turn targets on or off, [reset passwords](#help-desk-page) and [print password sheets](#first-passwords). The settings file can't be edited in the dashboard. Someone with several of these roles gets the highest one. The help desk role is separate from them: it only allows resets and password sheets, in the schools listed with it. Someone in several help desk groups gets the schools of all of them.
- Microsoft roles never go by email address, because Microsoft says [not to use one to decide access](https://learn.microsoft.com/en-us/entra/identity-platform/optional-claims-reference). Google's ID tokens don't list groups. If an address in `roles` is given to another person later, that person gets the role, so remove staff who leave.
- Roles are read from the settings on every request. A change to any other dashboard setting needs a restart. Until then, or while the settings file has a mistake, nobody can use the dashboard, except someone who already used an emergency link.
- Every 10 minutes the browser is sent to Microsoft or Google to confirm the sign-in, without asking the person. A lost group or a closed account therefore takes effect within 15 minutes, once the provider itself knows about it.
- A session ends after 30 minutes without use, after 8 hours, and when Enrollwright restarts.

**Protections**

- If `listen` is not a local address, the dashboard serves only HTTPS. A proxy on the same server can provide HTTPS instead. It must pass on the `Host` header, and requests for any other host are refused, except for [`/healthz`](#health-checks).
- Cookies are sent only over HTTPS, and scripts can't read them. Safari doesn't keep them on `http://localhost`.
- Forms sent by another website are refused. Pages load nothing from outside the server and can't be shown inside another site. Apart from the [password sheet](#first-passwords), no page has a style written in it. The only script is a copy of [htmx](https://htmx.org), and the browser runs no script that is written in a page. htmx is set to keep no pages in the browser, because they have student names in them.
- Every route names the role it needs, or that it is public: only signing in, the style and script, and `/healthz` are. [`/metrics`](#metrics) takes a token instead of a role. The program does not start if one doesn't.

**Emergency access.** If Microsoft or Google sign-in doesn't work, `enrollwright web local-login --config PATH` prints a link. It works once, within ten minutes, and gives admin access for at most an hour, or 15 minutes without use. Run it as the user the service runs as. Opening the link shows a button, so a mail or chat program that checks links doesn't use it up. Only a hash of the link is saved. The command needs a settings file without mistakes.

**Audit log.** Sign-ins, failures, lost roles, new emergency links and their use are recorded. A sign-in that can't be recorded is refused.

- An event for a failed sign-in has the person `unknown`, never the address, because it could be a student's. If the account belongs to the district but has no role, the reason has its Microsoft or Google ID, so that an admin can look it up.
- After 100 failures of one kind in an hour, the rest of that kind are not recorded in that hour, because anyone who can reach the dashboard could otherwise fill the log. The kinds are failures with a district account, failures with an emergency link, and all others.
- The regular 10-minute checks are recorded only if they fail for a reason other than the person being signed out.

**Source code.** Every page links to the exact source of the running version, as the AGPL requires. A normal build links to its commit in this repository. If you change Enrollwright, build it with `make build SOURCE_URL=https://...`. `serve` refuses to start if the build has uncommitted changes and no such link. It can't tell if a commit is missing from this repository, so a fork must always set the link.

### Dashboard pages

| Page | What it shows | Who can change something |
| --- | --- | --- |
| Home | The last import, the last run, the plans that wait for approval or can be applied, and warnings, such as alerts that don’t arrive | Operators import the export and make a plan |
| Plans | Every plan, newest first. A plan has the limits it is over at the top, then a summary, then its changes, with filters for school, change and target | Operators approve, reject or apply |
| Runs | Every run of the service, newest first: who or what started it, its progress, its result, and the changes it did not make | Operators stop a run or go on with its plan |
| Pending disables | The students whose accounts will be turned off later, from the last preview or run | |
| Holds | The current [holds](#account-lifecycle) | Operators add and end them |
| Review items | What the last preview or run could not decide | |
| Rollover | The [status](#year-rollover), the newest rollover plan and the students who [did not simply move up](#exceptions) | Operators preview and finish the rollover |
| Audit log | The [events](#audit-log), newest first, by student number and day | |
| Targets | Which targets are on, and who turned them on | Admins |
| Password sheets | The schools with [first passwords](#first-passwords) to print | Admins and the help desk role open sheets |

- **Who sees what:** apart from the password sheets, viewers, operators and admins see every page, with the names, usernames and email addresses of students. The help desk role sees only the pages to [reset a password](#help-desk-page) and to [print password sheets](#first-passwords).
- **Approving** needs a reason. If the plan turns accounts off, the person also types how many. It is the number of accounts, so a student with accounts in two directories counts as two. With a wrong number, nothing is approved. A reason to reject is optional.
- **A plan that has changed:** all rules for [saved plans](#saved-plans) are checked again when the form is sent. If the plan expired while the page was open, the page says why and how to make a new one.
- **During a run** any other form waits up to 30 seconds for the database. Then it changes nothing and says that a run is in progress.
- **Turning a target on** needs a tick that a preview or a plan was looked at. It is refused if the settings name another directory by then than the page showed.
- **Errors** from a directory or the database are not repeated on a page or in the output of `serve`, because they can hold a name. The output names a command that shows them.
- **Without scripts** every page works. With them, a filter changes the list without loading the page again.
- **Accessibility:** every page works with the keyboard alone. `make test-browser` opens the pages in Chrome, light and dark and in a wide and a narrow window, and checks them against the rules of WCAG 2.1 AA that [axe-core](https://github.com/dequelabs/axe-core) can test. A program can't find every problem.
- **Speed:** lists have 100 rows on a page. A plan with 10,000 changes opens in less than two seconds.

### Starting runs on the dashboard

An operator can do everything from a new export to a finished rollover in the browser. Accepting a rejected export, linking existing accounts and allowing a new account in place of a deleted one still need the command line. New passwords are printed on the page [Password sheets](#first-passwords), by admins and the help desk role.

| Button | Page | Same as |
| --- | --- | --- |
| Import and make a plan | Home | `plan create` |
| Apply this plan, Go on with this plan | A plan, or a run that applied one | `apply`, or `rollover apply` for a rollover plan |
| Preview the rollover | Rollover | `rollover preview`. The person ticks the grades that get new passwords and, if the SIS has not clearly moved, the school year |
| Finish the rollover | Rollover | `rollover finish` |
| Stop this run | A run | Stopping the service, for this run only |

- **The same rules hold** as for the command line: [limits and refusals](#limits-on-every-run), approval, the 24 hours of a plan, and the check for edits. They are checked before the run starts and again during it. The dashboard has no way around them.
- **Carried out by the service.** The run goes on if the person closes the page or signs out. A `dashboard` section is enough, and no `schedule` is needed.
- **One press, one run.** Each form has the number of the newest run when the page was made. If another one has started since, nothing starts, and the person sees that run. So pressing twice, or in two browsers, starts one run. If a command line has the database, the form waits up to 30 seconds and then starts nothing.
- **A plan before any target is on** is saved too, with a warning that its usernames become permanent. A scheduled run saves none then.
- **The page of a run** loads its state every 5 seconds. That doesn't count as use of the dashboard, so the [30 minutes](#dashboard-sign-in) without use still end the session.
- **Stop** finishes the change that is being made. The plan can go on later.
- **If the service stops or crashes,** the page of the run says so. It doesn't go on with a run that a person started, so an operator presses "Go on with this plan".
- **Changes that were not made** are listed with the reason in Enrollwright's words, never with the directory's own error.
- **Names:** the plan, the changes and the audit log have the sign-in name of the person who started the run. The audit log also has `start_run` and `stop_run`.

### Hosting student data

A hosted version that holds student records would make the project a vendor under the Family Educational Rights and Privacy Act (FERPA), usually as a [school official under the district’s direct control](https://www.troutman.com/insights/student-privacy-concerns-when-educational-institutions-outsource-the-ferpa-school-official-regulations/). State student privacy laws and district contracts add to that. A lawyer should review this before any hosted pilot.

## Technology and hosting

Enrollwright is one Go program with an embedded database and web dashboard. A technician installs a single file, with no separate database or runtime to maintain.

| Part | Choice | Reason |
| --- | --- | --- |
| Language | Go | One file for Windows and Linux; no runtime to patch |
| Database | SQLite, through a driver without C code | No database server; simple backups |
| Dashboard | Server-rendered HTML with small amounts of htmx | No separate front-end build |
| AD | `go-ldap` over LDAPS | Encrypted connection is needed to set passwords |
| Entra | Microsoft Graph over plain HTTPS | A small client for the few calls needed |
| Google | Google’s official Go client for the Directory API | Maintained by Google |
| Installs | Windows service, systemd unit and Linux container | Most AD districts run Windows Server |
| License | AGPL 3.0 or later | Anyone who runs a changed version as a network service must offer its users the source |

Microsoft also offers an [API for provisioning from outside systems](https://learn.microsoft.com/en-us/entra/identity/app-provisioning/inbound-provisioning-api-concepts). It needs an Entra ID P1 or higher license, and it does not document setting a chosen password. Enrollwright uses the regular Graph user calls instead.

### Database file

- `--db PATH` names the database. The default is `enrollwright.db` in the current folder. It must be on a local disk.
- `enrollwright import` refuses a database that does not exist, because a mistyped path would look like a district with no students. Add `--create-db` for the first import.
- A command that writes to the database locks it until the command finishes. A second one stops with an “already running” error. The background service takes the lock for each run, not for as long as it is up, so that people can still approve plans from the command line.
- Reading and backing up need no lock. Neither do signing in to the dashboard and sending alerts, which write only audit events, emergency links and what was sent, so people can sign in during a long run. A run lets a waiting sign-in write first, but waits no longer than a second for it before each of its own writes.
- `enrollwright db backup PATH` makes a consistent copy while Enrollwright is running. It never overwrites a file.
- Backups leave out [first passwords](#first-passwords) and those of unfinished [resets](#password-resets), which must not outlive their 14 days. After a restore, reset any password that was not handed out yet, and those that `passwords status` lists.
- To restore, stop Enrollwright, move `enrollwright.db` and any `enrollwright.db-wal` and `enrollwright.db-shm` away, and put the backup in place under the name `enrollwright.db`.
- The database and its backups hold student names. On Linux only their owner can read them. On Windows they get the permissions of their folder.

### Testing with flat files

The whole system can run on files alone, so development needs no district, AD server or cloud tenant. CSV exports in PowerSchool format go in. A file target stands in for AD, Entra or Google and keeps its accounts in a CSV anyone can open and compare.

A file target behaves like a real directory where it can. It refuses admin and read-only accounts, notices edits made after a plan, and accepts a repeated change without doing it twice. It keeps passwords only as salted hashes. It cannot create OUs, because an empty OU has no row to live in; a placement is only text. Reports call it a file, such as `google (file)`, and one run at a time may write to it.

The `file_targets` setting chooses it. Targets that are not named there are real directories.

```yaml
targets: [google]
file_targets:
  google: 'testdata/directory/google.csv'
```

The repository includes a small fictional district with spring, transfer and rollover exports, plus two broken ones. Real test tenants are needed only to check each connector before release, because files cannot reproduce rate limits, delays or permission errors.

For larger districts, `enrollwright devdata` writes made-up students as `mapped`, `powerschool` or `oneroster` files. The same seed always gives the same files. `--timeline` writes one export for each day from September 1, 2026 to August 31, 2027, and `--fault` writes a broken export. The OneRoster files hold active students only, because the standard has no way to mark a student as withdrawn or pre-enrolled in a full export. In the timeline, graduates get an exit date of June 4 but show as graduated only when the SIS rolls over on July 8. If a whole grade left without being marked as graduated, active students would drop by more than the 5% limit.

### Testing a school year

`make year` runs four made-up districts from September 1, 2026 to August 31, 2027, with one run a day: grade and cohort placement, each with AD and Google and with Entra and Google. The usual commands do the work, on a simulated clock. The directories are kept in memory and pass the same tests as the real connectors, but the connectors themselves are not part of this test.

A simulated person approves every plan without looking at it, which is the worst case. The seed decides on which days an export is broken, a directory fails, or a run is stopped or crashes.

- **Every day:** no active student’s account was turned off, no username is shared or changed, and no student has two accounts in a directory.
- **After each run that nothing went wrong with:** every account is on or off, and in the OU and groups, as the SIS says. The test works this out without Enrollwright’s own rules.
- **On failure,** the test names the seed, the first bad day and the students, and prints the command to repeat it.
- **Size:** each pull request runs 500 students and has to finish in five minutes. Every night there are 10,000, with the date as the seed. The usual tests have one district with 50.

### Testing with Active Directory

`make ad-up` starts a throwaway Samba domain in a container, with LDAPS, student OUs, student groups and a limited service account. Each start makes a new domain with new passwords. The tests refuse a domain whose name does not end in `.test`. Samba differs from Windows in ways that can hide a bug, such as unlimited search results, so the same tests must also pass on Windows Server before the AD connector is released. `docs/dev/windows-ad.md` has the steps and the known differences.

### Hosted options

| Option | What we would hold | Recommendation |
| --- | --- | --- |
| A. On premises only | Nothing | Version 1.0 |
| B. Hosted dashboard, on-premises engine | Health, version, run counts and settings; no student records | First paid offering |
| C. Fully hosted | Student records and admin credentials for every customer | Only if cloud-only districts ask for it |

Option B sells what small districts lack: alerts, updates, backups of settings and support. The engine connects outward, so the district opens no inbound ports. Option C makes one breach affect every district, so it needs security audits, insurance and contracts first.

## Roadmap

The plan aims for a rehearsal at a PowerSchool district on July 1, 2027. Enrollwright previews the rollover without writing, and the district compares it with what staff did by hand. No district has signed up yet, so the search runs alongside the build until April 30. Without one, the [rehearsal](#rehearsal) uses a simulated district, and version 1.0 waits for a real pilot.

The dates are a proposal worked back from July 1 and depend on how many hours the project gets.

| Milestone | Proposed dates, 2027 |
| --- | --- |
| M0 Foundations | Jan 4 to Jan 29 |
| M1 Preview only | Feb 1 to Mar 12 |
| M2 Google and Entra | Mar 15 to Apr 30 |
| M3 AD and passwords | May 3 to Jun 11 |
| M4 Lifecycle and rollover | May 17 to Jun 25 |
| Rollover rehearsal | Jul 1 |
| M5 Dashboard and installs | Jul 12 to Sep 10 |
| Version 1.0 | Oct 1 |

| Milestone | Delivers | Done when |
| --- | --- | --- |
| M0 Foundations | Repository, build, settings file, database, generated student data | A new contributor can build and test in one command |
| M1 Preview only | PowerSchool and OneRoster import, rules, plan, limits, command-line preview | A 10,000-student sample export produces a correct plan in under a minute |
| M2 Google and Entra | Approve and apply, audit log, both cloud connectors | A test tenant matches the sample export, and a second run changes nothing |
| M3 AD and passwords | AD connector, first passwords, Password Sync checks | One new student can sign in to AD and Google with the same password |
| M4 Lifecycle and rollover | Delays, graduates, returning students, rollover | A simulated school year ends with every account in the right state |
| M5 Dashboard and installs | Web dashboard, reset page, Windows installer, alerts, guides | A technician who has not seen Enrollwright installs it from the guide |
| Later | Infinite Campus and Skyward presets, hosted dashboard, direct SIS APIs, staff accounts | Decided after pilots |

The dashboard shows, makes, approves and applies plans, also for the rollover. Printing password sheets there is planned in [issue #108](https://github.com/wielandtech-labs/enrollwright/issues/108).

## Open questions

Work can start now with the default in each item.

- [ ] **Which PowerSchool district will pilot this?** The default design is a hybrid district with AD, Entra and Google. An Entra-only pilot would push the AD connector later.
- [ ] **Will contributors keep their copyright?** Default: yes, with a signed-off statement on each commit. The hosted service then stays under the AGPL too. Selling Enrollwright under other terms would need a contributor license agreement from the first outside contribution.
- [ ] **Do pilots need password changes to flow from Google back to AD?** Default: no; AD or Entra owns the password.
