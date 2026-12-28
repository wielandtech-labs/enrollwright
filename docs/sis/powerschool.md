# PowerSchool

> **Experimental.** The PowerSchool preset follows public documentation. Nobody has checked it against a real export yet ([issue #1](https://github.com/wielandtech-labs/enrollwright/issues/1)). Compare the first import with PowerSchool before you rely on it.

The preset reads one CSV file with the Students table, made by PowerSchool’s Data Export Manager. You don’t have to write a [column mapping](../SPEC.md#column-mapping).

## Set up Enrollwright

```sh
enrollwright config init --sis powerschool --config enrollwright.yaml
enrollwright config check --config enrollwright.yaml
```

The first command writes a commented settings file. It never replaces a file. Settings that only your district can decide have no value, and the second command lists them until you fill them in.

## Make the export

PowerSchool describes the tool in [Export Data Using the Data Export Manager](https://ps.powerschool-docs.com/pssis-admin/latest/export-data-using-the-data-export-manager). Menu names can differ between versions.

1. Work at the district level, not in one school. An export from one school would make every other student seem to be missing.
2. Open the Data Export Manager and choose to export from the **Students** table.
3. Select all nine [columns](#columns) below. Keep the suggested labels, such as `STUDENTS.Student_Number`.
4. **Don’t filter on `Enroll_Status`,** and don’t export only a current selection of students. See [Inactive students](#inactive-students).
5. Export all rows as a `.csv` file, separated by commas, with column headers and with quotes around the values. Choose UTF-8 as the character set.
6. Save the export as a template.

### Schedule it

1. Schedule the template to run every night. A [vendor’s guide](https://sis.apptegy.com/en/articles/15902614-connect-integration-powerschool) shows the schedule screens.
2. Send the file to a server that your district runs, over SFTP, and to the folder in `source.path`. It holds student names, so limit who can read that folder.
3. Use the same file name each time. If the name has a date in it, old files pile up when an import fails, and Enrollwright stops when several files match `source.file`.
4. Run `enrollwright import`, or [`enrollwright preview`](../SPEC.md#preview-command), well after the export finishes.

### Inactive students

Include students who have left. Enrollwright disables an account when the export says that the student is inactive. If inactive students are left out, a student who leaves is only missing, and that takes several imports to count.

PowerSchool searches [show only active students](https://powerschool.misd.net/State_Reporting/PowerSchool-State-Reporting-Procedures-for-General-Collections-2023-241.docx) unless the search starts with `/`, so an export of a current selection probably leaves the others out. An export without any inactive student is therefore rejected. If your district really has none, set `source.allow_no_inactive: true`.

## Columns

Letter case doesn’t matter, and neither does the `STUDENTS.` prefix. All nine columns must be there, even if some are always blank.

| Column | Used for | Source |
| --- | --- | --- |
| `Student_Number` | Permanent match key | [PowerSchool, Minnesota][mn] |
| `Enroll_Status` | Status | [PowerSchool, Import and Export][import] |
| `First_Name` | First name | [PowerSchool, Minnesota][mn] |
| `Middle_Name` | Middle name | [PowerSchool, Minnesota][mn] |
| `Last_Name` | Last name | [PowerSchool, Minnesota][mn] |
| `Grade_Level` | Grade | [PowerSchool, Minnesota][mn] |
| `SchoolID` | School code | [PowerSchool, Minnesota][mn] |
| `ExitDate` | Exit date | [PowerSchool, Minnesota][mn] |
| `ExitCode` | Exit reason | [PowerSchool, Minnesota][mn] |

The `STUDENTS.` prefix in headers appears in [a vendor’s setup guide](https://help.getshare911.com/powerschool-integration).

The Students table can hold other values, such as a preferred name or a graduation year, but their columns differ between districts. Name them under `source.columns` as `preferred_first_name` and `grad_year`. Without a graduation year, Enrollwright works it out from the grade. That gives graduates a year that is too late once the new school year begins, so a cohort district should name a `grad_year` column.

## Status codes

| `Enroll_Status` | PowerSchool’s name | Enrollwright | Source |
| --- | --- | --- | --- |
| `0` | Active | Active | [PowerSchool][import] |
| `-1` | Pre-registered | Pre-enrolled | [PowerSchool][import] |
| `-2` | Inactive | Inactive | [PowerSchool][import] |
| `1` | Inactive | Inactive | [PowerSchool][import] |
| `2` | Transferred out | Inactive | [PowerSchool][import] |
| `3` | Graduated | Inactive, with exit reason `graduated` | [PowerSchool][import] |
| `4` | Imported as historical | The row is left out and counted in the summary | [PowerSchool][import] |

Any other code rejects the import. PowerSchool also calls codes below `-2` and above `4` inactive. If your district uses one, add it to `source.values.status`.

## Grade codes

| `Grade_Level` | Grade | Source |
| --- | --- | --- |
| `-2` | PK | [North Carolina][nc]: PK3 |
| `-1` | PK | [North Carolina][nc]: PK4 |
| `0` | K | [North Carolina][nc] |
| `1` to `12` | The same | Unconfirmed |
| `99` | 12, but only with status `3` | [PowerSchool, California][ca] |

After the year-end process, PowerSchool keeps graduates in a “Graduated Students” school, with `SchoolID` `999999` and `Grade_Level` `99`. On a student who has not graduated, `99` rejects the import. So does any other code.

Pre-K codes can differ between districts. Check yours before the first import.

## Exit codes

Each district chooses its own exit codes, so the preset keeps `ExitCode` as it is. The exception is status `3`, where the reason is always `graduated`. To translate a code, list it in `source.values.exit_reason`. That also works for status `3`. Listing `'3': inactive` in `source.values.status` doesn’t change the reason, and a blank exit code can’t be translated.

## Change the preset

Anything under `source.columns` or `source.values` replaces the preset’s entry for that field or code. The rest of the preset stays, with one exception. If you name another column for `status` or `grade`, the preset’s codes for it no longer apply. List that column’s own codes in `source.values`.

```yaml
source:
  type: mapped-csv
  preset: powerschool
  date_format: MM/DD/YYYY
  columns:
    grad_year: Your_Column
  values:
    status: { '4': inactive, '5': inactive }
    grade: { '-3': PK }
    exit_reason: { 'G1': graduated }
```

## Unconfirmed

No public source was found for these. Check them in your own export.

- **Date format.** The preset expects dates such as `2027-06-04`. If `ExitDate` is written another way, the import is rejected. Set `source.date_format` to match.
- **Exact headers.** They may differ between PowerSchool versions. A header that doesn’t match rejects the import and is named in the message.
- **Exit dates of active students.** The year-end process [sets every student’s exit date](https://ed.sc.gov/data/information-systems/power-school/sis-documents/powerschool-end-of-year-process-manual-for-sc-users/) to the last day of the next school year, so active students probably have one in the future. Enrollwright stores it, but the status alone says whether a student has left.
- **What an exit date means.** PowerSchool’s documentation of its [SIF settings](https://ps-compliance.powerschool-docs.com/pssis-all-states/latest/sif-data-objects-settings) says that it is the day after the student’s last day.

[import]: https://ps.powerschool-docs.com/pssis-admin/latest/import-and-export
[mn]: https://ps-compliance.powerschool-docs.com/pssis-mn/latest/marss-b-audit-file
[ca]: https://ps-compliance.powerschool-docs.com/pssis-ca/latest/postsecondary-status-report
[nc]: https://www.dpi.nc.gov/documents/student-info/ps-qrd-prek-09102014/open
