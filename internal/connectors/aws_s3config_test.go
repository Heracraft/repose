package connectors

import (
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	hostdv1 "github.com/heracraft/repose/internal/gen/hostd/v1"
)

// s3Reference is AWS's own list of S3 actions and of the actions each API
// operation is checked against, trimmed from the service reference to what
// these tests read (testdata/aws_s3_reference.json names its source, version
// and the day it was fetched). A refresh that adds an action one of
// s3config's wildcards matches fails TestAWSS3ConfigWildcards, which is the
// point: someone reads the new action before a grant holds it.
type s3Reference struct {
	Version string `json:"version"`
	Actions []struct {
		Name        string   `json:"name"`
		Resources   []string `json:"resources"`
		Write       bool     `json:"write"`
		Permissions bool     `json:"permissions"`
	} `json:"actions"`
	Operations map[string][]string `json:"operations"`
}

func loadS3Reference(t *testing.T) s3Reference {
	t.Helper()
	raw, err := os.ReadFile("testdata/aws_s3_reference.json")
	if err != nil {
		t.Fatal(err)
	}
	var ref s3Reference
	if err := json.Unmarshal(raw, &ref); err != nil {
		t.Fatal(err)
	}
	if len(ref.Actions) < 150 || len(ref.Operations) < 150 {
		t.Fatalf("S3 reference looks cut short: %d actions, %d operations", len(ref.Actions), len(ref.Operations))
	}
	return ref
}

// bucketTyped reports whether AWS lists the bucket as a resource of action.
func (r s3Reference) bucketTyped(action string) bool {
	for _, a := range r.Actions {
		if a.Name == action {
			return slices.Contains(a.Resources, "bucket")
		}
	}
	return false
}

// opActions are the s3 actions AWS checks for API operation op.
func (r s3Reference) opActions(t *testing.T, op string) []string {
	t.Helper()
	all, ok := r.Operations[op]
	if !ok {
		t.Fatalf("S3 reference has no operation %s", op)
	}
	var out []string
	for _, a := range all {
		if strings.HasPrefix(a, "s3:") {
			out = append(out, a)
		}
	}
	if len(out) == 0 {
		t.Fatalf("S3 reference names no s3 action for %s", op)
	}
	return out
}

// iamLike matches s against IAM pattern p: * is any run of characters and ?
// is one. IAM reads action names without case and ARNs with it.
func iamLike(p, s string, fold bool) bool {
	expr := strings.NewReplacer(`\*`, `.*`, `\?`, `.`).Replace(regexp.QuoteMeta(p))
	if fold {
		expr = "(?i)" + expr
	}
	return regexp.MustCompile("^" + expr + "$").MatchString(s)
}

type simStrings []string

func (s *simStrings) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*s = simStrings{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return err
	}
	*s = many
	return nil
}

type simPolicy struct {
	Statement []struct {
		Effect    string
		Action    simStrings
		Resource  simStrings
		Condition map[string]any
	}
}

func awsSimPolicy(t *testing.T, scope string) simPolicy {
	t.Helper()
	needs, _, ok := Lookup(KindAWS).Narrow(scope)
	if !ok {
		t.Fatalf("%q is not a narrow AWS scope", scope)
	}
	raw, ok := AWSSessionPolicy(needs, "aws", "us-east-1", "123456789012")
	if !ok {
		t.Fatalf("%q: no session policy", scope)
	}
	var p simPolicy
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("%q: %v", scope, err)
	}
	for _, st := range p.Statement {
		if st.Effect != "Allow" {
			t.Fatalf("%q: a session policy statement with effect %q", scope, st.Effect)
		}
	}
	return p
}

