# Runbook: mutual TLS between the control plane and agents

**Setup**
```
marquire pki init -dir pki
marquire pki issue -dir pki -name cp -hosts marquire.example.com,10.0.0.5     # the control plane's server certificate
marquire pki issue -dir pki -name agent-1                                       # a client certificate per agent
marquire serve --tls-cert pki/cp.crt --tls-key pki/cp.key --agent-client-ca pki/ca.crt --no-agent
MARQUIRE_AGENT_TOKEN=... marquire agent -cp https://marquire.example.com -tls-ca pki/ca.crt -client-cert pki/agent-1.crt -client-key pki/agent-1.key
```
The agent API (`/agent/v1/`) needs **both a client certificate and the token**. Other routes (`/v1/`, the console) work without a certificate. `ca.key` can issue certificates: keep it only where you issue them.

**Symptoms**
- The agent logs `control plane answered 403`: there is no client certificate, or it comes from another CA.
- `x509: certificate signed by unknown authority`: the agent's `-tls-ca` differs from the CA of the server certificate.
- `certificate has expired`: certificates last one year (the CA five). Reissue with `pki issue`, swap them and restart the agent. Running databases do not stop.
- There is no revocation. For a leaked agent certificate, recreate the CA (and reissue to every agent) or block it at the firewall.
- When TLS is on, the built-in agent of the same process does not start (use an external agent).
