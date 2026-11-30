# repose production.
#
# Everything this environment is made of lives in ../modules/environment; this
# root pins the state key, configures the providers, and supplies the values
# that are true of production and nowhere else.
#
# Plan and apply through the Makefile: `make plan ENV=prod`, `make apply ENV=prod`.

terraform {
  required_version = ">= 1.6.0"

  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = ">= 4.0, < 5.0"
    }
    cloudflare = {
      source  = "cloudflare/cloudflare"
      version = ">= 5.0, < 6.0"
    }
  }

  # Created by hand on 2026-09-19 (docs/ops/AZURE-SETUP.md step 5) and
  # described by infra/bootstrap. Never managed from here: an apply that could
  # destroy this container could destroy the state describing it.
  # Locking is by blob lease; `tofu force-unlock` is in infra/README.md.
  backend "azurerm" {
    resource_group_name  = "repose-prod"
    storage_account_name = "reposetfstate3912"
    container_name       = "tfstate"
    key                  = "azure.tfstate"
    use_azuread_auth     = true
  }
}

provider "azurerm" {
  features {}
  # The snapshot account has shared keys disabled (module storage), so the
  # provider must talk to its data plane with Entra credentials or its
  # post-create readiness poll fails with 403 (seen on the first apply).
  storage_use_azuread = true
  subscription_id     = var.subscription_id

  # The subscription's resource providers were registered by hand
  # (docs/ops/AZURE-SETUP.md step 3). Letting the provider re-check them on
  # every plan adds minutes of polling against Azure Resource Manager for a
  # question whose answer never changes. A new subscription registers them
  # once, by following that step.
  resource_provider_registrations = "none"
}

# Token from the CLOUDFLARE_API_TOKEN environment variable. It is scoped to
# DNS edit on repose.run and is never written to a file in this repository.
provider "cloudflare" {}

module "environment" {
  source = "../modules/environment"

  env                 = "prod"
  resource_group_name = var.resource_group_name
  zone                = var.zone

  operator_cidrs         = var.operator_cidrs
  coolify_manager_cidrs  = var.coolify_manager_cidrs
  control_web_cidrs      = var.control_web_cidrs
  edge_operator_ssh_port = var.edge_operator_ssh_port

  operator_authorized_keys = var.operator_authorized_keys
  ssh_private_key_path     = var.ssh_private_key_path
  api_identity_object_id   = var.api_identity_object_id
  operator_object_id       = var.operator_object_id

  flake_path = var.flake_path
  build_on   = var.build_on

  # Both left at their defaults. null means every machine is installed
  # through the image this flake builds, which the apply builds ahead of any
  # VM; they are here so an operator bisecting an install can pin an image
  # or shorten the deadline for one apply with -var, without editing a
  # module. 45m is a deadline on a 15-to-20-minute install, not a budget.
  kexec_image      = var.kexec_image
  install_deadline = var.install_deadline

  hosts       = var.hosts
  join_tokens = var.join_tokens

  host_flake_attrs = var.host_flake_attrs

  # The globals are host-01's shape, a D16s_v7 with a 512 GB data disk
  # (DECISIONS I-14, I-39). A bigger host names its own values in host_shapes
  # instead, so it is added on an apply that leaves every host already
  # carrying guests out of the plan.
  host_size           = var.host_size
  host_class          = var.host_class
  host_data_disk_gb   = var.host_data_disk_gb
  host_os_disk_gb     = var.host_os_disk_gb
  host_data_disk_iops = var.host_data_disk_iops
  host_data_disk_mbps = var.host_data_disk_mbps
  host_shapes         = var.host_shapes

  # Prod owns repose-prod outright, so the inventory check speaks here
  # (DECISIONS I-1004). Declared and passed rather than left to the module
  # default: a global the root never passes is one prod cannot set, which is
  # how host_os_disk_gb sat at the module's 256 unreachable from here.
  resource_group_is_exclusive = var.resource_group_is_exclusive

  # Comes from the environment's tfvars, which is where somebody reads it.
  # The variable has no default, so a plan without that file fails rather than
  # silently picking a security type (docs/workstreams/11-infra-opentofu.md §6).
  host_security_type = var.host_security_type

  edge_size          = var.edge_size
  coolify_count      = var.coolify_count
  coolify_public_key = var.coolify_public_key
  coolify_size       = var.coolify_size

  edge_wireguard_public_key = var.edge_wireguard_public_key

  snapshots_account_name = var.snapshots_account_name
  keyvault_name          = var.keyvault_name
  park_keyvault_name     = var.park_keyvault_name

  connectors_keyvault_name  = var.connectors_keyvault_name
  connector_proxy_object_id = var.connector_proxy_object_id
  oidc_sign_key_name        = var.oidc_sign_key_name

  manage_dns         = var.manage_dns
  cloudflare_zone_id = var.cloudflare_zone_id
  dns_zone           = var.dns_zone
  # Empty: the zone is repose.run itself, so the dashboard is the apex
  # (DECISIONS I-1156).
  dns_prefix = ""

  alerts_enabled = var.alerts_enabled
  alert_email    = var.alert_email
}
