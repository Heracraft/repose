package connectors

import "testing"

func TestIsAutoReadable(t *testing.T) {
	tests := []struct {
		kind  Kind
		scope string
		want  bool
	}{
		// AWS safe reads
		{KindAWS, "ec2:read", true},
		{KindAWS, "logs:read:/aws/lambda/app", true},
		{KindAWS, "cloudwatch:read,pricing:read,ce:read", true},
		{KindAWS, "secretsmanager:read", true}, // metadata-only
		{KindAWS, "kms:read", true},            // metadata-only
		{KindAWS, "bedrock:read", true},        // metadata-only
		{KindAWS, "iam:read", true},
		// AWS sensitive reads, edits, and presets
		{KindAWS, "s3:read", false},
		{KindAWS, "s3:read:my-bucket", false},
		{KindAWS, "s3config:read", false}, // lists object names, shows the bucket policy
		{KindAWS, "s3config:read:my-bucket", false},
		{KindAWS, "ec2:read,s3config:read:my-bucket", false},
		{KindAWS, "dynamodb:read:users", false},
		{KindAWS, "sqs:read:jobs", false},
		{KindAWS, "ssm:read:/prod/db", false},
		{KindAWS, "kinesis:read:events", false},
		{KindAWS, "opensearch:read:logs", false},
		{KindAWS, "athena:read:primary", false},
		{KindAWS, "lambda:read:my-fn", false},
		{KindAWS, "apigateway:read", false},
		{KindAWS, "ecs:read:prod", false},
		{KindAWS, "codebuild:read:build", false},
		{KindAWS, "stepfunctions:read:wf", false},
		{KindAWS, "amplify:read:d1234", false},
		{KindAWS, "ec2:read,s3:read:my-bucket", false},
		{KindAWS, "ec2:edit", false},
		{KindAWS, "ec2:read,logs:edit:/app", false},
		{KindAWS, "viewer", false},
		{KindAWS, "editor", false},

		// Azure safe reads
		{KindAzure, "compute:read", true},
		{KindAzure, "compute:read:prod-rg,logs:read:prod-rg", true},
		{KindAzure, "keyvault:read:prod-rg", true}, // metadata-only
		{KindAzure, "openai:read:prod-rg", true},   // metadata-only (GET)
		{KindAzure, "acr:read:prod-rg", true},
		{KindAzure, "cosmosdb:read:prod-rg", true}, // ARM metadata-only
		{KindAzure, "cost:read,rbac:read,resourcegraph:read", true},
		// Azure sensitive reads, edits, and presets
		{KindAzure, "storage:read", false},
		{KindAzure, "storage:read:prod-rg", false},
		{KindAzure, "compute:read:prod-rg,storage:read:prod-rg", false},
		{KindAzure, "keyvault:edit:prod-rg", false},
		{KindAzure, "openai:edit:prod-rg", false},
		{KindAzure, "viewer", false},
		{KindAzure, "editor", false},

		// Cloudflare safe vs sensitive reads
		{KindCloudflare, "workers:read,pages:read,dns:read:example.com", true},
		{KindCloudflare, "kv:read", false},
		{KindCloudflare, "d1:read", false},
		{KindCloudflare, "r2:read", false},
		{KindCloudflare, "workers:edit", false},
		{KindCloudflare, "viewer", false},
		{KindCloudflare, "editor", false},

		// GitHub safe reads vs edits and presets
		{KindGitHub, "repo:read:acme/app", true},
		{KindGitHub, "actions:read:acme/app", true},
		{KindGitHub, "repo:read:acme/app,actions:read:acme/app", true},
		{KindGitHub, "repo:edit:acme/app", false},
		{KindGitHub, "actions:edit:acme/app", false},
		{KindGitHub, "viewer", false},
		{KindGitHub, "editor", false},

		// Kinds with no narrow scopes
		{KindCoolify, "full", false},
		{KindGrafana, "viewer", false},
		{KindGCP, "viewer", false},
	}

	for _, tc := range tests {
		d := Lookup(tc.kind)
		if d == nil {
			t.Fatalf("kind %s not registered", tc.kind)
		}
		if got := d.IsAutoReadable(tc.scope); got != tc.want {
			t.Errorf("%s IsAutoReadable(%q) = %v, want %v", tc.kind, tc.scope, got, tc.want)
		}
	}
}
