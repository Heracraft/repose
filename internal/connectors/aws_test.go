package connectors

import "testing"

func TestParseSigV4Target(t *testing.T) {
	cases := []struct {
		auth    string
		reg     string
		svc     string
		wantOK  bool
	}{
		{
			auth:   "AWS4-HMAC-SHA256 Credential=repose-connector/20261204/us-east-1/s3/aws4_request, SignedHeaders=host;x-amz-date, Signature=deadbeef",
			reg:    "us-east-1",
			svc:    "s3",
			wantOK: true,
		},
		{
			auth:   "AWS4-HMAC-SHA256 SignedHeaders=host, Credential=AKIAFAKE/20261204/eu-central-1/monitoring/aws4_request, Signature=abc",
			reg:    "eu-central-1",
			svc:    "monitoring",
			wantOK: true,
		},
		{
			auth:   "Bearer some-token",
			wantOK: false,
		},
		{
			auth:   "AWS4-HMAC-SHA256 Credential=k/20261204/us-east-1/s3.evil.com/aws4_request",
			wantOK: false,
		},
		{
			auth:   "AWS4-HMAC-SHA256 Credential=k/20261204/not-a-region/s3/aws4_request",
			wantOK: false,
		},
		{
			auth:   "AWS4-HMAC-SHA256 Credential=k/20261204/us-east-1/s3/wrong",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		reg, svc, ok := ParseSigV4Target(tc.auth)
		if ok != tc.wantOK || reg != tc.reg || svc != tc.svc {
			t.Errorf("ParseSigV4Target(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.auth, reg, svc, ok, tc.reg, tc.svc, tc.wantOK)
		}
	}
}

func TestAWSUpstreamHost(t *testing.T) {
	cases := []struct {
		svc, reg, part string
		want           string
		ok             bool
	}{
		{"s3", "us-east-1", "aws", "s3.us-east-1.amazonaws.com", true},
		{"lambda", "eu-west-1", "", "lambda.eu-west-1.amazonaws.com", true},
		{"ecr", "us-west-2", "aws", "api.ecr.us-west-2.amazonaws.com", true},
		{"pricing", "us-east-1", "aws", "api.pricing.us-east-1.amazonaws.com", true},
		{"iam", "us-east-1", "aws", "iam.amazonaws.com", true},
		{"route53", "us-east-1", "aws", "route53.amazonaws.com", true},
		{"aws-mcp", "us-east-1", "aws", "aws-mcp.us-east-1.api.aws", true},
		{"aws-mcp", "us-gov-west-1", "aws-us-gov", "", false},
		{"s3", "cn-north-1", "aws-cn", "s3.cn-north-1.amazonaws.com.cn", true},
		{"iam", "us-gov-west-1", "aws-us-gov", "iam.us-gov.amazonaws.com", true},
		{"s3.evil.com", "us-east-1", "aws", "", false},
		{"s3", "evil", "aws", "", false},
		{"s3", "us-east-1", "evil", "", false},
	}
	for _, tc := range cases {
		got, ok := AWSUpstreamHost(tc.svc, tc.reg, tc.part)
		if ok != tc.ok || got != tc.want {
			t.Errorf("AWSUpstreamHost(%q, %q, %q) = (%q, %v), want (%q, %v)", tc.svc, tc.reg, tc.part, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAWSConfig(t *testing.T) {
	got := string(AWSConfig("us-west-2"))
	want := "[default]\nregion = us-west-2\nrequest_checksum_calculation = when_required\nresponse_checksum_validation = when_required\ns3 =\n    addressing_style = path\n"
	if got != want {
		t.Fatalf("AWSConfig = %q, want %q", got, want)
	}
}
