#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# Starts a new Active Directory test domain, replacing any earlier one.
# Set AD_PORT to use another port. AD_BUILD_FLAGS goes to "docker build".
set -eu
cd "$(dirname "$0")/.."

name=enrollwright-ad
port=${AD_PORT:-1636}
started=$(date +%s)

echo "Starting the test domain. This takes about a minute."
# shellcheck disable=SC2086 # the flags are meant to split
docker build --quiet ${AD_BUILD_FLAGS:-} --tag "$name" internal/connector/ad/adtest/samba >/dev/null
scripts/ad-down.sh
docker run --detach --name "$name" --hostname dc1 --env AD_PORT="$port" \
	--publish "127.0.0.1:$port:636" "$name" >/dev/null

deadline=$(($(date +%s) + 120))
until docker exec "$name" ready.sh >/dev/null 2>&1; do
	if [ "$(docker inspect --format '{{.State.Running}}' "$name")" != true ] ||
		[ "$(date +%s)" -ge "$deadline" ]; then
		docker logs "$name" >&2
		echo "The test domain did not start. Its log is above." >&2
		exit 1
	fi
	sleep 1
done

mkdir -m 700 .ad-test
for file in ca.pem settings.json; do
	docker cp --quiet "$name:/run/ad-test/$file" ".ad-test/$file"
done
echo "The test domain is ready after $(($(date +%s) - started)) seconds. Its settings are in .ad-test/settings.json."
