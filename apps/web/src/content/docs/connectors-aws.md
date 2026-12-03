---
title: AWS connector
description: Let agents use AWS through roles in your account. No AWS key is stored anywhere; the machine gets credentials that last an hour.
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

An agent can ask for less: `read` or `edit` of `s3`, `lambda`, `logs`, `dynamodb`, `sqs`, `ecr` or `cloudwatch`, on every resource or one, like `s3:edit:my-bucket/uploads` or `lambda:read:deploy-fn`. The grant then holds only those actions.

## What the agents see

- The AWS SDKs and the `aws` CLI use the grant's credentials, which last an hour at most and renew while the grant lasts. The token that can assume your role never reaches the machine.
- The [AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md), signed as the grant's role.

A secret named `AWS_ACCESS_KEY_ID` comes before the grant, as it does for any AWS tool. With two AWS connectors, the one marked **Default for command-line tools** sets the environment.

## When AWS refuses a role

If a role's trust policy stops naming repose, AWS refuses the grant's role. The connector shows **Roles refused** and you get one notification. The agent reads which role AWS refused:

```text
AWS refused the aws connector's viewer role.
The account owner can check its trust at
https://repose.run/connectors.
```

Fix the trust policy from the CloudFormation template, then press **Check again**. Machines with a grant get credentials within a minute.
