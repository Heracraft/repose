---
title: AWS connector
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

`viewer` and `editor`. A `viewer` grant can't use the `editor` role.

An agent can ask for less: `read` or `edit` of `s3`, `lambda`, `logs`, `dynamodb`, `sqs`, `ecr`, `cloudwatch` or `amplify`, on every resource or one, like `s3:edit:my-bucket/uploads` or `lambda:read:deploy-fn`. The grant then holds only those actions.

`amplify` covers Amplify Hosting (`aws amplify`), which deploys static sites by upload. Only `amplify:edit` on every app can create an app. The new Amplify (`aws amplifygen3`) needs IAM to create one, which no AWS grant holds. When you add a domain, Amplify lists your Route 53 zones with the grant.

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
