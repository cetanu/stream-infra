# stream-infra

## Required stack configuration
```sh
pulumi config set vultr:apiKey --secret
pulumi config set stateRepositories "$(jq -c . state-repositories.example.json)"
pulumi config set webhookHost deploy.example.com
pulumi config set webhookSecret --secret
pulumi config set ddnsRecords '[{"host":"rtmp","domain":"example.com"},{"host":"deploy","domain":"example.com"}]'
pulumi config set ddnsPassword --secret
pulumi config set gpgPrivateKey --secret < gpg-private-key.asc
pulumi config set firewallRules "$(jq -c . firewall-rules.example.json)"
```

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
