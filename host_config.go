package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
	"gopkg.in/yaml.v3"
)

type cloudConfig struct {
	PackageUpdate bool        `yaml:"package_update"`
	Packages      []string    `yaml:"packages"`
	WriteFiles    []writeFile `yaml:"write_files"`
	RunCommands   []string    `yaml:"runcmd"`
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
	StateRepositories []stateRepository
	WebhookHost       string
	WebhookPath       string
	Event             string
	Action            string
	ListenPort        int
	DDNSRecords       []ddnsRecord
}

type ddnsRecord struct {
	Host   string `json:"host"`
	Domain string `json:"domain"`
}

type stateRepository struct {
	URL          string   `json:"url"`
	Branch       string   `json:"branch"`
	Root         string   `json:"root"`
	PillarRoot   string   `json:"pillarRoot"`
	State        string   `json:"state"`
	States       []string `json:"states,omitempty"`
	RepositoryID int64    `json:"repositoryId"`
}

type saltMinionConfig struct {
	FileClient        string                                        `yaml:"file_client"`
	FileserverBackend []string                                      `yaml:"fileserver_backend"`
	FileRoots         map[string][]string                           `yaml:"file_roots"`
	GitFSProvider     string                                        `yaml:"gitfs_provider"`
	GitFSRemotes      []map[string][]map[string]string              `yaml:"gitfs_remotes"`
	GitPillarProvider string                                        `yaml:"git_pillar_provider"`
	GitPillarIncludes bool                                          `yaml:"git_pillar_includes"`
	ExtPillar         []map[string][]map[string][]map[string]string `yaml:"ext_pillar"`
	GPGKeyDir         string                                        `yaml:"gpg_keydir"`
	GPGMustSucceed    bool                                          `yaml:"gpg_decrypt_must_succeed"`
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
		repositoryIDs := make([]int64, 0, len(deployment.StateRepositories))
		gitFSRemotes := make([]map[string][]map[string]string, 0, len(deployment.StateRepositories))
		gitPillarRemotes := make([]map[string][]map[string]string, 0, len(deployment.StateRepositories))
		states := make([]string, 0, len(deployment.StateRepositories))
		for _, repository := range deployment.StateRepositories {
			repositoryIDs = append(repositoryIDs, repository.RepositoryID)
			gitFSRemotes = append(gitFSRemotes, map[string][]map[string]string{
				repository.URL: {
					{"base": repository.Branch},
					{"root": repository.Root},
				},
			})
			gitPillarRemotes = append(gitPillarRemotes, map[string][]map[string]string{
				repository.Branch + " " + repository.URL: {
					{"root": repository.PillarRoot},
				},
			})
			states = append(states, repository.States...)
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

		caddyConfig := fmt.Sprintf(
			"%s {\n\thandle %s {\n\t\treverse_proxy 127.0.0.1:%d\n\t}\n}\n\nimport /etc/caddy/apps/*.caddy\n",
			deployment.WebhookHost,
			deployment.WebhookPath,
			deployment.ListenPort,
		)
		ddnsRecordValues := make([]string, 0, len(deployment.DDNSRecords))
		for _, record := range deployment.DDNSRecords {
			ddnsRecordValues = append(ddnsRecordValues, record.Host+":"+record.Domain)
		}
		ddnsEnvironment := fmt.Sprintf(
			"DDNS_RECORDS=%q\nDDNS_PASSWORD=%q\n",
			strings.Join(ddnsRecordValues, " "),
			ddnsPassword,
		)
		saltConfigBytes, err := yaml.Marshal(saltMinionConfig{
			FileClient:        "local",
			FileserverBackend: []string{"roots", "gitfs"},
			FileRoots:         map[string][]string{"base": {"/etc/salt/roots"}},
			GitFSProvider:     "gitpython",
			GitFSRemotes:      gitFSRemotes,
			GitPillarProvider: "gitpython",
			GitPillarIncludes: false,
			ExtPillar: []map[string][]map[string][]map[string]string{
				{"git": gitPillarRemotes},
			},
			GPGKeyDir:      "/etc/salt/gpgkeys",
			GPGMustSucceed: true,
		})
		if err != nil {
			return "", err
		}
		topBytes, err := yaml.Marshal(map[string]map[string][]string{
			"base": {"*": states},
		})
		if err != nil {
			return "", err
		}
		saltConfig := string(saltConfigBytes)
		cc := cloudConfig{
			PackageUpdate: true,
			Packages: []string{
				"ca-certificates",
				"curl",
				"git",
				"gnupg",
				"python3",
				"python3-git",
				"salt-minion",
			},
			WriteFiles: []writeFile{
				// Shared host services owns the programs and units. Pulumi only
				// writes their per-host configuration during bootstrap.
				{Path: "/etc/deployment-webhook.json", Content: string(listenerJSON) + "\n", Permissions: "0640"},
				{Path: "/etc/default/update-ddns", Content: ddnsEnvironment, Permissions: "0600"},
				{Path: "/run/deployment-gpg-private-key.asc", Content: gpgPrivateKey, Permissions: "0600"},
				{Path: "/etc/salt/minion.d/deployment.conf", Content: saltConfig, Permissions: "0644"},
				{Path: "/etc/salt/roots/top.sls", Content: string(topBytes), Permissions: "0644"},
				{Path: "/etc/caddy/Caddyfile", Content: caddyConfig, Permissions: "0644"},
			},
			RunCommands: []string{
				"set -eu",
				"install -d -o root -g root -m 0700 /etc/salt/gpgkeys",
				"gpg --batch --homedir /etc/salt/gpgkeys --import /run/deployment-gpg-private-key.asc",
				"gpg --batch --homedir /etc/salt/gpgkeys --with-colons --list-secret-keys | grep -q '^sec:'",
				"rm -f /run/deployment-gpg-private-key.asc",
				"if command -v ufw >/dev/null 2>&1; then ufw --force disable; fi",
				"systemctl disable --now salt-minion.service || true",
				"salt-call --local --retcode-passthrough state.apply",
			},
		}

		contents, err := yaml.Marshal(cc)
		if err != nil {
			return "", err
		}
		return "#cloud-config\n" + string(contents), nil
	}).(pulumi.StringOutput), nil
}

