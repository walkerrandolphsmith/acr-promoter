output "client_id" {
  description = "Client ID of the app registration. Set it as the Helm value config.source.clientId."
  value       = azuread_application.promoter.client_id
}

output "tenant_id" {
  description = "Source tenant ID. Set it as the Helm value config.source.tenantId."
  value       = data.azuread_client_config.current.tenant_id
}

output "service_principal_object_id" {
  description = "Object ID of the app's service principal in the source tenant."
  value       = azuread_service_principal.promoter.object_id
}

output "service_account_subject" {
  description = "Kubernetes service account the federated credential trusts."
  value       = azuread_application_federated_identity_credential.promoter.subject
}
