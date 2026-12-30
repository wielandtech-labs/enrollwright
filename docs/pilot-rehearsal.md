# Rehearse the yearly rollover

In a rehearsal, your staff do the summer rollover as they always do. Enrollwright plans the same rollover without making it. Then `enrollwright rehearse` compares the two. It doesn’t say which side is right. That is for you to decide.

During the rehearsal Enrollwright writes nothing to a directory. If you have no pilot district, use [made-up students](#with-made-up-students).

The commands below leave out `--secrets PATH`. Add it if your secrets folder isn’t `secrets` in the current folder.

## Before: in May and June

1. **Set up and preview.** Follow the setup guide for each directory: [Active Directory](active-directory-setup.md), [Entra](entra-setup.md) or [Google](google-setup.md). Then run some previews until the review items make sense.

2. **Link the accounts that exist.** A plan leaves out every student whose account Enrollwright can’t recognize by its student number. So without this step, there is little to compare. [Adopting existing accounts](SPEC.md#adopting-existing-accounts) explains the file.

    ```sh
    enrollwright adopt scan --out accounts.csv --config enrollwright.yaml
    enrollwright target enable google --config enrollwright.yaml
    enrollwright adopt apply accounts.csv --config enrollwright.yaml
    ```

    This is the only step that writes to a directory, and it writes only student numbers. Get the district’s approval first. Skip `target enable` and `adopt apply` if your accounts have the number already, but do the scan. Without one, a plan has no new accounts.

3. **Turn every target off again,** and check that `CHANGES` is `off` for all of them.

    ```sh
    enrollwright target disable google --config enrollwright.yaml
    enrollwright target list --config enrollwright.yaml
    ```

4. **Have at least one import before June 1.** Enrollwright needs the grades from before the summer to notice that the SIS has moved, and to list retained students.

5. **Agree on the day.** The plan must be made after the SIS has moved to the new school year, and before staff change the first account.

## During: on the day

1. **Import the new export,** and check that the SIS has moved.

    ```sh
    enrollwright import --config enrollwright.yaml
    enrollwright rollover status --config enrollwright.yaml
    ```

2. **Copy the database.** Use the copy for the rest of the rehearsal.

    ```sh
    enrollwright db backup rehearsal.db
    ```

    This matters. Saving a plan reserves the usernames of new students for good. If staff then choose other usernames, Enrollwright would report `usernames_disagree` for these students from then on and stop updating them. In a copy, nothing of this lasts.

3. **Make the plan in the copy.** There is no newer export, so it uses the import from before.

    ```sh
    enrollwright rollover preview --config enrollwright.yaml --db rehearsal.db
    ```

    Note the plan’s number. If the SIS hasn’t clearly moved, the command says what to add. Look at the plan with `plan show ID --details --db rehearsal.db`.

4. **Don’t approve the plan.** The rehearsal doesn’t need it.

5. **Now staff do the rollover by hand,** as in every year. They should not see the plan first, or the comparison says less. If they can, they fill in the student number of each new account.

## After: when staff are done

1. **Compare.** The plan can’t be applied any more after 24 hours, but it can be compared at any time.

    ```sh
    enrollwright rehearse --plan 1 --out differences.csv --config enrollwright.yaml --db rehearsal.db
    ```

    Do it soon, because everything that changed since the plan was made counts as work by staff.

2. **Read the counts, then the file.** It has a line for each difference.

    | Result | Meaning | What to ask |
    | --- | --- | --- |
    | `differs` | Staff did something else | Is a setting wrong, such as the OU template? Or was it a mistake by staff? |
    | `extra` | Staff did something that isn’t in the plan | Should Enrollwright do it too? Or was it unrelated, such as a club’s group? |
    | `not_done` | It is as it was before | Did staff forget it? Or should it not happen? |

    `same` is only counted. [Rehearsal](SPEC.md#rehearsal) explains each type of change.

3. **Look up what is hidden.** Names, usernames and email addresses are left out, and so are the OUs and groups that only staff chose. `--show-names` adds them. Keep that file as safe as the export.

4. **Write down each decision,** change the settings, and check them with a preview.

5. **Delete the copy and the files.** They hold student data.

What is left in the real database:

- **The rollover isn’t done there.** `rollover status` says `ready`, and `missed` once the window has closed. This is expected, and changes that depend on the grade go on waiting. When Enrollwright takes over, [run the rollover](SPEC.md#running-the-rollover) once. It has only what staff left open.
- **New accounts need their student number** before Enrollwright takes over. Run `adopt scan` again. An account that fits only by name can’t be accepted in the file, so fill in its number in the directory.

## With made-up students

This takes about ten minutes, with a CSV file in place of Google. Run it from the repository’s folder on any day from July 1 to August 31.

To practice earlier in the year, add `rollover: {opens: '01-02'}` to `demo/settings.yaml`. It opens the window on January 2.

1. Make up a school year. It goes from September 2026 to August 2027.

    ```sh
    go build -o bin/ ./cmd/enrollwright
    ./bin/enrollwright devdata --format powerschool --students 1000 --timeline --out demo/year
    mkdir demo/in
    cp docs/quickstart.yaml demo/settings.yaml
    cp testdata/directory/empty.csv demo/google.csv
    ```

2. Fill the directory with the accounts from June.

    ```sh
    cp demo/year/2027-06-01/students.csv demo/in/students.csv
    ./bin/enrollwright import --config demo/settings.yaml --db demo/enrollwright.db --create-db
    ./bin/enrollwright adopt scan --out demo/existing.csv --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets --school-year 2027
    ./bin/enrollwright plan create --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets --school-year 2027
    ./bin/enrollwright plan approve 1 --reason "made-up students" --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
    ./bin/enrollwright target enable google --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
    ./bin/enrollwright apply 1 --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
    ./bin/enrollwright target disable google --config demo/settings.yaml --db demo/enrollwright.db --secrets demo/secrets
    ```

3. Import the export from after the SIS moved, copy the database, and make the plan. `--school-year` is needed because these imports are all from the same day.

    ```sh
    cp demo/year/2027-07-09/students.csv demo/in/students.csv
    ./bin/enrollwright import --config demo/settings.yaml --db demo/enrollwright.db
    ./bin/enrollwright db backup demo/rehearsal.db --db demo/enrollwright.db
    ./bin/enrollwright rollover preview --config demo/settings.yaml --db demo/rehearsal.db --secrets demo/secrets --school-year 2028
    ```

4. Play the part of staff. Open `demo/google.csv` in a text editor. Move some students to their next grade’s OU, give one a group that isn’t in the settings, turn one off, and add an account for a new student with a username of your own.

5. Compare.

    ```sh
    ./bin/enrollwright rehearse --plan 2 --out demo/differences.csv --config demo/settings.yaml --db demo/rehearsal.db --secrets demo/secrets
    ```
