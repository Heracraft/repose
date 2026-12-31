---
title: Google Cloud connector
search_title: Google Cloud access for Claude Code, no stored keys
description: Let agents use Google Cloud with roles you grant. No Google key is stored anywhere; the machine gets short-lived tokens.
section: Using repose
parent: connectors
order: 14.24
---

*The connector shows **Not set up yet** until you finish step 3.*

Nothing secret is stored. A workload identity pool in your project trusts repose, and each scope is a principal you grant roles to. While a grant lives, the machine gets short-lived tokens that act as that scope's principal.

## Connect

1. In your Google Cloud project, make a workload identity pool.
2. Connect Google Cloud with the name its provider will have, such as `projects/123456789012/locations/global/workloadIdentityPools/repose/providers/repose`.

   ::: tabs
   === Dashboard
   **Connectors** → **Add a connector** → **Google Cloud**
   === CLI
   ```
   $ repose connectors add gcp --input audience=PROVIDER
   ```
   :::

3. The connector's page shows the `gcloud` commands that make the provider and grant each scope its roles. Run them, or do the same in the Google Cloud console.

Grant roles to each scope's principal, never to the whole pool, or a `viewer` grant gets the `editor`'s roles too. Each connector needs a provider of its own.

## Scopes

`viewer` and `editor`, each acting as its own principal, or as a service account you name on the connector's page.

## What the agents see

The Google Cloud libraries and `gcloud` use the grant: the Google Cloud environment variables are set on the machine.

With two Google Cloud connectors, the one marked **Default for command-line tools** sets the environment.
