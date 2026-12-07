package connectors

import (
	"strings"
	"testing"
)

// TestAWSNarrowScopes (DECISIONS I-1914): the products AWS takes, the
// role each scope rides on, a policy that would not fit refused, and the
// statements a part becomes.
func TestAWSNarrowScopes(t *testing.T) {
	aws := Lookup(KindAWS)
	for _, s := range []string{"s3:read", "s3:read:my-bucket", "s3:edit:my-bucket/uploads/", "lambda:edit:deploy-fn", "logs:read:/aws/lambda/deploy-fn",
		"dynamodb:read:orders", "sqs:edit:jobs.fifo", "ecr:edit:team/app", "cloudwatch:read", "amplify:edit", "amplify:read:d1a2b3c4d5e6f7"} {
		if !aws.HasScope(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"ec2:read", "s3:read:Bad_Bucket", "lambda:edit:fn:x", "cloudwatch:read:x", "s3:admin", "iam:edit", "amplify:edit:My_App", "amplify:edit:d12345678901234567890"} {
		if aws.HasScope(s) {
			t.Errorf("%q taken", s)
		}
	}
	if b := aws.NarrowBaseOf("s3:read:a-bucket,logs:read"); b != "viewer" {
		t.Errorf("reads ride on %q", b)
	}
	if b := aws.NarrowBaseOf("s3:read:a-bucket,lambda:edit:fn"); b != "editor" {
		t.Errorf("an edit rides on %q", b)
	}
	only := map[string]string{"viewer_role_arn": "arn:aws:iam::123456789012:role/v"}
	if !aws.ScopeUsable("s3:read:a-bucket", only) || aws.ScopeUsable("lambda:edit:fn", only) {
		t.Error("a narrow scope without its role's ARN")
	}
	var many []string
	for _, p := range []string{"lambda", "logs", "dynamodb", "sqs", "ecr", "cloudwatch"} {
		many = append(many, p+":edit")
	}
	if aws.HasScope(strings.Join(many, ",")) {
		t.Error("a policy past 2048 characters was taken")
	}

	pol := func(scope string) string {
		t.Helper()
		needs, _, ok := aws.Narrow(scope)
		if !ok {
			t.Fatalf("%q", scope)
		}
		p, ok := AWSSessionPolicy(needs, "aws", "eu-west-1", "123456789012")
		if !ok {
			t.Fatalf("%q: no policy", scope)
		}
		return p
	}
	p := pol("s3:read:my-bucket")
	for _, want := range []string{`"arn:aws:s3:::my-bucket"`, `"arn:aws:s3:::my-bucket/*"`, `"s3:GetObject"`, `"s3:ListBucket"`} {
		if !strings.Contains(p, want) {
			t.Errorf("s3 read lacks %s: %s", want, p)
		}
	}
	if strings.Contains(p, "PutObject") || strings.Contains(p, "ListAllMyBuckets") || strings.Contains(p, "s3:prefix") {
		t.Errorf("s3 read holds more: %s", p)
	}
	if p := pol("s3:edit:my-bucket/up"); !strings.Contains(p, `"s3:prefix":["up*"]`) || !strings.Contains(p, `"arn:aws:s3:::my-bucket/up*"`) || !strings.Contains(p, `"s3:PutObject"`) {
		t.Errorf("s3 edit under a prefix: %s", p)
	}
	if p := pol("s3:read"); !strings.Contains(p, "ListAllMyBuckets") || !strings.Contains(p, `"arn:aws:s3:::*"`) {
		t.Errorf("s3 read of every bucket: %s", p)
	}
	if p := pol("lambda:edit:fn"); !strings.Contains(p, `"arn:aws:lambda:eu-west-1:123456789012:function:fn:*"`) || !strings.Contains(p, `"lambda:UpdateFunctionCode"`) || strings.Contains(p, "ListFunctions") {
		t.Errorf("lambda edit of one function: %s", p)
	}
	if p := pol("amplify:edit"); !strings.Contains(p, `"arn:aws:amplify:eu-west-1:123456789012:apps/*"`) || !strings.Contains(p, `"amplify:CreateApp"`) || !strings.Contains(p, `"aws:RequestedRegion":["eu-west-1"]`) || !strings.Contains(p, `"amplify:StartDeployment"`) || strings.Contains(p, "PassRole") {
		t.Errorf("amplify edit of every app: %s", p)
	}
	if p := pol("amplify:edit:d1a2b3c4d5e6f7"); !strings.Contains(p, `"arn:aws:amplify:eu-west-1:123456789012:apps/d1a2b3c4d5e6f7/*"`) || strings.Contains(p, "CreateApp") || strings.Contains(p, "ListApps") || !strings.Contains(p, `"route53:ListHostedZones"`) || !strings.Contains(p, `"aws:ViaAWSService":["true"]`) {
		t.Errorf("amplify edit of one app: %s", p)
	}
	if p := pol("amplify:edit:d1a2b3c4d5e6f7,amplify:edit:d7f6e5d4c3b2a1"); strings.Count(p, "route53:ListHostedZones") != 1 {
		t.Errorf("two apps, Route 53 twice: %s", p)
	}
	if p := pol("amplify:read"); strings.Contains(p, "route53") || strings.Contains(p, "aws-mcp") {
		t.Errorf("amplify read: %s", p)
	}
	if part, acct, ok := AWSRoleParts("arn:aws-us-gov:iam::123456789012:role/x"); !ok || part != "aws-us-gov" || acct != "123456789012" {
		t.Errorf("role parts %q %q %v", part, acct, ok)
	}
	if _, _, ok := AWSRoleParts("arn:aws:s3:::bucket"); ok {
		t.Error("a bucket ARN read as a role")
	}
}
