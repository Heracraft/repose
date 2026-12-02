# Azure and external accounts: what to do before agents start

Plain-English checklist. Everything here is a one-time human action that
OpenTofu cannot do for you, or that agents should not be trusted to do with
your money. Do them in order; most take minutes, the quota request can take
a day.

## In Azure

1. **Pick the subscription and confirm the credits are on it.** Note the
   credit expiry date; put it in your calendar a month early. Everything
   below goes into this subscription.

2. **Check vCPU quota in East US.** Portal: Quotas → Compute → filter
   region East US. Every VM is in the Dsv7 family, and new hosts in the
   Dasv7 family (`host_shapes` and
   `host_size`, `edge_size` and `coolify_size` in
   `infra/azure/prod/prod.tfvars`):
   - `Standard Dsv7 Family vCPUs` (`StandardDsv7Family`): 350. Checked
     2026-10-25: 32 used, 96 with host-02.
   - `Standard Dasv7 Family vCPUs`: 350. Checked 2026-12-02: 0 used; an
     AMD host-03 (`D32as_v7`) takes 32 (DECISIONS I-1894).
   - `Total Regional vCPUs`: **350** since 2026-10-14 (raised from 65;
     `docs/ops/LAUNCH.md` §3). Checked 2026-10-25: 40 used, 104 with
     host-02. Two hosts plus the control VM and the edge are 86
     (16 + 64 + 4 + 2).

   Neither needs a request. A raise is often automatic within minutes; if
   it goes to a ticket it can take a day.

3. **Register resource providers** (done 2026-09-19; once per subscription): Microsoft.Compute, Microsoft.Network, Microsoft.Storage,
   Microsoft.KeyVault, Microsoft.ManagedIdentity. Portal: Subscription →
   Resource providers → Register.

4. **Create a resource group** named `repose-prod` in East US. Done
   2026-09-19. OpenTofu will put everything in it, and deleting it later
   deletes everything.

5. **Create the OpenTofu state store by hand.** Done 2026-09-19: storage
   account `reposetfstate3912` in `repose-prod`, container `tfstate`, blob
   versioning on, Standard LRS, no public access. Backend key
   `azure.tfstate`, auth via `az login`. This account must never be managed
   by OpenTofu itself.

6. **Decide how OpenTofu authenticates.** For now: `az login` on the machine
   running it (the dev shell provides `az`). Later, for CI, a service
   principal with Contributor on `repose-prod` and Key Vault Administrator
   on the vault. Do not create a subscription-wide Owner principal.

7. **Set a budget alert.** Cost Management → Budgets: $1,000 a month for
   the pre-launch month, with emails at 50, 80 and 100 percent. Two hosts
   and the control plane cost about $4,751 a month, so set it to $5,000 with
   the second host, and to about $4,000 once host-01 is retired, or it fires
   every month: host-02 adds about $3,420 a month of its own (VM, OS disk,
   2,048 GiB of Premium SSD v2 and its provisioned IOPS and throughput), and
   retiring host-01 later gives back about $940 of that (`infra/README.md`
   "Cost"). A forgotten `D16s_v7` burns $25 a day; a `D64s_v7`, about $100.

