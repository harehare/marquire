# Runbook: mutual TLS between the control plane and agents

**Setup**
```
marquire pki init -dir pki
marquire pki issue -dir pki -name cp -hosts marquire.example.com,10.0.0.5     # the control plane's server certificate
marquire pki issue -dir pki -name agent-1                                       # a client certificate per agent, named as its -id
marquire serve --tls-cert pki/cp.crt --tls-key pki/cp.key --agent-client-ca pki/ca.crt --no-agent
MARQUIRE_AGENT_TOKEN=... marquire agent -cp https://marquire.example.com -id agent-1 -tls-ca pki/ca.crt -client-cert pki/agent-1.crt -client-key pki/agent-1.key
```
The agent API (`/agent/v1/`) needs **both a client certificate and the token**. Other routes (`/v1/`, the console) work without a certificate. `ca.key` can issue certificates: keep it only where you issue them.

**The certificate's name must be the agent's `-id`** (by default its host name). Otherwise any holder of a certificate could ask for another agent's work, keys included. For certificates already issued under other names, `serve --agent-cert-any-name` (`MARQUIRE_AGENT_CERT_ANY_NAME=1`) turns the check off.

**Databases on another host.** By default `mq-db` listens on `127.0.0.1`, which only a gateway on the same host can reach. To run the agent elsewhere, give it a server certificate for the name the control plane will use, and tell the control plane which CA to trust:
```
marquire pki issue -dir pki -name db-host-1 -hosts 10.0.0.7
marquire serve ... --data-ca pki/ca.crt
marquire agent ... --data-host 10.0.0.7 --data-cert pki/db-host-1.crt --data-key pki/db-host-1.key
```
Each database takes a free port, so the firewall must let the control plane reach the host's ephemeral ports. Use `--data-advertise` when the control plane reaches the host by another name than it listens on, or when `--data-host` is `0.0.0.0`. The agent refuses to listen off the loopback address without TLS. The control plane is authenticated to `mq-db` by the database's key, not by a certificate.

**Symptoms**
- The agent logs `control plane answered 403`: there is no client certificate, or it comes from another CA.
- `x509: certificate signed by unknown authority`: the agent's `-tls-ca` differs from the CA of the server certificate.
- The agent logs `control plane answered 403` and the control plane `certificate issued for another name`: the certificate's name and `-id` differ.
- A database fails with `not ready within` and an `x509` error: `-data-cert` does not name `-data-advertise` (or `-data-host`).
- Queries answer 503 although the database is `active`: the control plane does not trust the data certificate (`--data-ca`), or cannot reach the port.
- `certificate has expired`: certificates last one year (the CA five). Reissue with `pki issue`, swap them and restart the agent. Running databases do not stop.
- There is no revocation. For a leaked agent certificate, recreate the CA (and reissue to every agent) or block it at the firewall.
- When TLS is on, the built-in agent of the same process does not start (use an external agent).
