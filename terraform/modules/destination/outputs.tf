output "client_id" {
  description = "Client ID of the managed identity. Set it as the Helm value workloadIdentity.clientId."
  value       = azurerm_user_assigned_identity.promoter.client_id
}

output "principal_id" {
  description = "Object ID of the managed identity's service principal."
  value       = azurerm_user_assigned_identity.promoter.principal_id
}

output "tenant_id" {
  description = "Tenant of the managed identity."
  value       = azurerm_user_assigned_identity.promoter.tenant_id
}

output "id" {
  description = "Resource ID of the managed identity."
  value       = azurerm_user_assigned_identity.promoter.id
}

output "service_account_subject" {
  description = "Kubernetes service account the federated credential trusts."
  value       = azurerm_federated_identity_credential.promoter.subject
}
