variable "name" {
  description = "Name of the user-assigned managed identity the promoter runs as."
  type        = string
  default     = "id-acr-promoter"
}

variable "resource_group_name" {
  description = "Resource group for the managed identity."
  type        = string
}

variable "location" {
  description = "Azure region for the managed identity."
  type        = string
}

variable "destination_registry_id" {
  description = "Resource ID of the destination container registry."
  type        = string
}

variable "role_definition_name" {
  description = "Role granted on the destination registry. AcrPush, or \"Container Registry Repository Writer\" for a registry that uses ABAC repository permissions."
  type        = string
  default     = "AcrPush"
}

variable "oidc_issuer_url" {
  description = "OIDC issuer URL of the Kubernetes cluster that runs the promoter (for AKS, the cluster's oidc_issuer_url)."
  type        = string
}

variable "namespace" {
  description = "Kubernetes namespace of the promoter's service account."
  type        = string
  default     = "acr-promoter"
}

variable "service_account_name" {
  description = "Name of the promoter's Kubernetes service account."
  type        = string
  default     = "acr-promoter"
}

variable "audience" {
  description = "Audience of the projected service account token. Azure Workload Identity uses api://AzureADTokenExchange."
  type        = string
  default     = "api://AzureADTokenExchange"
}

variable "tags" {
  description = "Tags for the managed identity."
  type        = map(string)
  default     = {}
}
