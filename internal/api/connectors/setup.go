package connectors

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	cn "github.com/heracraft/repose/internal/connectors"
)

// Setup is what the owner does at the provider for a federated connector
// (GET /v1/me/connectors/{name}/setup): the issuer, the audience, each
// scope's `sub`, and for AWS a CloudFormation template that makes the
// identity provider and one role per scope, each trusting only its own
// scope's sub (DECISIONS I-1854).
type Setup struct {
	Issuer     string       `json:"issuer"`
	Audience   string       `json:"audience"`
	Scopes     []SetupScope `json:"scopes"`
	Template   string       `json:"template,omitempty"`
	ConsoleURL string       `json:"console_url,omitempty"`
	// Commands is a shell script that makes the setup with the
	// provider's CLI (az, gcloud; slice D), titled CommandsTitle.
	Commands      string `json:"commands,omitempty"`
	CommandsTitle string `json:"commands_title,omitempty"`
}

// SetupScope is one scope's subject and the role the template names.
type SetupScope struct {
	Name     string `json:"name"`
	Sub      string `json:"sub"`
	RoleName string `json:"role_name,omitempty"`
	Policy   string `json:"policy,omitempty"`
	// Azure: the identity whose federated credential names Sub, and that
	// credential as az takes it. GCP: the principal the scope's roles are
	// granted to (slice D).
	ClientID   string `json:"client_id,omitempty"`
	Credential string `json:"credential,omitempty"`
	Principal  string `json:"principal,omitempty"`
}

// awsPolicies are the managed policies the template's roles start with.
// The IAM actions the AWS MCP Server's tools need are the release
// conductor's first live item (proposal §17 item 0); the owner can narrow
// either role after the stack is made.
var awsPolicies = map[string]string{
	"viewer": "arn:aws:iam::aws:policy/ReadOnlyAccess",
	"editor": "arn:aws:iam::aws:policy/PowerUserAccess",
}

// SetupFor returns the setup of the account's connector name.
func (s *Service) SetupFor(ctx context.Context, userID uuid.UUID, name string) (*Setup, error) {
	if err := s.gate(ctx, userID); err != nil {
		return nil, err
	}
	r, err := s.byName(ctx, s.Pool, userID, name)
	if err != nil {
		return nil, err
	}
	def := cn.Lookup(r.Kind)
	if def == nil || def.Method != cn.MethodFederate {
		return nil, refuse(400, "invalid", "Only a federated connector has a setup to make at the provider.")
	}
	iss := "https://id.repose.run"
	if s.Issuer != nil {
		iss = s.Issuer.URL
	}
	out := &Setup{Issuer: iss, Audience: r.Inputs["audience"]}
	short := strings.ReplaceAll(r.ID.String(), "-", "")
	short = short[len(short)-8:]
	for _, sc := range def.Scopes {
		ss := SetupScope{Name: sc.Name, Sub: cn.FederationSub(r.ID.String(), sc.Name)}
		if r.Kind == cn.KindAWS {
			ss.RoleName = "repose-" + r.Name + "-" + sc.Name + "-" + short
			if len(ss.RoleName) > 64 {
				ss.RoleName = ss.RoleName[:64]
			}
			ss.Policy = awsPolicies[sc.Name]
		}
		out.Scopes = append(out.Scopes, ss)
	}
	switch r.Kind {
	case cn.KindAzure:
		azureSetup(r, out)
	case cn.KindGCP:
		gcpSetup(r, out)
	}
	if r.Kind == cn.KindAWS {
		out.Template = awsTemplate(iss, out.Audience, out.Scopes)
		region := r.Inputs["region"]
		if region == "" {
			region = "us-east-1"
		}
		out.ConsoleURL = "https://" + region + ".console.aws.amazon.com/cloudformation/home?region=" + region + "#/stacks/create"
	}
	return out, nil
}

func awsTemplate(issuer, aud string, scopes []SetupScope) string {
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
