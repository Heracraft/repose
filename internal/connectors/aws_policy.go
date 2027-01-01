package connectors

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// AWS narrow scopes (DECISIONS I-1914, I-2337): an AWS grant may name
// products, read or edit, each on every resource of its kind or on one,
// which repose turns into a compact session policy on
// AssumeRoleWithWebIdentity. AWS gives the credentials what both the role
// and the policy allow, so the role stays the ceiling: viewer
// (ReadOnlyAccess) for reads, editor (PowerUserAccess) once any part edits.
//
// Services excluded by PowerUserAccess (iam, organizations, account) are
// read-only and marked viewerOnly: they ride on viewer and cannot be mixed
// with edit parts in a single session.

// awsProduct is one product of an AWS narrow scope: its actions on one
// resource (or every one), and the list/create calls AWS allows only on "*",
// which a part gets only when it names no resource.
type awsProduct struct {
	NarrowProduct
	read, edit       []string
	readAll, editAll []string
	// viaService are calls on "*" an edit part needs whatever resource it
	// names, which the service makes with the caller's own credentials
	// (forward access sessions): allowed only when an AWS service calls.
	viaService []string
	// regional binds "*" statements to the grant's region so a part cannot
	// reach resources outside its region.
	regional bool
	// viewerOnly marks read-only services that PowerUserAccess excludes
	// (iam, organizations, account): they work under viewer (ReadOnlyAccess)
	// and cannot be combined with edit parts riding on editor.
	viewerOnly bool
	// arns are the resources a part reaches: res "" is every one.
	arns func(partition, region, account, res string) []string
}

var (
	awsReadOnly  = []string{"read"}
	awsStarARNs  = func(string, string, string, string) []string { return []string{"*"} }
	awsUUIDRe    = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	awsS3Bucket  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9](/[A-Za-z0-9_.+=@-][A-Za-z0-9_.+/=@-]{0,199})?$`)
	awsS3Name    = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	awsSSMParam  = regexp.MustCompile(`^/?[A-Za-z0-9_.-][A-Za-z0-9_./-]{0,254}$`)
	awsSecretRe  = regexp.MustCompile(`^[A-Za-z0-9/_+=.@-]{1,512}$`)
	awsZoneIDRe  = regexp.MustCompile(`^Z[A-Z0-9]{1,31}$`)
	awsDistIDRe  = regexp.MustCompile(`^E[A-Z0-9]{8,30}$`)
	awsStackRe   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,127}$`)
	awsEFSRe     = regexp.MustCompile(`^fs-[0-9a-f]{8,17}$`)
	awsRDSNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	awsOSDomRe   = regexp.MustCompile(`^[a-z][a-z0-9-]{2,27}$`)
)

func awsS3ResourceCovers(have, want string) bool {
	hb, hp, _ := strings.Cut(have, "/")
	wb, wp, _ := strings.Cut(want, "/")
	if hb != wb {
		return false
	}
	if hp == "" {
		return true
	}
	if wp == "" {
		return false
	}
	if strings.HasSuffix(hp, "/") {
		return strings.HasPrefix(wp, hp)
	}
	return hp == wp || strings.HasPrefix(wp, hp+"/")
}

func awsSSMResourceCovers(have, want string) bool {
	h := strings.Trim(have, "/")
	w := strings.Trim(want, "/")
	if h == "" || w == "" {
		return false
	}
	return h == w || strings.HasPrefix(w, h+"/")
}

