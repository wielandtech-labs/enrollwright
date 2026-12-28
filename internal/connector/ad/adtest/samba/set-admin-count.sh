#!/bin/sh
# SPDX-License-Identifier: AGPL-3.0-or-later
#
# An "editor" for "samba-tool user edit", which has no option for adminCount.
set -eu
sed -i "0,/^objectClass:/s//adminCount: 1\nobjectClass:/" "$1"
