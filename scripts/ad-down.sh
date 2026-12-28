#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Removes the Active Directory test domain and its settings.
set -eu
cd "$(dirname "$0")/.."

docker rm --force --volumes enrollwright-ad >/dev/null 2>&1 || true
rm -rf .ad-test
