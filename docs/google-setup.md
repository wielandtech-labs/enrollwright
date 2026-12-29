# Connect Google Workspace

Enrollwright signs in with a service account of your own. You need a super admin of your Google Workspace, and about half an hour. Try this with a test tenant first if you have one.

This connector has not been tested on a real tenant yet. It changes only accounts that have a student number, and creates none until [a scan for existing accounts](SPEC.md#adopting-existing-accounts) has finished.

## 1. Make the service account

1. In the [Google Cloud console](https://console.cloud.google.com), create a project for Enrollwright.
2. Turn on the **Admin SDK API** for the project.
3. Under **IAM & Admin > Service Accounts**, create a service account. It needs no role in the project.
4. Add a key of the type JSON to it, and download the file.

Don't turn on domain-wide delegation. Enrollwright doesn't use it.

## 2. Make two admin roles

In the [Admin console](https://admin.google.com), under **Account > Admin roles**, create these custom roles. Use the privileges in the Admin API section, if your console still shows one.

| Role | Privileges | Why |
| --- | --- | --- |
| Enrollwright Reader | Users: Read | Find each student's account, and every name that is taken, staff included |
| | Organizational Units: Read | See which OUs exist |
| | Groups: Read and Update | See who is in which group, and add and remove students |
| Enrollwright Writer | Users: Create and Update | Create, move and suspend accounts, and set passwords |
| | Organizational Units: Create | Make the OUs of a new school or grade |

Leave out every Delete privilege. Enrollwright never deletes anything.

Assign both roles to the service account, with **Assign service accounts** and its email address:

- **Enrollwright Reader** for all organizational units.
- **Enrollwright Writer** only for the OUs under `placement.managed_ous`, such as `/Students`.

Google can't limit the Groups privilege to an OU. The key could therefore change the members of any group, so keep it as safe as an admin's password. Enrollwright only uses the groups in your settings.

## 3. Store the key

```sh
enrollwright secrets set google-service-account < key.json
```

In PowerShell:

```powershell
Get-Content -Raw key.json | enrollwright secrets set google-service-account
```

Then delete the downloaded file.

## 4. Add the settings

```yaml
targets: [google]
google:
  customer_id: C01abc234
  group_domain: students.example.org
```

- `customer_id` is in the Admin console under **Account > Account settings**.
- `group_domain` is the domain of your groups' addresses. With it, `students-HS` under `groups` means `students-HS@students.example.org`. Enrollwright doesn't create groups, so make them first.

## 5. Check the access

```sh
enrollwright target check google --config enrollwright.yaml
```

It names each permission that is missing. To test the right to make changes, it sends requests that can't succeed, such as a new account without a name. They may show up as failed requests in Google's logs. A new role can take a while to work.

Then look at some previews before you turn the target on with `enrollwright target enable google`.

## Scopes

Enrollwright asks for these scopes when it signs in. You don't enter them anywhere, because the roles decide what the service account may do.

| Scope | Used by | Why |
| --- | --- | --- |
| `admin.directory.user.readonly` | Preview and plans | List accounts |
| `admin.directory.orgunit.readonly` | Preview and plans | List OUs |
| `admin.directory.group.readonly` | Preview, plans and `apply` | List groups and their members |
| `admin.directory.user` | `apply` and `target check` | Create, update, move and suspend accounts, and set passwords |
| `admin.directory.orgunit` | `apply` and `target check` | List and create OUs |
| `admin.directory.group.member` | `apply` and `target check` | Add and remove members |

Each starts with `https://www.googleapis.com/auth/`. A preview can't change anything, because its sign-in has only the scopes that end in `readonly`.
