package connectors

import (
	"fmt"
	"regexp"
	"strings"
)

// AWS: federated and relayed sealed (DECISIONS I-1854, I-1914, I-1936).
// The account's IAM trusts repose's issuer, https://id.repose.run, with
// one role per scope pinned to that scope's `sub`. Nothing secret is
// stored. The api assumes the role itself, with a session policy for a
// narrow scope, and asks the connector proxy to seal those short-lived
// credentials into a child bound to the guest. The machine never holds
// AWS credentials: the AWS MCP Server is relayed at /mcp and CLIs/SDKs
// talk to AWS_ENDPOINT_URL (http://127.0.0.1:9228/<name>) with
// placeholder keys; the proxy re-signs each call with SigV4.
func init() {
	register(&Definition{
		Kind:      KindAWS,
		Title:     "AWS",
		Method:    MethodFederate,
		Transport: TransportRelay,
		Relayed:   true,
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
		// or every one, as a session policy (DECISIONS I-1914, I-2337).
		Products:     awsNarrowProducts(),
		NarrowCheck:  awsFits,
		NarrowReason: awsNarrowReason,
		NarrowBase:   awsBase,
		PresetCovers: awsPresetCovers,
		MCPURL:      "https://aws-mcp.{input:region}.api.aws/mcp",
		Env: []EnvVar{
			{Name: "AWS_ENDPOINT_URL", Value: fmt.Sprintf("http://127.0.0.1:%d/{name}", GuestPort)},
			{Name: "AWS_ACCESS_KEY_ID", Value: Placeholder},
			{Name: "AWS_SECRET_ACCESS_KEY", Value: Placeholder},
			{Name: "AWS_REGION", Value: "{input:region}"},
			{Name: "AWS_CONFIG_FILE", Value: "{dir}/" + AWSConfigFile},
			{Name: "AWS_SDK_LOAD_CONFIG", Value: "1"},
		},
		Steps: []string{
			"Connect here first.",
			"On the next page, create the CloudFormation stack.",
			"Paste the role ARNs it prints.",
		},
	})
}

var (
	awsRegionRe  = regexp.MustCompile(`^[a-z]{2}(-gov|-iso[a-z]*)?-(north|south|east|west|central|northeast|northwest|southeast|southwest)-[1-9]$`)
	awsServiceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
)

// ValidAWSRegion reports whether v is a valid AWS region name.
func ValidAWSRegion(v string) bool { return awsRegionRe.MatchString(v) }

// ValidAWSService reports whether v is a valid SigV4 service label.
func ValidAWSService(v string) bool { return awsServiceRe.MatchString(v) }

// ValidAWSPartition reports whether v is an AWS partition name ("" defaults to aws).
func ValidAWSPartition(v string) bool {
	return v == "" || v == "aws" || v == "aws-cn" || v == "aws-us-gov"
}

// awsRegion checks a region's shape (us-east-1, eu-central-2,
// us-gov-west-1): a typo is refused at connect, not at the first call.
func awsRegion(v string) (string, error) {
	if !awsRegionRe.MatchString(v) {
		return "", &ErrInput{Message: "The region is an AWS region, like us-east-1 or eu-central-1."}
	}
	return v, nil
}

// ParseSigV4Target extracts the SigV4 credential scope's region and
// service from an AWS4-HMAC-SHA256 Authorization header. guestd calls
// this before stripping Authorization so the proxy knows which AWS
// service endpoint to sign and dial without ever forwarding caller
// credentials (DECISIONS I-1936).
func ParseSigV4Target(auth string) (region, service string, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(auth), "AWS4-HMAC-SHA256")
	if !found || rest == "" || (rest[0] != ' ' && rest[0] != '\t') {
		return "", "", false
	}
	for _, part := range strings.Split(rest, ",") {
		part = strings.TrimSpace(part)
		cred, found := strings.CutPrefix(part, "Credential=")
		if !found {
			continue
		}
		fields := strings.Split(cred, "/")
		if len(fields) != 5 || fields[4] != "aws4_request" {
			return "", "", false
		}
		reg, svc := fields[2], fields[3]
		if !ValidAWSRegion(reg) || !ValidAWSService(svc) {
			return "", "", false
		}
		return reg, svc, true
	}
	return "", "", false
}

// AWSUpstreamHost returns the AWS HTTPS hostname for service in region
// and partition, or ("", false) when any component is invalid.
func AWSUpstreamHost(service, region, partition string) (string, bool) {
	host, _, ok := AWSUpstreamTarget(service, region, partition, "")
	return host, ok
}

// AWSUpstreamTarget returns the AWS HTTPS hostname and SigV4 signing region
// for service, region, partition, and request path (DECISIONS I-1936,
// I-2337). Global services (iam, route53, cloudfront, waf, budgets,
// savingsplans, ce, organizations, account, support) normalize both host and
// signing region to their partition's global endpoint so CLI/SDK calls made
// with a non-us-east-1 AWS_REGION still verify under SigV4. SES routes to
// email.<region>, and Bedrock data-plane paths route to bedrock-runtime.
func AWSUpstreamTarget(service, region, partition, reqPath string) (host, signingRegion string, ok bool) {
	if !ValidAWSService(service) || !ValidAWSRegion(region) || !ValidAWSPartition(partition) {
		return "", "", false
	}
	if partition == "" {
		partition = "aws"
	}
	switch service {
	case "aws-mcp", "eks-mcp":
		if partition != "aws" {
			return "", "", false
		}
		return service + "." + region + ".api.aws", region, true
	}
	suffix := "amazonaws.com"
	if partition == "aws-cn" {
		suffix = "amazonaws.com.cn"
	}
	switch service {
	case "ecr", "pricing":
		return "api." + service + "." + region + "." + suffix, region, true
	case "ses":
		return "email." + region + "." + suffix, region, true
	case "bedrock":
		if isBedrockRuntimePath(reqPath) {
			return "bedrock-runtime." + region + "." + suffix, region, true
		}
		return "bedrock." + region + "." + suffix, region, true
	}
	switch partition {
	case "aws":
		switch service {
		case "iam", "route53", "cloudfront", "waf", "budgets", "savingsplans":
			return service + ".amazonaws.com", "us-east-1", true
		case "ce", "organizations", "account", "support":
			return service + ".us-east-1.amazonaws.com", "us-east-1", true
		}
	case "aws-us-gov":
		switch service {
		case "iam", "route53":
			return service + ".us-gov.amazonaws.com", "us-gov-west-1", true
		case "budgets":
			return "budgets.amazonaws.com", "us-gov-west-1", true
		case "organizations", "support", "ce", "account":
			return service + ".us-gov-west-1.amazonaws.com", "us-gov-west-1", true
		}
	case "aws-cn":
		switch service {
		case "iam", "support":
			return service + ".cn-north-1.amazonaws.com.cn", "cn-north-1", true
		case "route53", "budgets":
			return service + ".amazonaws.com.cn", "cn-northwest-1", true
		case "cloudfront", "ce", "organizations", "account":
			return service + ".cn-northwest-1.amazonaws.com.cn", "cn-northwest-1", true
		}
	}
	return service + "." + region + "." + suffix, region, true
}

// isBedrockRuntimePath reports whether an HTTP path signed for service
// "bedrock" belongs to the bedrock-runtime data-plane host rather than the
// bedrock control-plane host.
func isBedrockRuntimePath(reqPath string) bool {
	seg, _, _ := strings.Cut(strings.TrimPrefix(reqPath, "/"), "/")
	switch seg {
	case "model", "guardrail", "guardrail-checks", "async-invoke":
		return true
	}
	return false
}
