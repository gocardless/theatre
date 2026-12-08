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

By default each Vault request (the login and every secret read) is attempted
once, and any error aborts the container start. An application can opt in to
retries from its own config file, since the flags are set cluster-wide by the
secrets injector webhook:

```yaml
environment:
  SOME_SECRET: vault:some-secret/2024010100
vault:
  max_attempts: 5     # attempts per Vault request, each with its own --vault-http-timeout
  retry_backoff: 2s   # wait before the first retry, doubling after each further retry
```

Values set here override `--vault-max-attempts` and `--vault-retry-backoff`.
Retries are logged as `vault_login_request.retry` and `vault_kv_request.retry`.
