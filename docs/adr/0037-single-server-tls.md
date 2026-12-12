# ADR-0037: Serving a domain without a proxy in front

- Status: accepted
- Date: 2026-12-12

## Context

The smallest deployment is one server. A proxy only for certificates is one more thing to install and keep.

## Decisions

**1. `--tls-domain` serves that name on 443 and redirects 80**, with a certificate from Let's Encrypt that `autocert` gets and renews, kept in `<data>/certs`. Only that name is asked for.

**2. The plain listener stays.** It is where the in-process agent reports, which it does not do over TLS. Keep `--addr` on the loopback.

**3. No capability for the low ports.** A capability would be inherited by every `mq-db`. The server lowers `net.ipv4.ip_unprivileged_port_start` to 80 instead, which suits a machine that runs nothing else.

`--tls-cert` and a proxy remain for other set-ups. `deploy/vps` has the systemd unit and scripts.
