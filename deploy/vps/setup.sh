#!/bin/sh
# Prepares a new Ubuntu server, once. Run as root from this directory:
#
#   sh setup.sh <mq-db version, such as 0.5.0>
set -eu
version=${1:?usage: sh setup.sh <mq-db version>}
here=$(cd "$(dirname "$0")" && pwd)

apt-get update
apt-get install -y ca-certificates curl sqlite3 ufw unattended-upgrades

id marquire >/dev/null 2>&1 || useradd --system --home-dir /var/lib/marquire --shell /usr/sbin/nologin marquire

# Ports 80 and 443 without privileges. Granting the service a capability instead would hand it to
# every mq-db it starts.
echo 'net.ipv4.ip_unprivileged_port_start=80' >/etc/sysctl.d/50-marquire.conf
sysctl --system >/dev/null

if [ -z "$(swapon --show)" ]; then
	fallocate -l 1G /swapfile
	chmod 600 /swapfile
	mkswap /swapfile
	swapon /swapfile
	echo '/swapfile none swap sw 0 0' >>/etc/fstab
fi

case $(uname -m) in
x86_64) target=x86_64-unknown-linux-musl ;;
aarch64) target=aarch64-unknown-linux-musl ;;
*) echo "no mq-db build for $(uname -m)" >&2 && exit 1 ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
url=https://github.com/harehare/mq-db/releases/download/v$version
curl -fsSL -o "$tmp/mq-db-$target" "$url/mq-db-$target"
curl -fsSL -o "$tmp/checksums.txt" "$url/checksums.txt"
(cd "$tmp" && sed -n "s# .*/# #p" checksums.txt | grep " mq-db-$target\$" | awk '{print $1 "  " $2}' | sha256sum -c -)
install -m 755 "$tmp/mq-db-$target" /usr/local/bin/mq-db

install -m 644 "$here/marquire.service" /etc/systemd/system/marquire.service
install -m 755 "$here/backup.sh" /etc/cron.daily/marquire-backup
[ -f /etc/marquire.env ] || install -m 600 "$here/marquire.env.example" /etc/marquire.env
systemctl daemon-reload
systemctl enable marquire

ufw allow OpenSSH
ufw allow 80/tcp
ufw allow 443/tcp
ufw --force enable

echo "Done. Edit /etc/marquire.env, then run deploy.sh from your own machine."
