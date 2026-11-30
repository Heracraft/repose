package connectors

import "regexp"

// AWS: federated (proposal §11.3). The account's IAM trusts repose's
// issuer, https://id.repose.run, with one role per scope pinned to that
// scope's `sub` (DECISIONS I-1854). Nothing secret is stored. The guest
// gets a federation token file and stable env; the shim starts AWS's
// SigV4 proxy for the managed AWS MCP Server, signing with the federated
// credentials. No connector proxy.
func init() {
	register(&Definition{
		Kind:      KindAWS,
		Title:     "AWS",
		Method:    MethodFederate,
		Transport: TransportLocal,
		Inputs: []Input{
			{Name: "viewer_role_arn", Label: "Viewer role ARN", Kind: "arn", Scope: "viewer"},
			{Name: "editor_role_arn", Label: "Editor role ARN", Kind: "arn", Scope: "editor"},
			{Name: "audience", Label: "Audience", Kind: "text", Default: "sts.amazonaws.com"},
			{Name: "region", Label: "Region", Kind: "text", Default: "us-east-1", Clean: awsRegion},
		},
		Scopes: []Scope{
			{Name: "viewer", Description: "The viewer role's permissions"},
			{Name: "editor", Description: "The editor role's permissions"},
		},
		Env: []EnvVar{
			{Name: "AWS_ROLE_ARN", Value: "{role_arn}"},
			{Name: "AWS_WEB_IDENTITY_TOKEN_FILE", Value: "{file}"},
			{Name: "AWS_ROLE_SESSION_NAME", Value: "{session}"},
			{Name: "AWS_REGION", Value: "{input:region}"},
		},
		Local: &Local{
			// Slice C's first measurement (F18, 2026-11-30): the package
			// is mcp-proxy-for-aws (mcp-proxy-for-aws-cli is the same code
			// with pinned dependencies); 1.8.0 (2026-11-03) signs with
			// AssumeRoleWithWebIdentity credentials from AWS_ROLE_ARN and
			// AWS_WEB_IDENTITY_TOKEN_FILE through botocore's default chain.
			Command: "uvx",
			Args:    []string{"mcp-proxy-for-aws==1.8.0", "https://aws-mcp.{region}.api.aws/mcp", "--disable-telemetry"},
		},
		Steps: []string{
			"Connect here first: the roles trust this connector's id, which it gets now.",
			"On the next page, create a stack from the CloudFormation template. It makes an identity provider for https://id.repose.run and one role per scope, each trusting only its own scope.",
			"Paste the role ARNs the stack prints under Change details, and check again.",
		},
	})
}

var awsRegionRe = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]*)?-(north|south|east|west|central|northeast|northwest|southeast|southwest)-[1-9]$`)

// awsRegion checks a region's shape (us-east-1, eu-central-2,
// us-gov-west-1): a typo is refused at connect, not at the first call.
func awsRegion(v string) (string, error) {
	if !awsRegionRe.MatchString(v) {
		return "", &ErrInput{Message: "The region is an AWS region, like us-east-1 or eu-central-1."}
	}
	return v, nil
}
