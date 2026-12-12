# Runbook: rotating `MARQUIRE_TOKEN_PEPPER`

Do this on a schedule, or at once if the pepper may have leaked. Nobody is signed out. Back up the database first. Design: [ADR-0028](../adr/0028-pepper-rotation.md).

**1. Make a new pepper and keep the old one.**
```sh
openssl rand -hex 32                    # the new pepper
```
If you never set `MARQUIRE_TOKEN_PEPPER`, the old one is in `<data>/pepper`: `cat /var/lib/marquire/pepper`.

**2. Restart with both.**
```
MARQUIRE_TOKEN_PEPPER=<new>
MARQUIRE_TOKEN_PEPPER_PREVIOUS=<old>
```
(Separate several old peppers with commas, if an earlier rotation is not finished.) New tokens and secrets use the new pepper. Everything issued earlier still works, and API tokens move to the new pepper as they are used.

**3. Re-encrypt the sealed values** (MFA secrets, webhook signing secrets, instance keys), with the same two variables set:
```sh
systemd-run --pipe --wait -p User=marquire -p EnvironmentFile=/etc/marquire.env \
  /usr/local/bin/marquire pepper rewrap --data /var/lib/marquire
# {"ok":true,"rewritten":42,"sealed_values":42}
```
It is one transaction and safe to run again. `rewritten: 0` on a second run means it is done. If it fails with `cannot open sealed value with any known pepper`, a pepper is missing from `MARQUIRE_TOKEN_PEPPER_PREVIOUS`; nothing was changed.

**4. Wait, then retire the old pepper.** API tokens that are still used have moved by now. Tokens that nobody used since step 2 have not, and will stop working when you remove the old pepper, so give automation time to run (a week or the longest cron interval you have). To see which tokens are still unused since step 2, check `last_used_time` in `GET /v1/tokens` or the console.

**5. Remove `MARQUIRE_TOKEN_PEPPER_PREVIOUS` and restart.** Then destroy every copy of the old pepper, including the one in your backups.

**If something goes wrong.** Until step 5, nothing is lost: keep both peppers listed (the new one as `MARQUIRE_TOKEN_PEPPER`, the old one as previous) and everything issued before or after step 2 works. Rolling back the other way, with the old pepper as current and the new one as previous, also works.
