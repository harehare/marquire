# ADR-0001: Three layers: control plane, agent, data plane

- Status: accepted
- Decision: Split the system into three layers. The control plane holds only the desired state. The agent reports the actual state. The data plane (`mq-db serve`) knows nothing about the others.
- Reason: static stability (queries keep working while the control side is down) and a smaller blast radius for failures.
- Consequence: the data plane does not depend on the control side.
