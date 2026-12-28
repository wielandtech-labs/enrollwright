# SPDX-License-Identifier: AGPL-3.0-or-later
#
# A throwaway Active Directory domain for tests. Never put real data in it.
FROM ubuntu:26.04

RUN apt-get update \
	&& DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
		krb5-user ldap-utils openssl samba-ad-dc samba-ad-provision winbind \
	&& rm -rf /var/lib/apt/lists/* /etc/samba/smb.conf

COPY entrypoint.sh ready.sh set-admin-count.sh /usr/local/bin/

EXPOSE 636
ENTRYPOINT ["entrypoint.sh"]
