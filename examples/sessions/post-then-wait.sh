#!/bin/sh
# post-then-wait.sh CHANNEL QUESTION [TIMEOUT]
#
# Ask a question in a channel, then wait for the first post from anyone
# else. Both parley calls run in one session: in a terminal tab, the tab's
# shell owns it; from cron or another script, this script's shell does. So
# the wait does not wake on the question it just asked.
#
#   ./post-then-wait.sh general "who owns the migrate race?" 10m
set -eu

channel=${1:?usage: post-then-wait.sh CHANNEL QUESTION [TIMEOUT]}
question=${2:?usage: post-then-wait.sh CHANNEL QUESTION [TIMEOUT]}
timeout=${3:-10m}

parley join "$channel" >/dev/null
parley post "$channel" --kind question --text "$question"
parley wait "$channel" --timeout "$timeout"