var awsProducts = map[string]awsProduct{
	// --- Compute & Containers ---
	"ec2": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"ec2:Describe*", "ec2:Get*", "ec2:List*"},
		edit:          []string{"ec2:*Instances", "ec2:ModifyInstance*", "ec2:*SecurityGroup*", "ec2:*Tags", "ec2:*Volume*", "ec2:CreateSnapshot", "ec2:DeleteSnapshot", "ec2:CopySnapshot", "ec2:*Address*", "ec2:*KeyPair"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"ecs": {
		NarrowProduct: NarrowProduct{Resource: "cluster", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`), SensitiveRead: true},
		read:          []string{"ecs:Describe*", "ecs:List*"},
		edit:          []string{"ecs:CreateService", "ecs:UpdateService", "ecs:DeleteService", "ecs:StopTask", "ecs:TagResource", "ecs:UntagResource"},
		readAll:       []string{"ecs:ListClusters", "ecs:ListTaskDefinitions", "ecs:DescribeTaskDefinition", "ecs:ListTaskDefinitionFamilies"},
		editAll:       []string{"ecs:CreateCluster", "ecs:RunTask", "ecs:StartTask", "ecs:RegisterTaskDefinition", "ecs:DeregisterTaskDefinition"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":ecs:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":ecs:" + r + ":" + a + ":"
			return []string{base + "cluster/" + res, base + "service/" + res + "/*", base + "task/" + res + "/*"}
		},
	},
	"eks": {
		NarrowProduct: NarrowProduct{Resource: "cluster", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)},
		read:          []string{"eks:Describe*", "eks:List*"},
		edit:          []string{"eks:AccessKubernetesApi", "eks:Update*", "eks:CreateNodegroup", "eks:DeleteNodegroup", "eks:CreateAddon", "eks:DeleteAddon", "eks:CreateFargateProfile", "eks:DeleteFargateProfile", "eks:TagResource", "eks:UntagResource"},
		readAll:       []string{"eks:ListClusters", "eks:DescribeAddonVersions"},
		editAll:       []string{"eks:CreateCluster"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":eks:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":eks:" + r + ":" + a + ":"
			return []string{base + "cluster/" + res, base + "nodegroup/" + res + "/*", base + "addon/" + res + "/*", base + "fargateprofile/" + res + "/*"}
		},
	},
	"ecr": {
		NarrowProduct: NarrowProduct{Resource: "repository", ResourceRe: regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{1,255}$`)},
		read:          []string{"ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:DescribeImages", "ecr:ListImages", "ecr:BatchCheckLayerAvailability"},
		edit:          []string{"ecr:PutImage", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart", "ecr:CompleteLayerUpload"},
		// GetAuthorizationToken is how docker logs in to any repository.
		readAll:  []string{"ecr:GetAuthorizationToken", "ecr:DescribeRepositories"},
		editAll:  []string{"ecr:CreateRepository"},
		regional: true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":ecr:" + r + ":" + a + ":repository/" + res}
		},
	},
	"lambda": {
		NarrowProduct: NarrowProduct{Resource: "function", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`), SensitiveRead: true},
		read:          []string{"lambda:GetFunction", "lambda:GetFunctionConfiguration", "lambda:ListVersionsByFunction", "lambda:ListAliases", "lambda:GetAlias", "lambda:GetPolicy"},
		edit:          []string{"lambda:UpdateFunctionCode", "lambda:UpdateFunctionConfiguration", "lambda:PublishVersion", "lambda:CreateAlias", "lambda:UpdateAlias", "lambda:InvokeFunction"},
		readAll:       []string{"lambda:ListFunctions"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":lambda:" + r + ":" + a + ":function:*"}
			}
			f := "arn:" + p + ":lambda:" + r + ":" + a + ":function:" + res
			return []string{f, f + ":*"}
		},
	},
	"autoscaling": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"autoscaling:Describe*"},
		edit:          []string{"autoscaling:SetDesiredCapacity", "autoscaling:UpdateAutoScalingGroup", "autoscaling:StartInstanceRefresh", "autoscaling:CancelInstanceRefresh", "autoscaling:PutScalingPolicy", "autoscaling:CreateOrUpdateTags", "autoscaling:DeleteTags"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"batch": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"batch:Describe*", "batch:List*"},
		edit:          []string{"batch:SubmitJob", "batch:CancelJob", "batch:TerminateJob", "batch:RegisterJobDefinition", "batch:DeregisterJobDefinition", "batch:UpdateJobQueue", "batch:UpdateComputeEnvironment", "batch:TagResource", "batch:UntagResource"},
		regional:      true,
		arns:          awsStarARNs,
	},

	// --- Storage ---
	"s3": {
		NarrowProduct: NarrowProduct{
			Resource:       "bucket[/prefix]",
			ResourceRe:     awsS3Bucket,
			ResourceCovers: awsS3ResourceCovers,
			SensitiveRead:  true,
		},
		// s3 is built by awsS3Statements: bucket and object actions take
		// different resources, and a prefix bounds what ListBucket shows.
	},
	// s3config: a bucket's configuration, apart from its objects (DECISIONS
	// I-2628). It is its own product so that a grant on objects never
	// changes what a bucket does with them, and a grant to change a
	// lifecycle rule never reads an object. The resource is a whole bucket:
	// configuration has no prefix.
	//
	// read is what a refresh of the bucket reads (terraform-provider-aws
	// v6.75.0, internal/service/s3): the two wildcards match bucket
	// configuration reads only, listed action by action in
	// TestAWSS3ConfigWildcards. HeadBucket is s3:ListBucket, which also lists
	// object names, and GetBucketPolicy names who else reaches the bucket, so
	// the product is SensitiveRead.
	//
	// edit is an explicit list of what cannot give anyone access to the
	// data or send it elsewhere: lifecycle, versioning and tags. A lifecycle
	// rule can expire every object, so edit is as destructive as s3:edit. No
	// narrow scope holds the bucket policy, ACL, public access block,
	// ownership controls, website, default encryption, CORS, replication,
	// logging, notification, inventory, analytics, Object Lock or ABAC writes
	// (TestAWSNoNarrowScopeExposesABucket). s3:PutBucketTagging is refused by
	// S3 on a bucket whose tags decide access (ABAC), where tags go through
	// s3:TagResource, which is not here.
	"s3config": {
		NarrowProduct: NarrowProduct{Resource: "bucket", ResourceRe: awsS3Name, SensitiveRead: true},
		read:          []string{"s3:GetBucket*", "s3:Get*Configuration", "s3:ListBucket", "s3:ListTagsForResource"},
		edit:          []string{"s3:PutLifecycleConfiguration", "s3:PutBucketVersioning", "s3:PutBucketTagging"},
		readAll:       []string{"s3:ListAllMyBuckets"},
		arns: func(p, _, _, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":s3:::" + res}
		},
	},
	"efs": {
		NarrowProduct: NarrowProduct{Resource: "file system", ResourceRe: awsEFSRe},
		read:          []string{"elasticfilesystem:Describe*", "elasticfilesystem:ListTagsForResource"},
		edit:          []string{"elasticfilesystem:UpdateFileSystem", "elasticfilesystem:PutLifecycleConfiguration", "elasticfilesystem:PutBackupPolicy", "elasticfilesystem:CreateAccessPoint", "elasticfilesystem:TagResource", "elasticfilesystem:UntagResource"},
		editAll:       []string{"elasticfilesystem:CreateFileSystem", "elasticfilesystem:CreateMountTarget", "elasticfilesystem:DeleteMountTarget", "elasticfilesystem:DeleteAccessPoint"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":elasticfilesystem:" + r + ":" + a + ":file-system/" + res}
		},
	},
	"backup": {
		NarrowProduct: NarrowProduct{Resource: "vault", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{2,50}$`)},
		read:          []string{"backup:Describe*", "backup:Get*", "backup:List*"},
		edit:          []string{"backup:StartBackupJob", "backup:StopBackupJob", "backup:PutBackupVaultNotifications", "backup:TagResource", "backup:UntagResource"},
		readAll:       []string{"backup:ListBackupVaults", "backup:ListBackupPlans", "backup:ListBackupJobs", "backup:ListRestoreJobs"},
		editAll:       []string{"backup:CreateBackupVault", "backup:CreateBackupPlan", "backup:UpdateBackupPlan"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":backup:" + r + ":" + a + ":backup-vault:" + res}
		},
	},

	// --- Databases & Analytics ---
	"dynamodb": {
		NarrowProduct: NarrowProduct{Resource: "table", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`), SensitiveRead: true},
		read:          []string{"dynamodb:GetItem", "dynamodb:BatchGetItem", "dynamodb:Query", "dynamodb:Scan", "dynamodb:DescribeTable", "dynamodb:ConditionCheckItem"},
		edit:          []string{"dynamodb:PutItem", "dynamodb:UpdateItem", "dynamodb:DeleteItem", "dynamodb:BatchWriteItem"},
		readAll:       []string{"dynamodb:ListTables"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":dynamodb:" + r + ":" + a + ":table/*"}
			}
			t := "arn:" + p + ":dynamodb:" + r + ":" + a + ":table/" + res
			return []string{t, t + "/index/*"}
		},
	},
	"rds": {
		NarrowProduct: NarrowProduct{Resource: "db", ResourceRe: awsRDSNameRe},
		read:          []string{"rds:Describe*", "rds:ListTagsForResource"},
		edit:          []string{"rds:StartDB*", "rds:StopDB*", "rds:RebootDB*", "rds:ModifyDBInstance", "rds:ModifyDBCluster", "rds:CreateDB*Snapshot", "rds:AddTagsToResource", "rds:RemoveTagsFromResource"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"*"}
			}
			base := "arn:" + p + ":rds:" + r + ":" + a + ":"
			return []string{base + "db:" + res, base + "cluster:" + res, base + "snapshot:" + res, base + "snapshot:" + res + "-*", base + "cluster-snapshot:" + res, base + "cluster-snapshot:" + res + "-*"}
		},
	},
	"elasticache": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"elasticache:Describe*", "elasticache:List*"},
		edit:          []string{"elasticache:Create*", "elasticache:Modify*", "elasticache:Reboot*", "elasticache:AddTagsToResource", "elasticache:RemoveTagsFromResource"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"opensearch": {
		NarrowProduct: NarrowProduct{Resource: "domain", ResourceRe: awsOSDomRe, SensitiveRead: true},
		read:          []string{"es:Describe*", "es:Get*", "es:ListTags", "es:ESHttpGet", "es:ESHttpHead"},
		edit:          []string{"es:UpdateDomainConfig", "es:ESHttpPost", "es:ESHttpPut", "es:ESHttpDelete", "es:AddTags", "es:RemoveTags"},
		readAll:       []string{"es:ListDomainNames", "es:ListVersions"},
		editAll:       []string{"es:CreateDomain"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":es:" + r + ":" + a + ":domain/*"}
			}
			d := "arn:" + p + ":es:" + r + ":" + a + ":domain/" + res
			return []string{d, d + "/*"}
		},
	},
	"athena": {
		NarrowProduct: NarrowProduct{Resource: "workgroup", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`), SensitiveRead: true},
		read: []string{
			"athena:GetWorkGroup", "athena:GetQueryExecution", "athena:GetQueryResults",
			"athena:GetQueryResultsStream", "athena:GetNamedQuery", "athena:GetPreparedStatement",
			"athena:GetDatabase", "athena:GetTableMetadata", "athena:GetDataCatalog",
			"athena:BatchGetNamedQuery", "athena:BatchGetQueryExecution",
			"athena:ListQueryExecutions", "athena:ListNamedQueries", "athena:ListPreparedStatements",
			"athena:ListTagsForResource",
		},
		edit:     []string{"athena:StartQueryExecution", "athena:StopQueryExecution", "athena:CreateNamedQuery", "athena:DeleteNamedQuery", "athena:UpdateWorkGroup", "athena:TagResource", "athena:UntagResource"},
		readAll:  []string{"athena:ListWorkGroups", "athena:ListDataCatalogs", "athena:ListDatabases", "athena:ListTableMetadata"},
		regional: true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":athena:" + r + ":" + a + ":workgroup/" + res}
		},
	},
	"glue": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read: []string{
			"glue:GetDatabase", "glue:GetDatabases", "glue:GetTable", "glue:GetTables",
			"glue:GetPartition", "glue:GetPartitions", "glue:GetTableVersion", "glue:GetTableVersions",
			"glue:GetJob", "glue:GetJobs", "glue:GetJobRun", "glue:GetJobRuns",
			"glue:GetCrawler", "glue:GetCrawlers", "glue:GetCrawlerMetrics",
			"glue:GetTrigger", "glue:GetTriggers", "glue:GetWorkflow", "glue:GetWorkflowRun",
			"glue:GetTags", "glue:ListJobs", "glue:ListCrawlers", "glue:ListTriggers", "glue:ListWorkflows",
		},
		edit:     []string{"glue:Create*", "glue:Update*", "glue:StartJobRun", "glue:BatchStopJobRun", "glue:StartCrawler", "glue:StopCrawler", "glue:TagResource", "glue:UntagResource"},
		regional: true,
		arns:     awsStarARNs,
	},

	// --- Networking, DNS & Edge ---
	"elb": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"elasticloadbalancing:Describe*"},
		edit:          []string{"elasticloadbalancing:Create*", "elasticloadbalancing:Modify*", "elasticloadbalancing:RegisterTargets", "elasticloadbalancing:DeregisterTargets", "elasticloadbalancing:Set*", "elasticloadbalancing:AddTags", "elasticloadbalancing:RemoveTags"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"route53": {
		NarrowProduct: NarrowProduct{Resource: "hosted zone id", ResourceRe: awsZoneIDRe},
		read:          []string{"route53:GetHostedZone", "route53:ListResourceRecordSets", "route53:ListTagsForResource", "route53:TestDNSAnswer"},
		edit:          []string{"route53:ChangeResourceRecordSets", "route53:UpdateHostedZoneComment", "route53:ChangeTagsForResource"},
		readAll:       []string{"route53:ListHostedZones*", "route53:GetChange", "route53:ListHealthChecks", "route53:GetHealthCheck*"},
		editAll:       []string{"route53:CreateHostedZone", "route53:CreateHealthCheck", "route53:UpdateHealthCheck"},
		arns: func(p, _, _, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":route53:::hostedzone/" + res}
		},
	},
	"cloudfront": {
		NarrowProduct: NarrowProduct{Resource: "distribution id", ResourceRe: awsDistIDRe},
		read:          []string{"cloudfront:GetDistribution*", "cloudfront:GetInvalidation", "cloudfront:ListInvalidations", "cloudfront:ListTagsForResource"},
		edit:          []string{"cloudfront:CreateInvalidation", "cloudfront:UpdateDistribution", "cloudfront:TagResource", "cloudfront:UntagResource"},
		readAll:       []string{"cloudfront:ListDistributions*", "cloudfront:ListCachePolicies", "cloudfront:ListOriginRequestPolicies", "cloudfront:GetCachePolicy*", "cloudfront:GetOriginRequestPolicy*"},
		editAll:       []string{"cloudfront:CreateDistribution*"},
		arns: func(p, _, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":cloudfront::" + a + ":distribution/" + res}
		},
	},
	"apigateway": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true, SensitiveRead: true},
		read:          []string{"apigateway:GET"},
		edit:          []string{"apigateway:POST", "apigateway:PUT", "apigateway:PATCH", "apigateway:DELETE"},
		arns: func(p, _, _, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":apigateway:" + res + "::/*"}
		},
	},
	"acm": {
		NarrowProduct: NarrowProduct{Resource: "certificate id", ResourceRe: awsUUIDRe, Fold: true},
		read:          []string{"acm:DescribeCertificate", "acm:GetCertificate", "acm:ListTagsForCertificate"},
		edit:          []string{"acm:AddTagsToCertificate", "acm:RemoveTagsFromCertificate", "acm:UpdateCertificateOptions", "acm:RenewCertificate", "acm:DeleteCertificate"},
		readAll:       []string{"acm:ListCertificates"},
		editAll:       []string{"acm:RequestCertificate", "acm:ImportCertificate"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":acm:" + r + ":" + a + ":certificate/" + res}
		},
	},
	"waf": {
		// WAFv2 serves both regional and CloudFront (us-east-1) scopes, so
		// omit aws:RequestedRegion.
		read: []string{
			"wafv2:GetWebACL", "wafv2:GetWebACLForResource", "wafv2:GetRuleGroup",
			"wafv2:GetIPSet", "wafv2:GetRegexPatternSet", "wafv2:GetLoggingConfiguration",
			"wafv2:GetSampledRequests", "wafv2:GetRateBasedStatementManagedKeys",
			"wafv2:List*", "wafv2:Describe*", "wafv2:CheckCapacity",
		},
		edit: []string{
			"wafv2:CreateWebACL", "wafv2:CreateRuleGroup", "wafv2:CreateIPSet", "wafv2:CreateRegexPatternSet",
			"wafv2:Update*", "wafv2:AssociateWebACL", "wafv2:DisassociateWebACL",
			"wafv2:PutLoggingConfiguration", "wafv2:TagResource", "wafv2:UntagResource",
		},
		arns: awsStarARNs,
	},

	// --- Messaging, Events & Workflow ---
	"sqs": {
		NarrowProduct: NarrowProduct{Resource: "queue", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}(\.fifo)?$`), SensitiveRead: true},
		read:          []string{"sqs:GetQueueAttributes", "sqs:GetQueueUrl", "sqs:ReceiveMessage", "sqs:ListQueueTags"},
		edit:          []string{"sqs:SendMessage", "sqs:DeleteMessage", "sqs:ChangeMessageVisibility", "sqs:PurgeQueue"},
		readAll:       []string{"sqs:ListQueues"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":sqs:" + r + ":" + a + ":" + res}
		},
	},
	"sns": {
		NarrowProduct: NarrowProduct{Resource: "topic", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}(\.fifo)?$`)},
		read:          []string{"sns:GetTopicAttributes", "sns:ListSubscriptionsByTopic", "sns:ListTagsForResource"},
		edit:          []string{"sns:Publish", "sns:Subscribe", "sns:Unsubscribe", "sns:TagResource", "sns:UntagResource"},
		readAll:       []string{"sns:ListTopics", "sns:ListSubscriptions", "sns:GetSubscriptionAttributes"},
		editAll:       []string{"sns:CreateTopic"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":sns:" + r + ":" + a + ":" + res}
		},
	},
	"events": {
		NarrowProduct: NarrowProduct{Resource: "bus", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9._/-]{1,256}$`)},
		read:          []string{"events:Describe*", "events:List*", "events:TestEventPattern"},
		edit:          []string{"events:PutEvents", "events:PutRule", "events:PutTargets", "events:RemoveTargets", "events:EnableRule", "events:DisableRule", "events:DeleteRule", "events:TagResource", "events:UntagResource"},
		readAll:       []string{"events:ListEventBuses", "events:ListRules", "events:ListArchives", "events:ListConnections", "events:ListApiDestinations"},
		editAll:       []string{"events:CreateEventBus"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":events:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":events:" + r + ":" + a + ":"
			if res == "default" {
				return []string{base + "event-bus/default", base + "rule/*"}
			}
			return []string{base + "event-bus/" + res, base + "rule/" + res + "/*"}
		},
	},
	"scheduler": {
		NarrowProduct: NarrowProduct{Resource: "group", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)},
		read:          []string{"scheduler:GetSchedule", "scheduler:GetScheduleGroup", "scheduler:ListTagsForResource"},
		edit:          []string{"scheduler:CreateSchedule", "scheduler:UpdateSchedule", "scheduler:DeleteSchedule", "scheduler:TagResource", "scheduler:UntagResource"},
		readAll:       []string{"scheduler:ListSchedules", "scheduler:ListScheduleGroups"},
		editAll:       []string{"scheduler:CreateScheduleGroup"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":scheduler:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":scheduler:" + r + ":" + a + ":"
			return []string{base + "schedule-group/" + res, base + "schedule/" + res + "/*"}
		},
	},
	"stepfunctions": {
		NarrowProduct: NarrowProduct{Resource: "state machine", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`), SensitiveRead: true},
		read:          []string{"states:DescribeStateMachine", "states:ListExecutions", "states:DescribeExecution", "states:GetExecutionHistory", "states:ListTagsForResource"},
		edit:          []string{"states:StartExecution", "states:StopExecution", "states:UpdateStateMachine", "states:TagResource", "states:UntagResource"},
		readAll:       []string{"states:ListStateMachines", "states:ListActivities"},
		editAll:       []string{"states:CreateStateMachine"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":states:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":states:" + r + ":" + a + ":"
			return []string{base + "stateMachine:" + res, base + "execution:" + res + ":*"}
		},
	},
	"ses": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"ses:Get*", "ses:List*", "ses:Describe*"},
		edit:          []string{"ses:SendEmail", "ses:SendRawEmail", "ses:SendTemplatedEmail", "ses:SendBulkEmail", "ses:CreateEmailTemplate", "ses:UpdateEmailTemplate", "ses:CreateEmailIdentity", "ses:TagResource", "ses:UntagResource"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"kinesis": {
		NarrowProduct: NarrowProduct{Resource: "stream", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`), SensitiveRead: true},
		read:          []string{"kinesis:Describe*", "kinesis:Get*", "kinesis:ListShards", "kinesis:ListTagsForStream"},
		edit:          []string{"kinesis:PutRecord", "kinesis:PutRecords", "kinesis:UpdateShardCount", "kinesis:AddTagsToStream", "kinesis:RemoveTagsFromStream"},
		readAll:       []string{"kinesis:ListStreams"},
		editAll:       []string{"kinesis:CreateStream"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":kinesis:" + r + ":" + a + ":stream/" + res}
		},
	},

	// --- Observability ---
	"logs": {
		NarrowProduct: NarrowProduct{Resource: "log group", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_./#-]{1,512}$`)},
		read:          []string{"logs:DescribeLogStreams", "logs:GetLogEvents", "logs:FilterLogEvents", "logs:StartQuery"},
		edit:          []string{"logs:CreateLogStream", "logs:PutLogEvents", "logs:PutRetentionPolicy"},
		readAll:       []string{"logs:DescribeLogGroups", "logs:GetQueryResults", "logs:StopQuery"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":logs:" + r + ":" + a + ":log-group:*"}
			}
			g := "arn:" + p + ":logs:" + r + ":" + a + ":log-group:" + res
			return []string{g, g + ":*"}
		},
	},
	"cloudwatch": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"cloudwatch:GetMetricData", "cloudwatch:GetMetricStatistics", "cloudwatch:ListMetrics", "cloudwatch:DescribeAlarms", "cloudwatch:GetDashboard", "cloudwatch:ListDashboards"},
		edit:          []string{"cloudwatch:PutMetricData", "cloudwatch:PutMetricAlarm", "cloudwatch:DeleteAlarms", "cloudwatch:PutDashboard"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"xray": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"xray:Get*", "xray:BatchGetTraces", "xray:List*"},
		edit:          []string{"xray:PutTraceSegments", "xray:PutTelemetryRecords", "xray:CreateSamplingRule", "xray:UpdateSamplingRule", "xray:CreateGroup", "xray:UpdateGroup", "xray:TagResource", "xray:UntagResource"},
		regional:      true,
		arns:          awsStarARNs,
	},

	// --- Security, Secrets & Config ---
	// secretsmanager: read inspects metadata only (matching ReadOnlyAccess);
	// edit adds GetSecretValue and updates (riding on PowerUserAccess) and
	// omits DeleteSecret.
	"secretsmanager": {
		NarrowProduct: NarrowProduct{Resource: "secret", ResourceRe: awsSecretRe},
		read:          []string{"secretsmanager:DescribeSecret", "secretsmanager:ListSecretVersionIds", "secretsmanager:GetResourcePolicy"},
		edit:          []string{"secretsmanager:GetSecretValue", "secretsmanager:PutSecretValue", "secretsmanager:UpdateSecret", "secretsmanager:RestoreSecret", "secretsmanager:TagResource", "secretsmanager:UntagResource"},
		readAll:       []string{"secretsmanager:ListSecrets"},
		editAll:       []string{"secretsmanager:CreateSecret"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":secretsmanager:" + r + ":" + a + ":secret:*"}
			}
			// Secrets Manager appends a 6-character random suffix to secret ARNs;
			// matching -?????? prevents prefix confusion across sibling names.
			return []string{"arn:" + p + ":secretsmanager:" + r + ":" + a + ":secret:" + res + "-??????"}
		},
	},
	// ssm: Parameter Store only (never ssm:SendCommand or ssm:StartSession).
	// SensitiveRead: GetParameter* reads parameter values (often secrets/config).
	"ssm": {
		NarrowProduct: NarrowProduct{
			Resource:       "parameter",
			ResourceRe:     awsSSMParam,
			ResourceCovers: awsSSMResourceCovers,
			SensitiveRead:  true,
		},
		read:     []string{"ssm:GetParameter", "ssm:GetParameters", "ssm:GetParametersByPath", "ssm:ListTagsForResource"},
		edit:     []string{"ssm:PutParameter", "ssm:DeleteParameter", "ssm:DeleteParameters", "ssm:AddTagsToResource", "ssm:RemoveTagsFromResource"},
		readAll:  []string{"ssm:DescribeParameters"},
		regional: true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":ssm:" + r + ":" + a + ":parameter/*"}
			}
			trimmed := strings.Trim(res, "/")
			if trimmed == "" {
				return []string{"arn:" + p + ":ssm:" + r + ":" + a + ":parameter/*"}
			}
			base := "arn:" + p + ":ssm:" + r + ":" + a + ":parameter/" + trimmed
			return []string{base, base + "/*"}
		},
	},
	// kms: read inspects key metadata (matching ReadOnlyAccess); edit allows
	// cryptographic operations and rotation, omitting ScheduleKeyDeletion and
	// PutKeyPolicy.
	"kms": {
		NarrowProduct: NarrowProduct{Resource: "key id", ResourceRe: awsUUIDRe, Fold: true},
		read:          []string{"kms:DescribeKey", "kms:GetKeyPolicy", "kms:GetKeyRotationStatus", "kms:ListKeyPolicies", "kms:ListResourceTags", "kms:ListGrants"},
		edit:          []string{"kms:Decrypt", "kms:Encrypt", "kms:GenerateDataKey*", "kms:ReEncrypt*", "kms:Sign", "kms:Verify", "kms:EnableKeyRotation", "kms:DisableKeyRotation", "kms:TagResource", "kms:UntagResource"},
		readAll:       []string{"kms:ListKeys", "kms:ListAliases"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":kms:" + r + ":" + a + ":key/" + res}
		},
	},
	"iam": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"iam:Get*", "iam:List*", "iam:Generate*", "iam:Simulate*"},
		viewerOnly:    true,
		arns:          awsStarARNs,
	},
	"accessanalyzer": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly, Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"access-analyzer:Get*", "access-analyzer:List*"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"organizations": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"organizations:Describe*", "organizations:List*"},
		viewerOnly:    true,
		arns:          awsStarARNs,
	},
	"account": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"account:Get*", "account:List*"},
		viewerOnly:    true,
		arns:          awsStarARNs,
	},

	// --- IaC & DevOps ---
	// amplify: one app, its branches, deployments and domains; creating
	// an app or listing them takes a part on every app. The editor role
	// has no IAM, so no call here can pass a service role: manual deploys
	// only.
	"amplify": {
		NarrowProduct: NarrowProduct{Resource: "app id", ResourceRe: regexp.MustCompile(`^d[a-z0-9]{1,19}$`), SensitiveRead: true},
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
	"cloudformation": {
		NarrowProduct: NarrowProduct{Resource: "stack", ResourceRe: awsStackRe},
		read:          []string{"cloudformation:Describe*", "cloudformation:GetTemplate*", "cloudformation:ListStackResources", "cloudformation:ListChangeSets"},
		edit:          []string{"cloudformation:CreateStack", "cloudformation:UpdateStack", "cloudformation:DeleteStack", "cloudformation:CreateChangeSet", "cloudformation:ExecuteChangeSet", "cloudformation:DeleteChangeSet", "cloudformation:CancelUpdateStack"},
		readAll:       []string{"cloudformation:ListStacks", "cloudformation:ListExports", "cloudformation:ValidateTemplate"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":cloudformation:" + r + ":" + a + ":stack/*"}
			}
			return []string{"arn:" + p + ":cloudformation:" + r + ":" + a + ":stack/" + res + "/*"}
		},
	},
	"codebuild": {
		NarrowProduct: NarrowProduct{Resource: "project", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9_-]{2,255}$`), SensitiveRead: true},
		read:          []string{"codebuild:BatchGet*", "codebuild:ListBuildsForProject"},
		edit:          []string{"codebuild:StartBuild", "codebuild:StopBuild", "codebuild:RetryBuild", "codebuild:UpdateProject"},
		readAll:       []string{"codebuild:ListProjects", "codebuild:ListBuilds", "codebuild:ListCuratedEnvironmentImages"},
		editAll:       []string{"codebuild:CreateProject"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":codebuild:" + r + ":" + a + ":project/" + res}
		},
	},
	"codepipeline": {
		NarrowProduct: NarrowProduct{Resource: "pipeline", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9.@_-]{1,100}$`)},
		read:          []string{"codepipeline:GetPipeline*", "codepipeline:ListPipelineExecutions", "codepipeline:ListActionExecutions", "codepipeline:ListTagsForResource"},
		edit:          []string{"codepipeline:StartPipelineExecution", "codepipeline:StopPipelineExecution", "codepipeline:RetryStageExecution", "codepipeline:PutApprovalResult", "codepipeline:UpdatePipeline", "codepipeline:TagResource", "codepipeline:UntagResource"},
		readAll:       []string{"codepipeline:ListPipelines"},
		regional:      true,
		arns: func(p, r, a, res string) []string {
			if res == "" {
				return []string{"arn:" + p + ":codepipeline:" + r + ":" + a + ":*"}
			}
			base := "arn:" + p + ":codepipeline:" + r + ":" + a + ":" + res
			return []string{base, base + "/*"}
		},
	},

	// --- Billing, Cost, Pricing & Quotas ---
	// pricing: AWS Price List API lives in us-east-1, eu-central-1 and
	// ap-south-1 only, so omit aws:RequestedRegion.
	"pricing": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"pricing:Describe*", "pricing:Get*", "pricing:List*"},
		arns:          awsStarARNs,
	},
	"ce": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"ce:Get*", "ce:Describe*", "ce:List*"},
		arns:          awsStarARNs,
	},
	"budgets": {
		NarrowProduct: NarrowProduct{Resource: "budget", ResourceRe: regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)},
		read:          []string{"budgets:ViewBudget", "budgets:Describe*", "budgets:ListTagsForResource"},
		edit:          []string{"budgets:ModifyBudget", "budgets:TagResource", "budgets:UntagResource"},
		arns: func(p, _, a, res string) []string {
			if res == "" {
				res = "*"
			}
			return []string{"arn:" + p + ":budgets::" + a + ":budget/" + res}
		},
	},
	"quotas": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"servicequotas:Get*", "servicequotas:List*"},
		edit:          []string{"servicequotas:RequestServiceQuotaIncrease", "servicequotas:PutServiceQuotaIncreaseRequestIntoTemplate", "servicequotas:DeleteServiceQuotaIncreaseRequestFromTemplate", "servicequotas:TagResource", "servicequotas:UntagResource"},
		regional:      true,
		arns:          awsStarARNs,
	},
	"savingsplans": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"savingsplans:Describe*", "savingsplans:ListTagsForResource"},
		arns:          awsStarARNs,
	},
	"support": {
		NarrowProduct: NarrowProduct{Access: awsReadOnly},
		read:          []string{"support:Describe*"},
		arns:          awsStarARNs,
	},

	// --- AI/ML ---
	// bedrock: read covers model/guardrail discovery (matching ReadOnlyAccess);
	// edit adds model invocation and guardrails (riding on PowerUserAccess).
	"bedrock": {
		NarrowProduct: NarrowProduct{Resource: "region", ResourceRe: awsRegionRe, Fold: true},
		read:          []string{"bedrock:Get*", "bedrock:List*"},
		edit:          []string{"bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream", "bedrock:ApplyGuardrail", "bedrock:TagResource", "bedrock:UntagResource"},
		regional:      true,
		arns:          awsStarARNs,
	},
}

