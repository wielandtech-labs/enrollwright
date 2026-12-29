# Sample district

Everyone here is fictional. The files let you run the whole engine without AD, Entra, Google or a real SIS. Schools: `100` elementary, `200` middle, `300` high. The expected results use the example settings in `docs/SPEC.md`.

The PowerSchool layout follows public documentation. It has not been checked against a real export. `preset: powerschool` reads these files; see `docs/sis/powerschool.md`.

## PowerSchool exports

Import these three in order.

| File | What happens | Expected result |
| --- | --- | --- |
| `powerschool/01-spring.csv` | First import, school year ending 2027 | 10 active students. Riley Stone (`001009`) is inactive and gets no account. Theo Marsh (`001011`) is pre-registered and gets no account yet, because `lifecycle.create_pre_enrolled` is off |
| `powerschool/02-transfers.csv` | Riley returns; Ivy Dunn (`001012`) transfers out | Riley's account is created. Ivy's is disabled, leaves its group and moves to `/Students/Disabled` |
| `powerschool/03-after-rollover.csv` | School year ending 2028 | Theo and a third Alex Smith (`001013`) get accounts. Sam Carter and Dana Fox graduated June 4, so their accounts are due to be disabled August 3. Nora Beck (`001010`) is retained in grade 3 and does not move |

Two files must be rejected if imported after `01-spring.csv`, leaving the earlier data in place.

| File | Problem |
| --- | --- |
| `powerschool/90-bad-most-students-missing.csv` | Active students drop from 10 to 4. The file is well formed, but the drop is over the 5% limits on the total and on students who left |
| `powerschool/91-bad-cut-off.csv` | The last row is cut off |

### After each run

`expected/` holds the directories after each of the three is applied, starting from `directory/empty.csv`, and once more on August 3, when the graduates' accounts are turned off and moved to `/Students/Disabled` too. `google-1-spring.csv` is Google after the first export, and so on. A test compares them. Every password hash has its own salt, so these files have `HASH` in its place. The third is as it is once the [year rollover](../docs/SPEC.md#year-rollover) is done. Until then, the accounts that exist keep their OU and groups.

## Usernames worth checking

| Student | Expected username | Why |
| --- | --- | --- |
| `001001` Alex James Smith | `30asmith` | First choice |
| `001002` Alex Jordan Smith | `30ajsmith` | First choice is taken, so the middle initial is added |
| `001013` Alex Smith | `30asmith2` | No middle name, so a number is added |
| `001003` José O'Brien-Núñez | `31jobriennune` | Accents and punctuation removed; last name cut to 10 letters |

## Existing accounts

`directory/google.csv` is a Google stand-in that already holds three accounts.

| Account | Expected result of an adoption scan |
| --- | --- |
| `29idunn` | Already linked to Ivy Dunn |
| `31jobriennune` | Proposed match for José O'Brien-Núñez, by expected email. José gets no other account until a person decides |
| `itadmin` | Never touched, because it is an admin outside the student OUs |

`directory/empty.csv` has the same header and no accounts, to test a district that starts from nothing.

### File format

The nine columns in `google.csv` are required, in any order.

- `enabled` and `privileged` are `true` or `false`.
- Several `groups` are separated by `;`, so a group name can't contain one.
- `password_hash` is a salted hash. Leave it empty in a file you write by hand.
- Names and other extra fields go in columns such as `field.first_name`. Enrollwright adds a column the first time it writes that field.
- `aliases` (separated by `;`) and `read_only` are optional.
- `must_change_password` is optional too, and is `true` if the student must choose a new password at the next sign-in. Any other column is an error.

Rows that don't change keep their exact bytes. A `.lock` file appears beside the CSV during a run and can be ignored.

Excel drops the zeros at the start of a student number. Edit these files in a text editor, or import the columns as text.
