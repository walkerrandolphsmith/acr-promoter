terraform {
  required_version = ">= 1.6"
  required_providers {
    azurerm = {
      source  = "hashicorp/azurerm"
      version = "~> 5.16"
    }
    azuread = {
      source  = "hashicorp/azuread"
      version = "~> 3.10"
    }
  }
}

# The destination tenant: the cluster, the destination registry and the
# promoter's managed identity live here.
provider "azurerm" {
  features {}
  tenant_id       = var.destination_tenant_id
  subscription_id = var.destination_subscription_id
}

# The source tenant: the source registry and the reader app registration.
provider "azurerm" {
  alias = "source"
  features {}
  tenant_id       = var.source_tenant_id
  subscription_id = var.source_subscription_id
}

provider "azuread" {
  alias     = "source"
  tenant_id = var.source_tenant_id
}
