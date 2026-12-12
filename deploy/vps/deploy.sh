#!/bin/sh
# Builds Marquire on this machine and puts it on the server, going back to the previous one if
# the new one does not come up:
#
#   deploy/vps/deploy.sh root@marquire.example.com
set -eu
host=${1:?usage: deploy.sh root@host}
arch=${GOARCH:-amd64}
cd "$(dirname "$0")/../.."

make console
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath \
	-ldflags "-s -w -X main.version=$(git describe --always --dirty)" -o "$tmp/marquire" ./cmd/marquire
scp "$tmp/marquire" "$host:/usr/local/bin/marquire.new"

ssh "$host" sh -s <<'REMOTE'
set -eu
bin=/usr/local/bin/marquire
[ -f /var/lib/marquire/marquire.db ] && /etc/cron.daily/marquire-backup
[ -f $bin ] && cp -p $bin $bin.old
chmod 755 $bin.new
mv $bin.new $bin
systemctl restart marquire
for i in $(seq 30); do
	sleep 1
	if $bin healthcheck --url http://127.0.0.1:8080/healthz >/dev/null 2>&1; then
		echo "marquire is up"
		exit 0
	fi
done
journalctl -u marquire -n 30 --no-pager
if [ -f $bin.old ]; then
	mv $bin.old $bin
	systemctl restart marquire
	echo "went back to the previous version" >&2
fi
exit 1
REMOTE
