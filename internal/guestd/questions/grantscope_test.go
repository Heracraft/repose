package questions

import (
	"testing"

	"github.com/heracraft/repose/internal/connectors"
)

// TestValidGrantTakesNarrowScopes (DECISIONS I-1912): repose-ask lets a
// narrow scope through to guestd, which checks it against the connector.
func TestValidGrantTakesNarrowScopes(t *testing.T) {
	for _, s := range []string{"", "viewer", "dns:edit:example.com,workers:read", "Workers:Edit, dns:read"} {
		if !ValidGrant("cloudflare", s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{"dns:edit;x", "$(id)", ":read", "a\tb"} {
		if ValidGrant("cloudflare", s) {
			t.Errorf("%q taken", s)
		}
	}
}

// TestAWSResourceSamplesPassEveryScopeValidator (DECISIONS I-2337): every
// AWS product's valid ResourceRe samples (including special characters like
// #, +, =, and @) must pass AWS's own HasScope, connectors.ValidScopeText
// (hostd), and questions.ValidGrant (repose-ask + guestd).
func TestAWSResourceSamplesPassEveryScopeValidator(t *testing.T) {
	aws := connectors.Lookup(connectors.KindAWS)
	samples := map[string][]string{
		"accessanalyzer": {"eu-central-1", "us-east-1"},
		"acm":            {"12345678-1234-1234-1234-1234567890ab"},
		"amplify":        {"d1a2b3c4d5e6f7"},
		"apigateway":     {"eu-central-1", "us-east-1"},
		"athena":         {"primary", "team.analytics_1"},
		"autoscaling":    {"eu-central-1", "us-west-2"},
		"backup":         {"Default", "prod_vault-1"},
		"batch":          {"eu-central-1", "us-east-1"},
		"bedrock":        {"eu-central-1", "us-west-2"},
		"budgets":        {"monthly-cap", "team.budget_1"},
		"cloudformation": {"web-stack-1"},
		"cloudfront":     {"E1A2B3C4D5E6F7"},
		"cloudwatch":     {"eu-central-1", "us-east-1"},
		"codebuild":      {"ci-build_1"},
		"codepipeline":   {"release", "release@v2.1_prod"},
		"dynamodb":       {"orders", "prod.orders_v1-a"},
		"ec2":            {"eu-central-1", "us-east-1"},
		"ecr":            {"team/app", "org.team/app_v1-a"},
		"ecs":            {"prod-cluster_1"},
		"efs":            {"fs-0123456789abcdef0"},
		"eks":            {"main-cluster_1"},
		"elasticache":    {"eu-central-1", "us-east-1"},
		"elb":            {"eu-central-1", "us-east-1"},
		"events":         {"default", "custom/app.bus_1"},
		"glue":           {"eu-central-1", "us-east-1"},
		"kinesis":        {"clicks", "prod.clicks_1"},
		"kms":            {"12345678-1234-1234-1234-1234567890ab"},
		"lambda":         {"deploy-fn_1"},
		"logs":           {"/aws/lambda/fn", "/aws/ecs/app#v1.log"},
		"opensearch":     {"search-prod"},
		"quotas":         {"eu-central-1", "us-east-1"},
		"rds":            {"prod-db-1"},
		"route53":        {"Z0123456789ABCDEF"},
		"s3":             {"my-bucket", "my-bucket/uploads/", "my-bucket/a+b=1@v2/file.txt"},
		"s3config":       {"my-bucket", "my.bucket-2"},
		"scheduler":      {"default", "team.jobs_1"},
		"secretsmanager": {"prod/api-key", "prod/app+v1=ok@team.secret"},
		"ses":            {"eu-central-1", "us-east-1"},
		"sns":            {"alerts", "alerts.fifo"},
		"sqs":            {"jobs", "jobs.fifo"},
		"ssm":            {"/app/prod", "app/prod.v1_a"},
		"stepfunctions":  {"order-flow_1"},
		"xray":           {"eu-central-1", "us-east-1"},
	}
	for name, prod := range aws.Products {
		if prod.ResourceRe == nil {
			continue
		}
		list, ok := samples[name]
		if !ok || len(list) == 0 {
			t.Errorf("AWS product %q has ResourceRe but no sample in TestAWSResourceSamplesPassEveryScopeValidator", name)
			continue
		}
		for _, res := range list {
			scope := name + ":read:" + res
			if !aws.HasScope(scope) {
				t.Errorf("%q refused by aws.HasScope", scope)
			}
			if !connectors.ValidScopeText(scope) {
				t.Errorf("%q refused by connectors.ValidScopeText", scope)
			}
			if !ValidGrant("aws", scope) {
				t.Errorf("%q refused by questions.ValidGrant", scope)
			}
		}
	}
}
