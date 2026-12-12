# ADR-0028: Rotating the pepper

- Status: accepted
- Date: 2026-12-09

## Context

One secret, `MARQUIRE_TOKEN_PEPPER`, keys every token hash (HMAC-SHA256), the mailed one-time secrets (verification, reset, invitation), the recovery-code hashes, and the AES-256-GCM seal around MFA secrets, webhook signing secrets and instance keys. Until now it could not change: a new value invalidated every token and every MFA enrollment. A leaked pepper, or a policy that asks for rotation, left only that choice.

## Decisions

**1. A list of previous peppers (`MARQUIRE_TOKEN_PEPPER_PREVIOUS`, comma-separated), never a version tag in the data.** Writes always use the current pepper. Reads try the current pepper and then each previous one. Nothing in the schema changes, and a rotation is a configuration change plus a restart.

**2. Hashes move when they are used.** A token that matches only under a previous pepper is re-hashed with the current one in the same request (a failed write is ignored; it moves on the next use). The secret is not stored, so no tool can re-hash a token ahead of time. Once the old pepper is retired, a token that was never used in between stops working and has to be created again. Operators can read `last_used_time` of tokens to see which are still on the old pepper's side of the line.

**3. One-time secrets are not migrated.** Verification, reset and invitation secrets live for hours or days. Lookups try every pepper, and they expire on their own. Recovery codes are matched the same way and stay under the old pepper until the user regenerates them (a used code is consumed either way).

**4. Sealed values are re-encrypted by a command.** `marquire pepper rewrap` opens each sealed value with any known pepper and seals it under the current one, in one transaction. A value that cannot be opened with any known pepper aborts the run and changes nothing, so a wrong `PREVIOUS` is reported instead of skipped. It is safe to run twice. After it finishes, nothing sealed needs the old pepper.

**5. Misconfiguration is refused.** A previous pepper equal to the current one is an error, and `rewrap` without a new `MARQUIRE_TOKEN_PEPPER` is an error, so the generated `<data>/pepper` file cannot be both.

## Consequences

- Rotation needs no downtime and signs nobody out, as long as the old pepper stays listed until the steps in the [runbook](../runbooks/rotate-pepper.md) are done.
- While a previous pepper is listed, a leak of it still lets an attacker forge hashes that verify. Keep the window short.
- Remote agents are not affected. They receive instance keys from the control plane over the agent API and never hold the pepper.
