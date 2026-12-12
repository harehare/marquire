# ADR-0005: Agents pull (long polling) and send heartbeats

| Approach | Pros | Cons |
| --- | --- | --- |
| Push (control plane to agent) | Low latency | The control plane must manage host reachability, NAT and authentication. Connections grow with the number of hosts |
| Pull (agent to control plane) | The control plane is passive. Works through firewalls. Agents keep the current state while the control plane is down | Latency (eased by long polling). Polling load |

- Decision: pull. The agent receives work by long polling and sends results and heartbeats by `POST`. Work is idempotent.
- Authentication: mutual TLS in production ([ADR-0017](0017-resilience.md)); a shared token locally.
- Consequence: the reconcile loop writes the desired state, and agents come to fetch it. The details are in [ADR-0013](0013-agent-and-data-plane.md).
