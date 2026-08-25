package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-oci/sdk/v4/go/oci/core"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/config"
)

type firewallRule struct {
	Name       string `json:"name"`
	Protocol   string `json:"protocol"`
	IPType     string `json:"ipType"`
	Subnet     string `json:"subnet"`
	SubnetSize int    `json:"subnetSize"`
	Port       string `json:"port,omitempty"`
	Notes      string `json:"notes,omitempty"`
}

type infrastructureConfig struct {
	resourcePrefix          string
	description             string
	compartmentID           string
	availabilityDomain      string
	imageID                 string
	label                   string
	vcnCIDR                 string
	subnetCIDR              string
	sshAuthorizedKey        string
	consoleSshAuthorizedKey string
	firewallRules           []firewallRule
}

func main() {
	pulumi.Run(func(ctx *pulumi.Context) error {
		cfg := config.New(ctx, "")

		serversRaw := cfg.Get("servers")
		var serverNamespaces []string
		if serversRaw != "" {
			if err := json.Unmarshal([]byte(serversRaw), &serverNamespaces); err != nil {
				return fmt.Errorf("invalid 'servers' config: %w", err)
			}
		} else {
			serverNamespaces = []string{""}
		}

		for _, ns := range serverNamespaces {
			srvCfg := config.New(ctx, ns)

			stackName := ctx.Stack()
			if ns != "" {
				stackName = stackName + "-" + ns
			}

			infra, err := loadInfrastructureConfig(srvCfg, stackName)
			if err != nil {
				return err
			}

			userData, err := buildHostCloudConfig(cfg, srvCfg)
			if err != nil {
				return err
			}

			vcn, err := core.NewVirtualNetwork(ctx, infra.resourcePrefix+"-vcn", &core.VirtualNetworkArgs{
				CompartmentId: pulumi.String(infra.compartmentID),
				DisplayName:   pulumi.String(infra.description),
				CidrBlock:     pulumi.String(infra.vcnCIDR),
			})
			if err != nil {
				return err
			}

			internetGateway, err := core.NewInternetGateway(ctx, infra.resourcePrefix+"-igw", &core.InternetGatewayArgs{
				CompartmentId: pulumi.String(infra.compartmentID),
				DisplayName:   pulumi.String(infra.resourcePrefix + "-igw"),
				Enabled:       pulumi.Bool(true),
				VcnId:         vcn.ID(),
			})
			if err != nil {
				return err
			}

			routeTable, err := core.NewRouteTable(ctx, infra.resourcePrefix+"-public-routes", &core.RouteTableArgs{
				CompartmentId: pulumi.String(infra.compartmentID),
				DisplayName:   pulumi.String(infra.resourcePrefix + "-public-routes"),
				VcnId:         vcn.ID(),
				RouteRules: core.RouteTableRouteRuleArray{&core.RouteTableRouteRuleArgs{
					Destination: pulumi.String("0.0.0.0/0"), DestinationType: pulumi.String("CIDR_BLOCK"), NetworkEntityId: internetGateway.ID(),
				}},
			})
			if err != nil {
				return err
			}

			subnet, err := core.NewSubnet(ctx, infra.resourcePrefix+"-public-subnet", &core.SubnetArgs{
				CompartmentId: pulumi.String(infra.compartmentID), DisplayName: pulumi.String(infra.resourcePrefix + "-public-subnet"),
				VcnId: vcn.ID(), CidrBlock: pulumi.String(infra.subnetCIDR), RouteTableId: routeTable.ID(), ProhibitPublicIpOnVnic: pulumi.Bool(false),
			})
			if err != nil {
				return err
			}

			nsg, err := core.NewNetworkSecurityGroup(ctx, infra.resourcePrefix+"-nsg", &core.NetworkSecurityGroupArgs{
				CompartmentId: pulumi.String(infra.compartmentID), DisplayName: pulumi.String(infra.resourcePrefix + "-nsg"), VcnId: vcn.ID(),
			})
			if err != nil {
				return err
			}

			for _, rule := range infra.firewallRules {
				args, err := ingressRuleArgs(nsg.ID(), rule)
				if err != nil {
					return err
				}
				_, err = core.NewNetworkSecurityGroupSecurityRule(ctx, infra.resourcePrefix+"-allow-"+rule.Name, args)
				if err != nil {
					return err
				}
			}

			_, err = core.NewNetworkSecurityGroupSecurityRule(ctx, infra.resourcePrefix+"-allow-egress", &core.NetworkSecurityGroupSecurityRuleArgs{
				NetworkSecurityGroupId: nsg.ID(), Direction: pulumi.String("EGRESS"), Protocol: pulumi.String("all"),
				Destination: pulumi.String("0.0.0.0/0"), DestinationType: pulumi.String("CIDR_BLOCK"),
			})
			if err != nil {
				return err
			}

			server, err := core.NewInstance(ctx, infra.resourcePrefix+"-node", &core.InstanceArgs{
				CompartmentId: pulumi.String(infra.compartmentID), AvailabilityDomain: pulumi.String(infra.availabilityDomain),
				DisplayName:   pulumi.String(infra.label),
				Shape:         pulumi.String("VM.Standard.E2.1.Micro"),
				SourceDetails: &core.InstanceSourceDetailsArgs{SourceType: pulumi.String("image"), SourceId: pulumi.String(infra.imageID)},
				Metadata: pulumi.StringMap{
					"ssh_authorized_keys": pulumi.String(infra.sshAuthorizedKey),
					"user_data":           userData.ApplyT(func(data string) string { return base64.StdEncoding.EncodeToString([]byte(data)) }).(pulumi.StringOutput),
				},
				CreateVnicDetails: &core.InstanceCreateVnicDetailsArgs{
					AssignPublicIp: pulumi.String("true"), SubnetId: subnet.ID(), NsgIds: pulumi.StringArray{nsg.ID()},
				},
			},
				pulumi.DeleteBeforeReplace(true),
				pulumi.IgnoreChanges([]string{"metadata"}),
			)
			if err != nil {
				return err
			}

			consoleConnection, err := core.NewInstanceConsoleConnection(ctx, infra.resourcePrefix+"-console", &core.InstanceConsoleConnectionArgs{
				InstanceId: server.ID(),
				PublicKey:  pulumi.String(infra.consoleSshAuthorizedKey),
			})
			if err != nil {
				return err
			}

			ctx.Export(infra.resourcePrefix+"-vcnId", vcn.ID())
			ctx.Export(infra.resourcePrefix+"-networkSecurityGroupId", nsg.ID())
			ctx.Export(infra.resourcePrefix+"-instanceId", server.ID())
			ctx.Export(infra.resourcePrefix+"-instancePublicIp", server.PublicIp)
			ctx.Export(infra.resourcePrefix+"-consoleConnection", consoleConnection.ConnectionString)
		}
		return nil
	})
}

