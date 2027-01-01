package connectors

import (
	"encoding/json"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// TestAWSNarrowScopes (DECISIONS I-1914, I-2337): the products AWS takes, the
// role each scope rides on, a policy that would not fit refused, and the
// statements a part becomes.
func TestAWSNarrowScopes(t *testing.T) {
	aws := Lookup(KindAWS)
	for _, s := range []string{
		"s3:read", "s3:read:my-bucket", "s3:edit:my-bucket/uploads/",
		"lambda:edit:deploy-fn", "logs:read:/aws/lambda/deploy-fn",
		"dynamodb:read:orders", "sqs:edit:jobs.fifo", "ecr:edit:team/app",
		"cloudwatch:read", "amplify:edit", "amplify:read:d1a2b3c4d5e6f7",
		// New services across all categories:
		"ec2:read", "ec2:edit", "ecs:read:prod", "eks:edit:main-cluster",
		"autoscaling:read", "batch:edit", "efs:read:fs-0123456789abcdef0",
		"backup:read:Default", "rds:read:prod-db", "elasticache:read",
		"opensearch:read:search-prod", "athena:edit:primary", "glue:read",
		"elb:read", "route53:edit:Z0123456789ABCDEF", "cloudfront:edit:E1A2B3C4D5E6F7",
		"apigateway:edit", "acm:read:12345678-1234-1234-1234-1234567890ab", "waf:read",
		"sns:edit:alerts.fifo", "events:edit:default", "scheduler:read:default",
		"stepfunctions:edit:order-flow", "ses:edit", "kinesis:read:clicks",
		"xray:read", "secretsmanager:read:prod/api-key", "secretsmanager:edit:prod/api-key",
		"ssm:read:/app/prod", "kms:read:12345678-1234-1234-1234-1234567890ab",
		"iam:read", "accessanalyzer:read", "organizations:read", "account:read",
		"cloudformation:edit:web-stack", "codebuild:edit:ci-build", "codepipeline:read:release",
		"pricing:read", "ce:read", "budgets:edit:monthly-cap", "quotas:edit",
		"savingsplans:read", "support:read", "bedrock:edit",
	} {
		if !aws.HasScope(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{
		"nosuchservice:read", "s3:read:Bad_Bucket", "lambda:edit:fn:x",
		"cloudwatch:read:x", "ec2:read:i-123", "s3:admin",
		"amplify:edit:My_App", "amplify:edit:d12345678901234567890",
		// Read-only services MUST refuse edit (IAM role ceiling):
		"iam:edit", "organizations:edit", "account:edit", "pricing:edit",
		"ce:edit", "accessanalyzer:edit", "savingsplans:edit", "support:edit",
		// Invalid resource shapes:
		"efs:read:not-an-fs", "route53:read:notzone", "cloudfront:read:bad",
		"acm:read:not-a-uuid", "kms:read:not-a-uuid", "rds:read:Bad_DB",
		"opensearch:read:A", "cloudformation:read:1bad",
		"ssm:read:/", "ssm:read:///", "ssm:read://app",
		"s3:read:my-bucket/", "s3:read:my-bucket/a*", "s3:edit:my-bucket/a?b",
		// PowerUserAccess-excluded viewerOnly services cannot mix with edit:
		"iam:read,s3:edit", "organizations:read,ec2:edit", "account:read,lambda:edit",
	} {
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
	// Policy past 2,048 characters is refused and reports a clear reason.
	overflow := strings.Join([]string{
		"amplify:edit:d1a2b3c4d5e6f7",
		"lambda:edit:deploy-fn",
		"logs:edit:/aws/lambda/deploy-fn",
		"dynamodb:edit:orders-table",
		"sqs:edit:jobs-queue.fifo",
		"ecr:edit:team/app-image",
		"ecs:edit:prod-cluster",
		"eks:edit:main-cluster",
		"stepfunctions:edit:order-flow",
	}, ",")
	if aws.HasScope(overflow) {
		t.Error("a policy past 2048 characters was taken")
	}
	if why := aws.NarrowProblem(overflow); !strings.Contains(why, "2,048-byte") {
		t.Errorf("overflow NarrowProblem = %q", why)
	}
	if why := aws.NarrowProblem("iam:read,s3:edit"); !strings.Contains(why, "PowerUserAccess") {
		t.Errorf("incompatible NarrowProblem = %q", why)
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
		var doc map[string]any
		if err := json.Unmarshal([]byte(p), &doc); err != nil {
			t.Fatalf("%q: invalid JSON: %v", scope, err)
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
	if p := pol("s3:edit:my-bucket/up"); !strings.Contains(p, `"s3:prefix":["up","up/*"]`) || !strings.Contains(p, `"arn:aws:s3:::my-bucket/up"`) || !strings.Contains(p, `"arn:aws:s3:::my-bucket/up/*"`) || strings.Contains(p, `"up*"`) || !strings.Contains(p, `"s3:PutObject"`) {
		t.Errorf("s3 edit under a path-bounded prefix: %s", p)
	}
	if p := pol("s3:edit:my-bucket/uploads/"); !strings.Contains(p, `"s3:prefix":["uploads/*"]`) || !strings.Contains(p, `"arn:aws:s3:::my-bucket/uploads/*"`) || !strings.Contains(p, `"s3:PutObject"`) {
		t.Errorf("s3 edit under a slash-terminated prefix: %s", p)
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

	// Security & least-privilege invariants on sensitive services:
	if p := pol("secretsmanager:read:prod/api"); !strings.Contains(p, `secret:prod/api-??????`) || strings.Contains(p, "GetSecretValue") || strings.Contains(p, "DeleteSecret") {
		t.Errorf("secretsmanager read: %s", p)
	}
	if p := pol("secretsmanager:edit:prod/api"); !strings.Contains(p, "GetSecretValue") || !strings.Contains(p, "PutSecretValue") || strings.Contains(p, "DeleteSecret") {
		t.Errorf("secretsmanager edit: %s", p)
	}
	if p := pol("ssm:read:/app/prod"); !strings.Contains(p, `"arn:aws:ssm:eu-west-1:123456789012:parameter/app/prod"`) || strings.Contains(p, "SendCommand") || strings.Contains(p, "StartSession") || strings.Contains(p, "parameter//") {
		t.Errorf("ssm read: %s", p)
	}
	if p := pol("kms:read"); strings.Contains(p, "Decrypt") || strings.Contains(p, "ScheduleKeyDeletion") {
		t.Errorf("kms read: %s", p)
	}
	if p := pol("kms:edit"); !strings.Contains(p, "kms:Decrypt") || strings.Contains(p, "ScheduleKeyDeletion") || strings.Contains(p, "PutKeyPolicy") {
		t.Errorf("kms edit: %s", p)
	}
	if p := pol("bedrock:read"); strings.Contains(p, "InvokeModel") || strings.Contains(p, "RequestedRegion") {
		t.Errorf("bedrock read: %s", p)
	}
	if p := pol("bedrock:edit"); !strings.Contains(p, "bedrock:InvokeModel") || strings.Contains(p, "StartAsyncInvoke") || strings.Contains(p, "RequestedRegion") {
		t.Errorf("bedrock edit (all regions): %s", p)
	}
	if p := pol("bedrock:edit:eu-central-1"); !strings.Contains(p, "bedrock:InvokeModel") || !strings.Contains(p, `"aws:RequestedRegion":["eu-central-1"]`) {
		t.Errorf("bedrock edit (single region): %s", p)
	}
	if p := pol("pricing:read"); strings.Contains(p, "RequestedRegion") {
		t.Errorf("pricing should not bind RequestedRegion: %s", p)
	}
	if p := pol("apigateway:read"); !strings.Contains(p, `"arn:aws:apigateway:*::/*"`) || !strings.Contains(p, `"apigateway:GET"`) {
		t.Errorf("apigateway read (all regions): %s", p)
	}
	if p := pol("apigateway:read:eu-central-1"); !strings.Contains(p, `"arn:aws:apigateway:eu-central-1::/*"`) || !strings.Contains(p, `"apigateway:GET"`) {
		t.Errorf("apigateway read (single region): %s", p)
	}
	// Audit security & ARN invariants (B5, B6, B7, P1, P2, P4):
	if p := pol("rds:edit:prod"); !strings.Contains(p, `"rds:ModifyDBInstance"`) || !strings.Contains(p, `"rds:ModifyDBCluster"`) ||
		strings.Contains(p, "ModifyDB*") || strings.Contains(p, "ModifyDBSnapshotAttribute") ||
		!strings.Contains(p, `"arn:aws:rds:eu-west-1:123456789012:snapshot:prod"`) ||
		!strings.Contains(p, `"arn:aws:rds:eu-west-1:123456789012:snapshot:prod-*"`) ||
		strings.Contains(p, `snapshot:prod"*"`) || strings.Contains(p, `snapshot:prod*"`) {
		t.Errorf("rds:edit:prod policy: %s", p)
	}
	if p := pol("ec2:edit"); !strings.Contains(p, `"ec2:Describe*"`) || !strings.Contains(p, `"ec2:*SecurityGroup*"`) || !strings.Contains(p, `"ec2:CreateSnapshot"`) || strings.Contains(p, "ec2:*Snapshot*") || strings.Contains(p, "ModifySnapshotAttribute") || strings.Contains(p, "RequestedRegion") {
		t.Errorf("ec2:edit policy: %s", p)
	}
	if p := pol("ec2:edit:eu-central-1"); !strings.Contains(p, `"ec2:Describe*"`) || !strings.Contains(p, `"ec2:*SecurityGroup*"`) || !strings.Contains(p, `"aws:RequestedRegion":["eu-central-1"]`) || strings.Contains(p, "eu-west-1") {
		t.Errorf("ec2:edit:eu-central-1 policy: %s", p)
	}
	if p := pol("athena:read"); strings.Contains(p, "athena:Get*") || strings.Contains(p, "GetSessionEndpoint") || !strings.Contains(p, "athena:GetQueryResults") {
		t.Errorf("athena:read policy: %s", p)
	}
	if p := pol("glue:read"); strings.Contains(p, "glue:Get*") || strings.Contains(p, "GetConnection") || !strings.Contains(p, "glue:GetTable") {
		t.Errorf("glue:read policy: %s", p)
	}
	if p := pol("waf:read"); strings.Contains(p, "wafv2:Get*") || strings.Contains(p, "GetDecryptedAPIKey") || !strings.Contains(p, "wafv2:GetWebACL") {
		t.Errorf("waf:read policy: %s", p)
	}
	if p := pol("eks:read"); strings.Contains(p, "AccessKubernetesApi") {
		t.Errorf("eks:read should not include AccessKubernetesApi: %s", p)
	}
	if p := pol("sns:edit:alerts"); strings.Contains(p, "PublishBatch") || strings.Contains(p, "SetTopicAttributes") || !strings.Contains(p, "sns:Publish") {
		t.Errorf("sns:edit policy: %s", p)
	}
	if p := pol("stepfunctions:edit:order-flow"); strings.Contains(p, "StartSyncExecution") || !strings.Contains(p, "states:StartExecution") {
		t.Errorf("stepfunctions:edit policy: %s", p)
	}
	if p := pol("events:edit:default"); !strings.Contains(p, `"arn:aws:events:eu-west-1:123456789012:event-bus/default"`) || !strings.Contains(p, `"arn:aws:events:eu-west-1:123456789012:rule/*"`) {
		t.Errorf("events:edit:default policy: %s", p)
	}
	if p := pol("events:edit:custom-bus"); !strings.Contains(p, `"arn:aws:events:eu-west-1:123456789012:event-bus/custom-bus"`) || !strings.Contains(p, `"arn:aws:events:eu-west-1:123456789012:rule/custom-bus/*"`) {
		t.Errorf("events:edit:custom-bus policy: %s", p)
	}
	if p := pol("codepipeline:edit:release"); !strings.Contains(p, `"arn:aws:codepipeline:eu-west-1:123456789012:release"`) || !strings.Contains(p, `"arn:aws:codepipeline:eu-west-1:123456789012:release/*"`) {
		t.Errorf("codepipeline:edit:release policy: %s", p)
	}
	if p := pol("ecs:edit:prod"); strings.Contains(p, "ecs:RunTask") || strings.Contains(p, "ecs:StartTask") || !strings.Contains(p, "ecs:UpdateService") {
		t.Errorf("ecs:edit:prod should omit RunTask/StartTask: %s", p)
	}
	if p := pol("ecs:edit"); !strings.Contains(p, "ecs:RunTask") || !strings.Contains(p, "ecs:StartTask") {
		t.Errorf("ecs:edit should include RunTask/StartTask: %s", p)
	}
	if p := pol("efs:edit:fs-0123456789abcdef0"); strings.Contains(p, "DeleteAccessPoint") || !strings.Contains(p, "CreateAccessPoint") {
		t.Errorf("efs:edit:<fs> should omit DeleteAccessPoint: %s", p)
	}
	if p := pol("efs:edit"); !strings.Contains(p, "DeleteAccessPoint") {
		t.Errorf("efs:edit should include DeleteAccessPoint: %s", p)
	}

	if part, acct, ok := AWSRoleParts("arn:aws-us-gov:iam::123456789012:role/x"); !ok || part != "aws-us-gov" || acct != "123456789012" {
		t.Errorf("role parts %q %q %v", part, acct, ok)
	}
	if _, _, ok := AWSRoleParts("arn:aws:s3:::bucket"); ok {
		t.Error("a bucket ARN read as a role")
	}
}

// TestAWSEveryCatalogProductValidates verifies every single product in the
// AWS catalog produces valid, compact session policies for read (and edit
// when allowed) and that read-only services reject edit.
func TestAWSEveryCatalogProductValidates(t *testing.T) {
	aws := Lookup(KindAWS)
	if len(awsProducts) < 45 {
		t.Fatalf("expected comprehensive AWS catalog, got %d products", len(awsProducts))
	}
	for name, prod := range awsProducts {
		if !aws.HasScope(name + ":read") {
			t.Errorf("%s:read refused", name)
		}
		needs, _, ok := aws.Narrow(name + ":read")
		if !ok {
			t.Fatalf("%s:read narrow failed", name)
		}
		p, ok := AWSSessionPolicy(needs, "aws-iso-b", "us-isof-south-1", "123456789012")
		if !ok || len(p) > AWSSessionPolicyMax {
			t.Errorf("%s:read policy invalid (len=%d ok=%v)", name, len(p), ok)
		}
		if prod.allowsAccess("edit") {
			if !aws.HasScope(name + ":edit") {
				t.Errorf("%s:edit refused", name)
			}
			en, _, ok := aws.Narrow(name + ":edit")
			if !ok {
				t.Fatalf("%s:edit narrow failed", name)
			}
			ep, ok := AWSSessionPolicy(en, "aws-iso-b", "us-isof-south-1", "123456789012")
			if !ok || len(ep) > AWSSessionPolicyMax {
				t.Errorf("%s:edit policy invalid (len=%d ok=%v)", name, len(ep), ok)
			}
		} else {
			if aws.HasScope(name + ":edit") {
				t.Errorf("read-only %s accepted edit", name)
			}
		}
	}
}

// TestAWSCompactMultiProductSessionPolicies verifies that statement merging
// and single-string encoding let realistic multi-service grants fit well
// under STS's 2,048-byte limit.
func TestAWSCompactMultiProductSessionPolicies(t *testing.T) {
	aws := Lookup(KindAWS)
	cases := []struct {
		name  string
		scope string
		maxB  int
	}{
		{"6 read services", "ec2:read,rds:read,pricing:read,ce:read,quotas:read,cloudwatch:read", 750},
		{"5 edit services", "ec2:edit,rds:edit,s3:edit:my-bucket,sqs:edit:jobs,sns:edit:alerts", 1500},
		{"4 container+obs services", "ecs:edit:prod,ecr:edit:app/web,logs:read:/ecs/prod,cloudwatch:read", 1500},
		{"3 billing read services", "pricing:read,ce:read,budgets:read,savingsplans:read,support:read", 600},
	}
	for _, tc := range cases {
		needs, _, ok := aws.Narrow(tc.scope)
		if !ok {
			t.Fatalf("%s (%q): refused", tc.name, tc.scope)
		}
		pol, ok := AWSSessionPolicy(needs, "aws-iso-b", "us-isof-south-1", "123456789012")
		if !ok {
			t.Fatalf("%s (%q): AWSSessionPolicy failed", tc.name, tc.scope)
		}
		t.Logf("%s: %d bytes (limit %d)", tc.name, len(pol), AWSSessionPolicyMax)
		if len(pol) > tc.maxB {
			t.Errorf("%s: %d bytes > expected budget %d: %s", tc.name, len(pol), tc.maxB, pol)
		}
	}
}

func TestAWSPresetAndResourceCovers(t *testing.T) {
	aws := Lookup(KindAWS)
	// Presets covering narrow scopes:
	for _, tc := range []struct {
		have, want string
		wantCover  bool
	}{
		{"viewer", "pricing:read", true},
		{"viewer", "iam:read", true},
		{"viewer", "s3:read:my-bucket", true},
		{"viewer", "s3:edit:my-bucket", false},
		{"editor", "s3:edit:my-bucket", true},
		{"editor", "pricing:read", true},
		{"editor", "ec2:edit,rds:read", true},
		// PowerUserAccess excludes iam, organizations, account:
		{"editor", "iam:read", false},
		{"editor", "organizations:read", false},
		{"editor", "account:read", false},
		{"editor", "viewer", false},
		// S3 prefix coverage (path-boundary semantics, no sibling bleed):
		{"s3:edit:my-bucket", "s3:read:my-bucket/uploads/", true},
		{"s3:edit:my-bucket", "s3:edit:my-bucket/uploads/", true},
		{"s3:edit:my-bucket/uploads", "s3:read:my-bucket/uploads", true},
		{"s3:edit:my-bucket/uploads", "s3:read:my-bucket/uploads/", true},
		{"s3:edit:my-bucket/uploads", "s3:read:my-bucket/uploads/a.txt", true},
		{"s3:edit:my-bucket/uploads", "s3:read:my-bucket/uploads-private/a.txt", false},
		{"s3:read:my-bucket/up", "s3:read:my-bucket/uploads/", false},
		{"s3:read:my-bucket/uploads/", "s3:read:my-bucket/uploads/a.txt", true},
		{"s3:read:my-bucket/uploads/", "s3:read:my-bucket/uploads", false},
		{"s3:read:my-bucket/uploads/", "s3:read:my-bucket", false},
		{"s3:read:my-bucket/uploads", "s3:read", false},
		{"s3:read:my-bucket", "s3:edit:my-bucket/uploads/", false},
		// SSM path prefix coverage (bare "/" refused; resource never covers unscoped):
		{"ssm:edit:/app", "ssm:read:/app/db", true},
		{"ssm:read:/app", "ssm:read:/app/db/host", true},
		{"ssm:read:/app", "ssm:read:/app2/db", false},
		{"ssm:read:/app", "ssm:read", false},
		{"ssm:read:/", "ssm:read", false},
		// Region-scoped services: unscoped covers any region; one region covers only itself (DECISIONS I-2811).
		{"ec2:edit", "ec2:edit:eu-central-1", true},
		{"ec2:edit", "ec2:read:eu-central-1", true},
		{"ec2:read", "ec2:read:eu-central-1", true},
		{"ec2:read", "ec2:edit:eu-central-1", false},
		{"ec2:edit:eu-central-1", "ec2:read:eu-central-1", true},
		{"ec2:edit:us-east-1", "ec2:edit:eu-central-1", false},
		{"ec2:edit:eu-central-1", "ec2:edit", false},
		{"apigateway:edit", "apigateway:read:eu-central-1", true},
		{"apigateway:read:us-east-1", "apigateway:read:eu-central-1", false},
	} {
		if got := aws.ScopeCovers(tc.have, tc.want); got != tc.wantCover {
			t.Errorf("ScopeCovers(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.wantCover)
		}
	}
	// Union collapses redundant S3 prefix when widening to full bucket:
	if u, ok := aws.NarrowUnion("s3:read:my-bucket/uploads", "s3:read:my-bucket"); !ok || u != "s3:read:my-bucket" {
		t.Errorf("NarrowUnion(s3 prefix + bucket) = (%q, %v)", u, ok)
	}
	// Union collapses redundant SSM child when widening to parent path:
	if u, ok := aws.NarrowUnion("ssm:read:/app/db", "ssm:edit:/app"); !ok || u != "ssm:edit:/app" {
		t.Errorf("NarrowUnion(ssm child + parent) = (%q, %v)", u, ok)
	}
	// Union preserves distinct regions and collapses a single region into unscoped:
	if u, ok := aws.NarrowUnion("ec2:edit:us-east-1", "ec2:edit:eu-central-1"); !ok || u != "ec2:edit:eu-central-1,ec2:edit:us-east-1" {
		t.Errorf("NarrowUnion(ec2 two regions) = (%q, %v)", u, ok)
	}
	if u, ok := aws.NarrowUnion("ec2:edit:eu-central-1", "ec2:edit"); !ok || u != "ec2:edit" {
		t.Errorf("NarrowUnion(ec2 region + all) = (%q, %v)", u, ok)
	}
}

// TestAWSRegionScopedProducts (DECISIONS I-2811): regional "*"-ARN services
// and apigateway take an optional AWS region resource, fold case, reject
// non-region strings, merge identical actions across regions into one
// RequestedRegion condition without escalating mixed read/edit regions, and
// keep SensitiveRead / auto-read semantics intact.
func TestAWSRegionScopedProducts(t *testing.T) {
	aws := Lookup(KindAWS)
	regionProducts := []string{
		"ec2", "autoscaling", "batch", "elasticache", "glue", "elb",
		"apigateway", "ses", "cloudwatch", "xray", "accessanalyzer",
		"quotas", "bedrock",
	}
	for _, prod := range regionProducts {
		if _, canon, ok := aws.Narrow(prod + ":read:EU-CENTRAL-1"); !ok || canon != prod+":read:eu-central-1" {
			t.Errorf("%s:read:EU-CENTRAL-1 = (%q, %v)", prod, canon, ok)
		}
		if aws.HasScope(prod + ":read:sg-0b1a97e7ae3e12955") {
			t.Errorf("%s accepted non-region resource", prod)
		}
	}
	if !aws.IsAutoReadable("ec2:read:eu-central-1") {
		t.Error("ec2:read:eu-central-1 should be auto-readable")
	}
	if aws.IsAutoReadable("apigateway:read:eu-central-1") {
		t.Error("apigateway:read:eu-central-1 should stay SensitiveRead")
	}
	if hint := aws.ScopeHintFor("ec2:edit:sg-0b1a97e7ae3e12955"); !strings.Contains(hint, "ec2:<read|edit>[:<region>]") {
		t.Errorf("ScopeHintFor(ec2 bad resource) = %q", hint)
	}

	// Two regions with identical access merge into one statement with both regions.
	needs, _, ok := aws.Narrow("ec2:edit:us-east-1,ec2:edit:eu-central-1")
	if !ok {
		t.Fatal("ec2 two-region edit refused")
	}
	pol, ok := AWSSessionPolicy(needs, "aws", "us-east-1", "123456789012")
	if !ok {
		t.Fatal("AWSSessionPolicy failed for two-region ec2:edit")
	}
	var doc struct {
		Statement []map[string]any `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(pol), &doc); err != nil {
		t.Fatalf("unmarshal policy: %v", err)
	}
	if len(doc.Statement) != 1 {
		t.Fatalf("two-region ec2:edit statements = %d, want 1: %s", len(doc.Statement), pol)
	}
	if !strings.Contains(pol, `"aws:RequestedRegion":["eu-central-1","us-east-1"]`) {
		t.Errorf("two-region ec2:edit policy = %s", pol)
	}

	// Mixed read and edit across regions must NOT merge or escalate read region to edit.
	mixed, _, ok := aws.Narrow("ec2:edit:eu-central-1,ec2:read:us-east-1")
	if !ok {
		t.Fatal("ec2 mixed-region refused")
	}
	mpol, ok := AWSSessionPolicy(mixed, "aws", "us-east-1", "123456789012")
	if !ok {
		t.Fatal("AWSSessionPolicy failed for mixed-region ec2")
	}
	var mdoc struct {
		Statement []map[string]any `json:"Statement"`
	}
	if err := json.Unmarshal([]byte(mpol), &mdoc); err != nil {
		t.Fatalf("unmarshal mixed policy: %v", err)
	}
	if len(mdoc.Statement) != 2 {
		t.Fatalf("mixed-region ec2 statements = %d, want 2: %s", len(mdoc.Statement), mpol)
	}
}

func TestAWSUpstreamTarget(t *testing.T) {
	cases := []struct {
		svc, reg, part, path string
		wantHost, wantReg    string
		wantOK               bool
	}{
		{"s3", "eu-west-1", "aws", "/bucket", "s3.eu-west-1.amazonaws.com", "eu-west-1", true},
		{"ecr", "eu-west-1", "aws", "/", "api.ecr.eu-west-1.amazonaws.com", "eu-west-1", true},
		{"pricing", "us-east-1", "aws", "/", "api.pricing.us-east-1.amazonaws.com", "us-east-1", true},
		{"ses", "eu-west-1", "aws", "/", "email.eu-west-1.amazonaws.com", "eu-west-1", true},
		{"bedrock", "us-west-2", "aws", "/foundation-models", "bedrock.us-west-2.amazonaws.com", "us-west-2", true},
		{"bedrock", "us-west-2", "aws", "/model/anthropic.claude-3-haiku-20240307-v1:0/converse", "bedrock-runtime.us-west-2.amazonaws.com", "us-west-2", true},
		{"bedrock", "us-west-2", "aws", "/guardrail/abc/version/1/apply", "bedrock-runtime.us-west-2.amazonaws.com", "us-west-2", true},
		{"bedrock", "us-west-2", "aws", "/async-invoke", "bedrock-runtime.us-west-2.amazonaws.com", "us-west-2", true},
		// Global commercial services normalize both host AND signing region to us-east-1:
		{"iam", "eu-west-1", "aws", "/", "iam.amazonaws.com", "us-east-1", true},
		{"route53", "ap-southeast-1", "aws", "/2013-04-01/hostedzone", "route53.amazonaws.com", "us-east-1", true},
		{"cloudfront", "eu-central-1", "aws", "/2020-05-31/distribution", "cloudfront.amazonaws.com", "us-east-1", true},
		{"waf", "eu-west-1", "aws", "/", "waf.amazonaws.com", "us-east-1", true},
		{"budgets", "eu-west-1", "aws", "/", "budgets.amazonaws.com", "us-east-1", true},
		{"savingsplans", "eu-west-1", "aws", "/", "savingsplans.amazonaws.com", "us-east-1", true},
		{"ce", "eu-west-1", "aws", "/", "ce.us-east-1.amazonaws.com", "us-east-1", true},
		{"organizations", "eu-west-1", "aws", "/", "organizations.us-east-1.amazonaws.com", "us-east-1", true},
		{"account", "eu-west-1", "aws", "/listRegions", "account.us-east-1.amazonaws.com", "us-east-1", true},
		{"support", "eu-west-1", "aws", "/", "support.us-east-1.amazonaws.com", "us-east-1", true},
		// GovCloud & China partitions:
		{"iam", "us-gov-east-1", "aws-us-gov", "/", "iam.us-gov.amazonaws.com", "us-gov-west-1", true},
		{"budgets", "us-gov-east-1", "aws-us-gov", "/", "budgets.amazonaws.com", "us-gov-west-1", true},
		{"ce", "us-gov-east-1", "aws-us-gov", "/", "ce.us-gov-west-1.amazonaws.com", "us-gov-west-1", true},
		{"account", "us-gov-east-1", "aws-us-gov", "/", "account.us-gov-west-1.amazonaws.com", "us-gov-west-1", true},
		{"ce", "cn-north-1", "aws-cn", "/", "ce.cn-northwest-1.amazonaws.com.cn", "cn-northwest-1", true},
		{"ses", "cn-northwest-1", "aws-cn", "/", "email.cn-northwest-1.amazonaws.com.cn", "cn-northwest-1", true},
		// Invalid inputs refused:
		{"s3.evil.com", "us-east-1", "aws", "/", "", "", false},
		{"s3", "bad-region", "aws", "/", "", "", false},
	}
	for _, tc := range cases {
		h, r, ok := AWSUpstreamTarget(tc.svc, tc.reg, tc.part, tc.path)
		if ok != tc.wantOK || h != tc.wantHost || r != tc.wantReg {
			t.Errorf("AWSUpstreamTarget(%q,%q,%q,%q) = (%q,%q,%v), want (%q,%q,%v)",
				tc.svc, tc.reg, tc.part, tc.path, h, r, ok, tc.wantHost, tc.wantReg, tc.wantOK)
		}
	}
}

func TestAWSScopeHelpUXAndLegacyTrim(t *testing.T) {
	aws := Lookup(KindAWS)
	full := aws.NarrowSummary()
	if len(full) != len(awsProducts) {
		t.Fatalf("NarrowSummary len = %d, want %d", len(full), len(awsProducts))
	}
	help := aws.ScopeHelp()
	t.Logf("AWS ScopeHelp (%d bytes): %s", len(help), help)
	if len(help) > 750 {
		t.Errorf("AWS ScopeHelp too long (%d bytes > 750): %s", len(help), help)
	}
	for _, want := range []string{"pricing:read", "ce:read", "iam:read", "ec2", "s3", "repose-mcp status --json", "presets: viewer, editor"} {
		if !strings.Contains(help, want) {
			t.Errorf("AWS ScopeHelp missing %q: %s", want, help)
		}
	}
	// Targeted hint for known product error is short and actionable:
	hint := aws.ScopeHintFor("pricing:edit")
	t.Logf("ScopeHintFor(pricing:edit) (%d bytes): %s", len(hint), hint)
	if !strings.Contains(hint, "pricing:read") || len(hint) > 100 {
		t.Errorf("ScopeHintFor(pricing:edit) = %q", hint)
	}
	hint2 := aws.ScopeHintFor("s3:read:Bad_Bucket")
	if !strings.Contains(hint2, "s3:<read|edit>[:<bucket[/prefix]>]") || len(hint2) > 120 {
		t.Errorf("ScopeHintFor(s3 bad bucket) = %q", hint2)
	}

	// TrimDeliveryProducts keeps LegacyMaxProducts (32) including all 8 original products:
	d := &hostdv1.ConnectorDelivery{
		Name: "aws", ConnectorId: "0193d000-0000-7000-8000-000000000001",
		Kind: string(KindAWS), Transport: string(TransportRelay),
		Grant: GrantNone, State: StateOK,
	}
	FillDeliveryMetadata(d, aws)
	if len(d.Products) != len(awsProducts) {
		t.Fatalf("FillDeliveryMetadata products = %d", len(d.Products))
	}
	rawPB, err := proto.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	summaryJSON, _ := json.Marshal(full)
	rawHelpLen := len("narrow scopes: " + strings.Join(full, ", ") + " (join with commas); presets: viewer, editor")
	t.Logf("AWS delivery protobuf (%d products): %d B; status narrow_scopes JSON: %d B; raw uncompacted ScopeHelp: %d B vs compact ScopeHelp: %d B",
		len(d.Products), len(rawPB), len(summaryJSON), rawHelpLen, len(help))
	if len(rawPB) > 4096 {
		t.Errorf("AWS delivery protobuf unexpectedly large: %d B", len(rawPB))
	}
	TrimDeliveryProducts(d, LegacyMaxProducts)
	if len(d.Products) != LegacyMaxProducts {
		t.Fatalf("trimmed products = %d, want %d", len(d.Products), LegacyMaxProducts)
	}
	got := map[string]bool{}
	for _, p := range d.Products {
		got[p.GetName()] = true
	}
	for _, orig := range []string{"s3", "lambda", "logs", "dynamodb", "sqs", "ecr", "cloudwatch", "amplify", "ec2", "pricing", "ce", "quotas"} {
		if !got[orig] {
			t.Errorf("trimmed legacy delivery missing %q", orig)
		}
	}
}

func BenchmarkParseNarrowAWS(b *testing.B) {
	aws := Lookup(KindAWS)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, _, ok := ParseNarrow("ec2:read,pricing:read,s3:edit:my-bucket/uploads/", aws.Products); !ok {
			b.Fatal("parse failed")
		}
	}
}

func BenchmarkAWSSessionPolicySingle(b *testing.B) {
	aws := Lookup(KindAWS)
	needs, _, _ := aws.Narrow("s3:edit:my-bucket/uploads/")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := AWSSessionPolicy(needs, "aws", "us-east-1", "123456789012"); !ok {
			b.Fatal("policy failed")
		}
	}
}

func BenchmarkAWSSessionPolicyMulti5(b *testing.B) {
	aws := Lookup(KindAWS)
	needs, _, _ := aws.Narrow("ec2:edit,rds:edit,s3:edit:my-bucket,sqs:edit:jobs,sns:edit:alerts")
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := AWSSessionPolicy(needs, "aws", "us-east-1", "123456789012"); !ok {
			b.Fatal("policy failed")
		}
	}
}

func BenchmarkAWSNarrowUnion(b *testing.B) {
	aws := Lookup(KindAWS)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, ok := aws.NarrowUnion("ec2:read,pricing:read", "s3:edit:my-bucket/uploads/"); !ok {
			b.Fatal("union failed")
		}
	}
}

func BenchmarkGuestEntryHasScopeAWS(b *testing.B) {
	aws := Lookup(KindAWS)
	d := &hostdv1.ConnectorDelivery{Name: "aws", Kind: string(KindAWS)}
	FillDeliveryMetadata(d, aws)
	ge := GuestEntry{
		Kind:           KindAWS,
		Scopes:         d.Scopes,
		Products:       ProductSpecsFromDelivery(d),
		NarrowReadBase: d.NarrowReadBase,
		NarrowEditBase: d.NarrowEditBase,
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if !ge.HasScope("ec2:read,s3:edit:my-bucket/uploads/") {
			b.Fatal("HasScope failed")
		}
	}
}

func BenchmarkAWSScopeHelp(b *testing.B) {
	aws := Lookup(KindAWS)
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if aws.ScopeHelp() == "" {
			b.Fatal("empty")
		}
	}
}
