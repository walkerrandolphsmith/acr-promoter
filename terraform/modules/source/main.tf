# A reader in the source tenant. The promoter presents its cluster's projected
# service account token as a client assertion for this app registration, so no
# secret or certificate exists anywhere. The app holds only a data-plane role
# on the source registry: no subscription or resource group roles, which is
# why the promoter talks to the registry's token endpoints instead of ARM.

data "azuread_client_config" "current" {}

resource "azuread_application" "promoter" {
  display_name     = var.display_name
  owners           = length(var.owners) > 0 ? var.owners : [data.azuread_client_config.current.object_id]
  sign_in_audience = "AzureADMyOrg"
  notes            = "Used by acr-promoter in another tenant to pull images from this tenant's registry."
}

resource "azuread_service_principal" "promoter" {
  client_id = azuread_application.promoter.client_id
  owners    = length(var.owners) > 0 ? var.owners : [data.azuread_client_config.current.object_id]
}

resource "azuread_application_federated_identity_credential" "promoter" {
  application_id = azuread_application.promoter.id
  display_name   = "${var.namespace}-${var.service_account_name}"
  description    = "Trusts the acr-promoter service account of the promoting cluster."
  issuer         = var.oidc_issuer_url
  subject        = "system:serviceaccount:${var.namespace}:${var.service_account_name}"
  audiences      = [var.audience]
}

resource "azurerm_role_assignment" "pull" {
  for_each = toset(concat([var.role_definition_name], var.additional_role_definition_names))

  scope                = var.source_registry_id
  role_definition_name = each.value
  principal_id         = azuread_service_principal.promoter.object_id
  principal_type       = "ServicePrincipal"
  description          = "acr-promoter reads images to promote"
}