func loadInfrastructureConfig(cfg *config.Config, stackName string) (infrastructureConfig, error) {
	prefix := valueOrDefault(cfg.Get("resourcePrefix"), stackName)
	if !validResourceName(prefix) {
		return infrastructureConfig{}, fmt.Errorf("'resourcePrefix' must contain only letters, numbers, and hyphens")
	}

	rules, err := parseFirewallRules(cfg.Require("firewallRules"))
	if err != nil {
		return infrastructureConfig{}, fmt.Errorf("invalid 'firewallRules': %w", err)
	}

	return infrastructureConfig{
		resourcePrefix:          prefix,
		description:             valueOrDefault(cfg.Get("description"), "Application host managed by Pulumi"),
		compartmentID:           cfg.Require("compartmentId"),
		availabilityDomain:      cfg.Require("availabilityDomain"),
		imageID:                 cfg.Require("imageId"),
		label:                   valueOrDefault(cfg.Get("label"), prefix+"-node"),
		vcnCIDR:                 valueOrDefault(cfg.Get("vcnCidr"), "10.0.0.0/16"),
		subnetCIDR:              valueOrDefault(cfg.Get("subnetCidr"), "10.0.0.0/24"),
		sshAuthorizedKey:        cfg.Require("sshAuthorizedKey"),
		consoleSshAuthorizedKey: cfg.Require("consoleSshAuthorizedKey"),
		firewallRules:           rules,
	}, nil
}

