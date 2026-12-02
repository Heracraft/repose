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

## What the agents see

- The AWS SDKs and the `aws` CLI use the grant: the AWS environment variables are set on the machine.
- The [AWS MCP Server](https://docs.aws.amazon.com/agent-toolkit/latest/userguide/getting-started-aws-mcp-server.md), signed as the grant's role.

A secret named `AWS_ACCESS_KEY_ID` comes before the grant, as it does for any AWS tool. With two AWS connectors, the one marked **Default for command-line tools** sets the environment.
