# Set up Active Directory

> [!WARNING]
> **Not yet run on Windows.** The connector passes its tests on a Samba domain, which behaves like Active Directory in most ways but not all. Nobody has run it against a Windows domain controller yet. Don’t use it on a district’s domain until [the Windows tests](dev/windows-ad.md) have passed.

Enrollwright signs in to one domain controller with a service account that may change only students. It can create, update, move, turn off and turn on accounts, and change their groups. It creates none until [a scan for existing accounts](SPEC.md#adopting-existing-accounts) has finished.

## What you need

- **LDAPS on the domain controllers**, port 636. Each needs [a certificate with its full name](https://learn.microsoft.com/en-us/troubleshoot/windows-server/active-directory/enable-ldap-over-ssl-3rd-certification-authority). Enrollwright checks it, and has no setting for a connection without encryption.
- **An OU for students**, the same as `placement.managed_ous`. Keep staff out of it.
- **An OU for student groups** that holds nothing else, if you use `groups`. Enrollwright never creates groups, so make them there first. Every group name in the settings is a group’s `sAMAccountName`.
- **The UPN suffix of the student email addresses.** Students get their email address as sign-in name (UPN). If its domain isn’t the domain’s own name, [add it as a UPN suffix](https://learn.microsoft.com/en-us/microsoft-365/identity/prepare-a-non-routable-domain-for-directory-synchronization?view=o365-worldwide).
- **Student numbers of at most 16 characters.** They are kept in [`employeeID`](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-ada1/9b7eea1c-f3f3-4248-8570-bad026b18285), which holds no more. Accounts that have it already count as linked. If your accounts have the number in `employeeNumber`, in an `extensionAttribute` or as the username, name that place under [`adopt.student_number_from`](SPEC.md#adopting-existing-accounts).

## 1. Create the service account

Use a normal user account with a long random password. Don’t put it in any admin group, and keep it outside the student OU. In PowerShell on a domain controller:

```powershell
New-ADUser svc-enrollwright -Enabled $true -UserPrincipalName svc-enrollwright@ad.example.org `
  -AccountPassword (Read-Host -AsSecureString 'Password')
```

If its password expires, Enrollwright stops until you store the new one. A managed service account, which has no password to store, can’t be used yet ([issue #85](https://github.com/wielandtech-labs/enrollwright/issues/85)).

## 2. Give it its rights

Replace the first three values with your own.

```powershell
$students = 'OU=Students,DC=ad,DC=example,DC=org'
$groups = 'OU=Student Groups,DC=ad,DC=example,DC=org'
$account = 'EXAMPLE\svc-enrollwright'

dsacls $students /I:T /G "${account}:CC;user" "${account}:CC;organizationalUnit"
dsacls $students /I:S /G "${account}:RPWPSD;;user" "${account}:CA;Reset Password;user"
dsacls $groups /I:S /G "${account}:RPWP;member;group"
```

| Right | Where | Why |
| --- | --- | --- |
| Create users | Student OU and below | New accounts. A move needs it too, in the OU that the account moves to |
| Create OUs | Student OU and below | A new school or grade |
| Read and write all properties | Users in the student OU | Names, email address, sign-in name, on or off, and `tokenGroups`, which shows every group an account is in, however deep |
| Delete | Users in the student OU | AD [needs it for a move](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-adts/6db12dc8-79d8-4d98-900c-04df669b68ee). Enrollwright never deletes an account |
| Reset password | Users in the student OU | First passwords and resets |
| Read and write members | Groups in the group OU | Adding students to groups and removing them |

- **Why a separate OU for groups:** someone who can change a group’s members can give away whatever that group allows. With this right on the group OU alone, the service account can’t touch any other group. Don’t put a group there that gives more than students should have.
- **Reading:** the account must also be able to read the domain’s OUs, users and groups. Every account can by default. If your domain restricts that, let this one read them. If it can’t see a group that a student is in, Enrollwright treats the account as protected and refuses to change it.

## 3. Store the password

Run this as the user that Enrollwright runs as. It asks for the password without showing it.

```sh
enrollwright secrets set active-directory-password
```

See [Credentials](SPEC.md#credentials) for how it is protected.

## 4. Fill in the settings

```yaml
targets: [active_directory]
active_directory:
  domain: ad.example.org
  user: svc-enrollwright@ad.example.org
```

Two more settings are optional:

- `ca_file` names a PEM file with your certificate authority’s certificate, if the server that runs Enrollwright doesn’t trust it already.
- `controller` names one domain controller, such as `dc1.ad.example.org`. Without it, Enrollwright asks DNS. Set it if this server doesn’t use the domain’s DNS, or if you want a certain one. A read-only domain controller is refused.

## 5. Test it

```sh
enrollwright target check active_directory --config enrollwright.yaml
enrollwright preview --config enrollwright.yaml --details
```

The first command signs in and asks AD what the service account may do. It names each right that is missing, and changes nothing. AD doesn’t say whether the rights to delete a user and to reset a password are there, so those are always `not confirmed`: compare them with the table above. Once some previews look right, [turn the target on](SPEC.md#applying-a-plan).

## Good to know

- **Accounts it refuses:** anyone in one of [Microsoft’s protected groups](https://learn.microsoft.com/en-us/windows-server/identity/ad-ds/plan/security-best-practices/appendix-c--protected-accounts-and-groups-in-active-directory), such as Domain Admins, directly or through other groups, and anyone with `adminCount` set to 1. That mark stays after someone leaves such a group, so a person has to clear it.
- **One domain controller:** a plan is read from and applied on the same one. If it is gone for good, name another under `controller` and make a new plan.
- **Sign-in name:** if a student’s email address changes, the sign-in name changes with it.
- **Account name:** a new account’s name in its OU (CN) is the username, so that two students with the same name don’t clash.
- **An index is optional:** a password reset searches by `employeeID`, which AD [doesn’t index by default](https://docs.azure.cn/en-us/entra/identity/app-provisioning/index-employeeid-attribute-entra-id-to-active-directory). Without an index the domain controller looks through all its users. If resets are slow in a very large domain, a schema administrator can add one. Enrollwright never changes the schema.
- **Passwords must meet the domain’s policy.** If AD refuses one, the account stays off.
- **Lockouts:** if the answer to a password change is lost, Enrollwright signs in once as the student to see whether the change was made. A wrong password counts as one failed sign-in.

| Message | Likely cause |
| --- | --- |
| `Active Directory refused the sign-in` | Wrong user or password, or the service account is locked, expired or turned off. Enrollwright tries only one domain controller, to avoid locking the account |
| `certificate signed by unknown authority` | Set `ca_file` |
| `find the domain controllers … through DNS` | This server doesn’t use the domain’s DNS. Set `controller` |
| `the domain does not accept the password` | The password is too short or too simple for the domain’s policy |
