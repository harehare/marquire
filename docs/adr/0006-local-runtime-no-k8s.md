# ADR-0006: A `Runtime` abstraction (process first, containers later); no Kubernetes

- Decision: a `Runtime` interface (`Start/Stop/Status/Signal`). The implementation today is a child process; a container implementation can follow. One machine can run several logical "hosts" (one agent each, with separate directories and port ranges).
- Compared with Kubernetes (a CloudNativePG-style operator): Kubernetes brings reconciliation, state and rolling updates ready-made, but it is heavy locally and moves away from the goal of learning the control-plane-and-PostgreSQL design. Compare again at stage 8.
- Ports: the agent picks a free port with `bind(:0)` and reports it. Ports are never fixed.