8. **Know the two settings agents must get right, so you can check them.**
   Hosts are AMD Dasv7 (or Dalsv7), or Intel Dsv7 (host-02 is a `Standard_D32s_v7`; each host's size is its own `host_shapes` entry, DECISIONS I-14, I-39, I-1894) with security type `Standard`. New hosts are AMD: on v7, beside ten busy neighbours, a guest's 10 ms sleep overran by 69-96 ms at p99 on Intel and under 1 ms on AMD, and the AMD size costs 31 percent less (`docs/reports/2026-12-02-guest-speed.md`). This subscription cannot create v5 or v6 sizes at all (verified 2026-09-20); the v7 families come with a 350 vCPU quota each, so no quota request is needed for them.
   The portal defaults to Trusted Launch, which silently disables nested
   virtualization. AMD sizes other than Dasv7 and Dalsv7 are refused: older
   ones are unmeasured, and a size with a local disk (a `d` before the `s`,
   like this dev box's `D8alds_v7`) fails the installer's disk check. If East
   US has no capacity for the AMD size when a host is created, the fallback
   is the same Intel size (`D32as_v7` to `D32s_v7`), then another region.

9. **Have an SSH key for bootstrapping.** nixos-anywhere needs to SSH into
   the fresh Ubuntu VM as `azureuser` with your key. The key on this box
   or your laptop is fine; its public key goes into the OpenTofu variables.

10. **The connector proxy's app registration** (DECISIONS I-1836,
    I-1840), when connectors go live (proposal 2026-11-30 §17 item 1):
    Entra ID, App registrations, new, `repose-connector-proxy`, single
    tenant, no redirect URI; under Certificates & secrets make a client
    secret. Put its tenant id, client id and secret in the
    `connector-proxy` Coolify application's env
    (`ops/coolify/connector-proxy.env.example`), and its service
    principal's object id in tofu as `connector_proxy_object_id` with
    `connectors_keyvault_name` set: the apply makes the vault and the
    `connector-wrap` key and gives this principal Get and UnwrapKey on
    that vault, nothing else, and gives the api nothing there.
    `oidc_sign_key_name` makes the OIDC issuer's signing key in the api's
    own vault and gives the api Sign.

## Outside Azure

10. **Postgres backups.** Nothing here, by design: Coolify runs
    them and the destination is configured in your own Coolify, on the
    Postgres service's Backups tab (`DECISIONS.md` I-112). No bucket, no
    token, no schedule and no check exist on the repose side. The one
    thing worth reading before you need it is `docs/ops/coolify.md`,
    "The instance's .env is half any backup".

11. **DNS for `repose.run`.** Until a token is in `CLOUDFLARE_API_TOKEN`
    and `manage_dns = true`, create these by hand as A records **with the
    proxy off**: `ssh` → the edge's IP, and `@`, `www`, `api` and `hooks`
    → the control plane's (`hooks` → the edge's). The table with the
    reasons is in `infra/README.md`, "DNS while manage_dns is false";
    `*.repose.run` for previews is later. Logto stays on your personal
    server at `accounts.herakraft.co` and its hostname does not change.

    A zone can answer a name that has no record, which is worse than no
    answer: `herakraft.co` serves every name under it from a **proxied
    wildcard**, so before the move to `repose.run` (I-1156) the repose
    names resolved to Cloudflare's proxy, which carries neither SSH nor
    WireGuard, and `ssh.repose.herakraft.co` reached the wrong place
    instead of failing to resolve (`DECISIONS.md` I-72). The old names
    keep answering while installed CLIs move; leave their records alone.

12. **Logto.** In your existing Logto: create an API resource with
    identifier `https://api.repose.herakraft.co` (an audience, not an
    address: it did not move with the api, DECISIONS I-1156); a Native application
    named `repose-cli` (device flow and loopback redirect
    `http://127.0.0.1:*/callback` allowed); a Single-page application named
    `repose-web` with redirect `https://repose.run/callback`.
    Confirm the GitHub connector is enabled. Copy the app ids and the
    issuer URL; agents need them as environment variables, never in git.

13. **Polar.** A sandbox organization at sandbox.polar.sh is enough to
    start (DECISIONS I-604). Create an organization access token
    (Settings > Developers; `polar_oat_...`) with the scopes the bootstrap
    names when one is missing. The objects the api needs are step 17, once
    there is a hostname to point the webhook at. The production
    organization is a launch step (`LAUNCH.md`), not a prerequisite.

14. **Resend.** Verify the sending domain `mailing.repose.run`, which is
    what `NOTIFY_FROM` sends as (`repose <notify@mailing.repose.run>`), and
    copy an API key.

15. **GitHub.** The repo should be private until the leaked-key history is
    handled (see `CHECKLIST.md`). Agents need push access to `main`.

