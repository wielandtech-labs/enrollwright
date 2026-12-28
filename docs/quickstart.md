# Quickstart

Make up a district, then preview the accounts it would get. You need no real student data, and no AD, Entra or Google account: a CSV file stands in for Google.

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

## 3. Preview

```sh
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027 --create-db
```

Enrollwright waits ten seconds to be sure that the export is complete. Then it imports the students and prints a summary like this:

```text
Imported students.csv: 200 students, 188 active.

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
- `--create-db` is only for the first time. `--school-year 2027` is there because the made-up students are always in the school year that ends in 2027.

## 4. Look closer

The export was moved to `demo/archive`, so these commands use the students that were imported before.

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

To save these changes for approval, use `plan create` instead of `preview`. [Saved plans](SPEC.md#saved-plans) describes it. It saves the usernames for good, so be sure of the preview first.

## 5. Try a broken export

Now half of the students are missing from the next export. Enrollwright rejects it, with exit code 2, and keeps the students it had.

```sh
./bin/enrollwright devdata --format powerschool --students 200 --fault half-missing --out demo/in
./bin/enrollwright preview --config demo/settings.yaml --db demo/enrollwright.db --school-year 2027
```

To start again, delete the `demo` folder and go back to step 2.

## Your own export

For your own PowerSchool export, see [PowerSchool](sis/powerschool.md). Keep real exports out of this repository’s folder.