// allows reports whether the policy lets action through on resource.
// anyCondition false counts only statements with no condition, so true means
// the call passes whatever its parameters; anyCondition true counts every
// statement, so false means no call can pass.
func (p simPolicy) allows(action, resource string, anyCondition bool) bool {
	for _, st := range p.Statement {
		if len(st.Condition) > 0 && !anyCondition {
			continue
		}
		if !slices.ContainsFunc(st.Action, func(a string) bool { return iamLike(a, action, true) }) {
			continue
		}
		if slices.ContainsFunc(st.Resource, func(r string) bool { return iamLike(r, resource, false) }) {
			return true
		}
	}
	return false
}

// names reports whether any statement names action, on any resource and
// under any condition.
func (p simPolicy) names(action string) bool {
	for _, st := range p.Statement {
		if slices.ContainsFunc(st.Action, func(a string) bool { return iamLike(a, action, true) }) {
			return true
		}
	}
	return false
}

const (
	simBucket  = "arn:aws:s3:::my-bucket"
	simObject  = "arn:aws:s3:::my-bucket/snapshots/a.zst"
	simOther   = "arn:aws:s3:::other-bucket"
	simLensARN = "arn:aws:s3:us-east-1:123456789012:storage-lens/default"
)

// s3ConfigReads is every S3 action s3config:read lets through on a bucket.
var s3ConfigReads = []string{
	"GetAccelerateConfiguration", "GetAnalyticsConfiguration", "GetBucketAbac", "GetBucketAcl",
	"GetBucketCORS", "GetBucketDefaultStorageClass", "GetBucketLocation", "GetBucketLogging",
	"GetBucketMetadataTableConfiguration", "GetBucketNotification", "GetBucketObjectLockConfiguration",
	"GetBucketOwnershipControls", "GetBucketPolicy", "GetBucketPolicyStatus", "GetBucketPublicAccessBlock",
	"GetBucketRequestPayment", "GetBucketTagging", "GetBucketVersioning", "GetBucketWebsite",
	"GetEncryptionConfiguration", "GetIntelligentTieringConfiguration", "GetInventoryConfiguration",
	"GetLifecycleConfiguration", "GetMetricsConfiguration", "GetReplicationConfiguration",
	"ListBucket", "ListTagsForResource",
}

// s3ConfigWrites is every S3 action s3config:edit adds.
var s3ConfigWrites = []string{"PutBucketTagging", "PutBucketVersioning", "PutLifecycleConfiguration"}

func s3Sorted(in ...[]string) []string {
	var out []string
	for _, s := range in {
		out = append(out, s...)
	}
	sort.Strings(out)
	return out
}

