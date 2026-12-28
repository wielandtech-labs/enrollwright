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

samba-tool ou create "$students"
samba-tool ou create "OU=Grade 9,$students"
samba-tool ou create "OU=Grade 10,$students"
samba-tool ou create "OU=Staff,$base"
samba-tool user create teacher1 "$(new_password)" --userou=OU=Staff
samba-tool user create svc-enrollwright "$service_password"

# The service account's rights, all under the student OU:
#   create users and OUs
#   read, change and move users; a move needs the delete right (SD)
#   reset users' passwords
# docs/dev/windows-ad.md gives the same rights on Windows. Change both together.
sid=$(samba-tool user show svc-enrollwright --attributes=objectSid | sed -n 's/^objectSid: //p')
user=bf967aba-0de6-11d0-a285-00aa003049e2
ou=bf967aa5-0de6-11d0-a285-00aa003049e2
reset_password=00299570-246d-11d0-a768-00aa006e0529
for ace in \
	"(OA;CI;CC;$user;;$sid)" \
	"(OA;CI;CC;$ou;;$sid)" \
	"(OA;CIIO;RPWPSD;;$user;$sid)" \
	"(OA;CIIO;CR;$reset_password;$user;$sid)"; do
	samba-tool dsacl set --objectdn="$students" --sddl="$ace" >/dev/null
done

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
