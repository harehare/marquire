#!/bin/sh
# Saves what cannot be made again: the control plane's database, the secrets beside it and the
# settings. Keeps two weeks. The documents' own backups are Marquire's (see MARQUIRE_BACKUP_URL).
set -eu
umask 077

data=/var/lib/marquire
out=/var/backups/marquire
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

mkdir -p "$out"
sqlite3 "$data/marquire.db" ".backup '$tmp/marquire.db'"
cp "$data/pepper" "$data/agent-token" "$data/metrics-token" /etc/marquire.env "$tmp/"
tar -czf "$out/control-$(date +%Y%m%d-%H%M%S).tar.gz" -C "$tmp" .
find "$out" -name 'control-*.tar.gz' -mtime +14 -delete
