# Test against Windows Server

`make ad-up` starts a Samba domain, which behaves like Active Directory in most ways but not all. This guide repeats the same tests on a real Windows domain controller.

> [!WARNING]
> Nobody has run these steps on Windows yet. They come from Microsoft's documentation and from the Samba setup. Someone must run them before the Active Directory connector is released ([issue #84](https://github.com/wielandtech-labs/enrollwright/issues/84)). When you do, fix what was wrong and replace this note with the date and the Windows version.

Use a new virtual machine that holds nothing else, on a private network. Never use a district's domain. The tests refuse any domain whose name doesn't end in `.test`, and they leave made-up accounts behind.

## 1. Install Windows

Download the [Windows Server 2025 evaluation](https://www.microsoft.com/en-us/evalcenter/evaluate-windows-server-2025). It lasts 180 days, and it must be activated over the internet within 10 days.

Run every command below in PowerShell as an administrator. First, name the machine. It restarts.

```powershell
Rename-Computer -NewName dc1 -Restart
```

## 2. Create the domain

The command asks for a recovery password, then restarts the machine.

```powershell
Install-WindowsFeature AD-Domain-Services -IncludeManagementTools
Install-ADDSForest -DomainName ad.example.test -DomainNetbiosName EXAMPLE -InstallDns
```

## 3. Turn on LDAPS

A domain controller offers LDAPS once it has [a certificate it trusts, with its full name](https://learn.microsoft.com/en-us/troubleshoot/windows-server/active-directory/enable-ldap-over-ssl-3rd-certification-authority). This makes one that signs itself, trusts it and restarts.

```powershell
New-Item -ItemType Directory C:\ad-test
$cert = New-SelfSignedCertificate -DnsName dc1.ad.example.test `
  -CertStoreLocation Cert:\LocalMachine\My -KeySpec KeyExchange `
  -Provider 'Microsoft RSA SChannel Cryptographic Provider'
Export-Certificate -Cert $cert -FilePath C:\ad-test\ca.cer
Import-Certificate -FilePath C:\ad-test\ca.cer -CertStoreLocation Cert:\LocalMachine\Root
certutil -encode C:\ad-test\ca.cer C:\ad-test\ca.pem
Restart-Computer
```

## 4. Add the OUs and accounts

```powershell
$base = 'DC=ad,DC=example,DC=test'
$students = "OU=Students,$base"
New-ADOrganizationalUnit Students -Path $base
New-ADOrganizationalUnit 'Grade 9' -Path $students
New-ADOrganizationalUnit 'Grade 10' -Path $students
New-ADOrganizationalUnit Staff -Path $base

function New-TestPassword { "Aa1-$([guid]::NewGuid().ToString('N'))" }
$service = New-TestPassword
New-ADUser svc-enrollwright -Enabled $true `
  -AccountPassword (ConvertTo-SecureString $service -AsPlainText -Force)
New-ADUser teacher1 -Path "OU=Staff,$base" -Enabled $true `
  -AccountPassword (ConvertTo-SecureString (New-TestPassword) -AsPlainText -Force)
```

Add the groups, and accounts that the connector must refuse:

```powershell
$groups = "OU=Student Groups,$base"
New-ADOrganizationalUnit 'Student Groups' -Path $base
1..8 | ForEach-Object { New-ADGroup "student-group-$_" -GroupScope Global -Path $groups }
New-ADGroup student-group-admin -GroupScope Global -Path $groups

foreach ($name in 'admin-direct', 'admin-nested', 'admin-primary', 'admin-before') {
  New-ADUser $name -Path $students -Enabled $true `
    -AccountPassword (ConvertTo-SecureString (New-TestPassword) -AsPlainText -Force)
}
New-ADGroup admin-helpers -GroupScope Global
Add-ADGroupMember admin-helpers admin-nested, student-group-admin
Add-ADGroupMember 'Domain Admins' admin-direct, admin-helpers, admin-primary
Set-ADUser admin-primary -Replace @{ primaryGroupID = 512 }
Set-ADUser admin-before -Replace @{ adminCount = 1 }
```

After a change, Windows [still accepts the password before it for a while](https://learn.microsoft.com/en-us/troubleshoot/windows-server/windows-security/new-setting-modifies-ntlm-network-authentication) in some sign-ins. The tests check that the old one stops working, so turn that off:

```powershell
New-ItemProperty HKLM:\SYSTEM\CurrentControlSet\Control\Lsa -Name OldPasswordAllowedPeriod `
  -PropertyType DWord -Value 0 -Force
```

Give the service account its rights with [`dsacls`](https://learn.microsoft.com/en-us/previous-versions/windows/it-pro/windows-server-2012-R2-and-2012/cc771151(v=ws.11)). They match those in `internal/connector/ad/adtest/samba/entrypoint.sh`, so change both together.

```powershell
$account = 'EXAMPLE\svc-enrollwright'
dsacls $students /I:T /G "${account}:CC;user" "${account}:CC;organizationalUnit"
dsacls $students /I:S /G "${account}:RPWPSD;;user" "${account}:CA;Reset Password;user"
dsacls $groups /I:S /G "${account}:RPWP;member;group"
```

The account can create users and OUs under `Students`, and can read, change, move and delete users there. It can also reset their passwords, and change the members of the groups under `Student Groups`. Moving a user [needs the delete right](https://learn.microsoft.com/en-us/openspecs/windows_protocols/ms-adts/6db12dc8-79d8-4d98-900c-04df669b68ee) (`SD`), so AD can't allow moves and forbid deletes. Enrollwright itself has no delete.

## 5. Run the tests

Write the settings file in the same PowerShell window. Replace the address with the machine's own.

```powershell
@{
  address          = '192.0.2.10:636'
  server_name      = 'dc1.ad.example.test'
  ca_file          = 'ca.pem'
  domain           = 'ad.example.test'
  service_user     = 'svc-enrollwright@ad.example.test'
  service_password = $service
} | ConvertTo-Json | Set-Content -Encoding ascii C:\ad-test\settings.json
```

Copy `settings.json` and `ca.pem` to a folder outside the repository, on the machine that has the code. Then run the tests there:

```sh
ENROLLWRIGHT_AD_TEST=/full/path/settings.json make test-ad
```

On Windows:

```powershell
$env:ENROLLWRIGHT_AD_TEST = 'C:\ad-test\settings.json'
go test -count=1 -v ./internal/connector/ad/...
```

Delete the virtual machine and both files afterward.

## Known differences between Samba and Windows

"Seen" means it was tried on the test server, with Samba 4.23. The Windows column comes from Microsoft's documentation, not from a test.

| Area | Samba test server | Windows Server |
| --- | --- | --- |
| Large searches | A search without paging returned all 1,600 objects (seen) | Returns at most [1,000 objects](https://learn.microsoft.com/en-us/troubleshoot/windows-server/active-directory/view-set-ldap-policy-using-ntdsutil) unless the client asks for pages. **A connector that forgets paging passes on Samba** |
| Large groups | All 1,600 members came back at once (seen) | Returns at most [1,500 values](https://learn.microsoft.com/en-us/troubleshoot/windows-server/active-directory/view-set-ldap-policy-using-ntdsutil) of an attribute; the client must ask for the rest by range |
| Protected accounts | Joining Domain Admins did not set `adminCount` (seen). Samba [has no process that does](https://bugzilla.samba.org/show_bug.cgi?id=13954) | Sets `adminCount` to 1 and replaces the account's permissions, [every 60 minutes by default](https://learn.microsoft.com/en-ca/archive/blogs/askds/five-common-questions-about-adminsdholder-and-sdprop). It stays 1 after the account leaves the group |
| Old password after a change | Accepted for an hour (seen), so the test server turns that off | Accepted for a while in [NTLM sign-ins](https://learn.microsoft.com/en-us/troubleshoot/windows-server/windows-security/new-setting-modifies-ntlm-network-authentication). Whether an LDAP sign-in does the same is not documented there |
| Functional level | 2008 R2 (seen) | A new Windows Server 2025 forest has [2016 or later](https://learn.microsoft.com/windows-server/get-started/whats-new-windows-server-2025) |
| Certificates | Read from files when Samba starts | Read from the machine's certificate store. The domain controller must trust the issuer |
| Several domain controllers | One, so nothing tests replication delays | Districts usually have more than one |
| Password Sync | Can't be tested | Google's tool runs only on Windows domain controllers |
