# theatre-secrets


This binary provides the functionality required to authenticate with and pull
secrets from Vault, along with the injection of these secrets into process
environment variables.

## `install`

Install `theatre-secrets` into a specific path.  This is run in an init
container in order to prepare a shared Kubernetes volume with the binary,
as it will be needed by the primary pod containers in order to fetch secrets
from Vault.

## `exec`

This is run as pid 1 of containers that want to use secrets from Vault in their
application environments. It:

- Performs an authentication flow with Vault, exchanging a Kubernetes service
  account token for a Vault token
- For any environment variable that is formatted `vault:/some/secret`, fetches
  the secret and places its contents back into the env var
- For any environment variable that is formatted
  `vault-file:/some/secret:/some/path`, fetches the secret and places its
  contents at the provided path. The provided path is returned to the env var
  for convenience
- For any environment variable that is formatted `vault-file:/some/secret`,
  fetches the secret and places its contents at a temporary path based on the
  name of the secret. The temporary path is returned to the env var for
  convenience
- Runs the command providing the fetched secrets in the processes environment


### Retrying Vault requests

The Vault client retries connection errors and 5xx responses up to twice, but
by default `--vault-http-timeout` is one deadline for all of those attempts. A
slow first attempt uses it up, and the error aborts the container start. An
application can opt in to a timeout per attempt from its own config file, since
the flags are set cluster-wide by the secrets injector webhook:

```yaml
environment:
  SOME_SECRET: vault:some-secret/2024010100
vault:
  max_attempts: 5 # attempts per Vault request, each with its own --vault-http-timeout
```

This applies to the login and to every secret read, and overrides
`--vault-max-attempts`. Permission errors and missing secrets are not retried.
The client waits about 1s, 2s, 3s, ... between attempts, with jitter. Each failed
attempt is logged as `vault_request.attempt_failed`.

### Reading secrets in parallel

Secrets are read one at a time by default, so a container start takes the
number of secrets times Vault's response time. An application with many
secrets can read several at once from its config file:

```yaml
vault:
  concurrency: 8   # secrets read from Vault at the same time
```

This overrides `--vault-concurrency`. Higher values shorten container starts
but send bursts of requests to Vault, so keep them modest. Once a read fails
(after its attempts), no further reads start and the container exits.
