# Webhooks

Organization admins can register up to 10 HTTPS endpoints that receive signed JSON events: `operation.succeeded`, `operation.failed`, `member.joined`, `review.requested`, `review.approved` and `webhook.test` (or `*` for all).

```sh
marquire webhook create https://example.com/hooks -events operation.failed
```

## Verify the signature

Each delivery has a header:

```text
Marquire-Signature: t=<unix>,v1=<hex HMAC-SHA256 of "<unix>.<body>">
```

The key is the webhook's secret (`whsec_...`), shown once. Reject old timestamps.

## Delivery

A `2xx` response is success; redirects are not followed. Failures are retried after 30 seconds, 2 minutes, 10 minutes, 1 hour and 6 hours, with identical bytes. URLs must be `https` and name a public host.
