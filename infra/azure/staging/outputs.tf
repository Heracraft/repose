output "edge_public_ip" {
  description = "The environment's ssh. name (ssh.repose-staging.herakraft.co) and every host's WireGuard endpoint."
  value       = module.environment.edge_public_ip
}

output "edge_ssh_jump" {
  description = "Operator jump target for reaching hosts."
  value       = module.environment.edge_ssh_jump
}

output "control_public_ip" {
  description = "Where the environment's dashboard and api names (repose-staging.herakraft.co, api.repose-staging.herakraft.co) resolve."
  value       = module.environment.control_public_ip
}

output "control_private_ip" {
  description = "Where hosts reach the api's gRPC listener on the VNet (nix/hosts/<host>.nix apiAddr)."
  value       = module.environment.control_private_ip
}

output "guest_egress_ip" {
  description = "Address every guest egresses from."
  value       = module.environment.guest_egress_ip
}

output "hosts" {
  description = "Per-host private address, jump target and class."
  value       = module.environment.hosts
}

output "snapshots" {
  description = "Snapshot account, container, endpoint and the host identity's client id."
  value       = module.environment.snapshots
}

output "keyvault" {
  description = "Vault URI and wrapping-key id for the api's environment."
  value       = module.environment.keyvault
}

output "fqdns" {
  description = "DNS names created."
  value       = module.environment.fqdns
}

output "park_keyvault" {
  description = "The guest park's vault URI and key name (DECISIONS I-653)."
  value       = module.environment.park_keyvault
}

output "connectors_keyvault" {
  description = "The connector proxy's vault URI and key name (DECISIONS I-1840)."
  value       = module.environment.connectors_keyvault
}

output "oidc_sign_key_id" {
  description = "The OIDC issuer's signing key id (DECISIONS I-1854)."
  value       = module.environment.oidc_sign_key_id
}
