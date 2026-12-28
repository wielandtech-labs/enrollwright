#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Creates a new domain with new passwords and certificates, then runs it.
# What the tests need is written to /run/ad-test.
set -eu
umask 077

domain=ad.example.test
base=DC=ad,DC=example,DC=test
students=OU=Students,$base
groups="OU=Student Groups,$base"
out=/run/ad-test
tls=/var/lib/samba/private/tls
mkdir -p "$out" "$tls"

# The prefix meets the domain's rule for mixed characters.
new_password() { echo "Aa1-$(openssl rand -hex 16)"; }

service_password=$(new_password)

openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=Enrollwright test CA" \
	-addext "keyUsage=critical,keyCertSign,cRLSign" \
	-keyout "$tls/ca.key" -out "$out/ca.pem" 2>/dev/null
openssl req -new -newkey rsa:2048 -nodes -subj "/CN=dc1.$domain" \
	-keyout "$tls/key.pem" -out "$tls/dc1.csr" 2>/dev/null
printf 'subjectAltName=DNS:dc1.%s\nextendedKeyUsage=serverAuth\nbasicConstraints=CA:FALSE\n' "$domain" >"$tls/dc1.ext"
openssl x509 -req -in "$tls/dc1.csr" -CA "$out/ca.pem" -CAkey "$tls/ca.key" -days 30 \
	-extfile "$tls/dc1.ext" -out "$tls/cert.pem" 2>/dev/null
rm "$tls/ca.key" "$tls/dc1.csr" "$tls/dc1.ext"
cp "$out/ca.pem" "$tls/ca.pem"

# xattr_tdb keeps file permissions in a database. Without it, Samba needs a
# privileged container.
samba-tool domain provision \
	--realm="$domain" --domain=EXAMPLE --host-name=dc1 --server-role=dc \
	--dns-backend=SAMBA_INTERNAL --adminpass="$(new_password)" \
	--option="vfs objects = dfs_samba4 acl_xattr xattr_tdb" \
	--option="xattr_tdb:file = /var/lib/samba/xattr.tdb" \
	--option="tls certfile = $tls/cert.pem" \
	--option="tls keyfile = $tls/key.pem" \
	--option="tls cafile = $tls/ca.pem" >"$out/provision.log" 2>&1 ||
	{ cat "$out/provision.log" >&2; exit 1; }

# Otherwise the password before the last still works for an hour,
# and the tests can't see that it was replaced.
sed -i 's/^\[global\]$/&\n\told password allowed period = 0/' /etc/samba/smb.conf

samba-tool ou create "$students"
samba-tool ou create "OU=Grade 9,$students"
samba-tool ou create "OU=Grade 10,$students"
samba-tool ou create "OU=Staff,$base"
samba-tool user create teacher1 "$(new_password)" --userou=OU=Staff
samba-tool user create svc-enrollwright "$service_password"

samba-tool ou create "$groups"
for n in 1 2 3 4 5 6 7 8; do
	samba-tool group add "student-group-$n" --groupou="OU=Student Groups"
done
# The service account may change the members of this one, so that only the
# connector stands between a student and an admin role.
samba-tool group add student-group-admin --groupou="OU=Student Groups"

# Accounts that the connector must refuse, although the service account could
# change them. Samba doesn't set adminCount by itself.
for name in admin-direct admin-nested admin-primary admin-before; do
	samba-tool user create "$name" "$(new_password)" --userou=OU=Students
done
samba-tool group add admin-helpers
samba-tool group addmembers admin-helpers admin-nested,student-group-admin
samba-tool group addmembers "Domain Admins" admin-direct,admin-helpers,admin-primary
samba-tool user setprimarygroup admin-primary "Domain Admins"
samba-tool user edit admin-before --editor=/usr/local/bin/set-admin-count.sh

# The service account's rights, under the student OU:
#   create users and OUs
#   read, change and move users; a move needs the delete right (SD)
#   reset users' passwords
# and in the OU for groups:
#   change the members of groups
# docs/dev/windows-ad.md gives the same rights on Windows. Change both together.
sid=$(samba-tool user show svc-enrollwright --attributes=objectSid | sed -n 's/^objectSid: //p')
user=bf967aba-0de6-11d0-a285-00aa003049e2
ou=bf967aa5-0de6-11d0-a285-00aa003049e2
reset_password=00299570-246d-11d0-a768-00aa006e0529
group=bf967a9c-0de6-11d0-a285-00aa003049e2
member=bf9679c0-0de6-11d0-a285-00aa003049e2
for ace in \
	"(OA;CI;CC;$user;;$sid)" \
	"(OA;CI;CC;$ou;;$sid)" \
	"(OA;CIIO;RPWPSD;;$user;$sid)" \
	"(OA;CIIO;CR;$reset_password;$user;$sid)"; do
	samba-tool dsacl set --objectdn="$students" --sddl="$ace" >/dev/null
done
samba-tool dsacl set --objectdn="$groups" --sddl="(OA;CIIO;RPWP;$member;$group;$sid)" >/dev/null

cat >"$out/settings.json" <<EOF
{
  "address": "127.0.0.1:${AD_PORT:-1636}",
  "server_name": "dc1.$domain",
  "ca_file": "ca.pem",
  "domain": "$domain",
  "service_user": "svc-enrollwright@$domain",
  "service_password": "$service_password"
}
EOF
printf %s "$service_password" >"$out/service-password"

exec samba --foreground --no-process-group