func ingressRuleArgs(nsgID pulumi.IDOutput, rule firewallRule) (*core.NetworkSecurityGroupSecurityRuleArgs, error) {
	args := &core.NetworkSecurityGroupSecurityRuleArgs{NetworkSecurityGroupId: nsgID, Direction: pulumi.String("INGRESS"), Protocol: pulumi.String(ociProtocol(rule.Protocol)), Source: pulumi.String(fmt.Sprintf("%s/%d", rule.Subnet, rule.SubnetSize)), SourceType: pulumi.String("CIDR_BLOCK"), Description: pulumi.String(rule.Notes)}
	if rule.Protocol == "tcp" || rule.Protocol == "udp" {
		min, max, err := parsePortRange(rule.Port)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", rule.Name, err)
		}
		if rule.Protocol == "tcp" {
			args.TcpOptions = &core.NetworkSecurityGroupSecurityRuleTcpOptionsArgs{DestinationPortRange: &core.NetworkSecurityGroupSecurityRuleTcpOptionsDestinationPortRangeArgs{Min: pulumi.Int(min), Max: pulumi.Int(max)}}
		} else {
			args.UdpOptions = &core.NetworkSecurityGroupSecurityRuleUdpOptionsArgs{DestinationPortRange: &core.NetworkSecurityGroupSecurityRuleUdpOptionsDestinationPortRangeArgs{Min: pulumi.Int(min), Max: pulumi.Int(max)}}
		}
	}
	return args, nil
}

func ociProtocol(protocol string) string {
	switch protocol {
	case "tcp":
		return "6"
	case "udp":
		return "17"
	case "icmp":
		return "1"
	default:
		return "all"
	}
}

func parsePortRange(value string) (int, int, error) {
	parts := strings.Split(value, "-")
	if len(parts) > 2 || value == "" {
		return 0, 0, fmt.Errorf("port must be a number or range")
	}
	min, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("port must be a number or range")
	}
	max := min
	if len(parts) == 2 {
		max, err = strconv.Atoi(parts[1])
		if err != nil {
			return 0, 0, fmt.Errorf("port must be a number or range")
		}
	}
	if min < 1 || max > 65535 || min > max {
		return 0, 0, fmt.Errorf("port range must be between 1 and 65535")
	}
	return min, max, nil
}

func parseFirewallRules(raw string) ([]firewallRule, error) {
	var rules []firewallRule
	if err := json.Unmarshal([]byte(raw), &rules); err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rules))
	for i, rule := range rules {
		if !validResourceName(rule.Name) || seen[rule.Name] {
			return nil, fmt.Errorf("rule %d has an invalid or duplicate name %q", i, rule.Name)
		}
		seen[rule.Name] = true
		if rule.Protocol != "tcp" && rule.Protocol != "udp" && rule.Protocol != "icmp" {
			return nil, fmt.Errorf("rule %q requires protocol tcp, udp, or icmp", rule.Name)
		}
		if rule.IPType != "v4" {
			return nil, fmt.Errorf("rule %q must use ipType v4; this stack does not provision IPv6", rule.Name)
		}
		ip := net.ParseIP(rule.Subnet)
		if ip == nil || (rule.IPType == "v4") != (ip.To4() != nil) {
			return nil, fmt.Errorf("rule %q subnet does not match ipType", rule.Name)
		}
		maxPrefix := 128
		if rule.IPType == "v4" {
			maxPrefix = 32
		}
		if rule.SubnetSize < 0 || rule.SubnetSize > maxPrefix {
			return nil, fmt.Errorf("rule %q has invalid subnetSize", rule.Name)
		}
	}
	return rules, nil
}

func valueOrDefault(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}

func intOrDefault(value string, fallback int) int {
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func boolOrDefault(value string, fallback bool) bool {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func validResourceName(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') &&
			(char < '0' || char > '9') && char != '-' {
			return false
		}
	}
	return true
}