// awsLegacyPriority orders the 32 AWS products kept when trimming deliveries
// for older hostd/guestd binaries capped at LegacyMaxProducts (DECISIONS
// I-2337): the original 8 products first, then the most frequently used
// services.
var awsLegacyPriority = []string{
	// Original 8 products (100% preserved).
	"s3", "lambda", "logs", "dynamodb", "sqs", "ecr", "cloudwatch", "amplify",
	// Next 24 highest-utility services.
	"ec2", "ecs", "eks", "rds", "route53", "cloudfront", "elb", "apigateway",
	"acm", "waf", "sns", "events", "stepfunctions", "secretsmanager", "ssm",
	"kms", "iam", "cloudformation", "pricing", "ce", "budgets", "quotas",
	"bedrock", "elasticache",
}

// awsNarrowProducts are awsProducts as a definition's Products.
func awsNarrowProducts() map[string]NarrowProduct {
	out := make(map[string]NarrowProduct, len(awsProducts))
	for n, p := range awsProducts {
		out[n] = p.NarrowProduct
	}
	return out
}

// AWSNeedsIncompatible reports whether needs mixes a PowerUserAccess-excluded
// viewer-only service (iam, organizations, account) with an edit part
// (DECISIONS I-2337). Such a combination cannot work in one AWS STS session.
func AWSNeedsIncompatible(needs []Need) bool {
	hasViewerOnly, hasEdit := false, false
	for _, n := range needs {
		if n.Access == "edit" {
			hasEdit = true
		}
		if p, ok := awsProducts[n.Product]; ok && p.viewerOnly {
			hasViewerOnly = true
		}
	}
	return hasViewerOnly && hasEdit
}

