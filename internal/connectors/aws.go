package connectors

import "regexp"

// AWS: federated (proposal §11.3). The account's IAM trusts repose's
// issuer, https://id.repose.run, with one role per scope pinned to that
// scope's `sub` (DECISIONS I-1854). Nothing secret is stored. The api
// assumes the role itself, with a session policy for a narrow scope, and
// the machine gets only those credentials, for an hour, refreshed every 30
// minutes: a config whose credential_process reads them, never the
// federation token that could assume the whole role (I-1914). The shim
// starts AWS's SigV4 proxy for the managed AWS MCP Server, which reads the
// same config. No connector proxy.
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
			{Name: "viewer", Description: "What the viewer role allows"},
			// PowerUserAccess: every service but IAM, across the account.
			{Name: "editor", Description: "What the editor role allows", Confirm: true},
		},
		// Narrower than a role: products, read or edit, on one resource
		// or every one, as a session policy (DECISIONS I-1914).
		Products:    awsNarrowProducts(),
		NarrowCheck: awsFits,
		NarrowBase:  awsBase,
		Env: []EnvVar{
			{Name: "AWS_CONFIG_FILE", Value: "{dir}/" + AWSConfigFile},
			{Name: "AWS_SDK_LOAD_CONFIG", Value: "1"},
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
			"Connect here first.",
			"On the next page, create the CloudFormation stack.",
			"Paste the role ARNs it prints.",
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
