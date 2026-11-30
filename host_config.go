package main

import (
	"embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
	"gopkg.in/yaml.v3"
)

type aptMirror struct {
	Arches []string `yaml:"arches"`
	URI    string   `yaml:"uri"`
}

type aptConfig struct {
	Security []aptMirror `yaml:"security"`
}

type cloudConfig struct {
	Apt            aptConfig   `yaml:"apt"`
	PackageUpdate  bool        `yaml:"package_update"`
	PackageUpgrade bool        `yaml:"package_upgrade"`
	Packages       []string    `yaml:"packages"`
	WriteFiles     []writeFile `yaml:"write_files"`
	RunCommands    []string    `yaml:"runcmd"`
}

type writeFile struct {
	Path        string `yaml:"path"`
	Content     string `yaml:"content"`
	Permissions string `yaml:"permissions"`
}

type webhookConfig struct {
	Secret        string  `json:"secret"`
	RepositoryIDs []int64 `json:"repositoryIds"`
	Event         string  `json:"event"`
	Action        string  `json:"action"`
	Path          string  `json:"path"`
	ListenAddress string  `json:"listenAddress"`
	ListenPort    int     `json:"listenPort"`
}

type deploymentConfig struct {
	Repositories []deploymentRepository
	WebhookHost  string
	WebhookPath  string
	Event        string
	Action       string
	ListenPort   int
	DDNSRecords  []ddnsRecord
}

type ddnsRecord struct {
	Host   string `json:"host"`
	Domain string `json:"domain"`
}

//go:embed deploy/*
var deploymentFiles embed.FS

type deploymentRepository struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	Branch       string `json:"branch"`
	RepositoryID int64  `json:"repositoryId"`
}