// awsPresetCovers reports whether preset covers every need of an AWS narrow
// scope: viewer (ReadOnlyAccess) covers every read-only narrow scope; editor
// (PowerUserAccess) covers every narrow scope except viewerOnly services
// (iam, organizations, account) excluded by PowerUserAccess (DECISIONS I-2337).
func awsPresetCovers(preset string, needs []Need) bool {
	if len(needs) == 0 {
		return false
	}
	switch preset {
	case "viewer":
		for _, n := range needs {
			if n.Access != "read" {
				return false
			}
		}
		return true
	case "editor":
		for _, n := range needs {
			if p, ok := awsProducts[n.Product]; ok && p.viewerOnly {
				return false
			}
		}
		return true
	default:
		return false
	}
}

// AWSSessionPolicyMax is the plaintext a session policy may hold (STS's
// AssumeRoleWithWebIdentity reference, 2026-12-02).
const AWSSessionPolicyMax = 2048

// awsStringOrSlice marshals a single-element slice as a plain JSON string
// and multi-element slices as a JSON array (both valid AWS IAM grammar),
// saving bytes against AWSSessionPolicyMax (DECISIONS I-2337).
type awsStringOrSlice []string

func (s awsStringOrSlice) MarshalJSON() ([]byte, error) {
	if len(s) == 1 {
		return json.Marshal(s[0])
	}
	return json.Marshal([]string(s))
}

