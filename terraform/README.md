# Terraform provider for Marquire

Manages Marquire databases. It is not published to the Terraform Registry yet, so build it and
tell Terraform where the binary is.

## Try it

1. Build the provider, from this directory:

   ```sh
   go build -o bin/terraform-provider-marquire .
   ```

2. Add to `~/.terraformrc`, with the absolute path of `bin`:

   ```hcl
   provider_installation {
     dev_overrides {
       "harehare/marquire" = "/path/to/marquire/terraform/bin"
     }
     direct {}
   }
   ```

3. Create an API token with the `db:admin` scope (`db:write` cannot delete), then run the
   example. With `dev_overrides`, skip `terraform init`.

   ```sh
   export MARQUIRE_URL=https://marquire.example.com
   export MARQUIRE_TOKEN=...
   cd examples
   terraform apply
   ```

## `marquire_database`

| Attribute | | Meaning |
| --- | --- | --- |
| `name` | required | Changing it renames the database |
| `mqdb_version` | optional | Defaults to the service's version |
| `config.timeout_s` | optional | 1 to 300 |
| `config.rate_limit_rps` | optional | 1 to 10000 |
| `config.access_log` | optional | Log queries |
| `config.replicated` | optional | Needs a backup destination on the service |
| `id`, `state`, `create_time` | read only | |

Removing a `config` setting keeps its current value: the API cannot unset one.

Import a database by its ID or name:

```sh
terraform import marquire_database.docs docs
```

Destroying the resource deletes the database and its documents. To guard against that, add
`lifecycle { prevent_destroy = true }`.

## Tests

The acceptance tests run the service in the test process, with the fake provisioner. Build the
console first (`make console` at the repository root), then:

```sh
TF_ACC=1 go test ./...
```

A Terraform binary is downloaded unless `TF_ACC_TERRAFORM_PATH` names one.
