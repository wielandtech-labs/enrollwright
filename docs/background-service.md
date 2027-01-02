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

## Alerts

Add an `alerts` section, so that you hear about failed runs, plans that wait for you, missing exports and credentials that expire. [The spec](SPEC.md#alerts) lists every problem and setting. Messages never have student data in them.

```yaml
alerts:
  email:
    server: smtp-relay.gmail.com:587
    from: enrollwright@example.org
    to: [it@example.org]
  export_days: [mon, tue, wed, thu, fri]   # if the SIS makes no export on weekends
  expires:
    dashboard-client-secret: 2028-06-30    # the date that Microsoft or Google showed
```

Then run `enrollwright doctor` with `--send-test`, and check that the message arrives.

### Google Workspace

1. In the Admin console, open **Apps > Google Workspace > Gmail > Routing** and add an [SMTP relay service](https://knowledge.workspace.google.com/admin/gmail/send-email-from-a-printer-scanner-or-app?hl=en).
2. Allow only addresses in your domains, accept mail only from this server's public IP address, and require TLS.
3. Use `smtp-relay.gmail.com:587` without a `username`.

### Microsoft 365

Microsoft is [turning off passwords for sending mail](https://techcommunity.microsoft.com/blog/exchange/reminder-smtp-auth-basic-authentication-will-be-disabled-by-default-soon/4583078) through `smtp.office365.com`, starting in early 2027. Use [one of its two ways without a password](https://learn.microsoft.com/en-us/exchange/mail-flow-best-practices/how-to-set-up-a-multifunction-device-or-application-to-send-email-using-microsoft-365-or-office-365) instead. Both use port 25, which your network must allow out:

- **Direct Send** reaches only people in your own tenant. Set `server` to the MX host of your domain with the port, such as `example-org.mail.protection.outlook.com:25`. Add this server's public IP address to the domain's SPF record, or the alerts may end up in the junk folder.
- **SMTP relay** also reaches people elsewhere. It uses the same server, and needs a connector in the Exchange admin center for this server's public IP address.

### Another mail server

If it asks for a password, set `email.username` and store the password with `enrollwright secrets set smtp-password`. The server must offer TLS with a certificate that this computer trusts.

### Webhook

1. Make a key, such as with `openssl rand -base64 32`, and store it with `enrollwright secrets set alert-webhook-secret`.
2. Give the same key to the program that receives the alerts. It should check the signature as [Standard Webhooks](https://www.standardwebhooks.com) describes.
3. Set `alerts.webhook` to its `https://` address.

Slack and Microsoft Teams expect messages in a form of their own, so their webhook addresses don't work here directly.

## Check the setup

`enrollwright doctor` looks for problems and says how to fix each one. It changes nothing. On Linux, run it as the service's user:

```sh
cd /var/lib/enrollwright
sudo -u enrollwright enrollwright doctor --config /etc/enrollwright/enrollwright.yaml
```

On Windows, run it as an administrator. The service runs as another account, so `doctor` can't see if that account lacks access to a folder. The messages of the service show that.

The service can't send an alert while it is down. If you have a monitoring tool, let it ask for `/healthz` on the dashboard, such as `https://enrollwright.example.org/healthz`. Status 200 means that the service works. 503 or no answer means that someone should look.

## Metrics

If you have a monitoring tool that reads the Prometheus format, it can show how runs went over time. [The spec](SPEC.md#metrics) lists every number. None of them is about a student. This needs the dashboard.

1. Make a long random token, such as with `openssl rand -base64 32`. Store it with `enrollwright secrets set metrics-token`, as in the other steps here.
2. Add `metrics: true` to the `dashboard` section and restart the service.
3. Give the same token to the tool. Keep it in a file that only the tool can read. For Prometheus:

   ```yaml
   scrape_configs:
     - job_name: enrollwright
       scheme: https
       authorization:
         credentials_file: /etc/prometheus/enrollwright-token
       static_configs:
         - targets: ['enrollwright.example.org']
   ```

Use the same host name as in `dashboard.url`, because the dashboard refuses others. If its certificate comes from your own certificate authority, Prometheus also needs that authority under `tls_config`.

These two rules are a start. The first is for a service with a run each day:

```yaml
groups:
  - name: enrollwright
    rules:
      - alert: EnrollwrightNoGoodRun
        expr: time() - enrollwright_last_good_run_timestamp_seconds > 36 * 3600
      - alert: EnrollwrightDown
        expr: up{job="enrollwright"} == 0 or enrollwright_healthy == 0
        for: 10m
```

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
| `An alert could not be sent` | The message says why. Runs go on as usual. Test it with `enrollwright doctor --send-test` |
| `a rollover is waiting to be applied` | Apply the rollover, or reject its plan. The run starts after that |
| `another Enrollwright command is using the database` | Nothing. The run starts when that command has finished |

The messages never name a student. The commands in them do show student numbers.