type awsStatement struct {
	Effect    string                         `json:"Effect"`
	Action    awsStringOrSlice               `json:"Action"`
	Resource  awsStringOrSlice               `json:"Resource"`
	Condition map[string]map[string][]string `json:"Condition,omitempty"`
}

type awsPolicyDoc struct {
	Version   string         `json:"Version"`
	Statement []awsStatement `json:"Statement"`
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameCondition(a, b map[string]map[string][]string) bool {
	if len(a) != len(b) {
		return false
	}
	for op, ka := range a {
		kb, ok := b[op]
		if !ok || len(ka) != len(kb) {
			return false
		}
		for k, va := range ka {
			vb, ok := kb[k]
			if !ok || !sameStrings(va, vb) {
				return false
			}
		}
	}
	return true
}

func requestedRegions(cond map[string]map[string][]string) ([]string, bool) {
	if len(cond) != 1 {
		return nil, false
	}
	eq, ok := cond["StringEquals"]
	if !ok || len(eq) != 1 {
		return nil, false
	}
	regs, ok := eq["aws:RequestedRegion"]
	return regs, ok && len(regs) > 0
}

// mergeAWSStatements combines statements with identical Effect, Resource, and
// Condition, deduplicating actions while preserving order (DECISIONS I-2337),
// and combines statements with identical Effect, Action, and Resource whose
// only condition is StringEquals on aws:RequestedRegion (DECISIONS I-2811).
func mergeAWSStatements(in []awsStatement) []awsStatement {
	out := make([]awsStatement, 0, len(in))
	for _, s := range in {
		merged := false
		for i := range out {
			if out[i].Effect == s.Effect && sameStrings(out[i].Resource, s.Resource) && sameCondition(out[i].Condition, s.Condition) {
				for _, act := range s.Action {
					if !slices.Contains(out[i].Action, act) {
						out[i].Action = append(out[i].Action, act)
					}
				}
				merged = true
				break
			}
		}
		if !merged {
			acts := make(awsStringOrSlice, 0, len(s.Action))
			for _, act := range s.Action {
				if !slices.Contains(acts, act) {
					acts = append(acts, act)
				}
			}
			s.Action = acts
			out = append(out, s)
		}
	}
	compact := make([]awsStatement, 0, len(out))
	for _, s := range out {
		regs, isReg := requestedRegions(s.Condition)
		merged := false
		if isReg {
			for i := range compact {
				cRegs, cIsReg := requestedRegions(compact[i].Condition)
				if cIsReg && compact[i].Effect == s.Effect && sameStrings(compact[i].Action, s.Action) && sameStrings(compact[i].Resource, s.Resource) {
					joined := append([]string{}, cRegs...)
					for _, r := range regs {
						if !slices.Contains(joined, r) {
							joined = append(joined, r)
						}
					}
					compact[i].Condition = map[string]map[string][]string{"StringEquals": {"aws:RequestedRegion": joined}}
					merged = true
					break
				}
			}
		}
		if !merged {
			compact = append(compact, s)
		}
	}
	return compact
}

// AWSSessionPolicy is the compact session policy of needs for a role of
// account in partition, in region: statements sharing identical Resource and
// Condition are merged and single-item Action/Resource fields encode as plain
// strings so multi-product grants fit comfortably under AWSSessionPolicyMax.
// ok is false past AWSSessionPolicyMax, for incompatible viewerOnly+edit
// mixes, or for a product the catalog lacks.
func AWSSessionPolicy(needs []Need, partition, region, account string) (string, bool) {
	if AWSNeedsIncompatible(needs) {
		return "", false
	}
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
		res := p.arns(partition, region, account, n.Resource)
		main := awsStatement{Effect: "Allow", Action: acts, Resource: res}
		if p.regional && len(res) == 1 && res[0] == "*" {
			if p.Resource == "region" {
				if n.Resource != "" {
					main.Condition = map[string]map[string][]string{"StringEquals": {"aws:RequestedRegion": {n.Resource}}}
				}
			} else {
				main.Condition = map[string]map[string][]string{"StringEquals": {"aws:RequestedRegion": {region}}}
			}
		}
		st = append(st, main)
		if n.Access == "edit" {
			for _, a := range p.viaService {
				if !slices.Contains(via, a) {
					via = append(via, a)
				}
			}
		}
		if n.Resource == "" && len(all) > 0 {
			wild := awsStatement{Effect: "Allow", Action: all, Resource: awsStringOrSlice{"*"}}
			if p.regional {
				wild.Condition = map[string]map[string][]string{"StringEquals": {"aws:RequestedRegion": {region}}}
			}
			st = append(st, wild)
		}
	}
	if len(via) > 0 {
		st = append(st, awsStatement{Effect: "Allow", Action: via, Resource: awsStringOrSlice{"*"}, Condition: map[string]map[string][]string{"Bool": {"aws:ViaAWSService": {"true"}}}})
	}
	st = mergeAWSStatements(st)
	b, err := json.Marshal(awsPolicyDoc{Version: "2012-10-17", Statement: st})
	if err != nil || len(b) > AWSSessionPolicyMax {
		return "", false
	}
	return string(b), true
}

