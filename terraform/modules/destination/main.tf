# The promoter's own identity, in the tenant that hosts the cluster and the
# destination registry. The pod's projected service account token is
# exchanged for an Entra token for this identity, which can push to the
# destination registry and nothing else.

resource "azurerm_user_assigned_identity" "promoter" {
  name                = var.name
  resource_group_name = var.resource_group_name
  location            = var.location
  tags                = var.tags
}

resource "azurerm_federated_identity_credential" "promoter" {
  name                      = "${var.namespace}-${var.service_account_name}"
  user_assigned_identity_id = azurerm_user_assigned_identity.promoter.id
  issuer                    = var.oidc_issuer_url
  subject                   = "system:serviceaccount:${var.namespace}:${var.service_account_name}"
  audience                  = [var.audience]
}

resource "azurerm_role_assignment" "push" {
  scope                = var.destination_registry_id
  role_definition_name = var.role_definition_name
  principal_id         = azurerm_user_assigned_identity.promoter.principal_id
  principal_type       = "ServicePrincipal"
  description          = "acr-promoter pushes promoted images"
}
