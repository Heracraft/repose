---
title: AWS connector
search_title: Scoped AWS access for Claude Code without stored keys
description: Let agents use AWS through roles in your account. No AWS key is stored anywhere, and no AWS credential enters the machine.
section: Using repose
parent: connectors
order: 14.225
---

*The connector shows **Not set up yet** until you paste the role ARNs in step 3.*

## Connect

1. Connect AWS with no roles.

   ::: tabs
   === Dashboard
   **Connectors** → **Add a connector** → **AWS**
   === CLI
   ```
   $ repose connectors add aws
   ```
   :::

2. On the connector's page, download the CloudFormation template and create a stack from it in your AWS account (**Upload a template file**). It makes one IAM role per scope.
3. When the stack is complete, copy the two role ARNs from its **Outputs** tab and paste them on the connector's page. A new role is sometimes refused for a few seconds: press **Check again**.

## Scopes

`viewer` (`ReadOnlyAccess`) and `editor` (`PowerUserAccess`). A `viewer` grant cannot use the `editor` role.

An agent can ask for a narrow scope instead of a preset: comma-joined `service:read[:resource]` or `service:edit[:resource]` parts, like `s3:edit:my-bucket/uploads`, `lambda:read:deploy-fn`, or `ec2:read,pricing:read`. Repose attaches a session policy to the assumed role so the grant holds only those actions.

| Category | Services (`read` and `edit`) | Read-only services (`read` only) |
| --- | --- | --- |
| Compute and containers | `ec2`, `ecs`, `eks`, `ecr`, `lambda`, `autoscaling`, `batch` | |
| Storage | `s3`, `s3config`, `efs`, `backup` | |
| Databases and analytics | `dynamodb`, `rds`, `elasticache`, `opensearch`, `athena`, `glue` | |
| Networking, DNS and edge | `elb`, `route53`, `cloudfront`, `apigateway`, `acm`, `waf` | |
| Messaging, events and workflow | `sqs`, `sns`, `events`, `scheduler`, `stepfunctions`, `ses`, `kinesis` | |
| Observability | `logs`, `cloudwatch`, `xray` | |
| Security, secrets and config | `secretsmanager`, `ssm`, `kms` | `iam`, `accessanalyzer`, `organizations`, `account` |
| IaC and DevOps | `amplify`, `cloudformation`, `codebuild`, `codepipeline` | |
| Billing, pricing and quotas | `budgets`, `quotas` | `pricing`, `ce`, `savingsplans`, `support` |
| AI and ML | `bedrock` | |

Run `repose-mcp status --json` on a machine to see each service's optional resource format.

- Regional services with no other resource (`ec2`, `elb`, `cloudwatch`, `bedrock`, `apigateway`, `autoscaling`, `batch`, `elasticache`, `glue`, `ses`, `xray`, `accessanalyzer`, `quotas`) take an optional AWS region as the resource, like `ec2:edit:eu-central-1`. Omit the region to cover all regions; name one region to limit the grant to that region.
- An agent asks for `s3` to reach a bucket's objects and for `s3config`, on a whole bucket, to reach its settings. With `s3config:read:my-bucket` it reads the settings and the bucket policy and lists object names, which is what `terraform plan` reads for a bucket.
- With `s3config:edit` an agent changes lifecycle rules, versioning and tags. With a lifecycle rule it can delete every object in the bucket. To change a bucket's policy, ACL, public access block, ownership, default encryption, CORS, website, replication, logging or notifications, an agent needs `editor`.
- `secretsmanager:read` inspects secret metadata under `ReadOnlyAccess`; `secretsmanager:edit` reads and updates secret values under `PowerUserAccess` and omits `DeleteSecret`.
- `ssm` covers Parameter Store (`GetParameter*`, `PutParameter`, `DeleteParameter*`) and excludes `SendCommand` and `StartSession`.
- `kms:read` inspects key metadata; `kms:edit` adds cryptographic operations and omits `ScheduleKeyDeletion` and `PutKeyPolicy`.
- `iam:read`, `organizations:read`, and `account:read` ride on the `viewer` role (`ReadOnlyAccess`). Because `PowerUserAccess` excludes those three services, you cannot combine them with `edit` parts in one grant.
- `amplify` covers Amplify Hosting (`aws amplify`), which deploys static sites by upload. Only `amplify:edit` on every app can create an app. The new Amplify (`aws amplifygen3`) needs IAM to create one, which no AWS grant holds. When you add a domain, Amplify lists your Route 53 zones with the grant.
- AWS caps inline session policies at 2,048 characters. If combining a new ask with a live grant passes that limit, revoke the live grant first or ask for fewer services.

## What the agents see

- The AWS SDKs and the `aws` CLI send calls through repose with placeholder keys (`AWS_ENDPOINT_URL`), and repose signs each call outside the machine. No AWS credential enters the machine, and revoking a grant stops access at once.
- The [AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md), signed outside the machine as the grant's role.

A secret named `AWS_ACCESS_KEY_ID` comes before the grant, as it does for any AWS tool. With two AWS connectors, the one marked **Default for command-line tools** sets the environment.

## Limits

- Requests pass through repose and stop at 10 MiB. Large S3 uploads and ECR image pushes fail.
- Offline signing like `aws s3 presign` and non-HTTP tools like SSM Session Manager do not work.
- Tools that ignore `AWS_ENDPOINT_URL` cannot reach AWS.

## When AWS refuses a role

If a role's trust policy stops naming repose, AWS refuses the grant's role. The connector shows **Roles refused** and you get one notification. The agent reads which role AWS refused:

```text
AWS refused the aws connector's viewer role.
The account owner can check its trust at
https://repose.run/connectors.
```

Fix the trust policy from the CloudFormation template, then press **Check again**. Machines with a grant get credentials within a minute.