// awsS3Statements: GetBucketLocation on the bucket; ListBucket on it,
// bound to the prefix on a path boundary when the part names one; object
// reads (and writes) under the prefix; ListAllMyBuckets only for a part on
// every bucket.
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
	list := awsStatement{Effect: "Allow", Action: awsStringOrSlice{"s3:ListBucket"}, Resource: awsStringOrSlice{b}}
	var objRes awsStringOrSlice
	switch {
	case prefix == "":
		objRes = awsStringOrSlice{b + "/*"}
	case strings.HasSuffix(prefix, "/"):
		list.Condition = map[string]map[string][]string{"StringLike": {"s3:prefix": {prefix + "*"}}}
		objRes = awsStringOrSlice{b + "/" + prefix + "*"}
	default:
		// Path-boundary scoping: my-bucket/uploads covers uploads and
		// uploads/*, never a sibling key like uploads-private/*.
		list.Condition = map[string]map[string][]string{"StringLike": {"s3:prefix": {prefix, prefix + "/*"}}}
		objRes = awsStringOrSlice{b + "/" + prefix, b + "/" + prefix + "/*"}
	}
	out := []awsStatement{
		{Effect: "Allow", Action: awsStringOrSlice{"s3:GetBucketLocation"}, Resource: awsStringOrSlice{b}},
		list,
		{Effect: "Allow", Action: objects, Resource: objRes},
	}
	if n.Resource == "" {
		out = append(out, awsStatement{Effect: "Allow", Action: awsStringOrSlice{"s3:ListAllMyBuckets"}, Resource: awsStringOrSlice{"*"}})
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

// awsNarrowReason explains why awsFits refused needs (DECISIONS I-2337).
func awsNarrowReason(needs []Need) string {
	if AWSNeedsIncompatible(needs) {
		return "The iam, organizations, and account scopes are read-only under the viewer role and cannot combine with edit scopes because the editor role (PowerUserAccess) excludes them; ask for them in their own grant."
	}
	return "The scope exceeds AWS's 2,048-byte session policy limit; ask for fewer services or use a preset (viewer or editor)."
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