func buildHostCloudConfig(rootCfg, srvCfg *config.Config) (pulumi.StringOutput, error) {
	deployment, err := loadDeploymentConfig(srvCfg)
	if err != nil {
		return pulumi.StringOutput{}, err
	}

	return pulumi.All(
		rootCfg.RequireSecret("webhookSecret"),
		rootCfg.RequireSecret("gpgPrivateKey"),
		rootCfg.RequireSecret("ddnsPassword"),
	).ApplyT(func(secrets []interface{}) (string, error) {
		secret := secrets[0].(string)
		gpgPrivateKey := secrets[1].(string)
		ddnsPassword := secrets[2].(string)
		repositoryIDs := make([]int64, 0, len(deployment.Repositories))
		for _, repository := range deployment.Repositories {
			repositoryIDs = append(repositoryIDs, repository.RepositoryID)
		}
		repositoriesJSON, err := json.Marshal(deployment.Repositories)
		if err != nil {
			return "", err
		}

		listenerJSON, err := json.Marshal(webhookConfig{
			Secret:        secret,
			RepositoryIDs: repositoryIDs,
			Event:         deployment.Event,
			Action:        deployment.Action,
			Path:          deployment.WebhookPath,
			ListenAddress: "127.0.0.1",
			ListenPort:    deployment.ListenPort,
		})
		if err != nil {
			return "", err
		}

		ddnsRecordValues := make([]string, 0, len(deployment.DDNSRecords))
		for _, record := range deployment.DDNSRecords {
			ddnsRecordValues = append(ddnsRecordValues, record.Host+":"+record.Domain)
		}
		ddnsEnvironment := fmt.Sprintf(
			"DDNS_RECORDS=%q\nDDNS_PASSWORD=%q\n",
			strings.Join(ddnsRecordValues, " "),
			ddnsPassword,
		)
		// Use the same OCI regional archive for security updates as for primary
		// packages; the public security mirror is unreachable from this host.
		availabilityDomain := srvCfg.Require("availabilityDomain")
		mirrorDomain := strings.ToLower(availabilityDomain[strings.LastIndex(availabilityDomain, ":")+1:])
		cc := cloudConfig{
			Apt:            aptConfig{Security: []aptMirror{{Arches: []string{"default"}, URI: "http://" + mirrorDomain + ".clouds.archive.ubuntu.com/ubuntu"}}},
			PackageUpdate:  true,
			PackageUpgrade: true,
			Packages: []string{
				"ca-certificates",
				"curl",
				"git",
				"gnupg",
				"python3",
				"python3-yaml",
				"python3-jinja2",
			},
			WriteFiles: []writeFile{
				// Host services owns application programs and units; Pulumi owns
				// the bounded reconciliation service and host configuration.
				{Path: "/etc/deployment-webhook.json", Content: string(listenerJSON) + "\n", Permissions: "0640"},
				{Path: "/etc/default/update-ddns", Content: ddnsEnvironment, Permissions: "0600"},
				{Path: "/run/deployment-gpg-private-key.asc", Content: gpgPrivateKey, Permissions: "0600"},
				{Path: "/etc/deployment-repositories.json", Content: string(repositoriesJSON) + "\n", Permissions: "0644"},
			},
			RunCommands: []string{
				"set -eu",
				"install -d -o root -g root -m 0700 /etc/deployment-gpg",
				"gpg --batch --homedir /etc/deployment-gpg --import /run/deployment-gpg-private-key.asc",
				"gpg --batch --homedir /etc/deployment-gpg --with-colons --list-secret-keys | grep -q '^sec:'",
				"rm -f /run/deployment-gpg-private-key.asc",
				"if command -v ufw >/dev/null 2>&1; then ufw --force disable; fi",
				"iptables -F INPUT",
				"systemctl daemon-reload",
				"trap 'rm -rf /run/systemd/system.control/deployment-reconcile.service.d && systemctl daemon-reload' EXIT",
				"systemctl set-property --runtime deployment-reconcile.service MemoryHigh=512M MemoryMax=768M",
				"systemctl start deployment-reconcile.service",
				"rm -rf /run/systemd/system.control/deployment-reconcile.service.d",
				"systemctl daemon-reload",
				"trap - EXIT",
				"systemctl enable --now deployment-reconcile.path deployment-reconcile.timer",
			},
		}
		for _, asset := range []struct{ source, target, mode string }{
			{"reconcile.py", "/usr/local/libexec/reconcile-deployments", "0755"},
			{"deployment-reconcile.service", "/etc/systemd/system/deployment-reconcile.service", "0644"},
			{"deployment-reconcile.path", "/etc/systemd/system/deployment-reconcile.path", "0644"},
			{"deployment-reconcile.timer", "/etc/systemd/system/deployment-reconcile.timer", "0644"},
		} {
			content, err := deploymentFiles.ReadFile("deploy/" + asset.source)
			if err != nil {
				return "", err
			}
			cc.WriteFiles = append(cc.WriteFiles, writeFile{Path: asset.target, Content: string(content), Permissions: asset.mode})
		}

		contents, err := yaml.Marshal(cc)
		if err != nil {
			return "", err
		}
		return "#cloud-config\n" + string(contents), nil
	}).(pulumi.StringOutput), nil
}

