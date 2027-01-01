# Run Enrollwright as a background service

The service imports exports and makes plans on a schedule, and serves the dashboard. [The spec](SPEC.md#background-service) has the exact rules.

> [!NOTE]
> The Windows service is tested on a GitHub Windows runner, not yet on a district's server. Nobody has tried it with a group managed service account.

## Before you start

- Run `enrollwright import`, `enrollwright preview` and `enrollwright config check` by hand until the preview looks right.
- Add a `schedule` section, a `dashboard` section or both to the settings:

  ```yaml
  schedule:
    times: ['05:30']       # in the district's time zone
    on_new_export: true
    auto_apply: false
  ```

- Leave `auto_apply: false` at first. The service then only makes plans, and you apply them on the dashboard or with `enrollwright apply`. It doesn't even save a plan until you turn on a target with `enrollwright target enable NAME`.
- With `auto_apply: true`, the service applies plans that stay within the [limits](SPEC.md#limits-on-every-run). A plan over a limit always waits for you.
- Use full paths in the settings, such as `D:\enrollwright\incoming`. A service has no current folder of its own.

## Windows

Put the files in separate folders. The service gets access to the database's folder, so the program must not be in it.

```text
C:\Program Files\Enrollwright\enrollwright.exe
D:\enrollwright\enrollwright.yaml
D:\enrollwright\data\enrollwright.db
D:\enrollwright\secrets\
D:\enrollwright\incoming\
D:\enrollwright\archive\
```

1. Only administrators should be able to change `enrollwright.exe` and `enrollwright.yaml`.
2. Open a terminal with **Run as administrator** and install the service:

   ```powershell
   & 'C:\Program Files\Enrollwright\enrollwright.exe' service install `
     --config D:\enrollwright\enrollwright.yaml `
     --db D:\enrollwright\data\enrollwright.db `
     --secrets D:\enrollwright\secrets
   ```

3. The command lists the folders that the service's account still needs. Allow each one, for example:

   ```powershell
   icacls D:\enrollwright\enrollwright.yaml /grant 'NT SERVICE\Enrollwright:R'
   icacls D:\enrollwright\incoming /grant 'NT SERVICE\Enrollwright:(OI)(CI)M'
   icacls D:\enrollwright\archive /grant 'NT SERVICE\Enrollwright:(OI)(CI)M'
   ```

4. Start it with `enrollwright service start`. From now on it starts with Windows.

Its messages are in the Event Viewer under **Windows Logs > Application**, from the source `Enrollwright`:

```powershell
Get-WinEvent -FilterHashtable @{ LogName = 'Application'; ProviderName = 'Enrollwright' } -MaxEvents 20
```

`enrollwright service stop` stops it after the current change. It starts again with Windows. `enrollwright service remove` removes the service and keeps all data. To change a path or the account, remove the service and install it again.

### Exports on another server

`NT SERVICE\Enrollwright` reaches other servers as the computer itself, such as `EXAMPLE\SERVER1$`. Either give that computer account access to the share, or use a [group managed service account](https://learn.microsoft.com/en-us/windows-server/identity/ad-ds/manage/group-managed-service-accounts/group-managed-service-accounts/getting-started-with-group-managed-service-accounts):

1. Create the account in AD, allow this server to use it, and run `Install-ADServiceAccount` here.
2. Give it the right **Log on as a service** on this server, in the local security policy or by group policy.
3. Install the service with `--account 'EXAMPLE\enrollwright$'`, and use that name in the `icacls` commands.

This account only runs the service. Enrollwright still signs in to AD [with the account in the settings](active-directory-setup.md).

## Linux

1. Make a user and the folders:

   ```sh
   sudo useradd --system --home-dir /var/lib/enrollwright --shell /usr/sbin/nologin enrollwright
   sudo install -m 0755 enrollwright /usr/local/bin/
   sudo install -d -m 0755 /etc/enrollwright
   sudo install -d -m 0700 -o enrollwright -g enrollwright /var/lib/enrollwright /var/lib/enrollwright/incoming /var/lib/enrollwright/archive
   ```

2. Put the settings in `/etc/enrollwright/enrollwright.yaml`, readable by the user `enrollwright`.
3. Run every other command as that user, so that the service can use the files. For example, for the first import:

   ```sh
   cd /var/lib/enrollwright
   sudo -u enrollwright enrollwright import --config /etc/enrollwright/enrollwright.yaml --create-db
   ```

4. Copy [`enrollwright.service`](../packaging/systemd/enrollwright.service) to `/etc/systemd/system/`. The service may write only to `/var/lib/enrollwright`. If exports arrive somewhere else, run `sudo systemctl edit enrollwright` and add that folder and the archive:

   ```ini
   [Service]
   ReadWritePaths=/srv/sis
   ```

5. Start it with `sudo systemctl enable --now enrollwright`.

`journalctl -u enrollwright` shows its messages, and `sudo systemctl stop enrollwright` stops it after the current change.

## Messages

| Message | What to do |
| --- | --- |
| `previewed` | No target is on. Look at `enrollwright preview`, then turn on a target |
| `nothing to change`, `applied` | Nothing |
| `plan ready` | Apply the plan on the dashboard or with the command in the message |
| `needs approval` | Look at the plan on the dashboard or with `enrollwright plan show`, then approve and apply it, or reject it |
| `partial` | Some changes were not made. The command in the message tries them again and says why |
| `rejected` | The export was refused. The message says why. Nothing was changed |
| `failed` | The message says what is wrong. The next run tries again |
| `interrupted` | The service was stopped during a run. It goes on when it starts again, unless a person started the run or approved the plan. Then go on with the plan on the dashboard |
| `stopped` | Someone stopped the run on the dashboard. The plan can go on |
| `needs school year` | The SIS has not clearly moved up. Check it, then confirm the school year on the dashboard's rollover page |
| `a rollover is waiting to be applied` | Apply the rollover, or reject its plan. The run starts after that |
| `another Enrollwright command is using the database` | Nothing. The run starts when that command has finished |

The messages never name a student. The commands in them do show student numbers.
