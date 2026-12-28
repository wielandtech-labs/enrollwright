#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Succeeds once the service account can sign in over LDAPS.
set -eu
grep -q '127.0.0.1 dc1.ad.example.test' /etc/hosts || echo '127.0.0.1 dc1.ad.example.test' >>/etc/hosts
LDAPTLS_CACERT=/run/ad-test/ca.pem exec ldapwhoami -x \
	-H ldaps://dc1.ad.example.test -D svc-enrollwright@ad.example.test \
	-y /run/ad-test/service-password
