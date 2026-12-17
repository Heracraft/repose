// Package awssdk pins the AWS SDK v2 modules added in Wave 0 (DECISIONS
// I-2592) so go mod tidy retains them in go.mod/go.sum before downstream
// workstreams import them directly. No binary imports this package.
package awssdk

import (
	_ "github.com/aws/aws-sdk-go-v2/aws"
	_ "github.com/aws/aws-sdk-go-v2/config"
	_ "github.com/aws/aws-sdk-go-v2/credentials"
	_ "github.com/aws/aws-sdk-go-v2/service/kms"
	_ "github.com/aws/aws-sdk-go-v2/service/kms/types"
	_ "github.com/aws/aws-sdk-go-v2/service/s3"
	_ "github.com/aws/aws-sdk-go-v2/service/s3/types"
	_ "github.com/aws/smithy-go"
)
