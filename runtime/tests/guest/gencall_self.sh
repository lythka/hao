#!/bin/sh
# The metadata-valued-self regression plus fixed-position conversion controls.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
export SOURCE="$here/gencall_self.swift" EXPECT_LINES=16
exec sh "$here/gencall.sh"
