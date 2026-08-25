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
pulumi config set stateRepositories "$(jq -c . state-repositories.example.json)"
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
gpg --armor --export 'stream-infra deployment' > salt-public-key.asc
gpg --armor --export-secret-keys 'stream-infra deployment' > gpg-private-key.asc
```
Encrypt individual values:
```sh
printf %s 'secret value' | gpg --armor --encrypt --recipient 'stream-infra deployment'
```
