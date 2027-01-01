# Set up Microsoft Entra ID

This guide connects Enrollwright to an Entra tenant whose student accounts exist only in the cloud. If Active Directory (AD) syncs your students to Entra, use the `active_directory` target instead. Enrollwright refuses to change a synced account in Entra.

It covers the worldwide Microsoft cloud. Government clouds and the one in China are not supported yet.

> **Not yet tried in a real tenant.** The connector passes its tests against a stand-in for Microsoft Graph. [Issue #24](https://github.com/wielandtech-labs/enrollwright/issues/24) tries it in a test tenant. Until then, don't use it on a district's own tenant.

## What the app can do

Enrollwright signs in as an app of your tenant, with a certificate. The app gets:

- permission to **read** the directory
- the **User Administrator** role on **one administrative unit** that holds your students and nobody else

An administrative unit is a part of the tenant that a role can be limited to. Graph's permissions can't be limited like that: each one covers the whole tenant, staff included. That is why the app gets a role for changes, and a permission only to read.

You need someone with the Privileged Role Administrator role. [Microsoft asks for](https://learn.microsoft.com/en-us/entra/identity/role-based-access-control/administrative-units) an Entra ID P1 license for each administrator of an administrative unit.

## 1. Make the administrative unit

1. In the [Entra admin center](https://entra.microsoft.com), make an administrative unit such as `Students`. Use assigned membership, not dynamic, and don't hide its members.
2. Add your student accounts. **Never add staff or admins.**
3. Add the **groups** that Enrollwright should fill. Adding a group doesn't add its members, and adding the members doesn't add the group, so do both.

Enrollwright never changes an account or group outside the unit. It does read all accounts, so that it never gives a student a username that someone else has.

## 2. Register the app

1. Register an app for this tenant only. It needs no redirect address.
2. Note its **application (client) ID** and the **directory (tenant) ID**.
3. Make a certificate with an RSA key. For example, on the server that runs Enrollwright:

   ```sh
   (umask 077 && openssl req -x509 -newkey rsa:3072 -sha256 -days 365 -nodes \
     -subj "/CN=Enrollwright" -keyout entra.key -out entra.crt)
   ```

4. Under [**Certificates & secrets** > **Certificates**](https://learn.microsoft.com/en-us/entra/identity-platform/certificate-credentials), upload `entra.crt`. Never upload or send `entra.key`.
5. Store both in Enrollwright, then delete the key file:

   ```sh
   cat entra.crt entra.key | enrollwright secrets set entra-certificate
   rm entra.key
   ```

`target check` shows when the certificate expires. To renew it, upload a new one, store it under the same name, then remove the old one from the app.

## 3. Give the app its permissions

Add these **application** permissions for Microsoft Graph, and grant admin consent.

| Permission | When | Why |
| --- | --- | --- |
| `Directory.Read.All` | Always | Reads accounts, groups, admin roles and the administrative unit |
| `RoleEligibilitySchedule.Read.Directory` | Always | Finds admins who switch their role on only when they need it. `Directory.Read.All` doesn't cover that |
| `User.Create` | Only to create accounts | Makes a new account |
| `AdministrativeUnit.ReadWrite.All` | Only to create accounts | Puts a new account in the unit |

**Leave the last two out until you want Enrollwright to create accounts.** They cover the whole tenant. Someone who steals a certificate with `AdministrativeUnit.ReadWrite.All` could add a staff account to the unit and then reset its password.

Don't add a permission such as `User.ReadWrite.All` or `Group.ReadWrite.All`. Enrollwright doesn't need it, and `target check` warns about it.

## 4. Give the app its role

1. Go to **Entra ID** > **Roles & admins** > **Admin units**, and choose your unit.
2. Under **Roles and administrators**, choose **User Administrator**.
3. Choose **Add assignments**, and add the app.

Assign it here, [for this unit](https://learn.microsoft.com/en-us/entra/identity/role-based-access-control/manage-roles-portal), and not under the roles of the whole tenant. Password resets [need at least this role](https://learn.microsoft.com/en-us/graph/api/user-update?view=graph-rest-1.0).

## 5. Fill in the settings

```yaml
targets: [entra]
entra:
  tenant: 11111111-2222-3333-4444-555555555555
  client_id: 66666666-7777-8888-9999-000000000000
  administrative_unit: aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee
  placement_groups:            # optional
    '/Students/High': students-high
    '/Students/Middle': students-middle
```

Entra has no OUs. With `placement_groups`, a group stands for an OU, and moving a student changes the group. A student whose OU isn't listed gets the group of the nearest OU above it. If there is none, being in the unit is enough. Without `placement_groups`, there are no moves.

Enrollwright never creates a group. These kinds can't be used, and a preview or plan that needs one stops with an error that names it:

| Kind of group | Why |
| --- | --- |
| Dynamic | A rule in Entra decides who is in it |
| Synced from AD | It can only be changed in AD |
| Can hold an admin role | Its members could become admins |
| Distribution list or mail-enabled security group | Microsoft Graph can't change it |
| Outside the administrative unit | The app has no rights on it |
| Two groups with the same name | Nothing says which one is meant |

## 6. Check it

```sh
enrollwright target check entra --config enrollwright.yaml
```

This signs in and lists missing permissions and roles, including the role for password resets. It changes nothing. Then look at some previews before you turn the target on:

```sh
enrollwright preview --config enrollwright.yaml
```

## What Enrollwright reads and writes

| In Enrollwright | In Entra |
| --- | --- |
| Student number | `employeeId`, [at most 16 characters](https://learn.microsoft.com/en-us/graph/api/resources/user?view=graph-rest-1.0) |
| Username | `mailNickname` |
| Email | `userPrincipalName`, the sign-in name |
| Fields | `givenName`, `surname`, `displayName`, `department`, `jobTitle`, `officeLocation`, `companyName` |

`mail` and the other addresses are only read. An existing account without an `employeeId` isn't linked to a student, so it is never changed until you [link it](SPEC.md#adopting-existing-accounts). If your accounts have the student number in an `extensionAttribute`, name it under `adopt.student_number_from`. It is only read.

These accounts are always refused:

- accounts that AD syncs
- accounts with an admin role, whether it is held directly, held through a group, or only eligible to be switched on. This includes every member of a group that can hold a role
- accounts outside the administrative unit

## Every call, and the least it needs

The third column is the least privileged application permission in Microsoft's documentation. The last one says what the app uses instead, where that differs.

| Call | Used for | Least privileged permission | What the app uses |
| --- | --- | --- | --- |
| [List users](https://learn.microsoft.com/en-us/graph/api/user-list?view=graph-rest-1.0) | Preview, plan, apply, and finding one student for a password reset | `User.Read.All` | `Directory.Read.All` |
| [Get a user](https://learn.microsoft.com/en-us/graph/api/user-get?view=graph-rest-1.0) | Apply and password resets | `User.Read.All` | `Directory.Read.All` |
| [List what a user is a member of](https://learn.microsoft.com/en-us/graph/api/user-list-memberof?view=graph-rest-1.0) | Groups and admin roles | `Directory.Read.All` | The same |
| [List groups](https://learn.microsoft.com/en-us/graph/api/group-list?view=graph-rest-1.0) | Which groups can be used | `Group-NestingSupport.ReadWrite.All`, which can write. `GroupMember.Read.All` and others only read | `Directory.Read.All` |
| [Get an administrative unit](https://learn.microsoft.com/en-us/graph/api/administrativeunit-get?view=graph-rest-1.0) | `target check` | `AdministrativeUnit.Read.All` | `Directory.Read.All` |
| [List the members of an administrative unit](https://learn.microsoft.com/en-us/graph/api/administrativeunit-list-members?view=graph-rest-1.0), or only its groups | What may be changed | `AdministrativeUnit.Read.All` | `Directory.Read.All` |
| [List role assignments](https://learn.microsoft.com/en-us/graph/api/rbacapplication-list-roleassignments?view=graph-rest-1.0) | Admins, and the app's own role | `RoleManagement.Read.Directory` | `Directory.Read.All` |
| [List eligible roles](https://learn.microsoft.com/en-us/graph/api/rbacapplication-list-roleeligibilityscheduleinstances?view=graph-rest-1.0) | Admins who switch a role on | `RoleEligibilitySchedule.Read.Directory` | The same |
| [List the app's permissions](https://learn.microsoft.com/en-us/graph/api/serviceprincipal-list-approleassignments?view=graph-rest-1.0) | `target check` | `Application.Read.All` | `Directory.Read.All` |
| [Update a user](https://learn.microsoft.com/en-us/graph/api/user-update?view=graph-rest-1.0): names, email, fields | Update | `User.ReadUpdate.All` | The role on the unit |
| The same call: `accountEnabled` | Disable and enable | `User.EnableDisableAccount.All` with `User.Read.All` | The role on the unit |
| The same call: `passwordProfile` | Set a password | `User-PasswordProfile.ReadWrite.All` | The role on the unit |
| [Add a group member](https://learn.microsoft.com/en-us/graph/api/group-post-members?view=graph-rest-1.0) | Groups and moves | `GroupMember.ReadWrite.All` | The role on the unit |
| [Remove a group member](https://learn.microsoft.com/en-us/graph/api/group-delete-members?view=graph-rest-1.0) | Groups and moves | `GroupMember.ReadWrite.All` | The role on the unit |
| [Create a user](https://learn.microsoft.com/en-us/graph/api/user-post-users?view=graph-rest-1.0) | Create | `User.Create` | The same |
| [Add a member to an administrative unit](https://learn.microsoft.com/en-us/graph/api/administrativeunit-post-members?view=graph-rest-1.0) | Create | `AdministrativeUnit.ReadWrite.All` | The same |

Reads are grouped with [JSON batching](https://learn.microsoft.com/en-us/graph/json-batching), which needs no permission of its own. Enrollwright never sends a request that deletes an account.

## Known limits

- **Old data:** Entra can show old data for a moment after a change. Enrollwright looks again a few times. If it still sees something else, it treats the account as changed by someone else, and the next plan sorts it out.
- **A create that is cut off:** if the server stops right after an account is made, the account can be left outside the unit, where Enrollwright won't touch it. Add it to the unit by hand, and make a new plan.
- **A password change that is cut off:** if the server stops before the answer arrives, the change is reported as out of date. Make a new plan.
- **Eligible group members:** someone who is only *eligible* to join a group that can hold an admin role isn't recognized as an admin. Keep such people out of the unit.
