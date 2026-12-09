data "azurerm_kubernetes_cluster" "aks" {
  name                = var.aks_name
  resource_group_name = var.aks_resource_group_name
}

data "azurerm_container_registry" "destination" {
  name                = var.destination_registry_name
  resource_group_name = var.destination_registry_resource_group_name
}

data "azurerm_container_registry" "source" {
  provider            = azurerm.source
  name                = var.source_registry_name
  resource_group_name = var.source_registry_resource_group_name
}

module "destination" {
  source = "../../modules/destination"

  resource_group_name     = var.identity_resource_group_name
  location                = data.azurerm_kubernetes_cluster.aks.location
  destination_registry_id = data.azurerm_container_registry.destination.id
  oidc_issuer_url         = data.azurerm_kubernetes_cluster.aks.oidc_issuer_url
  namespace               = var.namespace
  service_account_name    = var.service_account_name
}

module "source" {
  source = "../../modules/source"
  providers = {
    azuread = azuread.source
    azurerm = azurerm.source
  }

  source_registry_id   = data.azurerm_container_registry.source.id
  oidc_issuer_url      = data.azurerm_kubernetes_cluster.aks.oidc_issuer_url
  namespace            = var.namespace
  service_account_name = var.service_account_name
}
