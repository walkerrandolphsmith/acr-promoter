output "helm_values" {
  description = "Values for the acr-promoter Helm chart."
  value = {
    workloadIdentity = {
      clientId = module.destination.client_id
    }
    config = {
      source = {
        registry = data.azurerm_container_registry.source.login_server
        tenantId = module.source.tenant_id
        clientId = module.source.client_id
      }
      destination = {
        registry = data.azurerm_container_registry.destination.login_server
      }
    }
  }
}
