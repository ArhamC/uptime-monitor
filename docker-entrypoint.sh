#!/bin/sh
set -e

# Mounted volumes (Fly.io, Docker named volumes) are often owned by root.
# Give the data folder to the app user, then drop root privileges.
if [ "$(id -u)" = "0" ]; then
  chown -R app:app /data
  exec su-exec app uptime-monitor "$@"
fi

exec uptime-monitor "$@"