func loadDeploymentConfig(cfg *config.Config) (deploymentConfig, error) {
	var repositories []stateRepository
	if err := json.Unmarshal([]byte(cfg.Require("stateRepositories")), &repositories); err != nil {
		return deploymentConfig{}, fmt.Errorf("invalid 'stateRepositories': %w", err)
	}
	if len(repositories) == 0 {
		return deploymentConfig{}, fmt.Errorf("'stateRepositories' must contain at least one repository")
	}
	seenStates := make(map[string]bool, len(repositories))
	seenTopStates := make(map[string]bool, len(repositories))
	seenRepositoryIDs := make(map[int64]bool, len(repositories))
	sharedServicesConfigured := false
	for index := range repositories {
		repository := &repositories[index]
		repository.URL = strings.TrimSpace(repository.URL)
		repository.Branch = valueOrDefault(repository.Branch, "master")
		repository.Root = valueOrDefault(repository.Root, "salt")
		repository.PillarRoot = valueOrDefault(repository.PillarRoot, "pillar")
		repository.State = strings.TrimSpace(repository.State)
		if len(repository.States) == 0 {
			repository.States = []string{repository.State}
		}
		if repository.URL == "" || !validGitRef(repository.Branch) ||
			strings.HasPrefix(repository.Root, "/") || strings.Contains(repository.Root, "..") || !validGitRef(repository.Root) ||
			strings.HasPrefix(repository.PillarRoot, "/") || strings.Contains(repository.PillarRoot, "..") || !validGitRef(repository.PillarRoot) ||
			!validGitRef(repository.State) || repository.RepositoryID <= 0 ||
			seenStates[repository.State] || seenRepositoryIDs[repository.RepositoryID] {
			return deploymentConfig{}, fmt.Errorf("state repository %d is invalid or duplicates a state/repository ID", index)
		}
		for _, state := range repository.States {
			if !validGitRef(state) || seenTopStates[state] {
				return deploymentConfig{}, fmt.Errorf("state repository %d contains an invalid or duplicate top-file state %q", index, state)
			}
			seenTopStates[state] = true
		}
		seenStates[repository.State] = true
		seenRepositoryIDs[repository.RepositoryID] = true
		sharedServicesConfigured = sharedServicesConfigured || repository.State == "host-services"
	}
	if !sharedServicesConfigured {
		return deploymentConfig{}, fmt.Errorf("'stateRepositories' must include the shared host-services repository with state 'host-services'")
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
		StateRepositories: repositories,
		WebhookHost:       host,
		WebhookPath:       path,
		Event:             valueOrDefault(cfg.Get("webhookEvent"), "release"),
		Action:            valueOrDefault(cfg.Get("webhookAction"), "published"),
		ListenPort:        port,
		DDNSRecords:       ddnsRecords,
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
