# Enrollwright

**Student accounts, straight from your student information system.**

[![License: AGPL v3+](https://img.shields.io/badge/license-AGPL--3.0--or--later-blue.svg)](LICENSE)
![Status: in early development](https://img.shields.io/badge/status-early%20development-orange.svg)

> [!IMPORTANT]
> Enrollwright is being designed in the open. The Active Directory connector has not been tested on Windows, nor the Google and Entra ones on a real tenant. You can [try it with a made-up district](docs/quickstart.md), where a CSV file stands in for Google. This page describes the plan.

Enrollwright will keep K-12 student accounts in step with a school district's student information system (SIS). When a student enrolls, it creates their accounts using the district's own rules. When they change schools or grades, it updates them. When they leave or graduate, it disables them on the district's schedule.

It runs on the district's own server, so student records don't pass through anyone else's service.

## What it will do

- **Create accounts** in Active Directory, Microsoft Entra ID and Google Workspace, with custom usernames, emails, passwords, fields and groups.
- **Show every change first.** Each run makes a plan. Unusually large changes wait for a person to approve them, so a bad export can't disable a whole district.
- **Handle the new school year** as its own reviewed step, for districts that organize students by grade or by graduating class.
- **Treat graduates differently**, with a grace period before their accounts are disabled.
- **Keep passwords matched** between Microsoft and Google, using Google's Password Sync, single sign-on or a staff reset page.
- **Never delete an account.** It disables them; people decide what to delete.

## How it works

```mermaid
flowchart TD
  SIS[Student information system] -->|scheduled export| Plan[Work out what should change]
  Plan --> Check{Unusually large?}
  Check -->|no| Apply[Make the changes and log them]
  Check -->|yes| Person[A person reviews it]
  Person -->|approved| Apply
  Apply --> AD[Active Directory]
  Apply --> Entra[Microsoft Entra ID]
  Apply --> Google[Google Workspace]
```

PowerSchool comes first. Any SIS that exports OneRoster files, or a CSV with a custom column mapping, is planned for version 1.0 too. Presets for Infinite Campus and Skyward come later.

## Where things stand

The proposed schedule aims for a read-only rehearsal of a real rollover on July 1, 2027, and version 1.0 that October.

- [Quickstart: preview a made-up district](docs/quickstart.md)
- [Set up Active Directory](docs/active-directory-setup.md)
- [Set up Microsoft Entra ID](docs/entra-setup.md)
- [Run Enrollwright as a background service](docs/background-service.md)
- [Spec and roadmap](docs/SPEC.md)
- [Milestones](https://github.com/wielandtech-labs/enrollwright/milestones)
- [Issues ready to pick up](https://github.com/wielandtech-labs/enrollwright/issues?q=is%3Aopen+label%3Aagent-ready)
- [Sample district for testing](testdata/README.md)

## Does your district use PowerSchool?

We're looking for one district to help test this. The first test only reads data and changes nothing. If you're interested, comment on [issue #1](https://github.com/wielandtech-labs/enrollwright/issues/1). Please don't post any student information.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Coding agents should start with [AGENTS.md](AGENTS.md). To report a security problem, see [SECURITY.md](SECURITY.md).

## License

[GNU Affero General Public License](LICENSE), version 3 or later. If you change Enrollwright and run it as a network service, you must offer its users your source code.

Enrollwright is not affiliated with PowerSchool, Microsoft, Google or any other company named here.
