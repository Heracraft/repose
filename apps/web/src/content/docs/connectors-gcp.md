---
title: Google Cloud connector
description: Let a project's agents use Google Cloud with roles you grant, through workload identity federation, with no Google key stored anywhere.
section: Using repose
order: 14.24
---

The Google Cloud connector stores nothing secret. A workload identity pool in your project trusts repose's identity provider, `https://id.repose.run`, and each scope is a principal you grant roles to. While a grant lives, the machine gets a token from repose every 30 minutes, and Google exchanges it for access as that scope's principal.

## Connect

1. In your Google Cloud project, make a workload identity pool and an OIDC provider for `https://id.repose.run` that maps `google.subject` to `assertion.sub`.
2. On the dashboard, open **Settings**, **Connectors**, **Google Cloud**, and paste the provider's name, such as `projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose`. A scope can also act as a service account: paste its email.
3. The connector's page shows each scope's principal and the `gcloud` commands that grant it roles. Run them, or grant the same in the Google Cloud console.

Each principal is one scope's subject in your pool, `repose:connector:<id>:scope:<scope>`, so a `viewer` grant gets only the roles you gave the viewer principal.

## Scopes

| Scope | Acts as |
|---|---|
| `viewer` | The viewer principal, or the viewer service account you named |
| `editor` | The editor principal, or the editor service account you named |

## What the agents see

- `GOOGLE_APPLICATION_CREDENTIALS` in every shell, pointing at a credential file the Google Cloud libraries read, and `CLOUDSDK_AUTH_CREDENTIAL_FILE_OVERRIDE` at the same file for `gcloud`. The `gcloud` CLI isn't installed.
- No MCP server yet. Google's MCP servers are one per service, and repose adds them once they are shown to take these tokens.

When the account has two Google Cloud connectors, only the one marked **env default** sets those variables.