func loadDeploymentConfig(cfg *config.Config) (deploymentConfig, error) {
	var repositories []deploymentRepository
	if err := json.Unmarshal([]byte(cfg.Require("deploymentRepositories")), &repositories); err != nil {
		return deploymentConfig{}, fmt.Errorf("invalid 'deploymentRepositories': %w", err)
	}
	if len(repositories) == 0 {
		return deploymentConfig{}, fmt.Errorf("'deploymentRepositories' must contain at least one repository")
	}
	seenNames := make(map[string]bool)
	seenRepositoryIDs := make(map[int64]bool)
	for index := range repositories {
		repository := &repositories[index]
		repository.URL = strings.TrimSpace(repository.URL)
		repository.Branch = valueOrDefault(repository.Branch, "master")
		if !validResourceName(repository.Name) || !strings.HasPrefix(repository.URL, "https://") ||
			!validGitRef(repository.Branch) || repository.RepositoryID <= 0 ||
			seenNames[repository.Name] || seenRepositoryIDs[repository.RepositoryID] {
			return deploymentConfig{}, fmt.Errorf("deployment repository %d is invalid or duplicated", index)
		}
		seenNames[repository.Name] = true
		seenRepositoryIDs[repository.RepositoryID] = true
	}
	if repositories[0].Name != "host-services" {
		return deploymentConfig{}, fmt.Errorf("'deploymentRepositories' must start with host-services")
	}

	host := strings.TrimSpace(cfg.Require("webhookHost"))
	if !validHostname(host) {
		return deploymentConfig{}, fmt.Errorf("'webhookHost' must be a DNS hostname")
	}
	var ddnsRecords []ddnsRecord
	if err := json.Unmarshal([]byte(cfg.Require("ddnsRecords")), &ddnsRecords); err != nil {
		return deploymentConfig{}, fmt.Errorf("invalid 'ddnsRecords': %w", err)
	}
	if len(ddnsRecords) == 0 {
		return deploymentConfig{}, fmt.Errorf("'ddnsRecords' must contain at least one record")
	}
	seenDDNSRecords := make(map[string]bool, len(ddnsRecords))
	webhookRecordFound := false
	for index := range ddnsRecords {
		record := &ddnsRecords[index]
		record.Host = strings.TrimSpace(record.Host)
		record.Domain = strings.TrimSpace(record.Domain)
		if (record.Host != "@" && (!validHostname(record.Host) || strings.Contains(record.Host, "."))) ||
			!validHostname(record.Domain) {
			return deploymentConfig{}, fmt.Errorf("DDNS record %d requires host '@' or a single DNS label and a valid domain", index)
		}
		fqdn := record.Domain
		if record.Host != "@" {
			fqdn = record.Host + "." + record.Domain
		}
		fqdn = strings.ToLower(fqdn)
		if seenDDNSRecords[fqdn] {
			return deploymentConfig{}, fmt.Errorf("DDNS record %d duplicates %q", index, fqdn)
		}
		seenDDNSRecords[fqdn] = true
		webhookRecordFound = webhookRecordFound || strings.EqualFold(host, fqdn)
	}
	if !webhookRecordFound {
		return deploymentConfig{}, fmt.Errorf("'ddnsRecords' must include webhook host %q", host)
	}
	path := valueOrDefault(cfg.Get("webhookPath"), "/hooks/github")
	if !validWebhookPath(path) {
		return deploymentConfig{}, fmt.Errorf("'webhookPath' must be an absolute URL path")
	}
	port := intOrDefault(cfg.Get("webhookListenPort"), 9100)
	if port < 1024 || port > 65535 {
		return deploymentConfig{}, fmt.Errorf("'webhookListenPort' must be between 1024 and 65535")
	}
	return deploymentConfig{
		Repositories: repositories,
		WebhookHost:  host,
		WebhookPath:  path,
		Event:        valueOrDefault(cfg.Get("webhookEvent"), "release"),
		Action:       valueOrDefault(cfg.Get("webhookAction"), "published"),
		ListenPort:   port,
		DDNSRecords:  ddnsRecords,
	}, nil
}

func validGitRef(value string) bool {
	if value == "" || strings.HasPrefix(value, "-") || strings.Contains(value, "..") {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && !strings.ContainsRune("-._/", char) {
			return false
		}
	}
	return true
}

func validHostname(value string) bool {
	if value == "" || strings.HasPrefix(value, ".") || strings.HasSuffix(value, ".") {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' && char != '.' {
			return false
		}
	}
	return true
}

func validWebhookPath(value string) bool {
	if !strings.HasPrefix(value, "/") {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && !strings.ContainsRune("/-._~", char) {
			return false
		}
	}
	return true
}
