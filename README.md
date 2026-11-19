# stream-infra

## Required stack configuration
```sh
export OCI_CONFIG_FILE="$HOME/.oci/config"
export OCI_CONFIG_PROFILE=DEFAULT
pulumi config set compartmentId ocid1.compartment.oc1..example
pulumi config set availabilityDomain 'example:SYDNEY-AD-1'
pulumi config set imageId ocid1.image.oc1.ap-sydney-1.example # Ubuntu 22.04 x86_64 image
pulumi config set sshAuthorizedKey "$(< ~/.ssh/id_ed25519.pub)"
pulumi config set consoleSshAuthorizedKey "$(< ~/.ssh/oci_serial_console_rsa.pub)"
pulumi config set deploymentRepositories "$(jq -c . deployment-repositories.example.json)"
pulumi config set webhookHost deploy.example.com
pulumi config set webhookSecret --secret
pulumi config set ddnsRecords '[{"host":"rtmp","domain":"example.com"},{"host":"deploy","domain":"example.com"}]'
pulumi config set ddnsPassword --secret
pulumi config set gpgPrivateKey --secret < gpg-private-key.asc
pulumi config set firewallRules "$(jq -c . firewall-rules.example.json)"
```

The stack creates an OCI serial-console connection using `consoleSshAuthorizedKey`,
which must be an RSA public key. This keeps bootstrap logs accessible without
opening SSH to the internet.

## GPG setup
```sh
gpg --quick-generate-key 'stream-infra deployment' rsa4096 encr never
gpg --armor --export 'stream-infra deployment' > deployment-public-key.asc
gpg --armor --export-secret-keys 'stream-infra deployment' > gpg-private-key.asc
```
Encrypt individual values:
```sh
printf %s 'secret value' | gpg --armor --encrypt --recipient 'stream-infra deployment'
```

## Deployment

Salt is replaced by one systemd reconciliation service. Bootstrap, the five-minute
systemd timer, and authenticated webhooks all use `deployment-reconcile.service`.
Manual deployments must use `sudo systemctl start deployment-reconcile.service`
so they receive the same serialization and resource limits.

The service has `MemoryHigh=128M`, `MemoryMax=192M`, `MemorySwapMax=0`, and
`OOMPolicy=kill`. These are initial budgets for the 1 GiB host, not measured peak
requirements. Check `systemctl show deployment-reconcile.service -p MemoryPeak`
and `journalctl -u deployment-reconcile.service` after rollout. An over-budget
run fails within the deployment cgroup; applications started through systemd run
in their own service cgroups.

`deploymentRepositories` is an ordered JSON array of `name`, `url`, `branch`, and
`repositoryId`. `host-services` must come first because it supplies the shared
Python deployment helpers. All repositories are fetched before any are applied.
Each repository supplies `deploy/apply.py` and `deploy/config.yaml`. Applications
remain prebuilt release downloads; nothing is compiled on the host. GPG values
in configuration are decrypted using `/etc/deployment-gpg`.

Failed runs are logged in the journal and retried by the timer, or by another
webhook/manual invocation. Webhooks received during a run queue another pass.
A process lock also serializes runs. Direct execution of the runner redirects
to systemd so manual invocations receive the same memory limits.

Publish all three repositories' deployment changes before provisioning a new
host. Existing instances ignore metadata changes in Pulumi: `pulumi up` alone
will not replace their running deployment mechanism. This change supplies fresh
bootstrap configuration, without an in-place Salt migration. Existing Salt cron
jobs must be removed before activating the new runner on an existing host.
