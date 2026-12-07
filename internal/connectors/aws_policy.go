package connectors

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// AWS narrow scopes (DECISIONS I-1914): an AWS grant may name products,
// read or edit, each on every resource of its kind or on one, which repose
// turns into a session policy on AssumeRoleWithWebIdentity. AWS gives the
// credentials what both the role and the policy allow, so the role stays
// the ceiling: the viewer role for reads, the editor role once a part
// edits.

// awsProduct is one product of an AWS narrow scope: its actions on one
// resource (or every one), and the list calls AWS allows only on "*",
// which a part gets only when it names no resource.
type awsProduct struct {
	NarrowProduct
	read, edit       []string
	readAll, editAll []string
	// viaService are calls on "*" an edit part needs whatever resource it
	// names, which the service makes with the caller's own credentials
	// (forward access sessions): allowed only when an AWS service calls.
	viaService []string
	// regional binds the calls on "*" to the grant's region, so a part
	// cannot make a resource where its ARNs never reach.
	regional bool
	// arns are the resources a part reaches: res "" is every one.
	arns func(partition, region, account, res string) []string
}

var awsProducts = map[string]awsProduct{
	"s3": {
		NarrowProduct: NarrowProduct{Resource: "bucket[/prefix]", ResourceRe: regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/[A-Za-z0-9!_.*'()/-]{0,200})?$`)},
		// s3 is built by awsS3Statements: bucket and object actions take
		// different resources, and a prefix bounds what ListBucket shows.
	},
	"lambda": {
		NarrowProduct: NarrowProduct{Resource: "function", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)},
		read:          []string{"lambda:GetFunction", "lambda:GetFunctionConfiguration", "lambda:ListVersionsByFunction", "lambda:ListAliases", "lambda:GetAlias", "lambda:GetPolicy"},
		edit:          []string{"lambda:UpdateFunctionCode", "lambda:UpdateFunctionConfiguration", "lambda:PublishVersion", "lambda:CreateAlias", "lambda:UpdateAlias", "lambda:InvokeFunction"},
		readAll:       []string{"lambda:ListFunctions"},
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":lambda:" + r + ":" + a + ":function:*"}
			}
			f := "arn:" + p + ":lambda:" + r + ":" + a + ":function:" + res
			return []string{f, f + ":*"}
		},
	},
	"logs": {
		NarrowProduct: NarrowProduct{Resource: "log group", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_./#-]{1,512}$`)},
		read:          []string{"logs:DescribeLogStreams", "logs:GetLogEvents", "logs:FilterLogEvents", "logs:StartQuery"},
		edit:          []string{"logs:CreateLogStream", "logs:PutLogEvents", "logs:PutRetentionPolicy"},
		readAll:       []string{"logs:DescribeLogGroups", "logs:GetQueryResults", "logs:StopQuery"},
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":logs:" + r + ":" + a + ":log-group:*"}
			}
			g := "arn:" + p + ":logs:" + r + ":" + a + ":log-group:" + res
			return []string{g, g + ":*"}
		},
	},
	"dynamodb": {
		NarrowProduct: NarrowProduct{Resource: "table", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`)},
		read:          []string{"dynamodb:GetItem", "dynamodb:BatchGetItem", "dynamodb:Query", "dynamodb:Scan", "dynamodb:DescribeTable", "dynamodb:ConditionCheckItem"},
		edit:          []string{"dynamodb:PutItem", "dynamodb:UpdateItem", "dynamodb:DeleteItem", "dynamodb:BatchWriteItem"},
		readAll:       []string{"dynamodb:ListTables"},
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":dynamodb:" + r + ":" + a + ":table/*"}
			}
			t := "arn:" + p + ":dynamodb:" + r + ":" + a + ":table/" + res
			return []string{t, t + "/index/*"}
		},
	},
	"sqs": {
		NarrowProduct: NarrowProduct{Resource: "queue", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}(\.fifo)?$`)},
		read:          []string{"sqs:GetQueueAttributes", "sqs:GetQueueUrl", "sqs:ReceiveMessage", "sqs:ListQueueTags"},
		edit:          []string{"sqs:SendMessage", "sqs:DeleteMessage", "sqs:ChangeMessageVisibility", "sqs:PurgeQueue"},
		readAll:       []string{"sqs:ListQueues"},
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":sqs:" + r + ":" + a + ":" + res}
		},
	},
	"ecr": {
		NarrowProduct: NarrowProduct{Resource: "repository", ResourceRe: regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{1,255}$`)},
		read:          []string{"ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:DescribeImages", "ecr:ListImages", "ecr:BatchCheckLayerAvailability"},
		edit:          []string{"ecr:PutImage", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart", "ecr:CompleteLayerUpload"},
		// GetAuthorizationToken is how docker logs in to any repository.
		readAll: []string{"ecr:GetAuthorizationToken", "ecr:DescribeRepositories"},
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":ecr:" + r + ":" + a + ":repository/" + res}
		},
	},
	// amplify: one app, its branches, deployments and domains; creating
	// an app or listing them takes a part on every app. The editor role
	// has no IAM, so no call here can pass a service role: manual deploys
	// only.
	"amplify": {
		NarrowProduct: NarrowProduct{Resource: "app id", ResourceRe: regexp.MustCompile(`^d[a-z0-9]{1,19}$`)},
		read:          []string{"amplify:GetApp", "amplify:GetBranch", "amplify:GetDomainAssociation", "amplify:GetJob", "amplify:ListBranches", "amplify:ListDomainAssociations", "amplify:ListJobs", "amplify:ListTagsForResource"},
		edit:          []string{"amplify:CreateBranch", "amplify:UpdateBranch", "amplify:DeleteBranch", "amplify:CreateDeployment", "amplify:StartDeployment", "amplify:StopJob", "amplify:CreateDomainAssociation", "amplify:UpdateDomainAssociation", "amplify:DeleteDomainAssociation", "amplify:UpdateApp", "amplify:DeleteApp", "amplify:TagResource", "amplify:UntagResource"},
		readAll:       []string{"amplify:ListApps"},
		editAll:       []string{"amplify:CreateApp"},
		// CreateDomainAssociation lists the account's Route 53 zones with
		// the caller's credentials (CloudTrail, invokedBy
		// amplify.amazonaws.com, 2026-12-07).
		viaService: []string{"route53:ListHostedZones"},
		regional:   true,
		arns: func(p, r, a, res string) []string {
			// IAM's * matches "/", so apps/* holds branches, jobs and
			// domains too.
			if res == "" {
				return []string{"arn:" + p + ":amplify:" + r + ":" + a + ":apps/*"}
			}
			app := "arn:" + p + ":amplify:" + r + ":" + a + ":apps/" + res
			return []string{app, app + "/*"}
		},
	},
	"cloudwatch": {
		read: []string{"cloudwatch:GetMetricData", "cloudwatch:GetMetricStatistics", "cloudwatch:ListMetrics", "cloudwatch:DescribeAlarms", "cloudwatch:GetDashboard", "cloudwatch:ListDashboards"},
		edit: []string{"cloudwatch:PutMetricData", "cloudwatch:PutMetricAlarm", "cloudwatch:DeleteAlarms", "cloudwatch:PutDashboard"},
		arns: func(string, string, string, string) []string { return []string{"*"} },
	},
}

// awsNarrowProducts are awsProducts as a definition's Products.
func awsNarrowProducts() map[string]NarrowProduct {
	out := map[string]NarrowProduct{}
	for n, p := range awsProducts {
		out[n] = p.NarrowProduct
	}
	return out
}

// AWSSessionPolicyMax is the plaintext a session policy may hold (STS's
// AssumeRoleWithWebIdentity reference, 2026-12-02).
const AWSSessionPolicyMax = 2048

type awsStatement struct {
	Effect    string                         `json:"Effect"`
	Action    []string                       `json:"Action"`
	Resource  []string                       `json:"Resource"`
	Condition map[string]map[string][]string `json:"Condition,omitempty"`
}

// AWSSessionPolicy is the session policy of needs for a role of account
// in partition, in region: one statement per part, plus the list calls
// a part with no resource gets on "*". ok is false past
// AWSSessionPolicyMax or for a product the catalog lacks.
func AWSSessionPolicy(needs []Need, partition, region, account string) (string, bool) {
	var st []awsStatement
	var via []string
	for _, n := range needs {
		p, known := awsProducts[n.Product]
		if !known {
			return "", false
		}
		if n.Product == "s3" {
			st = append(st, awsS3Statements(partition, n)...)
			continue
		}
		acts := append([]string{}, p.read...)
		all := append([]string{}, p.readAll...)
		if n.Access == "edit" {
			acts = append(acts, p.edit...)
			all = append(all, p.editAll...)
		}
		st = append(st, awsStatement{Effect: "Allow", Action: acts, Resource: p.arns(partition, region, account, n.Resource)})
		if n.Access == "edit" {
			for _, a := range p.viaService {
				if !slices.Contains(via, a) {
					via = append(via, a)
				}
			}
		}
		if n.Resource == "" && len(all) > 0 {
			wild := awsStatement{Effect: "Allow", Action: all, Resource: []string{"*"}}
			if p.regional {
				wild.Condition = map[string]map[string][]string{"StringEquals": {"aws:RequestedRegion": {region}}}
			}
			st = append(st, wild)
		}
	}
	if len(via) > 0 {
		st = append(st, awsStatement{Effect: "Allow", Action: via, Resource: []string{"*"}, Condition: map[string]map[string][]string{"Bool": {"aws:ViaAWSService": {"true"}}}})
	}
	b, err := json.Marshal(map[string]any{"Version": "2012-10-17", "Statement": st})
	if err != nil || len(b) > AWSSessionPolicyMax {
		return "", false
	}
	return string(b), true
}

// awsS3Statements: GetBucketLocation on the bucket; ListBucket on it,
// bound to the prefix when the part names one; object reads (and writes)
// under the prefix; ListAllMyBuckets only for a part on every bucket.
func awsS3Statements(partition string, n Need) []awsStatement {
	bucket, prefix, _ := strings.Cut(n.Resource, "/")
	if bucket == "" {
		bucket = "*"
	}
	b := "arn:" + partition + ":s3:::" + bucket
	objects := []string{"s3:GetObject", "s3:GetObjectVersion"}
	if n.Access == "edit" {
		objects = append(objects, "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload")
	}
	list := awsStatement{Effect: "Allow", Action: []string{"s3:ListBucket"}, Resource: []string{b}}
	if prefix != "" {
		list.Condition = map[string]map[string][]string{"StringLike": {"s3:prefix": {prefix + "*"}}}
	}
	out := []awsStatement{
		{Effect: "Allow", Action: []string{"s3:GetBucketLocation"}, Resource: []string{b}},
		list,
		{Effect: "Allow", Action: objects, Resource: []string{b + "/" + prefix + "*"}},
	}
	if n.Resource == "" {
		out = append(out, awsStatement{Effect: "Allow", Action: []string{"s3:ListAllMyBuckets"}, Resource: []string{"*"}})
	}
	return out
}

// awsFits reports whether needs' policy fits for any role: checked with
// the longest partition and region and a full account id, so a scope that
// passes here fits at every grant.
func awsFits(needs []Need) bool {
	_, ok := AWSSessionPolicy(needs, "aws-iso-b", "us-isof-south-1", "123456789012")
	return ok
}

// awsBase is the preset a narrow AWS scope rides on: the viewer role for
// reads, the editor role once a part edits.
func awsBase(needs []Need) string {
	for _, n := range needs {
		if n.Access == "edit" {
			return "editor"
		}
	}
	return "viewer"
}

// AWSConfigFile is an AWS grant's non-secret config file: sets the
// region and path-style S3 addressing so requests go cleanly through
// AWS_ENDPOINT_URL (DECISIONS I-1936). AWSCredentialsFile is kept only
// for legacy guest compatibility.
const (
	AWSConfigFile      = "config"
	AWSCredentialsFile = "credentials.json"
)

// AWSConfig is the non-secret AWS config file for a relayed AWS grant.
// request_checksum_calculation = when_required avoids aws-chunked
// streaming checksums that AWS SDKs (v2 / botocore 1.36+) add by default
// on S3 uploads, which otherwise require re-signing chunk trailers.
func AWSConfig(region string) []byte {
	return []byte("[default]\nregion = " + region + "\nrequest_checksum_calculation = when_required\nresponse_checksum_validation = when_required\ns3 =\n    addressing_style = path\n")
}

// AWSRoleParts is a role ARN's partition and account.
func AWSRoleParts(roleArn string) (partition, account string, ok bool) {
	f := strings.Split(roleArn, ":")
	if len(f) < 6 || f[0] != "arn" || f[2] != "iam" || len(f[4]) != 12 {
		return "", "", false
	}
	return f[1], f[4], true
}
