# Quickstart

Make up a district, look for accounts that exist already, then preview the new accounts and create them. You need no real student data, and no AD, Entra or Google account: a CSV file stands in for Google.

Run every command from the repository’s folder. They are the same in a Linux terminal and in Windows PowerShell.

## 1. Build Enrollwright

Install [Git](https://git-scm.com/downloads) and [Go](https://go.dev/dl/), then open a new terminal. If your Go is older than the version in `go.mod`, it downloads the right one.

```sh
git clone https://github.com/wielandtech-labs/enrollwright.git
cd enrollwright
go build -o bin/ ./cmd/enrollwright
```

## 2. Make up a district

This writes 200 fictional students to `demo/in/students.csv`, in the layout of a PowerSchool export. The other two files are the settings and an empty directory.

```sh
./bin/enrollwright devdata --format powerschool --students 200 --out demo/in
cp docs/quickstart.yaml demo/settings.yaml
cp testdata/directory/empty.csv demo/google.csv
./bin/enrollwright config check --config demo/settings.yaml
```

Open `demo/settings.yaml` to see the rules for usernames, OUs and groups. [Account rules](SPEC.md#account-rules) describes every setting.

## 3. Import, and look for accounts

```sh
./bin/enrollwright import --config demo/settings.yaml --db demo/enrollwright.db --create-db
./bin/enrollwright adopt scan --out demo/existing.csv --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets --school-year 2027
```

The import waits ten seconds to be sure that the export is complete. `--create-db` is only for the first time.

A real district already has accounts, and nobody should get a second one. So no account is created before [a scan](SPEC.md#adopting-existing-accounts) has looked for them. This directory is empty, so the scan finds nothing and `demo/existing.csv` has only a header. `--school-year 2027` is there because the made-up students are always in the school year that ends in 2027.

## 4. Preview

```sh
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027
```

There is no newer export, so the preview uses the students from before. It ends like this:

```text
Changes by target and school:
TARGET         SCHOOL  CREATE  ADD_GROUP
google (file)  100     44      44
google (file)  110     53      53
google (file)  200     16      16
google (file)  210     23      23
google (file)  300     25      25
google (file)  310     27      27

Over a limit: google: 188 accounts to create, which is over the limit of 10% of 0 active accounts.
376 changes would need a person's approval. This was only a preview, so no account was changed.
```

- Every active student would get an account and be added to their school’s group.
- So many new accounts at once are over a [limit](SPEC.md#limits-on-every-run), so a real run would wait for a person. The exit code, 11, says the same.
- `demo/google.csv` is still empty. A preview changes no account.

## 5. Look closer

List every change:

```sh
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027 --details
```

Write them to a file for a spreadsheet. `--show-names` adds names, usernames and email addresses:

```sh
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027 --show-names --format csv --out demo/changes.csv
```

A spreadsheet can drop the zeros at the start of a student number, so import that column as text.

[Preview command](SPEC.md#preview-command) explains the options and exit codes.

## 6. Apply a plan

A plan saves the changes, so that what you approve is what gets applied. This makes one with [`plan create`](SPEC.md#saved-plans). It saves the usernames for good, so be sure of the preview first. It also refuses a school year that doesn’t fit today’s date. If it does, leave this step out.

```text
./bin/enrollwright plan create --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets --school-year 2027
./bin/enrollwright plan approve 1 --reason "first accounts" --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
./bin/enrollwright target enable google --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
./bin/enrollwright apply 1 --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
```

`demo/google.csv` now has the accounts. Every target is turned off until someone runs `target enable`. [Applying a plan](SPEC.md#applying-a-plan) says what happens when something goes wrong.

## 7. Try a broken export

Now half of the students are missing from the next export. Enrollwright rejects it, with exit code 2, and keeps the students it had.

```sh
./bin/enrollwright devdata --format powerschool --students 200 --fault half-missing --out demo/in
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027
```

To start again, delete the `demo` folder and go back to step 2.

## Your own export

For your own PowerSchool export, see [PowerSchool](sis/powerschool.md). Keep real exports out of this repository’s folder.
