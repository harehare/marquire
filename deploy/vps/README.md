# One small server, no containers

`marquire` serves HTTPS itself and starts `mq-db` for each database, so the server runs nothing
else. Memory notes are at the end. Written for Ubuntu.

## Once

1. Point the domain's DNS `A` record at the server.
2. If the provider has its own packet filter (Sakura VPS does), open 22, 80 and 443 there too.
3. Copy this directory to the server and prepare it:

   ```sh
   scp -r deploy/vps root@SERVER:/root/marquire-setup
   ssh root@SERVER 'sh /root/marquire-setup/setup.sh 0.5.1'
   ```

4. Edit `/etc/marquire.env` on the server.
5. Allow only key logins over SSH (`PasswordAuthentication no`), after checking that your key works.

## Every release

```sh
deploy/vps/deploy.sh root@SERVER
```

It backs up first. If the new version does not come up, the previous one is put back; should the
new one have already changed the database's layout, restore the backup as well.

## Backups

`/var/backups/marquire` holds a daily copy of the control plane's database, its secrets and the
settings. It is on the same disk, so **copy it somewhere else regularly**, and keep it private:

```sh
scp 'root@SERVER:/var/backups/marquire/*' ~/backups/marquire/
```

Without `pepper` from it, no token works against a restored database.

## Looking after it

```sh
journalctl -u marquire -f
systemctl status marquire
```

A database at work takes roughly 10 to 25 MB of memory when small, and more than 100 MB after a
scan of a few thousand documents (measured with mq-db 0.3.2 on macOS). Idle ones are stopped.