16. **Cachix.** Create a cache named `repose` at cachix.org (public; the
    agents are public binaries). Copy its public key (`repose.cachix.org-1:
    ...`) into `repose.host.overlayCache.publicKey` with the URL
    `https://repose.cachix.org` in `nix/hosts/host-01.nix` (or the generic
    host), and add the cache's auth token to the GitHub repository as the
    secret `CACHIX_AUTH_TOKEN`. CI then pushes the agent overlay on every
    push to `main` and hosts substitute the agents instead of fetching
    upstream (DECISIONS I-46). Until then builds fetch the release
    binaries themselves, which is slower but correct.

17. **Polar objects and the webhook** (after the api has a hostname; do it
    in the sandbox first and repeat in production before launch). Nothing
    is clicked together by hand (DECISIONS I-604). With the organization
    access token, from a checkout of this repository:

    ```
    ops/polar/bootstrap.sh > /tmp/polar.env     # prompts for polar_oat_...
    ```

    It uses `POLAR_ENVIRONMENT` (sandbox by default) and points the
    webhook at `https://api.repose.run/v1/billing/webhook` unless
    given `--webhook-url`. It creates, or finds on a
    rerun by `metadata.repose`: the meter "Egress overage" (events named
    `egress_overage`, the sum of `metadata.gb`); the products `repose
    Solo`, `repose Plus` and `repose Pro`, each with its monthly price
    ($29, $59, $99), a metered price of 5 cents a unit on that meter and a
    seven-day trial; the introductory discount ($9 off, repeating 3 months,
    Solo's product only, no code); and the webhook endpoint (raw format,
    `api_version` 2026-10) subscribed to the eight events of 09-billing.md
    §5.11. It also sets the organization: one subscription per customer,
    trial abuse prevention, plan and seat changes off in the customer
    portal, metered usage shown, prices exclusive of tax, and Polar's
    customer emails that repose sends itself (trial ending, past due,
    cancellation, revoked, updated) off. It refuses a
    production organization unless given `--production`. `/tmp/polar.env`
    is the block to paste into the api's Coolify environment (both `api`
    and `api-grpc`): `POLAR_ENVIRONMENT`, `POLAR_PRODUCT_SOLO`,
    `POLAR_PRODUCT_PLUS`, `POLAR_PRODUCT_PRO`, `POLAR_PRODUCT_OWN` (the Own
    hardware plan; paste it only where that plan is to be sold, I-1364),
    `POLAR_DISCOUNT_INTRO` and,
    on the run that creates the endpoint, `POLAR_WEBHOOK_SECRET` (a rerun
    names the endpoint's page in Polar, which shows it); add
    `POLAR_ACCESS_TOKEN` beside them. Coolify restarts the app itself. Delete the file afterwards: it holds the webhook secret.

    Tax needs nothing here: Polar is the merchant of record and adds it
    at checkout for the buyer's country.

    Until `POLAR_ACCESS_TOKEN` is set the api runs normally, the billing
    routes answer `503 billing_disabled` and every start of a non-exempt
    account is refused with `subscription_required` (DECISIONS I-16,
    I-289); with it set but the environment, the webhook secret, a product
    or the discount missing, the api refuses to start rather than selling
    nothing quietly. The web application needs no Polar value: the
    checkout is Polar's hosted page, reached from the URL
    `POST /billing/checkout` answers.

## What you do not need to do

- Create VMs, networks, disks, Key Vault, Blob containers: OpenTofu does
  that (workstream 11).
- Install NixOS on anything by hand: nixos-anywhere does that from the
  flake (workstream 01, 06).
- Set up Grafana: your existing Loki and Grafana are reused; workstream 10
  adds Prometheus there and needs a WireGuard peer on that server, which is
  the one manual step on your personal box.

## The benchmark you chose to skip

The M0 gate would have measured the nested-virtualization penalty before
committing to Azure hosts. Skipping it means the first M1 host is the
benchmark in practice: workstream 03's checklist records real build, Docker
and clone timings from that host into `RESEARCH.md`, and the Hetzner
fallback (`DECISIONS.md` R3-20) stays available if they are bad.
