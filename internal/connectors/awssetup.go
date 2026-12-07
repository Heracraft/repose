package connectors

import (
	"fmt"
	"strings"
)

// AWSScope is one scope of an AWS connector's setup: its subject and the
// role the template makes for it.
type AWSScope struct {
	Name     string `json:"name"`
	Sub      string `json:"sub"`
	RoleName string `json:"role_name,omitempty"`
	Policy   string `json:"policy,omitempty"`
}

// awsPolicies are the managed policies the template's roles start with.
// The IAM actions the AWS MCP Server's tools need are the release
// conductor's first live item (proposal §17 item 0); the owner can narrow
// either role after the stack is made.
var awsPolicies = map[string]string{
	"viewer": "arn:aws:iam::aws:policy/ReadOnlyAccess",
	"editor": "arn:aws:iam::aws:policy/PowerUserAccess",
}

// AWSSetup is an AWS connector's setup (DECISIONS I-1854): one role per
// scope, each pinned to its own scope's sub, and the CloudFormation
// template that makes them and the identity provider. The api and the
// fake api both answer it, so the dashboard shows the same either way.
func AWSSetup(issuer, aud, connectorID, connectorName string) ([]AWSScope, string) {
	short := strings.ReplaceAll(connectorID, "-", "")
	if len(short) > 8 {
		short = short[len(short)-8:]
	}
	var scopes []AWSScope
	for _, sc := range Lookup(KindAWS).Scopes {
		role := "repose-" + connectorName + "-" + sc.Name + "-" + short
		if len(role) > 64 {
			role = role[:64]
		}
		scopes = append(scopes, AWSScope{Name: sc.Name, Sub: FederationSub(connectorID, sc.Name), RoleName: role, Policy: awsPolicies[sc.Name]})
	}
	return scopes, awsTemplate(issuer, aud, scopes)
}

func awsTemplate(issuer, aud string, scopes []AWSScope) string {
	host := strings.TrimPrefix(issuer, "https://")
	var b strings.Builder
	b.WriteString("AWSTemplateFormatVersion: '2010-09-09'\n")
	b.WriteString("Description: repose connector - an identity provider for " + issuer + " and one role per scope, each trusting only its own scope\n")
	b.WriteString("Parameters:\n  CreateProvider:\n    Type: String\n    AllowedValues: ['true', 'false']\n    Default: 'true'\n    Description: false when this account already has an identity provider for " + host + "\n")
	b.WriteString("Conditions:\n  MakeProvider: !Equals [!Ref CreateProvider, 'true']\n")
	b.WriteString("Resources:\n  Provider:\n    Type: AWS::IAM::OIDCProvider\n    Condition: MakeProvider\n    Properties:\n      Url: " + issuer + "\n      ClientIdList:\n        - " + aud + "\n")
	for _, sc := range scopes {
		res := "Role" + strings.ToUpper(sc.Name[:1]) + sc.Name[1:]
		fmt.Fprintf(&b, "  %s:\n    Type: AWS::IAM::Role\n    Properties:\n      RoleName: %s\n      MaxSessionDuration: 3600\n", res, sc.RoleName)
		b.WriteString("      AssumeRolePolicyDocument:\n        Version: '2012-10-17'\n        Statement:\n          - Effect: Allow\n")
		fmt.Fprintf(&b, "            Principal:\n              Federated: !Sub 'arn:${AWS::Partition}:iam::${AWS::AccountId}:oidc-provider/%s'\n", host)
		b.WriteString("            Action: sts:AssumeRoleWithWebIdentity\n            Condition:\n              StringEquals:\n")
		fmt.Fprintf(&b, "                '%s:aud': %s\n                '%s:sub': %s\n", host, aud, host, sc.Sub)
		if sc.Policy != "" {
			fmt.Fprintf(&b, "      ManagedPolicyArns:\n        - %s\n", sc.Policy)
		}
	}
	b.WriteString("Outputs:\n")
	for _, sc := range scopes {
		res := "Role" + strings.ToUpper(sc.Name[:1]) + sc.Name[1:]
		fmt.Fprintf(&b, "  %sArn:\n    Value: !GetAtt %s.Arn\n", res, res)
	}
	return b.String()
}

// AWSConsoleURL is the CloudFormation console's create-stack page.
func AWSConsoleURL(region string) string {
	return "https://" + region + ".console.aws.amazon.com/cloudformation/home?region=" + region + "#/stacks/create"
}