// TestAWSS3ConfigScopes (DECISIONS I-2628): the shapes s3config takes, the
// role each rides on, and what covers what. A prefix is refused: a bucket's
// configuration has none.
func TestAWSS3ConfigScopes(t *testing.T) {
	aws := Lookup(KindAWS)
	for _, s := range []string{"s3config:read", "s3config:edit", "s3config:read:my-bucket", "s3config:edit:my.bucket-2"} {
		if !aws.HasScope(s) {
			t.Errorf("%q refused", s)
		}
	}
	for _, s := range []string{
		"s3config:read:my-bucket/uploads", "s3config:edit:my-bucket/uploads/", "s3config:edit:my-bucket/",
		"s3config:read:My_Bucket", "s3config:read:ab", "s3config:admin:my-bucket", "s3config:read:*",
	} {
		if aws.HasScope(s) {
			t.Errorf("%q taken", s)
		}
	}
	if b := aws.NarrowBaseOf("s3config:read:my-bucket"); b != "viewer" {
		t.Errorf("a read rides on %q", b)
	}
	if b := aws.NarrowBaseOf("s3config:edit:my-bucket"); b != "editor" {
		t.Errorf("an edit rides on %q", b)
	}
	for _, tc := range []struct {
		have, want string
		covers     bool
	}{
		// Objects and configuration are separate grants, both ways.
		{"s3:edit:my-bucket", "s3config:read:my-bucket", false},
		{"s3:edit", "s3config:read:my-bucket", false},
		{"s3:read:my-bucket", "s3config:read:my-bucket", false},
		{"s3config:edit:my-bucket", "s3:read:my-bucket", false},
		{"s3config:edit", "s3:read:my-bucket/uploads", false},
		// Within the product: edit holds read, every bucket holds one.
		{"s3config:edit:my-bucket", "s3config:read:my-bucket", true},
		{"s3config:read:my-bucket", "s3config:edit:my-bucket", false},
		{"s3config:edit", "s3config:edit:my-bucket", true},
		{"s3config:read:my-bucket", "s3config:read:other-bucket", false},
		{"s3config:read:my-bucket", "s3config:read", false},
		// The presets already hold it: nothing a preset grant could not do.
		{"viewer", "s3config:read:my-bucket", true},
		{"viewer", "s3config:edit:my-bucket", false},
		{"editor", "s3config:edit:my-bucket", true},
	} {
		if got := aws.ScopeCovers(tc.have, tc.want); got != tc.covers {
			t.Errorf("ScopeCovers(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.covers)
		}
	}
	// A second bucket adds a part; a live objects grant keeps its own part.
	if u, ok := aws.NarrowUnion("s3config:edit:my-bucket", "s3config:read:other-bucket"); !ok || u != "s3config:edit:my-bucket,s3config:read:other-bucket" {
		t.Errorf("two buckets = (%q, %v)", u, ok)
	}
	if u, ok := aws.NarrowUnion("s3:edit:my-bucket/uploads", "s3config:edit:my-bucket"); !ok || u != "s3:edit:my-bucket/uploads,s3config:edit:my-bucket" {
		t.Errorf("objects with configuration = (%q, %v)", u, ok)
	}
}

// TestAWSS3ConfigPolicy: what a read part and an edit part let through, on
// one bucket and on every bucket, counted against every action AWS lists.
func TestAWSS3ConfigPolicy(t *testing.T) {
	ref := loadS3Reference(t)
	onBucket := func(p simPolicy, resource string) []string {
		var got []string
		for _, a := range ref.Actions {
			if slices.Contains(a.Resources, "bucket") && p.allows("s3:"+a.Name, resource, false) {
				got = append(got, a.Name)
			}
		}
		sort.Strings(got)
		return got
	}
	objectActions := func(p simPolicy, resource string) []string {
		var got []string
		for _, a := range ref.Actions {
			if (slices.Contains(a.Resources, "object") || slices.Contains(a.Resources, "accesspointobject")) && p.allows("s3:"+a.Name, resource, true) {
				got = append(got, a.Name)
			}
		}
		return got
	}

	read := awsSimPolicy(t, "s3config:read:my-bucket")
	if got, want := onBucket(read, simBucket), s3Sorted(s3ConfigReads); !slices.Equal(got, want) {
		t.Errorf("read of one bucket allows\n %v\nwant\n %v", got, want)
	}
	edit := awsSimPolicy(t, "s3config:edit:my-bucket")
	if got, want := onBucket(edit, simBucket), s3Sorted(s3ConfigReads, s3ConfigWrites); !slices.Equal(got, want) {
		t.Errorf("edit of one bucket allows\n %v\nwant\n %v", got, want)
	}
	for name, p := range map[string]simPolicy{"read": read, "edit": edit} {
		if got := onBucket(p, simOther); len(got) != 0 {
			t.Errorf("%s of one bucket reaches another bucket: %v", name, got)
		}
		if got := objectActions(p, simObject); len(got) != 0 {
			t.Errorf("%s of one bucket holds object actions: %v", name, got)
		}
		if p.names("s3:ListAllMyBuckets") {
			t.Errorf("%s of one bucket lists every bucket", name)
		}
	}

	every := awsSimPolicy(t, "s3config:edit")
	for _, b := range []string{simBucket, simOther} {
		if got, want := onBucket(every, b), s3Sorted(s3ConfigReads, s3ConfigWrites); !slices.Equal(got, want) {
			t.Errorf("edit of every bucket on %s allows\n %v\nwant\n %v", b, got, want)
		}
	}
	if !every.allows("s3:ListAllMyBuckets", "*", false) {
		t.Error("a part on every bucket cannot list them")
	}
	// arn:aws:s3:::* also matches an object's ARN, so no action here may be
	// one AWS checks against an object.
	if got := objectActions(every, simObject); len(got) != 0 {
		t.Errorf("edit of every bucket holds object actions: %v", got)
	}
	if got := onBucket(awsSimPolicy(t, "s3config:read"), simOther); !slices.Equal(got, s3Sorted(s3ConfigReads)) {
		t.Errorf("read of every bucket allows %v", got)
	}
}

// TestAWSS3ConfigWildcards lists what s3:GetBucket* and s3:Get*Configuration
// match today. Each is a read of a bucket's configuration, except one that
// reads a Storage Lens configuration, whose ARN no s3config resource matches.
func TestAWSS3ConfigWildcards(t *testing.T) {
	ref := loadS3Reference(t)
	want := map[string][]string{
		"s3:GetBucket*": {
			"GetBucketAbac", "GetBucketAcl", "GetBucketCORS", "GetBucketDefaultStorageClass", "GetBucketLocation",
			"GetBucketLogging", "GetBucketMetadataTableConfiguration", "GetBucketNotification",
			"GetBucketObjectLockConfiguration", "GetBucketOwnershipControls", "GetBucketPolicy",
			"GetBucketPolicyStatus", "GetBucketPublicAccessBlock", "GetBucketRequestPayment", "GetBucketTagging",
			"GetBucketVersioning", "GetBucketWebsite",
		},
		"s3:Get*Configuration": {
			"GetAccelerateConfiguration", "GetAnalyticsConfiguration", "GetBucketMetadataTableConfiguration",
			"GetBucketObjectLockConfiguration", "GetEncryptionConfiguration", "GetIntelligentTieringConfiguration",
			"GetInventoryConfiguration", "GetLifecycleConfiguration", "GetMetricsConfiguration",
			"GetReplicationConfiguration", "GetStorageLensConfiguration",
		},
	}
	seen := 0
	for _, pattern := range awsProducts["s3config"].read {
		if !strings.ContainsAny(pattern, "*?") {
			continue
		}
		seen++
		var got []string
		for _, a := range ref.Actions {
			if !iamLike(pattern, "s3:"+a.Name, true) {
				continue
			}
			got = append(got, a.Name)
			if a.Write || a.Permissions {
				t.Errorf("%s matches %s, which writes or manages permissions", pattern, a.Name)
			}
			if !slices.Contains(a.Resources, "bucket") && a.Name != "GetStorageLensConfiguration" {
				t.Errorf("%s matches %s, which is not a bucket action", pattern, a.Name)
			}
		}
		sort.Strings(got)
		if !slices.Equal(got, s3Sorted(want[pattern])) {
			t.Errorf("%s matches\n %v\nwant\n %v\nread each new action before a grant holds it", pattern, got, want[pattern])
		}
	}
	if seen != len(want) {
		t.Errorf("s3config:read holds %d wildcards, this test knows %d", seen, len(want))
	}
	for _, write := range awsProducts["s3config"].edit {
		if strings.ContainsAny(write, "*?") {
			t.Errorf("s3config:edit holds the wildcard %s; writes are listed one by one", write)
		}
	}
	for _, scope := range []string{"s3config:edit:my-bucket", "s3config:edit"} {
		if awsSimPolicy(t, scope).allows("s3:GetStorageLensConfiguration", simLensARN, true) {
			t.Errorf("%s reaches a Storage Lens configuration", scope)
		}
	}
}

// TestAWSS3ConfigTofuRefresh is the check a deploy cannot make here: the S3
// calls `tofu plan` and `tofu apply` make for the seven resources of
// infra/aws/modules/storage, each turned into the action AWS checks and
// tried against the session policy. The calls are from the pinned provider's
// source (terraform-provider-aws v6.75.0, internal/service/s3, the file
// named on each row).
func TestAWSS3ConfigTofuRefresh(t *testing.T) {
	ref := loadS3Reference(t)
	reads := []struct{ resource, file, op string }{
		{"aws_s3_bucket", "bucket.go findBucket", "HeadBucket"},
		{"aws_s3_bucket", "bucket_policy.go findBucketPolicy", "GetBucketPolicy"},
		{"aws_s3_bucket", "bucket_acl.go findBucketACL", "GetBucketAcl"},
		{"aws_s3_bucket", "bucket_cors_configuration.go findCORSRules", "GetBucketCors"},
		{"aws_s3_bucket", "bucket_website_configuration.go findBucketWebsite", "GetBucketWebsite"},
		{"aws_s3_bucket", "bucket_versioning.go findBucketVersioning", "GetBucketVersioning"},
		{"aws_s3_bucket", "bucket_accelerate_configuration.go findBucketAccelerateConfiguration", "GetBucketAccelerateConfiguration"},
		{"aws_s3_bucket", "bucket_request_payment_configuration.go findBucketRequestPayment", "GetBucketRequestPayment"},
		{"aws_s3_bucket", "bucket_logging.go findLoggingEnabled", "GetBucketLogging"},
		{"aws_s3_bucket", "bucket_lifecycle_configuration.go findBucketLifecycleConfiguration", "GetBucketLifecycleConfiguration"},
		{"aws_s3_bucket", "bucket_replication_configuration.go findReplicationConfiguration", "GetBucketReplication"},
		{"aws_s3_bucket", "bucket_server_side_encryption_configuration.go findServerSideEncryptionConfiguration", "GetBucketEncryption"},
		{"aws_s3_bucket", "bucket_object_lock_configuration.go findObjectLockConfiguration", "GetObjectLockConfiguration"},
		{"aws_s3_bucket", "bucket.go findBucketRegion (manager.GetBucketRegion)", "HeadBucket"},
		{"aws_s3_bucket", "tags.go ListTags, first try (S3 Control)", "ListTagsForResource"},
		{"aws_s3_bucket", "tags.go bucketListTags, the fallback", "GetBucketTagging"},
		{"aws_s3_bucket_ownership_controls", "bucket_ownership_controls.go", "GetBucketOwnershipControls"},
		{"aws_s3_bucket_public_access_block", "bucket_public_access_block.go", "GetPublicAccessBlock"},
		{"aws_s3_bucket_server_side_encryption_configuration", "bucket_server_side_encryption_configuration.go", "GetBucketEncryption"},
		{"aws_s3_bucket_versioning", "bucket_versioning.go", "GetBucketVersioning"},
		{"aws_s3_bucket_lifecycle_configuration", "bucket_lifecycle_configuration.go", "GetBucketLifecycleConfiguration"},
		{"aws_s3_bucket_policy", "bucket_policy.go", "GetBucketPolicy"},
	}
	writes := []string{
		"PutBucketLifecycleConfiguration", "DeleteBucketLifecycle",
		"PutBucketVersioning",
		"PutBucketTagging", "DeleteBucketTagging",
	}
	// What can hand the bucket or its data to someone else, or send records
	// of it elsewhere, or lock it: no narrow scope holds these. Default
	// encryption is here because a move from a KMS key to S3's own keys
	// takes the key policy off new objects, and CORS because it decides
	// which sites' pages read the bucket in a visitor's browser.
	exposing := []string{
		"PutBucketPolicy", "DeleteBucketPolicy", "PutBucketAcl",
		"PutPublicAccessBlock", "DeletePublicAccessBlock",
		"PutBucketOwnershipControls", "DeleteBucketOwnershipControls",
		"PutBucketWebsite", "DeleteBucketWebsite",
		"PutBucketEncryption", "DeleteBucketEncryption",
		"PutBucketCors", "DeleteBucketCors",
		"PutBucketReplication", "DeleteBucketReplication",
		"PutBucketLogging", "PutBucketNotificationConfiguration",
		"PutBucketInventoryConfiguration", "PutBucketAnalyticsConfiguration",
		"PutObjectLockConfiguration", "TagResource", "UntagResource",
		"DeleteBucket",
	}

	read := awsSimPolicy(t, "s3config:read:my-bucket")
	edit := awsSimPolicy(t, "s3config:edit:my-bucket")
	objects := awsSimPolicy(t, "s3:edit:my-bucket")
	prefix := awsSimPolicy(t, "s3:edit:my-bucket/uploads")
	yes := func(b bool) string {
		if b {
			return "yes"
		}
		return "no"
	}
	t.Logf("| call | action AWS checks | s3config:read | s3config:edit | s3:edit | s3:edit:<bucket>/<prefix> |")
	row := func(op, action string) (r, e, o, p bool) {
		r, e = read.allows(action, simBucket, false), edit.allows(action, simBucket, false)
		o, p = objects.allows(action, simBucket, true), prefix.allows(action, simBucket, true)
		t.Logf("| %s | %s | %s | %s | %s | %s |", op, action, yes(r), yes(e), yes(o), yes(p))
		return
	}
	for _, c := range reads {
		for _, action := range ref.opActions(t, c.op) {
			if !ref.bucketTyped(strings.TrimPrefix(action, "s3:")) {
				t.Errorf("%s: %s is not a bucket action", c.op, action)
			}
			r, e, _, p := row(c.op, action)
			if !r || !e {
				t.Errorf("%s (%s, %s) needs %s: read %v, edit %v", c.op, c.resource, c.file, action, r, e)
			}
			// HeadBucket is s3:ListBucket, which an objects part holds for
			// its own listing; every other read here is configuration.
			if p && action != "s3:ListBucket" && action != "s3:GetBucketLocation" {
				t.Errorf("a prefix part reads configuration: %s", action)
			}
		}
	}
	for _, op := range writes {
		for _, action := range ref.opActions(t, op) {
			r, e, o, p := row(op, action)
			if r || !e {
				t.Errorf("%s needs %s: read %v, edit %v", op, action, r, e)
			}
			if o || p {
				t.Errorf("an objects part changes configuration: %s (bucket %v, prefix %v)", action, o, p)
			}
		}
	}
	for _, op := range exposing {
		for _, action := range ref.opActions(t, op) {
			if r, e, o, p := row(op, action); r || e || o || p {
				t.Errorf("%s (%s) is allowed: read %v, edit %v, objects %v, prefix %v", op, action, r, e, o, p)
			}
		}
	}
}

// TestAWSNoNarrowScopeExposesABucket goes the other way round: every S3
// action AWS marks as a write or as permissions management, against every
// product's widest part. The ones any narrow scope names are the six
// below and nothing else, so the bucket policy, ACLs, the public access
// block and the rest stay with the editor preset.
func TestAWSNoNarrowScopeExposesABucket(t *testing.T) {
	ref := loadS3Reference(t)
	aws := Lookup(KindAWS)
	var policies []simPolicy
	for name, prod := range awsProducts {
		policies = append(policies, awsSimPolicy(t, name+":read"))
		if prod.allowsAccess("edit") {
			policies = append(policies, awsSimPolicy(t, name+":edit"))
		}
	}
	if len(policies) < len(aws.Products) {
		t.Fatalf("%d policies for %d products", len(policies), len(aws.Products))
	}
	var got []string
	for _, a := range ref.Actions {
		if !a.Write && !a.Permissions {
			continue
		}
		if slices.ContainsFunc(policies, func(p simPolicy) bool { return p.names("s3:" + a.Name) }) {
			got = append(got, a.Name)
		}
	}
	sort.Strings(got)
	want := s3Sorted([]string{"AbortMultipartUpload", "DeleteObject", "PutObject"}, s3ConfigWrites)
	if !slices.Equal(got, want) {
		t.Errorf("narrow scopes name the S3 writes\n %v\nwant\n %v", got, want)
	}
	// PutBucketAbac turns a bucket's tags into access rules. AWS lists it
	// as a plain write, so it gets its own line.
	for _, action := range []string{"s3:PutBucketAbac", "s3:PutBucketPolicy", "s3:PutBucketAcl", "s3:PutBucketPublicAccessBlock", "s3:PutBucketWebsite", "s3:PutEncryptionConfiguration", "s3:PutBucketCORS"} {
		if slices.ContainsFunc(policies, func(p simPolicy) bool { return p.names(action) }) {
			t.Errorf("a narrow scope names %s", action)
		}
	}
}

// TestAWSS3ObjectScopesUnchanged: s3 parts let through what they did before
// s3config existed, so a live grant at s3:edit:<bucket> gains nothing when
// the api that knows s3config deploys (the policy is rebuilt at each assume).
func TestAWSS3ObjectScopesUnchanged(t *testing.T) {
	ref := loadS3Reference(t)
	readSet := []string{"GetBucketLocation", "GetObject", "GetObjectVersion", "ListBucket"}
	editSet := s3Sorted(readSet, []string{"AbortMultipartUpload", "DeleteObject", "PutObject"})
	for scope, want := range map[string][]string{
		"s3:read:my-bucket":         readSet,
		"s3:edit:my-bucket":         editSet,
		"s3:edit:my-bucket/uploads": editSet,
		"s3:read":                   s3Sorted(readSet, []string{"ListAllMyBuckets"}),
		"s3:edit":                   s3Sorted(editSet, []string{"ListAllMyBuckets"}),
	} {
		p := awsSimPolicy(t, scope)
		var got []string
		for _, a := range ref.Actions {
			if p.names("s3:" + a.Name) {
				got = append(got, a.Name)
			}
		}
		sort.Strings(got)
		if !slices.Equal(got, s3Sorted(want)) {
			t.Errorf("%s names\n %v\nwant\n %v", scope, got, want)
		}
	}
	// A prefix part with configuration on the same bucket: the objects stay
	// under the prefix, and the listing is the bucket's, which s3config:read
	// says it is.
	both := awsSimPolicy(t, "s3:edit:my-bucket/uploads,s3config:read:my-bucket")
	if both.allows("s3:GetObject", simObject, true) {
		t.Error("configuration widened a prefix part's objects")
	}
	if !both.allows("s3:GetObject", "arn:aws:s3:::my-bucket/uploads/a.txt", true) || !both.allows("s3:ListBucket", simBucket, false) {
		t.Error("the combined grant lost a part")
	}
}

// TestAWSS3ConfigPolicySize: what the new part costs of STS's 2,048
// characters, at the longest partition and a 63-character bucket name.
func TestAWSS3ConfigPolicySize(t *testing.T) {
	aws := Lookup(KindAWS)
	size := func(scope string) (int, bool) {
		t.Helper()
		needs, _, ok := ParseNarrow(scope, aws.Products)
		if !ok {
			t.Fatalf("%q does not parse", scope)
		}
		p, ok := AWSSessionPolicy(needs, "aws-iso-b", "us-isof-south-1", "123456789012")
		return len(p), ok
	}
	long := strings.Repeat("a", 63)
	for _, tc := range []struct {
		name, scope string
		max         int
	}{
		{"read of one bucket", "s3config:read:" + long, 300},
		{"edit of one bucket", "s3config:edit:" + long, 400},
		{"edit of every bucket", "s3config:edit", 400},
		{"the release ask: one bucket's rules and the state file", "s3config:edit:sample-snapshots-123456789012,s3:edit:sample-tfstate-123456789012/prod", 850},
		{"objects and configuration of one bucket", "s3:edit:" + long + ",s3config:edit:" + long, 600},
		{"six parts across five services", "ec2:edit,rds:edit,s3:edit:my-bucket,s3config:edit:my-bucket,sqs:edit:jobs,sns:edit:alerts", 1700},
		{"four buckets edited at once", "s3config:edit:" + long + ",s3config:edit:b" + long[1:] + ",s3config:edit:c" + long[1:] + ",s3config:edit:d" + long[1:], AWSSessionPolicyMax},
	} {
		n, ok := size(tc.scope)
		t.Logf("%s: %d bytes of %d", tc.name, n, AWSSessionPolicyMax)
		if !ok || n > tc.max {
			t.Errorf("%s: %d bytes (fits %v), budget %d", tc.name, n, ok, tc.max)
		}
		if !aws.HasScope(tc.scope) {
			t.Errorf("%s: %q refused", tc.name, tc.scope)
		}
	}
	// Past the limit the ask is refused with the reason, as for any scope.
	var many []string
	fit := 0
	for i := 0; i < MaxNeeds; i++ {
		many = append(many, "s3config:edit:"+string(rune('a'+i))+long[1:])
		if _, ok := size(strings.Join(many, ",")); ok {
			fit = i + 1
		}
	}
	t.Logf("buckets with 63-character names one grant can edit: %d", fit)
	over := strings.Join(many, ",")
	if aws.HasScope(over) {
		t.Error("ten 63-character buckets fit, so the size check no longer sees s3config")
	}
	if why := aws.NarrowProblem(over); !strings.Contains(why, "2,048") {
		t.Errorf("ten buckets refused with %q", why)
	}
}

// TestAWSS3ConfigSurfaces (DECISIONS I-2088, I-2097): the product reaches
// the places an agent learns scopes from, with a bucket and no prefix.
func TestAWSS3ConfigSurfaces(t *testing.T) {
	aws := Lookup(KindAWS)
	if !slices.Contains(aws.NarrowSummary(), "s3config:<read|edit>[:<bucket>]") {
		t.Errorf("status --json narrow_scopes lacks s3config: %v", aws.NarrowSummary())
	}
	if help := aws.ScopeHelp(); !strings.Contains(help, " s3config,") {
		t.Errorf("scope help lacks s3config: %s", help)
	}
	if hint := aws.ScopeHintFor("s3config:read:my-bucket/uploads"); !strings.Contains(hint, "s3config:<read|edit>[:<bucket>]") {
		t.Errorf("hint for a prefix = %q", hint)
	}
	d := &hostdv1.ConnectorDelivery{Name: "aws", Kind: string(KindAWS)}
	FillDeliveryMetadata(d, aws)
	var spec *hostdv1.ConnectorProduct
	for _, p := range d.Products {
		if p.GetName() == "s3config" {
			spec = p
		}
	}
	if spec == nil {
		t.Fatal("the delivery to a machine lacks s3config")
	}
	entry := GuestEntry{Kind: KindAWS, Scopes: d.Scopes, Products: ProductSpecsFromDelivery(d), NarrowReadBase: d.NarrowReadBase, NarrowEditBase: d.NarrowEditBase}
	if !entry.HasScope("s3config:edit:my-bucket") || entry.HasScope("s3config:edit:my-bucket/uploads") {
		t.Error("a machine reads s3config's resource differently from the api")
	}
	// An older hostd or guestd takes 32 products; s3config is not one of
	// them, and the 32 it had stay.
	TrimDeliveryProducts(d, LegacyMaxProducts)
	for _, p := range d.Products {
		if p.GetName() == "s3config" {
			t.Error("s3config took a place in the 32 products of an older host")
		}
	}
}
